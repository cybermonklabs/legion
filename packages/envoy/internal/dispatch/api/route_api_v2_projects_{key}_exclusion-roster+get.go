package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Caller: callerRule{Kind: callerExclusionRosterReader}, Versions: onlyV2,
		// The configured broker service's alone: its caller rule refuses every other caller 403
		// SERVICE_CALLER_REQUIRED by its credential, so no statement holds the roster to what a
		// viewer sees, and the gate, in front of that rule's late part, refuses a restricted member
		// alone.
		Sight:       sightUntilPrivate,
		Read:        readNoHistory,
		Description: "Read a project's key, name and explicit member emails: its owner, directly listed people, and full members of listed groups. The array is empty when none are listed; public visibility does not add members. Only the read-only broker service configured for that project can read the roster. A restricted member gets 403 RESTRICTED_MEMBER, and every other authenticated caller 403 SERVICE_CALLER_REQUIRED, before any project lookup.",
		Handler:     s.getProjectExclusionRoster,
		Resource:    "exclusion-roster", Kind: kindReport,
		// Membership addresses: the handler answers every request no-store, its refusals too.
		CacheControl: "no-store",
		Shape:        routeShape{Status: http.StatusOK, Response: projectExclusionRoster{}, NoETag: "Membership addresses are not cacheable."},
		Refusals:     []apicode.Refusal{undeclaredKeyRefusal, serviceCallerRefusal, actingSessionMismatchRefusal, projectMissingRefusal},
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

// exclusionRosterPath is the path value that names the project whose roster the route reads.
const exclusionRosterPath = "key"

// readsExclusionRoster is whether caller is reader, the read-only broker service
// Deps.ExclusionRosterReaders names for a project, on that service's own token: a credential that
// names no person, is no service-account token, is read-only, names no project and proves the
// session reader. An empty reader, a project no entry names, admits nobody.
// callerExclusionRosterReader's test, which the late part of the route's caller gate asks
// (callerKindFacts.lateRefuses) of the project its path names (exclusionRosterPath).
func readsExclusionRoster(caller model.Actor, reader string) bool {
	credential := caller.Credential
	return reader != "" && caller.Owner == nil && caller.Service != nil && *caller.Service == reader &&
		credential != nil && !credential.ServiceAccount && credential.ReadOnly &&
		credential.ProjectScope == ciphertoken.ProjectScopeNone && credential.Session == reader
}

// getProjectExclusionRoster answers GET /api/v2/projects/{key}/exclusion-roster for the caller its
// rule admitted (callerExclusionRosterReader), whose session parameter may name its own session
// alone.
func (s *server) getProjectExclusionRoster(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	key := r.PathValue(exclusionRosterPath)
	if session := requestSession(r); session != "" && session != caller.Credential.Session {
		writeError(w, r, apicode.ActorSessionMismatch,
			"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var roster projectExclusionRoster
	if err := pool.QueryRow(r.Context(), projectExclusionRosterSQL, key).Scan(&roster.Project, &roster.Name, &roster.Emails); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = errProjectNotFound()
		}
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, roster)
}
