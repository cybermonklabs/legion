package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const guardedCloseDescription = "To resume a single close held by an exact offer, send status done_with_exact_basis, its exact_close guard and the current expected_sequence. An obsolete basis returns 409 EXACT_CLOSE_STALE. An older server refuses this status. "

type exactCloseGuard struct {
	AskID string `json:"ask_id"`
	Issue string `json:"issue_key"`
	Basis string `json:"basis"`
}

type exactCloseRead struct {
	Guard exactCloseGuard `json:"guard"`
	State string          `json:"state" enum:"waiting,ready,obsolete"`
}

type exactOfferCloseError struct {
	*apiError
	guard exactCloseGuard
}

func (e *exactOfferCloseError) Unwrap() error { return e.apiError }

type exactOfferCloseRefusal struct {
	errorBody
	ExactOffer exactCloseGuard `json:"exact_offer"`
}

func exactOfferBlocksClose(issue, askID string, held *model.AskExactEdit) error {
	return exactOfferCloseErrorFor(exactCloseGuard{AskID: askID, Issue: issue, Basis: exactCloseBasis(held)})
}

func exactOfferCloseErrorFor(guard exactCloseGuard) error {
	return &exactOfferCloseError{
		apiError: errorf(apicode.ExactOfferOpen, "answer or explicitly retract exact-edit ask %s before closing this issue", guard.AskID),
		guard:    guard,
	}
}

func exactCloseBasis(held *model.AskExactEdit) string {
	if held == nil || len(held.Base) != 2 || len(held.ApprovalReviews) != 2 || held.Approver == "" {
		return ""
	}
	for i, doc := range held.Base {
		if doc.ArtifactID == "" || doc.Version < 1 || doc.ContentSHA256 == "" || held.ApprovalReviews[i] == "" {
			return ""
		}
	}
	encoded, _ := json.Marshal(struct {
		Base     []model.AskExactDocument
		Reviews  []string
		Approver string
	}{held.Base, held.ApprovalReviews, held.Approver})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func (s *server) exactCloseState(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issue string, guard exactCloseGuard) (string, error) {
	if issue != guard.Issue || guard.Basis == "" || !canonicalUUID(guard.AskID) {
		return "obsolete", nil
	}
	ask, err := s.loadAsk(ctx, tx, guard.AskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "obsolete", nil
	}
	if err != nil {
		return "", err
	}
	held := exactEditOf(ask.Options)
	if ask.IssueKey == nil || *ask.IssueKey != issue || exactCloseBasis(held) != guard.Basis {
		return "obsolete", nil
	}
	var specID *string
	if err := tx.QueryRow(ctx, `select `+refs.IssueSpec(`$1::text`), issue).Scan(&specID); err != nil {
		return "", err
	}
	p, err := s.exactPackage(ctx, tx, ledger, issue, deref(specID))
	if refusal, ok := errors.AsType[*apiError](err); ok && (refusal.code == apicode.ReviewVersionMoved || refusal.code == apicode.AskKindFixed) || errors.Is(err, pgx.ErrNoRows) {
		return "obsolete", nil
	}
	if err != nil {
		return "", err
	}
	if !slices.Equal(p.snapshot(), held.Base) || !slices.Equal(p.reviews(), held.ApprovalReviews) || p.approver != held.Approver {
		return "obsolete", nil
	}
	switch ask.State {
	case "open":
		return "waiting", nil
	case "resolved":
		if ask.Resolution != nil && ask.Resolution.Kind == "retracted" {
			return "ready", nil
		}
	case "answered":
		if answer := ask.Answer; answer != nil && answer.ExactEdit != nil &&
			slices.Equal(answer.ExactEdit.Base, held.Base) && slices.Equal(answer.ExactEdit.Result, held.Base) &&
			slices.Equal(answer.ExactEdit.ApprovalReviews, held.ApprovalReviews) && answer.ExactEdit.Approver == held.Approver &&
			slices.ContainsFunc(ask.Options, func(option model.AskOption) bool {
				return option.Label == answer.ExactEdit.Option && option.ExactEdit == nil
			}) {
			return "ready", nil
		}
	}
	return "obsolete", nil
}

func (s *server) readExactClose(ctx context.Context, ask model.Ask) (*exactCloseRead, error) {
	if ask.IssueKey == nil || exactEditOf(ask.Options) == nil {
		return nil, nil
	}
	issue := *ask.IssueKey
	guard := exactCloseGuard{AskID: ask.ID, Issue: issue, Basis: exactCloseBasis(exactEditOf(ask.Options))}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := lockPatchOwners(ctx, tx, issue); err != nil {
		return nil, err
	}
	ctx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	state, err := s.exactCloseState(ctx, tx, ledger, issue, guard)
	if err != nil {
		return nil, err
	}
	if state == "ready" {
		var otherOpen bool
		if err := tx.QueryRow(ctx, `select exists (select from asks a where a.issue_key = $1 and `+openIssueAsk+` and `+exactIssueAsk+`)`, issue).Scan(&otherOpen); err != nil {
			return nil, err
		}
		if otherOpen {
			state = "waiting"
		}
	}
	return &exactCloseRead{Guard: guard, State: state}, nil
}
