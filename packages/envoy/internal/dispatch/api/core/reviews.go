package core

import (
	"context"
	"encoding/json"
	"fmt"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func latestVersionNumber(ctx context.Context, q Queryer, artifactID string) (*int, error) {
	var latest *int
	if err := q.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&latest); err != nil {
		return nil, fmt.Errorf("latest artifact version: %w", err)
	}
	return latest, nil
}

func SettledVersionNumber(ctx context.Context, q Queryer, artifactID string) (int, error) {
	latest, err := latestVersionNumber(ctx, q, artifactID)
	if err != nil || latest == nil {
		return 0, err
	}
	return *latest, nil
}

func versionOfText(ctx context.Context, q Queryer, artifactID, markdown string) (version *int, unsettled bool, err error) {
	return scanVersionOfText(q.QueryRow(ctx, versionOfTextStatement, artifactID, markdown))
}

const versionOfTextStatement = versions.MatchStatement

func scanVersionOfText(row pgx.Row) (version *int, unsettled bool, err error) {
	var matched, latest *int
	if err := row.Scan(&matched, &latest); err != nil {
		return nil, false, fmt.Errorf("read the version of the document's text: %w", err)
	}
	if matched != nil {
		return matched, false, nil
	}
	return latest, true, nil
}

const latestReviewsSelect = `
		select distinct on (artifact_id) ` + docs.ReviewColumns + `
		from artifact_reviews where artifact_id = any(`

const latestReviewsOrder = `) and ` + docs.CurrentReviewAuthoritySQL + `
		order by artifact_id, ` + docs.ReviewOrder + `
	`

const latestReviewsStatement = latestReviewsSelect + `$1::uuid[]` + latestReviewsOrder

var (
	openApprovalAsksStatement      = inboxsql.OpenApprovalAsksFor(`$1::text[]`)
	openApprovalAsksAtCutStatement = inboxsql.OpenApprovalAsksAtCutFor(`$1::text[]`)
)

type OpenApprovalRequest struct {
	id               string
	author           model.Actor
	waitingOn        string
	documents        []model.AskApprovalDocument
	documentsUnknown bool
}

func approvalTargets(artifacts []*model.Artifact) []string {
	ids := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		if artifact.Kind == "doc" {
			ids = append(ids, artifact.ID)
		}
	}
	return ids
}

func scanLatestReviews(rows pgx.Rows, latestReviews map[string]model.ArtifactReview) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load latest reviews: %w", err)
	}
	for rows.Next() {
		review, err := docs.ScanReview(rows)
		if err != nil {
			return err
		}
		latestReviews[review.ArtifactID] = review
	}
	return rows.Err()
}

func scanOpenApprovalRequests(rows pgx.Rows, requests map[string]OpenApprovalRequest) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load open approval asks: %w", err)
	}
	for rows.Next() {
		artifactID, request, err := ScanOpenApprovalRequest(rows)
		if err != nil {
			return err
		}
		requests[artifactID] = request
	}
	return rows.Err()
}

func ScanOpenApprovalRequest(row pgx.Row) (string, OpenApprovalRequest, error) {
	var id, artifactID, waitingOn string
	var author, documents []byte
	if err := row.Scan(&id, &author, &artifactID, &documents, &waitingOn); err != nil {
		return "", OpenApprovalRequest{}, err
	}
	var actor model.Actor
	if err := json.Unmarshal(author, &actor); err != nil {
		return "", OpenApprovalRequest{}, fmt.Errorf("decode approval ask author: %w", err)
	}
	request := OpenApprovalRequest{id: id, author: actor, waitingOn: waitingOn, documentsUnknown: documents == nil}
	var named []model.AskApprovalDocument
	if documents != nil {
		if err := json.Unmarshal(documents, &named); err != nil {
			return "", OpenApprovalRequest{}, fmt.Errorf("decode approval ask documents: %w", err)
		}
	}
	if len(named) > 1 {
		request.documents = named
	}
	return artifactID, request, nil
}

type ApprovalFacts struct {
	Reviews  map[string]model.ArtifactReview `json:"-" dispatch:"private"`
	Requests map[string]OpenApprovalRequest  `json:"-" dispatch:"private"`
}

