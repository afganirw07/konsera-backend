package checkout

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

func issueTickets(ctx context.Context, tx *sql.Tx, bookingID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO tickets (booking_item_id, owner_user_id, ticket_code, qr_token)
		SELECT bi.id, b.user_id,
		       upper(substr(md5(bi.id::text || gen_random_uuid()::text), 1, 20)),
		       encode(gen_random_bytes(32), 'hex')
		FROM booking_items bi
		JOIN bookings b ON b.id = bi.booking_id
		CROSS JOIN generate_series(1, bi.quantity)
		WHERE bi.booking_id = $1
		ON CONFLICT (ticket_code) DO NOTHING
	`, bookingID)
	return err
}

func releaseBookingHold(ctx context.Context, tx *sql.Tx, bookingID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE ticket_inventories ti
		SET held_count = GREATEST(ti.held_count - bi.quantity, 0),
		    version = ti.version + 1,
		    updated_at = NOW()
		FROM (
			SELECT ticket_tier_id, event_session_id, SUM(quantity) AS quantity
			FROM booking_items
			WHERE booking_id = $1
			GROUP BY ticket_tier_id, event_session_id
		) bi
		WHERE ti.ticket_tier_id = bi.ticket_tier_id
		  AND ti.event_session_id = bi.event_session_id
	`, bookingID)
	return err
}

func (r *Repository) ExpireStale(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err = tx.ExecContext(ctx, `
		WITH expired AS (
			DELETE FROM carts
			WHERE held_until <= NOW()
			RETURNING ticket_tier_id, event_session_id, quantity
		), grouped AS (
			SELECT ticket_tier_id, event_session_id, SUM(quantity) AS quantity
			FROM expired
			GROUP BY ticket_tier_id, event_session_id
		)
		UPDATE ticket_inventories ti
		SET held_count = GREATEST(ti.held_count - grouped.quantity, 0),
		    version = ti.version + 1,
		    updated_at = NOW()
		FROM grouped
		WHERE ti.ticket_tier_id = grouped.ticket_tier_id
		  AND ti.event_session_id = grouped.event_session_id
	`); err != nil {
		return err
	}

	if _, err = tx.ExecContext(ctx, `
		WITH expired AS (
			UPDATE bookings
			SET status = 'expired'
			WHERE status IN ('pending', 'awaiting_payment')
			  AND hold_expires_at IS NOT NULL
			  AND hold_expires_at <= NOW()
			RETURNING id
		), grouped AS (
			SELECT bi.ticket_tier_id, bi.event_session_id, SUM(bi.quantity) AS quantity
			FROM booking_items bi
			JOIN expired e ON e.id = bi.booking_id
			GROUP BY bi.ticket_tier_id, bi.event_session_id
		)
		UPDATE ticket_inventories ti
		SET held_count = GREATEST(ti.held_count - grouped.quantity, 0),
		    version = ti.version + 1,
		    updated_at = NOW()
		FROM grouped
		WHERE ti.ticket_tier_id = grouped.ticket_tier_id
		  AND ti.event_session_id = grouped.event_session_id
	`); err != nil {
		return err
	}

	return tx.Commit()
}
