package documents

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type rebuildArtifactInput struct {
	Markdown    *string `json:"markdown"`
	DeleteCount *int64  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the supplied markdown was made at; absent is 0. Supplied markdown made at another count is refused 409 and stores nothing. A rebuild with no markdown stores no caller's text and is not judged by it."`
}

type editArtifactV2Input struct {
	documentkit.EditArtifactInput `dispatch:"private"`
	Rebuild                       *rebuildArtifactInput `json:"rebuild" description:"Rebuilds the document's stored history, which Dispatch cannot load. It stands alone in its request, with {} for a rebuild with no markdown, and needs the person scope."`
}

// ValidateJSONBody refuses a rebuild beside another change, since an edit reads the history that a
// rebuild replaces. It refuses a null rebuild too: the person scope is held wherever the member
// stands, and a null one would then ask for that scope and rebuild nothing.
func (input *editArtifactV2Input) ValidateJSONBody(body []byte) error {
	var members map[string]documentkit.JsonMember
	if err := json.Unmarshal(body, &members); err != nil {
		return core.InvalidJSONBody(err)
	}
	named := false
	var beside []string
	for _, name := range slices.Sorted(maps.Keys(members)) {
		switch {
		case strings.EqualFold(name, "rebuild"):
			named = true
		case members[name].Null:
		case slices.ContainsFunc([]string{"ops", "summary", "precondition", "delete_count"}, func(member string) bool { return strings.EqualFold(name, member) }):
			beside = append(beside, name)
		}
	}
	switch {
	case !named:
		return nil
	case input.Rebuild == nil:
		return core.InputErrorf("rebuild", apicode.InvalidInput, "rebuild is null, which asks for no rebuild: send {} to rebuild the document with no markdown, or leave rebuild out")
	case len(beside) > 0:
		return core.InputErrorf(beside[0], apicode.InvalidInput, "rebuild stands alone in its request, and this one names %s beside it: nothing was written", strings.Join(beside, " and "))
	}
	return nil
}

func (s *Server) rebuildForPerson(w http.ResponseWriter, r *http.Request, input rebuildArtifactInput, member string) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.rebuildDocument(w, r, actor, input, member)
}

func (s *Server) rebuildArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input rebuildArtifactInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.rebuildDocument(w, r, actor, input, "")
}

func (s *Server) rebuildDocument(w http.ResponseWriter, r *http.Request, actor model.Actor, input rebuildArtifactInput, member string) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	documentkit.Of(s.Server).PauseContentWrite(r.Context(), artifact.ID)
	if input.Markdown != nil {
		var ok bool
		if r, ok = documentkit.Of(s.Server).WithDocumentWriter(w, r); !ok {
			return
		}
	}
	eventOwner := core.OwnerForArtifact(artifact)
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, *store.OwnerOf(eventOwner.IssueKey, eventOwner.ArtifactID)); err != nil {
			return err
		}
		if _, err := core.LoadArtifactRowByID(ctx, tx, artifact.ID); err != nil {
			return err
		}
		if err := core.ClaimDocument(tx, artifact); err != nil || input.Markdown == nil {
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
	report, written, err := s.Deps.Docs.RebuildDocument(documentCtx, artifact.ID, input.Markdown, actor, DocumentPrecondition(nil, input.DeleteCount))
	if errors.Is(err, docs.ErrDocumentLoads) {
		core.WriteError(w, r, apicode.DocumentLoads, err.Error())
		return
	}
	if errors.Is(err, docs.ErrDocumentDeleted) {
		if refusal := RefuseDeletedUnderOwnerLock(r.Context(), tx, artifact.ID); refusal != nil {
			err = refusal
		}
	}
	if err != nil && member != "" {
		err = &core.RefusedMember{Member: member, Err: err}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var published []*model.Event
	if written.Wrote {
		event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, written, nil)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		published = append(published, event)
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), core.AppendedEvents(published...)...)
	routing.WriteJSON(w, http.StatusOK, report)
}
