package documentkit

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func latestVersionNumber(ctx context.Context, q core.Queryer, artifactID string) (*int, error) {
	var latest *int
	if err := q.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&latest); err != nil {
		return nil, fmt.Errorf("latest artifact version: %w", err)
	}
	return latest, nil
}

func SettledVersionNumber(ctx context.Context, q core.Queryer, artifactID string) (int, error) {
	latest, err := latestVersionNumber(ctx, q, artifactID)
	if err != nil || latest == nil {
		return 0, err
	}
	return *latest, nil
}

func versionOfText(ctx context.Context, q core.Queryer, artifactID, markdown string) (version *int, unsettled bool, err error) {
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
	reviews, err := s.QueueApprovalReviewReceipts(ctx, tx, ledger, artifact, request, document, state, actor, reason, askID)
	return reviews.Primary, reviews.Events, err
}

// ApprovalReviews holds the review of the named document, every review, and their events.
type ApprovalReviews struct {
	Primary *model.ArtifactReview
	All     []*model.ArtifactReview
	Events  []*model.Event
}

// QueueApprovalReviewReceipts queues reviews for each approval document and returns their receipts.
func (s *Server) QueueApprovalReviewReceipts(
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
) (ApprovalReviews, error) {
	documents, err := docs.UnderWriteSchema(ctx, func() ([]model.AskApprovalDocument, error) {
		return s.Deps.SpecForm.ApprovalDocuments(ctx, tx, core.HoldTerms(tx), request, document, state)
	})
	if err != nil {
		return ApprovalReviews{}, err
	}
	reviews := ApprovalReviews{
		Primary: new(model.ArtifactReview),
		All:     make([]*model.ArtifactReview, 0, len(documents)),
		Events:  make([]*model.Event, 0, len(documents)),
	}
	for _, document := range documents {
		reviewed, review := artifact, reviews.Primary
		if document.ArtifactID != artifact.ID {
			var err error
			if reviewed, err = core.ArtifactMetadata(ctx, tx, document.ArtifactID); err != nil {
				return ApprovalReviews{}, err
			}
			review = new(model.ArtifactReview)
		}
		if err := core.TaskApprovalReviewChanged(ctx, tx, reviewed.ID, document.Version, state, askID != nil && document.RequestedVersion == document.Version); err != nil {
			return ApprovalReviews{}, err
		}
		reviewEvent := new(model.Event)
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			return ledger.QueueReview(b, s.Deps.Events, reviewed, document.Version, state, docs.ReviewKindPerson,
				actor, reason, askID, func(written model.ArtifactReview, event model.Event) {
					*review, *reviewEvent = written, event
				})
		}); err != nil {
			return ApprovalReviews{}, err
		}
		reviews.All = append(reviews.All, review)
		reviews.Events = append(reviews.Events, reviewEvent)
	}
	return reviews, nil
}
