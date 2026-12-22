package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Auth: authAny, Versions: onlyV2,
		// The configured broker service's alone: the handler refuses every other caller 403
		// SERVICE_CALLER_REQUIRED before reading anything, by its credential, so no statement holds
		// the roster to what a viewer sees, and the gate refuses a restricted member alone.
		Sight:       sightUntilPrivate,
		Read:        readNoHistory,
		Description: "Read a project's key, name and explicit member emails: its owner, directly listed people, and full members of listed groups. The array is empty when none are listed; public visibility does not add members. Only the read-only broker service configured for that project can read the roster. A restricted member gets 403 RESTRICTED_MEMBER, and every other authenticated caller 403 SERVICE_CALLER_REQUIRED, before any project lookup.",
		Handler:     s.getProjectExclusionRoster,
		Resource:    "exclusion-roster", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: projectExclusionRoster{}, NoETag: "Membership addresses are not cacheable."},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, serviceCallerRefusal, actingSessionMismatchRefusal, projectMissingRefusal},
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

func (s *server) getProjectExclusionRoster(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	key := r.PathValue("key")
	reader := s.deps.ExclusionRosterReaders[key]
	credential := caller.Credential
	if reader == "" || caller.Owner != nil || caller.Service == nil || *caller.Service != reader ||
		credential == nil || credential.ServiceAccount || !credential.ReadOnly ||
		credential.ProjectScope != ciphertoken.ProjectScopeNone || credential.Session != reader {
		writeError(w, r, apicode.ServiceCallerRequired, "only the read-only broker service configured for this project reads its exclusion roster")
		return
	}
	if session := requestSession(r); session != "" && session != credential.Session {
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
