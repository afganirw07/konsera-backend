package organizer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	dto "konsera-backend/internal/DTO/organizer"
	"konsera-backend/internal/models"
	repository "konsera-backend/internal/repository/organizer"
	"strings"

	"github.com/google/uuid"
)

var ErrForbidden = errors.New("you do not have permission to access this resource")

type OrganizerService struct {
	repo *repository.OrganizerRepository
}

func NewOrganizerService(repo *repository.OrganizerRepository) *OrganizerService {
	return &OrganizerService{repo: repo}
}

func parseID(value, field string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid %s", field)
	}
	return id, nil
}

func (s *OrganizerService) Create(ctx context.Context, actor string, req *dto.CreateOrganizerRequest) (*models.Organizer, error) {
	userID, err := parseID(actor, "user_id")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.CompanyName) == "" {
		return nil, fmt.Errorf("company_name is required")
	}
	item := &models.Organizer{UserID: userID, CompanyName: req.CompanyName,
		LegalEntityType: req.LegalEntityType, TaxID: req.TaxID, BankAccountName: req.BankAccountName,
		BankAccountNumber: req.BankAccountNumber, BankName: req.BankName,
		VerificationStatus: "pending"}
	if err := s.repo.Create(ctx, item); err != nil {
		return nil, err
	}
	return item, nil
}

func (s *OrganizerService) List(ctx context.Context, actor string, isAdmin bool) ([]*models.Organizer, error) {
	if isAdmin {
		return s.repo.List(ctx)
	}
	userID, err := parseID(actor, "user_id")
	if err != nil {
		return nil, err
	}
	item, err := s.repo.GetByUserID(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return []*models.Organizer{}, nil
	}
	if err != nil {
		return nil, err
	}
	return []*models.Organizer{item}, nil
}

func (s *OrganizerService) Get(ctx context.Context, actor string, isAdmin bool, id string) (*models.Organizer, error) {
	parsed, err := parseID(id, "organizer_id")
	if err != nil {
		return nil, err
	}
	return s.loadOwned(ctx, parsed, actor, isAdmin)
}

