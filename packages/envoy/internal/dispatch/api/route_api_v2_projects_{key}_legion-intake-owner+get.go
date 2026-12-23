package api

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// IntakeOwnerReader reads the Dispatch decision for the daemon's exact notification receipt.
type IntakeOwnerReader func(context.Context, string, uint64, string) (dispatchwire.IntakeOwner, error)

type legionIntakeOwnerQuery struct {
	Sequence string `query:"sequence" required:"true"`
	EventID  string `query:"event_id" required:"true"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion-intake-owner", Auth: authAny, Versions: onlyV2,
		Resource: "legion-intake-owner", Kind: kindReport, Read: readNoHistory,
		Description: "Read the ownership Dispatch recorded for the exact stored GitHub notification ID and positive stream sequence. Only the project's proven Legion daemon may call this route. A missing or unread receipt is unread, not unowned.",
		Handler:     s.getLegionIntakeOwner, Query: legionIntakeOwnerQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: dispatchwire.IntakeOwner{}},
		Scope: scopeProject, ProjectOf: projectPathProject, ProjectScopedCallers: true,
		NoCommand: "The Legion intake reads this result only when a delivery fails.",
		Refusals: []apicode.Refusal{
			{Condition: apicode.IntakeOwnerOutsideProjectScope, Code: apicode.ProjectScope},
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
		},
	}
})

func (s *server) getLegionIntakeOwner(w http.ResponseWriter, r *http.Request) {
	if _, _, err := s.optionalActor(r); err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	project := r.PathValue("key")
	// Public projects outside the credential's scope get the same answer as missing ones.
	if covers, scoped := s.callerProject(r); scoped && covers != project {
		s.writeHandlerError(w, r, outsideProjectScopeError(covers))
		return
	}
	if !s.callerIsProjectDaemon(r, project) {
		writeError(w, r, apicode.RoleHolderForbidden, "only the proven daemon of this project can read its intake ownership")
		return
	}
	query := v2Query[legionIntakeOwnerQuery](r)
	sequence, err := strconv.ParseUint(query.Sequence, 10, 64)
	if err != nil || sequence == 0 || len(query.EventID) > 512 || strings.TrimSpace(query.EventID) == "" || strings.ContainsRune(query.EventID, 0) {
		writeError(w, r, apicode.InvalidQuery, "give a positive stream sequence and a notification event ID")
		return
	}
	answer := dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}
	if read := s.deps.ReadIntakeOwner; read != nil {
		owned, err := read(r.Context(), project, sequence, query.EventID)
		if err != nil {
			slog.WarnContext(r.Context(), "dispatch: intake ownership unread", "project", project, "sequence", sequence, "error", err)
		} else if owned.Valid() {
			answer = owned
		}
	}
	WriteJSON(w, http.StatusOK, answer)
}
