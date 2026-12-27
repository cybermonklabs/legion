package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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

type exactCloseBasisResponse struct {
	Issue              string           `json:"issue_key"`
	LastSeq            int              `json:"last_seq"`
	State              string           `json:"state" enum:"none,offer,unavailable"`
	FirstGuard         *exactCloseGuard `json:"first_guard"`
	OtherExactActivity bool             `json:"other_exact_activity"`
}

type openExactOffer struct {
	id      string
	options []byte
}

func readFirstOpenExactOffer(ctx context.Context, q queryer, issue string) (*openExactOffer, error) {
	offer := new(openExactOffer)
	err := q.QueryRow(ctx, `select a.id::text, a.options`+openExactOffers, issue).Scan(&offer.id, &offer.options)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the first open exact offer: %w", err)
	}
	return offer, nil
}

func (offer openExactOffer) guard(issue string) (exactCloseGuard, error) {
	var options []model.AskOption
	if err := json.Unmarshal(offer.options, &options); err != nil {
		return exactCloseGuard{}, fmt.Errorf("read the first exact offer's options: %w", err)
	}
	return exactCloseGuard{AskID: offer.id, Issue: issue, Basis: exactCloseBasis(exactEditOf(options))}, nil
}

func (s *server) readIssueExactCloseBasis(r *http.Request, since int) (exactCloseBasisResponse, error) {
	ctx, issue := r.Context(), r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		return exactCloseBasisResponse{}, err
	}
	defer tx.Rollback(ctx)
	if _, _, err := s.readExactCloseBasisPosition(r, tx, issue); err != nil {
		return exactCloseBasisResponse{}, err
	}
	if err := lockPatchOwners(ctx, tx, issue); err != nil {
		return exactCloseBasisResponse{}, err
	}
	viewer, lastSeq, err := s.readExactCloseBasisPosition(r, tx, issue)
	if err != nil {
		return exactCloseBasisResponse{}, err
	}
	answer := exactCloseBasisResponse{Issue: issue, LastSeq: lastSeq, State: "unavailable"}
	if since > answer.LastSeq {
		return exactCloseBasisResponse{}, errorf(apicode.PositionInvalid, "since must be at or before last_seq %d", answer.LastSeq)
	}

	first, err := readFirstOpenExactOffer(ctx, tx, issue)
	if err != nil {
		return exactCloseBasisResponse{}, err
	}
	var guard *exactCloseGuard
	var openingID int64
	if first != nil {
		var sees bool
		err := tx.QueryRow(ctx, sightAskStatement, first.id, access.VisibilityArgument(viewer)).Scan(&sees)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !sees {
			return answer, nil
		}
		if err != nil {
			return exactCloseBasisResponse{}, fmt.Errorf("read visibility of the first exact offer: %w", err)
		}
		value, err := first.guard(issue)
		if err != nil || value.Basis == "" {
			return answer, nil
		}
		guard = &value
		var payload []byte
		err = tx.QueryRow(ctx, `select id, payload from events
			where issue_key = $1 and type = 'ask.opened' and payload->>'id' = $2
			order by id limit 1`, issue, first.id).Scan(&openingID, &payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return answer, nil
		}
		if err != nil {
			return exactCloseBasisResponse{}, fmt.Errorf("read the first exact offer's opening event: %w", err)
		}
		if _, known := exactCloseActivityOf(issue, "ask.opened", payload, new(true), true); !known {
			return answer, nil
		}
	}
	activity, complete, err := readExactCloseActivity(ctx, tx, viewer, issue, since, answer.LastSeq, openingID)
	if err != nil {
		return exactCloseBasisResponse{}, err
	}
	if complete {
		answer.State = "none"
		if guard != nil {
			answer.State, answer.FirstGuard = "offer", guard
		}
		answer.OtherExactActivity = activity
	}
	return answer, nil
}

func (s *server) readExactCloseBasisPosition(r *http.Request, tx pgx.Tx, issue string) (model.Viewer, int, error) {
	ctx := r.Context()
	_, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return model.Viewer{}, 0, err
	}
	var project string
	var sequence int
	var sees bool
	err = tx.QueryRow(ctx, `select i.project_key, i.last_seq, `+access.IssueProjectClause("i.key", "$2")+`
		from issues i where i.key = $1`, issue, access.VisibilityArgument(viewer)).Scan(&project, &sequence, &sees)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !sees {
		return model.Viewer{}, 0, errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		return model.Viewer{}, 0, fmt.Errorf("read the issue's close sequence: %w", err)
	}
	if err := s.authorizeExactCloseBasis(r, issue, project); err != nil {
		return model.Viewer{}, 0, err
	}
	return viewer, sequence, nil
}

