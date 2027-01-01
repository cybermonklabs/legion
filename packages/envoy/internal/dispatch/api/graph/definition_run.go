package graph

import (
	"context"
	"encoding/json"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/draftstream"
)

func (s *Server) streamDefinition(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "definition", apicode.DefinitionNotFound) {
		return
	}
	id := r.PathValue("id")
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if err := graphkit.Of(s.Server).CheckDefinitionAccess(r.Context(), id, person.ID, caller); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r = core.ObserveAndClearAuthTime(r)
	options := draftstream.Options{Poll: draftstream.Poll, Bound: graphkit.Of(s.Server).DefineBound(), Clock: s.Clock()}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	statement := graphkit.ReadingAs("$3") + `
		select draft, ` + graphkit.PendingDefinition + `, (` + graphkit.PendingDefinition + ` and ` + conversationkit.StoppedRun("d", options.Bound) + `)
		from definitions d where id = $1 and person = $2 and ` + core.DefinitionVisible("d", graphkit.ReadingViewer)
	var claimed chan error
	draftstream.Serve(w, r, options, s.WhileCallerStands(r, func(ctx context.Context) (json.RawMessage, bool, error) {
		select {
		case err := <-claimed:
			if err != nil {
				return nil, false, err
			}
			claimed = nil
		default:
		}
		var draft json.RawMessage
		var pending, stopped bool
		err := s.Deps.Store.Pool.QueryRow(ctx, statement, id, person.ID, credential).Scan(&draft, &pending, &stopped)
		if err != nil || !pending {
			return nil, !pending, err
		}
		if stopped && claimed == nil {
			if err := s.CallerStillResolves(r); err != nil {
				return nil, false, err
			}
			claim := make(chan error, 1)
			claimed = claim
			s.Detached.Go(func() {
				err := graphkit.Of(s.Server).ResumeDefinition(ctx, id, person.ID)
				if err != nil && ctx.Err() == nil && conversationkit.Of(s.Server).PostContext().Err() == nil {
					s.Log().Warn("dispatch: resume a stopped Define for its stream", "definition", id, "error", err)
				}
				claim <- err
			})
		}
		return draft, false, nil
	}))
}
