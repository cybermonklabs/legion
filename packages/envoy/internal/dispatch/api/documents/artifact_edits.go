package documents

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/documents"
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
	answer := documents.EditArtifactResponseV2(edit)
	if sent == nil || sent.Document == "" {
		answer.Token = ""
	}
	return answer
}

// documentEdit is one batch of edits. Artifact reads the document that the request addresses, and Actor
// names the writer. Body is the JSON that Input was read from.
type documentEdit struct {
	Input    documentkit.EditArtifactInput                                                  `json:"-" dispatch:"private"`
	Body     []byte                                                                         `json:"-" dispatch:"private"`
	Headers  http.Header                                                                    `json:"-" dispatch:"private"`
	Removal  model.RemovalRule                                                              `json:"-" dispatch:"private"`
	Actor    func() (model.Actor, error)                                                    `json:"-" dispatch:"private"`
	Artifact func(ctx context.Context, q core.Queryer) (artifact model.Artifact, err error) `json:"-" dispatch:"private"`
}

func (s *Server) EditArtifact(w http.ResponseWriter, r *http.Request) {
	var input documentkit.EditArtifactInput
	body, err := core.DecodeJSONBody(r, &input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.applyEdits(r.Context(), documentEdit{
		Input: input, Body: body, Headers: r.Header, Removal: model.RemovalNeedsNoToken,
		Actor: func() (model.Actor, error) {
			caller, human, ok := core.AdmittedCallerOf(r)
			if !ok {
				return model.Actor{}, core.ErrNoAdmittedCaller
			}
			return s.RecordedActor(r, caller, human, input.Actor)
		},
		Artifact: func(ctx context.Context, q core.Queryer) (model.Artifact, error) {
			artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(ctx, q, r)
			if err == nil {
				core.SuccessorValue(r, "id", artifact.ID)
			}
			return artifact, err
		},
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) applyEdits(ctx context.Context, asked documentEdit) (any, error) {
	input, removal := asked.Input, asked.Removal
	if err := documentkit.ReplaceFieldsRefusal(input.Ops, asked.Body); err != nil {
		return nil, err
	}
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	ctx = documentkit.Of(s.Server).DocumentWriterContext(ctx, caller)
	actor, err := asked.Actor()
	if err != nil {
		return nil, err
	}
	callerProject, err := core.CallerProjectIn(ctx, asked.Headers)
	if err != nil {
		return nil, err
	}
	writer := core.IssueWriter{Actor: actor, Credential: caller.Credential, Caller: caller, CallerProject: callerProject}
	personScoped := actor.Kind != "user" && caller.Credential.Holds(model.ScopePerson)
	artifact, err := asked.Artifact(ctx, s.Deps.Store.Pool)
	if err != nil {
		return nil, err
	}
	if err := editedDocumentRefusal(ctx, s.Deps.Store.Pool, artifact); err != nil {
		return nil, err
	}
	documentkit.Of(s.Server).PauseContentWrite(ctx, artifact.ID)
	onLine := accesslog.StartEdit(ctx)
	onLine.AskOperations(len(input.Ops))
	eventOwner := core.OwnerForArtifact(artifact)
	begin := s.BeginInTurn
	if len(input.Ops) != 0 || input.Precondition != nil {
		var load store.TurnLoad
		ctx, load = s.Deps.Docs.LoadBeforeLock(ctx, artifact.ID, *store.OwnerOf(artifact.IssueKey, &artifact.ID))
		begin = func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			return s.BeginInTurnLoading(ctx, load, opening)
		}
	}
	documentkit.Of(s.Server).NoteStoredHistory(ctx, onLine, artifact.ID)
	var status *string
	tx, err := begin(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if status, err = s.RequireOpenOwnerStatus(ctx, tx, eventOwner); err != nil {
			return err
		}
		if err := documentkit.RefuseRetiredUnderOwnerLock(ctx, tx, artifact, artifact.Name); err != nil {
			return err
		}
		if err := RefuseDeletedUnderOwnerLock(ctx, tx, artifact.ID); err != nil {
			return err
		}
		return documentkit.RequirePlanWriteBy(ctx, tx, artifact, writer)
	})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	mutation := core.GoingMutation(ctx)
	documentCtx, err = mutation.GuardDocument(documentCtx, artifact)
	if err != nil {
		return nil, err
	}
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	if err := tokenlessPreconditionRefusal(input.Precondition); err != nil {
		return nil, err
	}
	precondition := DocumentPrecondition(input.Precondition, input.DeleteCount).WithRemoval(removal)
	edit, err := s.Deps.Docs.ApplyOps(documentCtx, artifact.ID, input.Ops, actor, precondition)
	if err != nil {
		return nil, err
	}
	var written *docs.VersionResult
	var published []*model.Event
	if edit.Changed {
		summary := strings.TrimSpace(pmdoc.LineFeeds(input.Summary))
		if summary != "" {
			namedVersion, err := s.Deps.Docs.NamedVersion(documentCtx, artifact.ID, summary, actor)
			if err != nil {
				return nil, err
			}
			written = &namedVersion
		} else {
			snapshot, err := s.Deps.Docs.SnapshotVersion(documentCtx, artifact.ID, actor)
			if err != nil {
				return nil, err
			}
			if snapshot.Wrote {
				written = &snapshot
			}
		}
		if written != nil {
			var diff *string
			if written.Version.Named {
				diff, err = s.NamedVersionDiff(ctx, tx, ledger, artifact.ID, written.Version)
				if err != nil {
					return nil, err
				}
			}
			event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, *written, diff)
			if err != nil {
				return nil, err
			}
			published = append(published, event)
		}
	}
	var superseded *displaymodel.SupersededApproval
	var moved *displaymodel.MovedApprovalRequest
	if written != nil {
		superseded = s.supersededApprovalAdvice(
			ctx, tx, ledger, core.RouteName(ctx), core.ArtifactIssueKey(artifact), artifact.ID, written.Version.Number,
		)
		moved = s.movedApprovalRequestAdvice(
			ctx, tx, ledger, core.RouteName(ctx), core.ArtifactIssueKey(artifact), artifact.ID,
		)
	}
	var reverting []displaymodel.AdviceAsk
	if actor.Kind == "session" && edit.RewordsAsks() {
		reverting = documentkit.Of(s.Server).AnsweredAsksRevertingAdvice(ctx, tx, core.RouteName(ctx), core.ArtifactIssueKey(artifact), artifact.ID, edit)
	}
	var advice *displaymodel.WriteAdvice
	if artifact.IssueKey != nil && status != nil {
		advice = documentkit.Of(s.Server).WriteAdvice(
			ctx, tx, core.RouteName(ctx), *artifact.IssueKey, actor, documentkit.AdviceAsks{}, *status, "", len(edit.AddedAskBlocks) > 0,
		)
	}
	var version *model.Version
	if written != nil {
		version = new(core.VisibleArtifactVersion(ctx, artifact.Project, written.Version))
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
			return nil, core.ErrGoingMutation
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			return mutation.Keep(ctx, tx, core.GoingKept{Status: http.StatusOK, Body: core.GoingValue(editAnswer(removal, input.Precondition, responsePayload))})
		}
	}
	s.PublishFirst(ctx, ledger, published...)
	if err := ledger.CommitReading(ctx, keep); err != nil {
		return nil, err
	}
	committed := s.Clock().Now()
	if edit.Applied > 0 {
		s.Deps.Docs.ScheduleSettlement(artifact.ID)
	}
	responsePayload.LostOps = lostOps(ledger, artifact.ID)
	answer := editAnswer(removal, input.Precondition, responsePayload)
	blocks := &displaymodel.EditBlocks{
		DecisionBlocksAdded: len(edit.AddedAskBlocks),
		DecisionBlockChecks: s.DecisionBlockChecks(ctx, artifact, edit.AddedAskBlocks, actor, committed,
			func(ctx context.Context) (model.Viewer, error) { return s.ViewerAt(ctx, caller) }),
		AnsweredAsksReverting: reverting,
	}
	if artifact.IssueKey == nil || advice == nil {
		return displaymodel.WithRawAdvice(answer, DocumentWriteAdvice{
			EditBlocks: blocks, SupersededApproval: superseded, MovedApprovalRequest: moved,
		}), nil
	}
	advice.EditBlocks = blocks
	advice.SupersededApproval = superseded
	advice.MovedApprovalRequest = moved
	return displaymodel.WithAdvice(answer, advice), nil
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
