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
		Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Caller: routing.Caller{Kind: routing.CallerExclusionRosterReader}, Versions: routing.OnlyV2,
		Sight:       routing.SightUntilPrivate,
		Read:        core.ReadNoHistory,
		Description: "Read a project's key, name and explicit member emails: its owner, directly listed people, and full members of listed groups. The array is empty when none are listed; public visibility does not add members. Only the read-only broker service configured for that project can read the roster. A restricted member gets 403 RESTRICTED_MEMBER, and every other authenticated caller 403 SERVICE_CALLER_REQUIRED, before any project lookup.",
		Handler:     (&Server{Server: s}).getProjectExclusionRoster,
		Resource:    "exclusion-roster", Kind: routing.KindReport,
		CacheControl: "no-store",
		Shape:        core.RouteShape{Status: http.StatusOK, Response: projectExclusionRoster{}, NoETag: "Membership addresses are not cacheable."},
		Refusals:     []apicode.Refusal{core.UndeclaredKeyRefusal, core.ServiceCallerRefusal, core.ActingSessionMismatchRefusal, core.ProjectMissingRefusal},
		RefusalForm:  routing.RefusalProblem,
	}
})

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
			join people full_member on full_member.email = member.person and full_member.member_kind = 'full'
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
		core.WriteError(w, r, apicode.ActorSessionMismatch,
			"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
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