func applyApprovals(id string, latest int, retired bool, facts ApprovalFacts) *model.ArtifactApproval {
	approval := &model.ArtifactApproval{State: "draft", LatestVersion: latest}
	if review, ok := facts.Reviews[id]; ok {
		version := review.Version
		at := review.CreatedAt.UTC().Format(time.RFC3339Nano)
		actor := review.Actor
		approval.Version = &version
		approval.By = &actor
		approval.At = &at
		approval.Seq = review.EventSeq
		approval.Reason = review.Reason
		approval.AskID = review.AskID
		approval.Kind = review.Kind
		approval.CarriesVersion = review.CarriesVersion
		approval.ContentSHA256 = review.ContentSHA256
		approval.ContentSHA256Source = review.ContentSHA256Source
		switch {
		case review.State == "changes_requested":
			approval.State = "changes_requested"
		case review.Version == latest && !retired:
			approval.State = "approved"
		default:
			approval.State = "stale"
		}
	}
	if request, ok := facts.Requests[id]; ok && (approval.State != "approved" || approval.Kind == docs.ReviewKindParentOwner) {
		author := request.author
		askID := request.id
		approval.State = "awaiting"
		approval.RequestedBy = &author
		approval.AskID = &askID
		approval.WaitingOn = request.waitingOn
		approval.Documents = request.documents
		approval.DocumentsUnknown = request.documentsUnknown
	}
	return approval
}

func NewestListedVersion(artifact *model.Artifact) int {
	newest := 0
	for _, version := range artifact.Versions {
		newest = max(newest, version.Number)
	}
	return newest
}

func QueueApprovals(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, newest func(*model.Artifact) int) func() {
	ids := approvalTargets(artifacts)
	if len(ids) == 0 {
		return func() {}
	}
	facts := queueApprovalFacts(ctx, b, ids, latestReviewsStatement, openApprovalAsksStatement, openApprovalAsksAtCutStatement)
	return func() {
		for _, artifact := range artifacts {
			if artifact.Kind != "doc" {
				continue
			}
			latest := newest(artifact)
			artifact.Approval = applyApprovals(artifact.ID, latest, artifact.Retired, facts)
		}
	}
}

func queueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews, requests, requestsAtCut string) ApprovalFacts {
	facts := ApprovalFacts{Reviews: map[string]model.ArtifactReview{}, Requests: map[string]OpenApprovalRequest{}}
	b.Queue(reviews, keys).Query(func(rows pgx.Rows) error {
		return scanLatestReviews(rows, facts.Reviews)
	})
	if _, atCut := asof.CutFrom(ctx); atCut {
		requests = requestsAtCut
	}
	b.Queue(requests, keys).Query(func(rows pgx.Rows) error {
		return scanOpenApprovalRequests(rows, facts.Requests)
	})
	return facts
}

func ReviewFromAnswer(selected []string, text *string) (string, *string, error) {
	if len(selected) != 1 {
		return "", nil, Errorf(apicode.InvalidAnswer, "an approval ask takes exactly one of Approve or Request changes")
	}
	reason := (*string)(nil)
	if text != nil && strings.TrimSpace(*text) != "" {
		trimmed := strings.TrimSpace(*text)
		reason = &trimmed
	}
	switch selected[0] {
	case docs.ApprovalOptionApprove:
		return "approved", reason, nil
	case docs.ApprovalOptionRequestChanges:
		if reason == nil {
			return "", nil, Errorf(apicode.ReasonRequired, "requesting changes requires a reason")
		}
		return "changes_requested", reason, nil
	default:
		return "", nil, Errorf(apicode.InvalidAnswer, "selected answers must be ask option labels")
	}
}

func (s *Server) QueueApprovalReviews(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	artifact model.Artifact,
	request *model.AskApproval,
	document model.AskApprovalDocument,
	state string,
	actor model.Actor,
	reason *string,
	askID *string,
) (*model.ArtifactReview, []*model.Event, error) {
	documents, err := docs.UnderWriteSchema(ctx, func() ([]model.AskApprovalDocument, error) {
		return s.Deps.SpecForm.approvalDocuments(ctx, tx, request, document, state)
	})
	if err != nil {
		return nil, nil, err
	}
	named := new(model.ArtifactReview)
	appended := make([]*model.Event, 0, len(documents))
	for _, document := range documents {
		reviewed, review := artifact, named
		if document.ArtifactID != artifact.ID {
			var err error
			if reviewed, err = ArtifactMetadata(ctx, tx, document.ArtifactID); err != nil {
				return nil, nil, err
			}
			review = new(model.ArtifactReview)
		}
		if err := TaskApprovalReviewChanged(ctx, tx, reviewed.ID, document.Version, state, askID != nil && document.RequestedVersion == document.Version); err != nil {
			return nil, nil, err
		}
		reviewEvent := new(model.Event)
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			return ledger.QueueReview(b, s.Deps.Events, reviewed, document.Version, state, docs.ReviewKindPerson,
				actor, reason, askID, func(written model.ArtifactReview, event model.Event) {
					*review, *reviewEvent = written, event
				})
		}); err != nil {
			return nil, nil, err
		}
		appended = append(appended, reviewEvent)
	}
	return named, appended, nil
}

func ArtifactMetadata(ctx context.Context, q Queryer, id string) (model.Artifact, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+` where id = $1`, id))
	if err != nil {
		return model.Artifact{}, fmt.Errorf("read the document an approval request names: %w", err)
	}
	return artifact, nil
}
