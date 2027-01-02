package core

import (
	"context"
	"encoding/json"
	"fmt"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	asked            []model.AskApprovalDocument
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
	request.asked = named
	if len(named) > 1 {
		request.documents = named
	}
	return artifactID, request, nil
}

type ApprovalFacts struct {
	Reviews  map[string]model.ArtifactReview `json:"-" dispatch:"private"`
	Requests map[string]OpenApprovalRequest  `json:"-" dispatch:"private"`
}

// ReviewedDocument is the entry a review of the document id records, whose latest version is
// latest: the entry that open, its open approval request, names for it, else the document at its
// latest version. It reports false when open names no entry for the document.
func ReviewedDocument(id, name string, latest int, open *model.AskApproval) (model.AskApprovalDocument, bool) {
	if open == nil {
		return model.AskApprovalDocument{ArtifactID: id, Name: name, Version: latest}, true
	}
	if entry := open.Document(id); entry != nil {
		return *entry, true
	}
	return model.AskApprovalDocument{}, false
}

// ReviewedDocuments are the documents a review records besides or with the document it names, each
// at the version open, its open approval request, names for it: the documents of a request that
// names more than one, and none otherwise.
func ReviewedDocuments(open *model.AskApproval) []model.AskApprovalDocument {
	if open == nil || len(open.Documents) < 2 {
		return nil
	}
	return open.Documents
}

func ApplyApprovals(id string, latest int, retired bool, facts ApprovalFacts) *model.ArtifactApproval {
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
	var open *model.AskApproval
	if request, ok := facts.Requests[id]; ok {
		open = &model.AskApproval{Documents: request.asked}
	}
	if reviewed, named := ReviewedDocument(id, "", latest, open); named {
		approval.ReviewVersion = reviewed.Version
	}
	approval.ReviewDocuments = ReviewedDocuments(open)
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
	facts := QueueApprovalFacts(ctx, b, ids, latestReviewsStatement, openApprovalAsksStatement, openApprovalAsksAtCutStatement)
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

func QueueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews, requests, requestsAtCut string) ApprovalFacts {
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

func ArtifactMetadata(ctx context.Context, q Queryer, id string) (model.Artifact, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, ArtifactByIDStatement, id))
	if err != nil {
		return model.Artifact{}, fmt.Errorf("read the document an approval request names: %w", err)
	}
	return artifact, nil
}
