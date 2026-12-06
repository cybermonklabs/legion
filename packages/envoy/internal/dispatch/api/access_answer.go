package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type personAccessAnswerParams struct {
	Person string `query:"person" required:"true"`
}

type projectAccessAnswerParams struct {
	Person string `query:"person"`
}

// accessAnswerQuery admits only configured service accounts before using the query or database.
// A broker token can name a service but also proves a session. It is not a service-account token.
func (s *server) accessAnswerQuery(w http.ResponseWriter, r *http.Request, person string, personRequired bool) (*store.Pool, string, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return nil, "", false
	}
	cred := actor.Credential
	if actor.Service == nil || actor.Kind != "" || actor.Owner != nil || cred == nil ||
		cred.Session != "" || cred.TokenID != "" || !slices.Contains(s.deps.AccessAccounts, *actor.Service) {
		writeError(w, r, apicode.AccessAccountRequired,
			"this route requires a verified service account listed in DISPATCH_ACCESS_ACCOUNTS")
		return nil, "", false
	}
	person = strings.TrimSpace(person)
	if personRequired && person == "" {
		writeError(w, r, apicode.InvalidQuery, "person is required")
		return nil, "", false
	}
	if s.deps.System == nil || s.deps.System.Pool == nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return nil, "", false
	}
	return s.deps.System.Pool, person, true
}

// getProjectAccessAnswer reads a project's visibility to the named person, or to no person.
func (s *server) getProjectAccessAnswer(w http.ResponseWriter, r *http.Request) {
	s.getProjectAccessAnswerFrom(w, r, r.URL.Query().Get("person"))
}

func (s *server) getProjectAccessAnswerV2(w http.ResponseWriter, r *http.Request) {
	s.getProjectAccessAnswerFrom(w, r, v2Query[projectAccessAnswerParams](r).Person)
}

func (s *server) getProjectAccessAnswerFrom(w http.ResponseWriter, r *http.Request, requested string) {
	pool, person, ok := s.accessAnswerQuery(w, r, requested, false)
	if !ok {
		return
	}
	answer, err := access.Answer(r.Context(), pool, r.PathValue("key"), person)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// getPersonAccessAnswer reads the person's member kind and the database time of that read.
func (s *server) getPersonAccessAnswer(w http.ResponseWriter, r *http.Request) {
	pool, person, ok := s.accessAnswerQuery(w, r, v2Query[personAccessAnswerParams](r).Person, true)
	if !ok {
		return
	}
	answer, err := access.PersonAnswer(r.Context(), pool, person)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Dispatch does not hold any person's credentials.
	held := false
	answer.Held = &held
	WriteJSON(w, http.StatusOK, answer)
}

// getProjectRepositoriesAnswer uses exactly the access-answer admission check.
// A confirmer's declaration alone grants no right to read this answer.
func (s *server) getProjectRepositoriesAnswer(w http.ResponseWriter, r *http.Request) {
	pool, _, ok := s.accessAnswerQuery(w, r, "", false)
	if !ok {
		return
	}
	answer, err := s.projectRepositories(r.Context(), pool, r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// admittedRepositoriesPool adds the two v1 watch permissions without changing accessAnswerQuery,
// R7 or the v2 successor's access-account-only policy. Authorization precedes the metadata read.
func (s *server) admittedRepositoriesPool(w http.ResponseWriter, r *http.Request) (*store.Pool, string, bool) {
	key := r.PathValue("key")
	r = s.withResolvedCaller(r)
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return nil, "", false
	}
	_, reader := privacyAuthorization(r)
	subject, projected := projectedServiceSubject(actor)
	watch := projected && subject != "" && subject == s.deps.ClosingConfirmers["session-watch"]
	if requestAPIVersion(r) == apiV1 && r.Method == http.MethodGet && (reader || watch) {
		pool, pinned, err := s.projectMetadataPool(r, key)
		if err != nil {
			s.writePrivacyError(w, r, err)
			return nil, "", false
		}
		return pool, pinned, true
	}
	pool, _, ok := s.accessAnswerQuery(w, r, "", false)
	return pool, key, ok
}

func (s *server) getAdmittedRepositories(w http.ResponseWriter, r *http.Request) {
	pool, key, ok := s.admittedRepositoriesPool(w, r)
	if !ok {
		return
	}
	answer, err := s.admittedRepositories(r.Context(), pool, key)
	if err != nil {
		s.writePrivacyError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, answer)
}

type projectHeldIssuesAnswer struct {
	Project    string   `json:"project"`
	HeldIssues []string `json:"held_issues"`
}

// One snapshot includes existence, every project's current state and each own
// issue's ancestry across project boundaries. A repeated row records a cycle
// before stopping, so a short loop cannot look like a complete chain.
// Closed asked projects and all-public snapshots need only the depth-zero rows.
var projectHeldIssuesSQL = `/* held-issues */
	with recursive asked as (
		select p.key, ` + access.ClosedToDeveloperBoxesSQL("p") + ` as closed
		from projects p where p.key = $1
	), closed_projects as (
		select p.key from projects p where ` + access.ClosedToDeveloperBoxesSQL("p") + `
	), chain as (
		select i.key as own_key, i.key, i.parent_key, i.project_key,
			0 as depth, array[i.key] as path, false as cycle
		from issues i join asked on asked.key = i.project_key
		union all
		select c.own_key, i.key, i.parent_key, i.project_key,
			c.depth + 1, c.path || i.key, i.key = any(c.path)
		from chain c join issues i on i.key = c.parent_key
		where c.depth < ` + parentDepthCapSQL + ` and not c.cycle
			and (select not asked.closed and exists (
				select 1 from closed_projects p where p.key <> asked.key
			) from asked)
	), held as (
		select c.own_key as key
		from chain c cross join asked
		group by c.own_key, asked.key, asked.closed
		having asked.closed
			or bool_or(c.project_key <> asked.key and c.project_key in (select key from closed_projects))
			or (bool_or(c.cycle or (c.depth = ` + parentDepthCapSQL + ` and c.parent_key is not null))
				and exists (select 1 from closed_projects p where p.key <> asked.key))
	)
	select asked.key, held.key from asked left join held on true
	order by held.key collate "C"`

func (s *server) getProjectHeldIssuesAnswer(w http.ResponseWriter, r *http.Request) {
	pool, _, ok := s.accessAnswerQuery(w, r, "", false)
	if !ok {
		return
	}
	rows, err := pool.Query(r.Context(), projectHeldIssuesSQL, r.PathValue("key"))
	if err != nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return
	}
	defer rows.Close()
	answer := projectHeldIssuesAnswer{HeldIssues: []string{}}
	found := false
	for rows.Next() {
		var key *string
		if err := rows.Scan(&answer.Project, &key); err != nil {
			writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
			return
		}
		found = true
		if key != nil {
			answer.HeldIssues = append(answer.HeldIssues, *key)
		}
	}
	if rows.Err() != nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return
	}
	if !found {
		writeError(w, r, apicode.ProjectNotFound, "project not found")
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
