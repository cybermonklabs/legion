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
		status, err = s.admitDocumentEdit(ctx, r, tx, artifact, actor)
		return err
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
		var event *model.Event
		written, event, err = s.saveEdit(documentCtx, tx, ledger, artifact, input.Summary, actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if event != nil {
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
	s.PublishFirst(r.Context(), ledger, published...)
	if err := ledger.CommitReading(r.Context(), keep); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	committed := s.Clock().Now()
	if edit.Applied > 0 {
		s.Deps.Docs.ScheduleSettlement(artifact.ID)
	}
	responsePayload.LostOps = lostOps(ledger, artifact.ID)
	answer := editAnswer(removal, input.Precondition, responsePayload)
	blocks := &displaymodel.EditBlocks{
		DecisionBlocksAdded: len(edit.AddedAskBlocks),
		DecisionBlockChecks: s.DecisionBlockChecks(r.Context(), artifact, edit.AddedAskBlocks, actor, committed,
			func(ctx context.Context) (model.Viewer, error) { return s.CallerViewer(r.WithContext(ctx)) }),
		AnsweredAsksReverting: reverting,
	}
	if artifact.IssueKey == nil || advice == nil {
		routing.WriteJSON(w, http.StatusOK, displaymodel.WithRawAdvice(answer, DocumentWriteAdvice{
			EditBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
		}))
		return
	}
	advice.EditBlocks = blocks
	advice.SupersededApproval = superseded
	advice.MovedApprovalRequest = moved
	routing.WriteJSON(w, http.StatusOK, displaymodel.WithAdvice(answer, advice))
}

func (s *Server) admitDocumentEdit(ctx context.Context, r *http.Request, tx pgx.Tx, artifact model.Artifact, actor model.Actor) (*string, error) {
	status, err := s.RequireOpenOwnerStatus(ctx, tx, core.OwnerForArtifact(artifact))
	if err != nil {
		return nil, err
	}
	if err := documentkit.RefuseRetiredUnderOwnerLock(ctx, tx, artifact, artifact.Name); err != nil {
		return nil, err
	}
	if err := RefuseDeletedUnderOwnerLock(ctx, tx, artifact.ID); err != nil {
		return nil, err
	}
	return status, documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, artifact, actor)
}

func (s *Server) saveEdit(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, summary string, actor model.Actor) (*docs.VersionResult, *model.Event, error) {
	var written docs.VersionResult
	var err error
	if summary = strings.TrimSpace(pmdoc.LineFeeds(summary)); summary != "" {
		written, err = s.Deps.Docs.NamedVersion(ctx, artifact.ID, summary, actor)
	} else {
		written, err = s.Deps.Docs.SnapshotVersion(ctx, artifact.ID, actor)
	}
	if err != nil || summary == "" && !written.Wrote {
		return nil, nil, err
	}
	var diff *string
	if written.Version.Named {
		if diff, err = s.NamedVersionDiff(ctx, tx, ledger, artifact.ID, written.Version); err != nil {
			return nil, nil, err
		}
	}
	event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, core.OwnerForArtifact(artifact), actor, artifact.ID, artifact.Name, written, diff)
	if err != nil {
		return nil, nil, err
	}
	return &written, event, nil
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
