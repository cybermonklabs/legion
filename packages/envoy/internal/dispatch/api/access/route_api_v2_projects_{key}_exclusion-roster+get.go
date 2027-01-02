package access

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: core.ExclusionRosterPattern, Caller: routing.Caller{Kind: routing.CallerExclusionRosterReader}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.CtxMemory}},
		Sight:    routing.SightPath, FullMembersOnly: true,
		Read:        core.ReadNoHistory,
		Description: "Read a project's key, name and explicit member emails: its owner, directly listed people, and members of listed groups. The array is empty when none are listed; public visibility does not add members. Only the read-only broker service configured for that project can read the roster, whether or not the project's access list names it. Every other authenticated caller gets the same 404 as for an unknown project if it cannot see the project, and 403 SERVICE_CALLER_REQUIRED if it can. A token whose own scope does not reach this route gets its 403 first, for a hidden project as for an unknown one.",
		Handler:     (&Server{Server: s}).getProjectExclusionRoster,
		Resource:    "exclusion-roster", Kind: routing.KindReport,
		CacheControl: "no-store",
		Shape:        core.RouteShape{Status: http.StatusOK, Response: projectExclusionRoster{}, NoETag: "Membership addresses are not cacheable."},
		Refusals:     []apicode.Refusal{core.UndeclaredKeyRefusal, serviceCallerRefusal, core.ActingSessionMismatchRefusal, core.ProjectMissingRefusal},
	}
})

var serviceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

type projectExclusionRoster struct {
	Project string   `json:"project" description:"The exact project key in the request."`
	Name    string   `json:"name" description:"The project's current name."`
	Emails  []string `json:"emails" nullable:"false" description:"Explicit member email addresses, in byte order without duplicates."`
}

const projectExclusionRosterSQL = `
	select p.key, p.name, array(
		select email from (
			select p.owner as email where p.owner is not null and p.owner <> ''
			union
			select principal from project_access
			where project_key = p.key and principal_kind = 'person'
			union
			select member.person from project_access listed
			join access_group_members member on member.group_name = listed.principal
			where listed.project_key = p.key and listed.principal_kind = 'group'
		) roster order by email collate "C"
	) from projects p where p.key = $1`

func (s *Server) getProjectExclusionRoster(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	key := r.PathValue(core.ExclusionRosterPath)
	if session := core.RequestSession(r); session != "" && session != caller.Credential.Session {
		s.WriteHandlerError(w, r, core.AnotherSessionError())
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var roster projectExclusionRoster
	if err := pool.QueryRow(r.Context(), projectExclusionRosterSQL, key).Scan(&roster.Project, &roster.Name, &roster.Emails); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = core.ErrProjectNotFound()
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, roster)
}
