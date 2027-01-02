package documentkit

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

// QueueApprovalReviews queues the review of each document that document's review covers, the
// documents of request where one is open. read is the spec digest of the issue that the caller
// read, nil where it names none. An approval of the issue's spec document takes the issue's node
// row, is refused with SPEC_CHANGED and nothing written where read names a digest the issue no
// longer holds, and records read.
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
	read *string,
) (*model.ArtifactReview, []*model.Event, error) {
	documents, err := docs.UnderWriteSchema(ctx, func() ([]model.AskApprovalDocument, error) {
		return s.Deps.SpecForm.ApprovalDocuments(ctx, tx, core.HoldTerms(tx), request, document, state)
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
			if reviewed, err = core.ArtifactMetadata(ctx, tx, document.ArtifactID); err != nil {
				return nil, nil, err
			}
			review = new(model.ArtifactReview)
		}
		var specDigest *string
		if state == "approved" && core.IsSpecDocument(reviewed) {
			spec, err := core.TakeSpecFact(ctx, tx, *reviewed.IssueKey)
			if err != nil {
				return nil, nil, err
			}
			if read != nil && *read != spec.Digest {
				return nil, nil, core.Errorf(apicode.SpecChanged, "The spec of %s changed since you opened it. Read it again, then approve.", *reviewed.IssueKey)
			}
			specDigest = read
		}
		if err := core.TaskApprovalReviewChanged(ctx, tx, reviewed.ID, document.Version, state, askID != nil && document.RequestedVersion == document.Version); err != nil {
			return nil, nil, err
		}
		reviewEvent := new(model.Event)
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			return ledger.QueueReview(b, s.Deps.Events, reviewed, document.Version, state, docs.ReviewKindPerson,
				actor, reason, askID, specDigest, func(written model.ArtifactReview, event model.Event) {
					*review, *reviewEvent = written, event
				})
		}); err != nil {
			return nil, nil, err
		}
		appended = append(appended, reviewEvent)
	}
	return named, appended, nil
}