func (s *OrganizerService) Update(ctx context.Context, actor string, isAdmin bool, id string, req *dto.UpdateOrganizerRequest) (*models.Organizer, error) {
	parsed, err := parseID(id, "organizer_id")
	if err != nil {
		return nil, err
	}
	if _, err = s.loadOwned(ctx, parsed, actor, isAdmin); err != nil {
		return nil, err
	}
	if req.VerificationStatus != nil && !isAdmin {
		return nil, fmt.Errorf("only admins can change verification_status")
	}
	if req.CommissionRateOverride != nil && !isAdmin {
		return nil, fmt.Errorf("only admins can change commission_rate_override")
	}
	if req.CompanyName != nil && strings.TrimSpace(*req.CompanyName) == "" {
		return nil, fmt.Errorf("company_name cannot be empty")
	}
	updated, err := s.repo.Update(ctx, parsed, &models.Organizer{CompanyName: stringValue(req.CompanyName),
		LegalEntityType: req.LegalEntityType, TaxID: req.TaxID, BankAccountName: req.BankAccountName,
		BankAccountNumber: req.BankAccountNumber, BankName: req.BankName,
		VerificationStatus: stringValue(req.VerificationStatus), CommissionRateOverride: req.CommissionRateOverride})
	if err != nil {
		return nil, err
	}
	if updated.VerificationStatus == "approved" {
		if err = s.repo.GrantRole(ctx, updated.UserID, "organizer"); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

func (s *OrganizerService) loadOwned(ctx context.Context, id uuid.UUID, actor string, isAdmin bool) (*models.Organizer, error) {
	item, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if isAdmin {
		return item, nil
	}
	actorID, err := parseID(actor, "user_id")
	if err != nil {
		return nil, err
	}
	if item.UserID != actorID {
		return nil, ErrForbidden
	}
	return item, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (s *OrganizerService) Delete(ctx context.Context, actor string, isAdmin bool, id string) error {
	parsed, err := parseID(id, "organizer_id")
	if err != nil {
		return err
	}
	if _, err = s.loadOwned(ctx, parsed, actor, isAdmin); err != nil {
		return err
	}
	return s.repo.Delete(ctx, parsed)
}

func (s *OrganizerService) CreateVerification(ctx context.Context, actor string, isAdmin bool, organizerID string, req *dto.CreateOrganizerVerificationRequest) (*models.OrganizerVerification, error) {
	parsed, err := parseID(organizerID, "organizer_id")
	if err != nil {
		return nil, err
	}
	if _, err = s.loadOwned(ctx, parsed, actor, isAdmin); err != nil {
		return nil, err
	}
	item := &models.OrganizerVerification{OrganizerID: parsed, DocumentType: req.DocumentType, DocumentURL: req.DocumentURL}
	if err := s.repo.CreateVerification(ctx, item); err != nil {
		return nil, err
	}
	return item, nil
}

func (s *OrganizerService) ListVerifications(ctx context.Context, actor string, isAdmin bool, organizerID string) ([]*models.OrganizerVerification, error) {
	parsed, err := parseID(organizerID, "organizer_id")
	if err != nil {
		return nil, err
	}
	if _, err = s.loadOwned(ctx, parsed, actor, isAdmin); err != nil {
		return nil, err
	}
	return s.repo.ListVerifications(ctx, parsed)
}

func (s *OrganizerService) GetVerification(ctx context.Context, actor string, isAdmin bool, organizerID, id string) (*models.OrganizerVerification, error) {
	organizerUUID, err := parseID(organizerID, "organizer_id")
	if err != nil {
		return nil, err
	}
	verificationUUID, err := parseID(id, "verification_id")
	if err != nil {
		return nil, err
	}
	if _, err = s.loadOwned(ctx, organizerUUID, actor, isAdmin); err != nil {
		return nil, err
	}
	return s.repo.GetVerification(ctx, organizerUUID, verificationUUID)
}

func (s *OrganizerService) UpdateVerification(ctx context.Context, organizerID, id string, req *dto.UpdateOrganizerVerificationRequest) (*models.OrganizerVerification, error) {
	organizerUUID, err := parseID(organizerID, "organizer_id")
	if err != nil {
		return nil, err
	}
	verificationUUID, err := parseID(id, "verification_id")
	if err != nil {
		return nil, err
	}
	updated, err := s.repo.UpdateVerification(ctx, organizerUUID, verificationUUID, &models.OrganizerVerification{
		DocumentType: stringValue(req.DocumentType), DocumentURL: stringValue(req.DocumentURL), Status: stringValue(req.Status),
		ReviewedBy: parseOptionalUUID(req.ReviewedBy), ReviewedAt: req.ReviewedAt, RejectionReason: req.RejectionReason})
	if err != nil {
		return nil, err
	}
	if updated.Status == "approved" {
		organizer, err := s.repo.GetByID(ctx, organizerUUID)
		if err != nil {
			return nil, err
		}
		if err = s.repo.GrantRole(ctx, organizer.UserID, "organizer"); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

func parseOptionalUUID(value *string) *uuid.UUID {
	if value == nil {
		return nil
	}
	id, err := uuid.Parse(*value)
	if err != nil {
		return nil
	}
	return &id
}

func (s *OrganizerService) DeleteVerification(ctx context.Context, actor string, isAdmin bool, organizerID, id string) error {
	organizerUUID, err := parseID(organizerID, "organizer_id")
	if err != nil {
		return err
	}
	verificationUUID, err := parseID(id, "verification_id")
	if err != nil {
		return err
	}
	if _, err = s.loadOwned(ctx, organizerUUID, actor, isAdmin); err != nil {
		return err
	}
	return s.repo.DeleteVerification(ctx, organizerUUID, verificationUUID)
}
