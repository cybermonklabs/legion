package core

import (
	"context"
	"encoding/json"
	"fmt"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
)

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

func ApprovalTargets(artifacts []*model.Artifact) []string {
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
	Specs    map[string]SpecFact             `json:"-" dispatch:"private"`
}

// SpecFact is the issue's specquery.Fact that the approval of its spec document is read against.
// ApprovalFacts.Specs holds one for each spec document it reads, by the document's id, and none for
// any other document.
type SpecFact = specquery.Fact

// SpecChangedSince is whether the spec of an issue changed after review approved the issue's spec
// document, spec being the issue's SpecFact now (specquery.ChangedSince).
func SpecChangedSince(review model.ArtifactReview, spec SpecFact) bool {
	return specquery.ChangedSince(review.SpecDigest, spec)
}

// ApprovalCurrent is whether review approves the document as it stands (specquery.ApprovalCurrent).
func ApprovalCurrent(review model.ArtifactReview, latest int, retired bool, spec SpecFact, held bool) bool {
	return specquery.ApprovalCurrent(review, latest, retired, spec, held)
}

func ApplyApprovals(id string, latest int, retired bool, facts ApprovalFacts) *model.ArtifactApproval {
	approval := &model.ArtifactApproval{State: "draft", LatestVersion: latest}
	spec, held := facts.Specs[id]
	if held {
		approval.SpecDigest = &spec.Digest
	}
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
		case ApprovalCurrent(review, latest, retired, spec, held):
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
	ids := ApprovalTargets(artifacts)
	if len(ids) == 0 {
		return func() {}
	}
	facts := QueueApprovalFacts(ctx, b, ids, latestReviewsStatement, openApprovalAsksStatement, openApprovalAsksAtCutStatement, specFactsStatement)
	return func() {
		for _, artifact := range artifacts {
			if artifact.Kind != "doc" {
				continue
			}
			latest := newest(artifact)
			artifact.Approval = ApplyApprovals(artifact.ID, latest, artifact.Retired, facts)
		}
	}
}

// specFactsStatement reads the SpecFact of each spec document of $1, document ids.
var specFactsStatement = `select a.id::text, ` + specquery.FactSQL(`a.issue_key`) + `
	from artifacts a where a.id = any($1::uuid[]) and a.is_primary and a.issue_key is not null`

// QueueApprovalFacts queues the reads of the facts ApplyApprovals takes, each statement taking keys:
// the newest reviews, the open approval requests, at the present or at a cut, and the spec facts,
// each row of specs a document id, its issue's spec digest and whether the issue holds a settled
// criterion.
func QueueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews, requests, requestsAtCut, specs string) ApprovalFacts {
	facts := ApprovalFacts{Reviews: map[string]model.ArtifactReview{}, Requests: map[string]OpenApprovalRequest{}, Specs: map[string]SpecFact{}}
	b.Queue(reviews, keys).Query(func(rows pgx.Rows) error {
		return scanLatestReviews(rows, facts.Reviews)
	})
	if _, atCut := asof.CutFrom(ctx); atCut {
		requests = requestsAtCut
	}
	b.Queue(requests, keys).Query(func(rows pgx.Rows) error {
		return scanOpenApprovalRequests(rows, facts.Requests)
	})
	b.Queue(specs, keys).Query(func(rows pgx.Rows) error {
		return ScanSpecFacts(rows, facts.Specs)
	})
	return facts
}

// ScanSpecFacts reads rows of a document id, its issue's spec digest and whether the issue holds a
// settled criterion into specs.
func ScanSpecFacts(rows pgx.Rows, specs map[string]SpecFact) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load the spec facts of approvals: %w", err)
	}
	for rows.Next() {
		id, spec, err := ScanSpecFact(rows)
		if err != nil {
			return err
		}
		specs[id] = spec
	}
	return rows.Err()
}

// ScanSpecFact reads one row of a document id, its issue's spec digest and whether the issue holds
// a settled criterion.
func ScanSpecFact(row pgx.Row) (string, SpecFact, error) {
	var id string
	var spec SpecFact
	if err := row.Scan(&id, &spec.Digest, &spec.SettledCriterion); err != nil {
		return "", SpecFact{}, fmt.Errorf("read the spec facts of an approval: %w", err)
	}
	return id, spec, nil
}

// TakeSpecFact takes the node row of issue, which each write of the issue's spec digest holds, and
// reads the issue's SpecFact under it, so no such write commits between the read and the caller's
// commit.
func TakeSpecFact(ctx context.Context, tx pgx.Tx, issue string) (SpecFact, error) {
	if err := graphstore.TakeIssueNodes(ctx, tx, []string{issue}); err != nil {
		return SpecFact{}, err
	}
	return specquery.ReadFact(ctx, tx, issue)
}

func ArtifactMetadata(ctx context.Context, q Queryer, id string) (model.Artifact, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, ArtifactByIDStatement, id))
	if err != nil {
		return model.Artifact{}, fmt.Errorf("read the document an approval request names: %w", err)
	}
	return artifact, nil
}
