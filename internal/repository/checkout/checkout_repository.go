package checkout

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"konsera-backend/internal/models"
	"math"
	"time"

	"github.com/google/uuid"
)

type Repository struct{ db *sql.DB }

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

var ErrTicketInventoryUnavailable = errors.New("ticket inventory is not available")

func inventoryAvailable(total, sold, held, quantity int) bool {
	return total-sold-held >= quantity
}

func scanCart(s interface{ Scan(...any) error }) (*models.Cart, error) {
	x := &models.Cart{}
	e := s.Scan(&x.ID, &x.UserID, &x.TicketTierID, &x.EventSessionID, &x.SeatID, &x.Quantity, &x.HeldUntil, &x.CreatedAt)
	return x, e
}
func (r *Repository) Cart(ctx context.Context, user, id uuid.UUID) (*models.Cart, error) {
	return scanCart(r.db.QueryRowContext(ctx, `SELECT id,user_id,ticket_tier_id,event_session_id,seat_id,quantity,held_until,created_at FROM carts WHERE user_id=$1 AND id=$2`, user, id))
}
func (r *Repository) Carts(ctx context.Context, user uuid.UUID) ([]*models.Cart, error) {
	rows, e := r.db.QueryContext(ctx, `SELECT id,user_id,ticket_tier_id,event_session_id,seat_id,quantity,held_until,created_at FROM carts WHERE user_id=$1 AND held_until>NOW() ORDER BY created_at DESC`, user)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []*models.Cart{}
	for rows.Next() {
		x, e := scanCart(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
func (r *Repository) CreateCart(ctx context.Context, x *models.Cart) error {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()

	var total, sold, held int
	e = tx.QueryRowContext(ctx, `SELECT total_quota,sold_count,held_count FROM ticket_inventories WHERE ticket_tier_id=$1 AND event_session_id=$2 FOR UPDATE`, x.TicketTierID, x.EventSessionID).Scan(&total, &sold, &held)
	if e != nil {
		return e
	}
	if !inventoryAvailable(total, sold, held, x.Quantity) {
		return fmt.Errorf("reserve ticket inventory: %w", ErrTicketInventoryUnavailable)
	}
	if _, e = tx.ExecContext(ctx, `UPDATE ticket_inventories SET held_count=held_count+$3,version=version+1,updated_at=NOW() WHERE ticket_tier_id=$1 AND event_session_id=$2`, x.TicketTierID, x.EventSessionID, x.Quantity); e != nil {
		return e
	}
	created, e := scanCart(tx.QueryRowContext(ctx, `INSERT INTO carts(user_id,ticket_tier_id,event_session_id,seat_id,quantity,held_until) VALUES($1,$2,$3,$4,$5,$6) RETURNING id,user_id,ticket_tier_id,event_session_id,seat_id,quantity,held_until,created_at`, x.UserID, x.TicketTierID, x.EventSessionID, x.SeatID, x.Quantity, x.HeldUntil))
	if e != nil {
		return e
	}
	*x = *created
	return tx.Commit()
}
func (r *Repository) UpdateCart(ctx context.Context, user, id uuid.UUID, qty int) (*models.Cart, error) {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var old *models.Cart
	old, e = scanCart(tx.QueryRowContext(ctx, `SELECT id,user_id,ticket_tier_id,event_session_id,seat_id,quantity,held_until,created_at FROM carts WHERE user_id=$1 AND id=$2 AND held_until>NOW() FOR UPDATE`, user, id))
	if e != nil {
		return nil, e
	}
	delta := qty - old.Quantity
	if delta > 0 {
		var total, sold, held int
		if e = tx.QueryRowContext(ctx, `SELECT total_quota,sold_count,held_count FROM ticket_inventories WHERE ticket_tier_id=$1 AND event_session_id=$2 FOR UPDATE`, old.TicketTierID, old.EventSessionID).Scan(&total, &sold, &held); e != nil {
			return nil, e
		}
		if !inventoryAvailable(total, sold, held, delta) {
			return nil, fmt.Errorf("reserve ticket inventory: %w", ErrTicketInventoryUnavailable)
		}
	}
	if _, e = tx.ExecContext(ctx, `UPDATE carts SET quantity=$3 WHERE user_id=$1 AND id=$2`, user, id, qty); e != nil {
		return nil, e
	}
	if _, e = tx.ExecContext(ctx, `UPDATE ticket_inventories SET held_count=held_count+$3,version=version+1,updated_at=NOW() WHERE ticket_tier_id=$1 AND event_session_id=$2`, old.TicketTierID, old.EventSessionID, delta); e != nil {
		return nil, e
	}
	updated, e := scanCart(tx.QueryRowContext(ctx, `SELECT id,user_id,ticket_tier_id,event_session_id,seat_id,quantity,held_until,created_at FROM carts WHERE id=$1`, id))
	if e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return updated, nil
}
func (r *Repository) DeleteCart(ctx context.Context, user, id uuid.UUID) error {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var tier, session uuid.UUID
	var quantity int
	if e = tx.QueryRowContext(ctx, `SELECT ticket_tier_id,event_session_id,quantity FROM carts WHERE user_id=$1 AND id=$2 FOR UPDATE`, user, id).Scan(&tier, &session, &quantity); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, `DELETE FROM carts WHERE user_id=$1 AND id=$2`, user, id); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, `UPDATE ticket_inventories SET held_count=GREATEST(held_count-$3,0),version=version+1,updated_at=NOW() WHERE ticket_tier_id=$1 AND event_session_id=$2`, tier, session, quantity); e != nil {
		return e
	}
	return tx.Commit()
}
func (r *Repository) Checkout(ctx context.Context, user, event uuid.UUID) (*models.Booking, error) {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	hold := time.Now().Add(time.Hour)
	row := tx.QueryRowContext(ctx, `INSERT INTO bookings(booking_code,user_id,event_id,status,hold_expires_at) VALUES(upper(substr(md5(random()::text),1,12)),$1,$2,'awaiting_payment',$3) RETURNING id,booking_code,user_id,event_id,status,subtotal_amount,discount_amount,platform_fee_amount,total_amount,promo_code_id,hold_expires_at,paid_at,cancelled_at,created_at,updated_at`, user, event, hold)
	x, e := scanBooking(row)
	if e != nil {
		return nil, e
	}
	rows, e := tx.QueryContext(ctx, `SELECT c.ticket_tier_id,c.event_session_id,c.quantity,tt.price FROM carts c JOIN ticket_tiers tt ON tt.id=c.ticket_tier_id WHERE c.user_id=$1 AND c.held_until>NOW() AND EXISTS(SELECT 1 FROM events ev WHERE ev.id=$2 AND ev.id=tt.event_id) FOR UPDATE`, user, event)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var subtotal float64
	count := 0
	for rows.Next() {
		var tier, session uuid.UUID
		var qty int
		var price float64
		if e = rows.Scan(&tier, &session, &qty, &price); e != nil {
			return nil, e
		}
		line := price * float64(qty)
		_, e = tx.ExecContext(ctx, `INSERT INTO booking_items(booking_id,ticket_tier_id,event_session_id,unit_price,quantity,line_total) VALUES($1,$2,$3,$4,$5,$6)`, x.ID, tier, session, price, qty, line)
		if e != nil {
			return nil, e
		}
		subtotal += line
		count++
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	if count == 0 {
		return nil, fmt.Errorf("cart is empty")
	}
	rate, e := r.commissionRate(ctx, tx, event)
	if e != nil {
		return nil, e
	}
	platformFee := math.Round(subtotal*rate) / 100
	total := subtotal + platformFee
	_, e = tx.ExecContext(ctx, `UPDATE bookings SET subtotal_amount=$2,platform_fee_amount=$3,total_amount=$4 WHERE id=$1`, x.ID, subtotal, platformFee, total)
	if e != nil {
		return nil, e
	}
	if _, e = tx.ExecContext(ctx, `DELETE FROM carts WHERE user_id=$1 AND held_until>NOW() AND EXISTS(SELECT 1 FROM ticket_tiers tt WHERE tt.id=carts.ticket_tier_id AND tt.event_id=$2)`, user, event); e != nil {
		return nil, e
	}
	x.SubtotalAmount = subtotal
	x.PlatformFeeAmount = platformFee
	x.TotalAmount = total
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return x, nil
}

func (r *Repository) commissionRate(ctx context.Context, tx *sql.Tx, event uuid.UUID) (float64, error) {
	var rate float64
	e := tx.QueryRowContext(ctx, `
		SELECT COALESCE(
			(SELECT o.commission_rate_override
			 FROM events e
			 JOIN organizers o ON o.id = e.organizer_id
			 WHERE e.id = $1),
			(SELECT cs.rate_percentage
			 FROM commission_settings cs
			 WHERE cs.scope = 'event' AND cs.scope_ref_id = $1
			   AND cs.effective_from <= NOW() AND cs.deleted_at IS NULL
			 ORDER BY cs.effective_from DESC LIMIT 1),
			(SELECT cs.rate_percentage
			 FROM commission_settings cs
			 WHERE cs.scope = 'organizer'
			   AND cs.scope_ref_id = (SELECT organizer_id FROM events WHERE id = $1)
			   AND cs.effective_from <= NOW() AND cs.deleted_at IS NULL
			 ORDER BY cs.effective_from DESC LIMIT 1),
			(SELECT cs.rate_percentage
			 FROM commission_settings cs
			 WHERE cs.scope = 'global'
			   AND cs.effective_from <= NOW() AND cs.deleted_at IS NULL
			 ORDER BY cs.effective_from DESC LIMIT 1),
			0
		)
	`, event).Scan(&rate)
	return rate, e
}
func scanBooking(s interface{ Scan(...any) error }) (*models.Booking, error) {
	x := &models.Booking{}
	e := s.Scan(&x.ID, &x.BookingCode, &x.UserID, &x.EventID, &x.Status, &x.SubtotalAmount, &x.DiscountAmount, &x.PlatformFeeAmount, &x.TotalAmount, &x.PromoCodeID, &x.HoldExpiresAt, &x.PaidAt, &x.CancelledAt, &x.CreatedAt, &x.UpdatedAt)
	return x, e
}
func (r *Repository) Bookings(ctx context.Context, user uuid.UUID) ([]*models.Booking, error) {
	rows, e := r.db.QueryContext(ctx, `SELECT id,booking_code,user_id,event_id,status,subtotal_amount,discount_amount,platform_fee_amount,total_amount,promo_code_id,hold_expires_at,paid_at,cancelled_at,created_at,updated_at FROM bookings WHERE user_id=$1 ORDER BY created_at DESC`, user)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []*models.Booking{}
	for rows.Next() {
		x, e := scanBooking(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
func (r *Repository) Booking(ctx context.Context, user, id uuid.UUID) (*models.Booking, error) {
	return scanBooking(r.db.QueryRowContext(ctx, `SELECT id,booking_code,user_id,event_id,status,subtotal_amount,discount_amount,platform_fee_amount,total_amount,promo_code_id,hold_expires_at,paid_at,cancelled_at,created_at,updated_at FROM bookings WHERE user_id=$1 AND id=$2`, user, id))
}
func (r *Repository) UpdateBooking(ctx context.Context, user, id uuid.UUID, status string) (*models.Booking, error) {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()

	var current string
	if e = tx.QueryRowContext(ctx, `SELECT status FROM bookings WHERE user_id=$1 AND id=$2 FOR UPDATE`, user, id).Scan(&current); e != nil {
		return nil, e
	}
	if status == "cancelled" && (current == "pending" || current == "awaiting_payment") {
		if e = releaseBookingHold(ctx, tx, id); e != nil {
			return nil, e
		}
	}
	x, e := scanBooking(tx.QueryRowContext(ctx, `UPDATE bookings SET status=$3,cancelled_at=CASE WHEN $3::booking_status='cancelled' THEN NOW() ELSE cancelled_at END WHERE user_id=$1 AND id=$2 RETURNING id,booking_code,user_id,event_id,status,subtotal_amount,discount_amount,platform_fee_amount,total_amount,promo_code_id,hold_expires_at,paid_at,cancelled_at,created_at,updated_at`, user, id, status))
	if e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return x, nil
}
func (r *Repository) DeleteBooking(ctx context.Context, user, id uuid.UUID) error {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()

	var current string
	if e = tx.QueryRowContext(ctx, `SELECT status FROM bookings WHERE user_id=$1 AND id=$2 FOR UPDATE`, user, id).Scan(&current); e != nil {
		return e
	}
	if current == "pending" || current == "awaiting_payment" {
		if e = releaseBookingHold(ctx, tx, id); e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, `UPDATE bookings SET status='cancelled',cancelled_at=NOW() WHERE user_id=$1 AND id=$2`, user, id); e != nil {
		return e
	}
	return tx.Commit()
}
