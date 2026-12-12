package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type fixtureCompleteInput struct {
	IDs []fixtureImportIdentity `json:"ids" required:"true"`
}

type fixtureCompleteReceipt struct {
	Complete bool                    `json:"complete"`
	Checked  int                     `json:"checked"`
	Missing  []fixtureImportIdentity `json:"missing"`
}

// Completion reads all mapped identities in one database snapshot. References to allocated
// targets and rows of another kind do not consume an identity.
func (s *server) completeFixtureImport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireDocumentTestHooks(w, r); !ok {
		return
	}
	hooks, ok := s.deps.Docs.(fixtureImportHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return
	}
	if err := hooks.RequireTestHooks(); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	var input fixtureCompleteInput
	if err := decodeFixtureJSON(r, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.IDs == nil {
		writeError(w, r, apicode.ArtifactInput, "fixture completion names the whole ids map (an empty array when no identities were allocated)")
		return
	}
	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	kinds := make([]string, 0, len(preassigned.identities))
	sources := make([]string, 0, len(preassigned.identities))
	targets := make([]string, 0, len(preassigned.identities))
	for _, identity := range preassigned.identities {
		switch identity.Kind {
		case "comment", "ask", "message", "result":
		default:
			writeError(w, r, apicode.ArtifactInput, "the ids map names only comment, ask, message or result identities")
			return
		}
		kinds = append(kinds, identity.Kind)
		sources = append(sources, identity.Source)
		targets = append(targets, identity.Target)
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select named.kind, named.source, named.target::text
		from unnest($1::text[], $2::text[], $3::uuid[]) with ordinality as named(kind, source, target, position)
		where not case named.kind
			when 'comment' then exists(select 1 from comments where id = named.target)
			when 'ask' then exists(select 1 from asks where id = named.target)
			when 'message' then exists(select 1 from messages where id = named.target)
			when 'result' then exists(select 1 from check_results where id = named.target)
			else false end
		order by named.position
	`, kinds, sources, targets)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	missing := []fixtureImportIdentity{}
	for rows.Next() {
		var identity fixtureImportIdentity
		if err := rows.Scan(&identity.Kind, &identity.Source, &identity.Target); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		missing = append(missing, identity)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(missing) != 0 {
		names := make([]string, 0, len(missing))
		for _, identity := range missing {
			names = append(names, fmt.Sprintf("%s source %s target %s", identity.Kind, identity.Source, identity.Target))
		}
		writeError(w, r, apicode.FixtureIncomplete, "fixture import has unconsumed identities: "+strings.Join(names, "; "))
		return
	}
	WriteJSON(w, http.StatusOK, fixtureCompleteReceipt{Complete: true, Checked: len(input.IDs), Missing: missing})
}
