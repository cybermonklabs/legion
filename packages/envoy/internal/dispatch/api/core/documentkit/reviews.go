package documentkit

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"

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

func (s *Server) versionOfText(ctx context.Context, artifactID, markdown string) (version *int, unsettled bool, err error) {
	found, err := scanVersionsOfText(s.Deps.Store.Pool.QueryRow(ctx, versionOfTextStatement, artifactID, markdown))
	if err != nil {
		return nil, false, err
	}
	return s.versionHolding(ctx, artifactID, markdown, found)
}

// versionHolding asks the documents about a text with a question that the newest version does not match word for word:
// the two can differ in the state of their questions alone, where an older version matches the text or none does.
func (s *Server) versionHolding(ctx context.Context, artifactID, markdown string, found versionsOfText) (version *int, unsettled bool, err error) {
	if found.newest == nil {
		return nil, true, nil
	}
	if found.same != nil && *found.same == *found.newest {
		return found.same, false, nil
	}
	if pmdoc.HoldsWaitingOpener(markdown) {
		held, err := s.Deps.Docs.NewestVersionHolds(ctx, artifactID, markdown)
		if err != nil {
			return nil, false, err
		}
		if held {
			return found.newest, false, nil
		}
	}
	if found.same != nil {
		return found.same, false, nil
	}
	return found.newest, true, nil
}

const versionOfTextStatement = versions.MatchStatement

type versionsOfText struct{ same, newest *int }

func scanVersionsOfText(row pgx.Row) (found versionsOfText, err error) {
	if err := row.Scan(&found.same, &found.newest); err != nil {
		return versionsOfText{}, fmt.Errorf("read the version of the document's text: %w", err)
	}
	return found, nil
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
		if err := core.TaskApprovalReviewChanged(ctx, tx, reviewed.ID, document.Version, state, askID != nil && document.RequestedVersion == document.Version); err != nil {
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
