package inbox

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	markops "github.com/sjawhar/envoy/dispatchops/marks"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var markKindUnknownRefusal = apicode.Refusal{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind}

var markMemberKinds = func() map[string][]string {
	kinds := map[string][]string{}
	for _, kind := range markops.Kinds {
		core.EachDeclaredMember(markops.ItemArms[kind], func(member string, _ reflect.Type) {
			kinds[member] = append(kinds[member], kind)
		})
	}
	return kinds
}()

func v2MarkIDs() *routing.IDRoute {
	return &routing.IDRoute{Reason: "a mark's target by its kind: an issue key, a session, or the id of an artifact, a thread, a message or an ask"}
}

func listedKinds(named routing.Optional[string], has []string) []string {
	kinds := markops.Kinds
	if named.Set {
		kinds = []string{named.Value}
	}
	if len(has) == 0 {
		return kinds
	}
	return slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool {
		return kind != "agent" && (kind != "issue" || !slices.Contains(has, "pinned"))
	})
}

func holdsAny(mark markops.MarkV2, has []string) bool {
	return slices.Contains(has, "pinned") && mark.Pinned != nil && *mark.Pinned ||
		slices.Contains(has, "unread_replies") && mark.UnreadReplies != nil && *mark.UnreadReplies > 0
}

func markTargetID(kind, id string) string {
	if kind == "issue" || kind == "agent" {
		return id
	}
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

var (
	threadHeldSQL  = `select exists (` + threadsHeld(`= $1`) + `)`
	threadSeenSQL  = `select exists (` + threadsSeen(`= $1`) + `)`
	messageSeenSQL = `select exists (select 1 from messages m where m.id = $1 and ` + core.MarkedMessageSeen("m", "$2") + `)`
)

func (s *Server) requireThreadV2(ctx context.Context, id, sent string) error {
	statement, viewer := core.HeldStatement(ctx, threadHeldSQL, threadSeenSQL)
	return s.requireSeen(ctx, id, "thread", statement, core.Errorf(apicode.ThreadNotFound, "%s", core.NoThreadText(sent)), viewer)
}

func (s *Server) requireMarkedMessage(ctx context.Context, id, sent string) error {
	statement, viewer := core.HeldStatement(ctx, conversationkit.MessageHeldSQL, messageSeenSQL)
	return s.requireSeen(ctx, id, "message", statement, conversationkit.MissingMessageV2(sent), viewer)
}

type listedDocumentDeleted struct{ error }

func (deleted *listedDocumentDeleted) Unwrap() error { return deleted.error }

func (s *Server) requireListedDocument(ctx context.Context, id, sent string) error {
	_, err := documentkit.LoadLiveArtifactRowByID(ctx, s.Deps.Store.Pool, id)
	var deleted *core.ArtifactDeletedRefusal
	switch {
	case errors.As(err, &deleted):
		return &listedDocumentDeleted{core.Errorf(apicode.ArtifactDeleted, "the artifact with the id %s was deleted", sent)}
	case documentkit.IsArtifactNotFound(err):
		return core.Errorf(apicode.ArtifactNotFound, "no artifact has the id %s", sent)
	}
	return err
}

func (s *Server) requireSeen(ctx context.Context, id, what, statement string, missing error, viewer []any) error {
	defer core.AuthTimeOf(ctx).Span()()
	held, err := conversationkit.HeldV2(ctx, s.Database(), id, what, statement, viewer...)
	if err == nil && !held {
		return missing
	}
	return err
}

func (s *Server) requireMarkTarget(ctx context.Context, target markTarget) error {
	switch target.kind {
	case "issue":
		return s.RefuseMissingIssueV2(ctx, target.id)
	case "agent":
		return nil
	case "artifact":
		if target.listed {
			return s.requireListedDocument(ctx, target.id, target.sent)
		}
		_, err := documentkit.LoadLiveArtifactRowByID(ctx, s.Deps.Store.Pool, target.id)
		return err
	case "thread":
		return s.requireThreadV2(ctx, target.id, target.sent)
	case "message":
		return s.requireMarkedMessage(ctx, target.id, target.sent)
	case "ask":
		held, err := s.AskReads().Held(ctx, target.id)
		if err == nil && !held {
			return askroutes.NoAsk(target.sent)
		}
		return err
	}
	return core.Errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(slices.Sorted(maps.Keys(markops.Arms)), ", "))
}

// AnswersMark writes err where it is a refusal of the marks that has more than its text, and reports whether it was.
func (s *Server) AnswersMark(w http.ResponseWriter, r *http.Request, err error) bool {
	if stale, ok := errors.AsType[*markStale](err); ok {
		core.WriteBody(w, r, apicode.PreconditionFailed, 0, func(name string) any {
			return markops.MarkStaleV2{Code: name, Error: stale.Error(), State: stale.mark}
		})
		return true
	}
	deleted, ok := errors.AsType[*listedDocumentDeleted](err)
	if ok {
		w.Header().Set("Cache-Control", "no-store")
		s.WriteHandlerError(w, r, deleted.error)
	}
	return ok
}

func (s *Server) writeMarkError(w http.ResponseWriter, r *http.Request, err error) {
	if !s.AnswersMark(w, r, err) {
		s.WriteHandlerError(w, r, err)
	}
}

func (s *Server) listedMarks(ctx context.Context, actor model.Actor, kind string, in *markops.ListInput, limit, offset int) ([]markops.MarkV2, int, error) {
	if len(in.IDs) == 0 {
		return s.marksPage(ctx, actor, kind, nil, in.Has, limit, offset)
	}
	targets, err := s.markTargetsNamed(ctx, kind, in.IDs)
	if err != nil {
		return nil, 0, err
	}
	if !in.Kind.Set {
		return s.marksPage(ctx, actor, kind, targets.ids, in.Has, limit, offset)
	}
	marks, err := s.marksOfTargets(ctx, actor, kind, targets, in.Has)
	return cutMarks(marks, limit, offset), len(marks), err
}

func (s *Server) getMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if err := s.requireMarkTarget(r.Context(), markTarget{kind: kind, id: id, sent: id}); err != nil {
		s.writeMarkError(w, r, err)
		return
	}
	mark, err := s.MarkOf(r.Context(), actor, kind, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, mark)
}

func (s *Server) patchMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	writes, err := markOfPath(r)
	if err == nil {
		err = s.requireMarks(r.Context(), writes)
	}
	if err == nil {
		_, err = s.writeMarks(r.Context(), actor, writes)
	}
	if err != nil {
		s.writeMarkError(w, r, err)
		return
	}
	mark, err := s.MarkOf(r.Context(), actor, r.PathValue("kind"), r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, mark)
}

type markTarget struct {
	kind, id, sent string
	listed         bool
}

//carry:part mark_writes.go

//carry:part mark_write_plans.go

//carry:part mark_reads.go