func (s *server) authorizeExactCloseBasis(r *http.Request, issue, project string) error {
	var supplied *model.Actor
	if session := strings.TrimSpace(requestSessionSent(r)); session != "" {
		supplied = &model.Actor{Kind: "session", ID: session}
	}
	actor, err := s.actorFrom(r, supplied)
	if err != nil {
		return err
	}
	credential, _ := s.credentialOf(r)
	callerProject, _ := s.callerProject(r)
	if actor.ID != legionDaemonSessionPrefix+project ||
		!s.isIssueDaemon(r, actor, issue) ||
		(actor.Proven && callerProject != project) ||
		(!actor.Proven && credential != credentialSharedToken) {
		return errorf(apicode.ExactCloseBasisForbidden, "only the issue's own project daemon can read its exact-close basis")
	}
	return nil
}

func readExactCloseActivity(ctx context.Context, tx pgx.Tx, viewer model.Viewer, issue string, since, lastSeq int, openingID int64) (other, complete bool, err error) {
	if since == lastSeq {
		return false, true, nil
	}
	rows, err := tx.Query(ctx, `select e.seq, e.id, e.type,
		case when e.type like 'ask.%' or e.type = 'artifact.approved' then e.payload end,
		`+exactIssueAsk+`,
		case when a.id is not null then `+access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$4")+` else false end
		from events e
		left join asks a on a.issue_key = e.issue_key and a.id::text = case
			when e.type = 'artifact.approved' then e.payload->>'ask_id'
			when e.type like 'ask.%' then e.payload->>'id'
		end
		where e.issue_key = $1 and e.seq > $2 and e.seq <= $3 order by e.seq`,
		issue, since, lastSeq, access.VisibilityArgument(viewer))
	if err != nil {
		return false, false, fmt.Errorf("read the issue's exact-offer activity: %w", err)
	}
	defer rows.Close()
	sequence := since
	for rows.Next() {
		var seq int
		var id int64
		var typ string
		var payload []byte
		var exact *bool
		var seen bool
		if err := rows.Scan(&seq, &id, &typ, &payload, &exact, &seen); err != nil {
			return false, false, fmt.Errorf("read an exact-offer activity event: %w", err)
		}
		otherActivity, known := exactCloseActivityOf(issue, typ, payload, exact, seen)
		if seq != sequence+1 || !known {
			return false, false, nil
		}
		sequence = seq
		other = other || otherActivity && id != openingID
	}
	if err := rows.Err(); err != nil {
		return false, false, fmt.Errorf("read the issue's exact-offer activity: %w", err)
	}
	return other, sequence == lastSeq, nil
}

func exactCloseActivityOf(issue, typ string, payload []byte, exact *bool, seen bool) (activity, known bool) {
	switch typ {
	case "ask.follower_added", "ask.follower_removed", "ask.rewriting", "ask.rewrite_failed":
		return false, true
	case "ask.opened", "ask.answered", "ask.resolved", "ask.edited", "ask.asked_of", "ask.handed_back", "ask.anchor_refreshed":
		var ask struct {
			ID         string               `json:"id"`
			Issue      string               `json:"issue_key"`
			Kind       string               `json:"kind"`
			State      string               `json:"state"`
			Answer     *model.AskAnswer     `json:"answer"`
			Resolution *model.AskResolution `json:"resolution"`
		}
		if json.Unmarshal(payload, &ask) != nil || !canonicalUUID(ask.ID) || ask.Issue != issue ||
			(ask.Kind != "question" && ask.Kind != "approval") || exact == nil || !seen {
			return false, false
		}
		switch typ {
		case "ask.opened":
			if ask.State != "open" {
				return false, false
			}
		case "ask.answered":
			if ask.State != "answered" || ask.Answer == nil || ask.Answer.User == "" {
				return false, false
			}
		case "ask.resolved":
			if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind == "" ||
				(*exact && ask.Resolution.Kind != "retracted") {
				return false, false
			}
		}
		return *exact, true
	case "artifact.approved":
		var review struct {
			ArtifactID string          `json:"artifact_id"`
			Version    int             `json:"version"`
			AskID      json.RawMessage `json:"ask_id"`
		}
		if json.Unmarshal(payload, &review) != nil || !canonicalUUID(review.ArtifactID) || review.Version < 1 {
			return false, false
		}
		if string(review.AskID) == "null" {
			return false, true
		}
		var askID string
		if json.Unmarshal(review.AskID, &askID) != nil || !canonicalUUID(askID) || exact == nil || !seen {
			return false, false
		}
		return *exact, true
	default:
		return false, typ != "" && !strings.HasPrefix(typ, "ask.")
	}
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
