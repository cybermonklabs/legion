package documents

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type EditArtifactResponse struct {
	Applied         int                           `json:"applied"`
	Changed         bool                          `json:"changed"`
	LostOps         []int                         `json:"lost_ops"`
	Token           string                        `json:"token"`
	UnchangedOps    []int                         `json:"unchanged_ops"`
	Version         *model.Version                `json:"version"`
	Written         string                        `json:"written"`
	UnguardedBlocks []model.EditBlockPrecondition `json:"unguarded_blocks,omitempty"`
}

func editAnswer(removal model.RemovalRule, sent *model.EditPrecondition, edit EditArtifactResponse) any {
	if removal == model.RemovalNeedsNoToken {
		return edit
	}
	answer := core.EditArtifactResponseV2(edit)
	if sent == nil || sent.Document == "" {
		answer.Token = ""
	}
	return answer
}

func (s *Server) EditArtifact(w http.ResponseWriter, r *http.Request) {
	var input documentkit.EditArtifactInput
	body, err := core.DecodeJSONBody(r, &input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.ApplyEdits(w, r, input, body, model.RemovalNeedsNoToken)
}

func (s *Server) ApplyEdits(w http.ResponseWriter, r *http.Request, input documentkit.EditArtifactInput, body []byte, removal model.RemovalRule) {
	if err := documentkit.ReplaceFieldsRefusal(input.Ops, body); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r, ok := documentkit.Of(s.Server).WithDocumentWriter(w, r)
	if !ok {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	personScoped := s.personScoped(r, actor)
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.SuccessorValue(r, "id", artifact.ID)
	if err := editedDocumentRefusal(r.Context(), s.Deps.Store.Pool, artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	documentkit.Of(s.Server).PauseContentWrite(r.Context(), artifact.ID)
	onLine := accesslog.StartEdit(r.Context())
	onLine.AskOperations(len(input.Ops))
	eventOwner := core.OwnerForArtifact(artifact)
	begin := s.BeginInTurn
	if len(input.Ops) != 0 || input.Precondition != nil {
		ctx, load := s.Deps.Docs.LoadBeforeLock(r.Context(), artifact.ID, *store.OwnerOf(artifact.IssueKey, &artifact.ID))
		r = r.WithContext(ctx)
		begin = func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			return s.BeginInTurnLoading(ctx, load, opening)
		}
	}
	documentkit.Of(s.Server).NoteStoredHistory(r.Context(), onLine, artifact.ID)
	var status *string
	tx, err := begin(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if status, err = s.RequireOpenOwnerStatus(ctx, tx, eventOwner); err != nil {
			return err
		}
		if err := documentkit.RefuseRetiredUnderOwnerLock(ctx, tx, artifact, artifact.Name); err != nil {
			return err
		}
		if err := RefuseDeletedUnderOwnerLock(ctx, tx, artifact.ID); err != nil {
			return err
		}
		return documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, artifact, actor)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	mutation := core.GoingMutation(r.Context())
	documentCtx, err = mutation.GuardDocument(documentCtx, artifact)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	if err := tokenlessPreconditionRefusal(input.Precondition); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	precondition := DocumentPrecondition(input.Precondition, input.DeleteCount).WithRemoval(removal)
	edit, err := s.Deps.Docs.ApplyOps(documentCtx, artifact.ID, input.Ops, actor, precondition)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var written *docs.VersionResult
	var published []*model.Event
	if edit.Changed {
		summary := strings.TrimSpace(pmdoc.LineFeeds(input.Summary))
		if summary != "" {
			namedVersion, err := s.Deps.Docs.NamedVersion(documentCtx, artifact.ID, summary, actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			written = &namedVersion
		} else {
			snapshot, err := s.Deps.Docs.SnapshotVersion(documentCtx, artifact.ID, actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if snapshot.Wrote {
				written = &snapshot
			}
		}
		if written != nil {
			var diff *string
			if written.Version.Named {
				diff, err = s.NamedVersionDiff(r.Context(), tx, ledger, artifact.ID, written.Version)
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
			}
			event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, *written, diff)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			published = append(published, event)
		}
	}
	var superseded *displaymodel.SupersededApproval
	var moved *displaymodel.MovedApprovalRequest
	if written != nil {
		superseded = s.supersededApprovalAdvice(
			r.Context(), tx, ledger, core.RouteName(r.Context()), core.ArtifactIssueKey(artifact), artifact.ID, written.Version.Number,
		)
		moved = s.movedApprovalRequestAdvice(
			r.Context(), tx, ledger, core.RouteName(r.Context()), core.ArtifactIssueKey(artifact), artifact.ID,
		)
	}
	var reverting []displaymodel.AdviceAsk
	if actor.Kind == "session" && edit.RewordsAsks() {
		reverting = documentkit.Of(s.Server).AnsweredAsksRevertingAdvice(r.Context(), tx, core.RouteName(r.Context()), core.ArtifactIssueKey(artifact), artifact.ID, edit)
	}
	var advice *displaymodel.WriteAdvice
	if artifact.IssueKey != nil && status != nil {
		advice = documentkit.Of(s.Server).WriteAdvice(
			r.Context(), tx, core.RouteName(r.Context()), *artifact.IssueKey, actor, documentkit.AdviceAsks{}, *status, "", len(edit.AddedAskBlocks) > 0,
		)
	}
	var version *model.Version
	if written != nil {
		version = new(core.VisibleArtifactVersion(r.Context(), artifact.Project, written.Version))
	}
	unchanged := edit.Unchanged
	if unchanged == nil {
		unchanged = []int{}
	}
	responsePayload := EditArtifactResponse{
		Applied:         edit.Applied,
		Changed:         edit.Changed,
		Token:           edit.Token,
		UnchangedOps:    unchanged,
		Version:         version,
		Written:         edit.Written,
		UnguardedBlocks: edit.UnguardedBlocks,
	}
	var keep func(context.Context, pgx.Tx) error
	if mutation != nil {
		if version == nil {
			s.WriteHandlerError(w, r, core.ErrGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			return mutation.Keep(ctx, tx, core.GoingKept{Status: http.StatusOK, Body: core.GoingValue(editAnswer(removal, input.Precondition, responsePayload))})
		}
	}
	answer := func(lost []int, checks []displaymodel.DecisionBlockCheck) any {
		payload := responsePayload
		payload.LostOps = lost
		edited := editAnswer(removal, input.Precondition, payload)
		blocks := &displaymodel.EditBlocks{
			DecisionBlocksAdded: len(edit.AddedAskBlocks), DecisionBlockChecks: checks, AnsweredAsksReverting: reverting,
		}
		if artifact.IssueKey == nil || advice == nil {
			return displaymodel.WithRawAdvice(edited, DocumentWriteAdvice{
				EditBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
			})
		}
		advised := *advice
		advised.EditBlocks, advised.SupersededApproval, advised.MovedApprovalRequest = blocks, superseded, moved
		return displaymodel.WithAdvice(edited, &advised)
	}
	s.PublishFirst(r.Context(), ledger, published...)
	if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, keep, func() core.WriteAnswer {
		return core.WriteAnswer{
			Status: http.StatusOK, Body: answer(nil, replayedDecisionBlockChecks(edit.AddedAskBlocks)),
			Events: core.AppendedEvents(published...), Later: []string{"lost_ops", "advice.decision_block_checks"},
		}
	})); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	committed := s.Clock().Now()
	if edit.Applied > 0 {
		s.Deps.Docs.ScheduleSettlement(artifact.ID)
	}
	checks := s.DecisionBlockChecks(r.Context(), artifact, edit.AddedAskBlocks, actor, committed,
		func(ctx context.Context) (model.Viewer, error) { return s.CallerViewer(r.WithContext(ctx)) })
	routing.WriteJSON(w, http.StatusOK, answer(lostOps(ledger, artifact.ID), checks))
}

func tokenlessPreconditionRefusal(precondition *model.EditPrecondition) error {
	if precondition == nil || precondition.Document != "" || len(precondition.Blocks) != 0 {
		return nil
	}
	refusal := &docs.ErrInvalidPrecondition{Reason: "provide exactly one of document or blocks"}
	if precondition.Blocks == nil {
		return core.InputErrorf("precondition.document", apicode.InvalidPrecondition, "%s", refusal)
	}
	return refusal
}

func lostOps(ledger *docs.Ledger, artifactID string) []int {
	lost, known := ledger.LostOps(artifactID)
	if !known {
		return nil
	}
	if lost == nil {
		return []int{}
	}
	return lost
}

func editedDocumentRefusal(ctx context.Context, q core.Queryer, artifact model.Artifact) error {
	if artifact.Kind != "doc" {
		return core.Errorf(apicode.NotDocument, "artifact is not a document")
	}
	if artifact.Retired {
		return documentkit.ReadRetiredDocumentRefusal(ctx, q, artifact, artifact.Name)
	}
	return nil
}
