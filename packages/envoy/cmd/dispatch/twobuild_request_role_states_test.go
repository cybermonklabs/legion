//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	roleHiddenProject = "HIDDEN"
	roleHiddenWord    = "undercroft"
	roleReader        = "reader@example.com"
	roleHiddenSession = roleHiddenWord + "-session"
)

type roleStates struct {
	builds        *twoBuilds
	shown, hidden *rolloutSide
	reads         []string
}

// newRoleStates has the build before fill a project that stays public and one that goes private, whose every text holds
// roleHiddenWord, then migrates and fills the keys.
func newRoleStates(t *testing.T, builds *twoBuilds) *roleStates {
	t.Helper()
	previous := builds.startPrevious(t, rolloutEnv(earlierRolloutApplication))
	previous.createProject(t, rolloutProject, "Stays public")
	previous.createProject(t, roleHiddenProject, "Goes private")
	states := &roleStates{builds: builds}
	fill := func(project, name string) *rolloutSide {
		side := &rolloutSide{builds: builds, process: previous, ids: map[string]string{}, named: map[string]string{}}
		for _, request := range writesOfEachKind(t, name) {
			if request.path == "/api/v1/priorities" {
				continue // A priority belongs to no project, so everybody reads its name.
			}
			request.path = strings.ReplaceAll(request.path, "/"+rolloutProject+"/", "/"+project+"/")
			request.body = strings.ReplaceAll(request.body, `"`+rolloutProject+`"`, `"`+project+`"`)
			side.send(t, request)
		}
		return side
	}
	states.shown, states.hidden = fill(rolloutProject, "shown"), fill(roleHiddenProject, roleHiddenWord)
	states.hidden.send(t, rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/{issue}/comments", asSession: true, status: http.StatusCreated,
		body: `{"body":"Written by a session.","actor":{"kind":"session","id":"` + roleHiddenSession + `"}}`})
	// The build stores such a record for a search under a session's own credential, which this test can't issue.
	migrateSQL(t, builds.database, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only,
			page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, http_status, pipeline_version)
		values (gen_random_uuid(), now(), '/api/v2/search-results', 'session', '`+roleHiddenSession+`', 'a session', 'lighthouse', false, '{}', true,
			20, 0, 0, false, '', '{}', '{}', '[]', 1, 'ok', 200, '')`)
	if signedIn := previous.send(t, http.MethodGet, "/api/v1/projects", "", asUser(roleReader)); signedIn.status != http.StatusOK {
		t.Fatalf("sign %s in: %s", roleReader, signedIn)
	}
	awaitNothingOwed(t, builds.database)
	const issue = "/api/v1/issues/{issue}"
	for _, path := range []string{
		"/api/v1/issues", "/api/v2/issues", "/api/v1/issues?project=" + roleHiddenProject, issue, "/api/v2/issues/{issue}", issue + "/comments",
		issue + "/messages", issue + "/asks", issue + "/artifacts", issue + "/events", issue + "/handoffs/planning/latest", "/api/v1/comments/{comment}",
		"/api/v1/messages/{message}", "/api/v1/asks/{ask}", "/api/v1/artifacts/{spec}/text", "/api/v1/artifacts/{document}",
		"/api/v1/artifacts/{document}/text", "/api/v1/projects/" + roleHiddenProject + "/artifacts", "/api/v1/events/log",
		"/api/v1/search?" + url.Values{"q": {"lighthouse"}}.Encode(),
		"/api/v1/references?" + url.Values{"to": {"dispatch://" + states.hidden.ids["child"]}}.Encode(),
		"/api/v2/search-records?" + url.Values{"from": {time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, "to": {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}.Encode(),
	} {
		states.reads = append(states.reads, states.hidden.fill(path))
	}
	builds.migrateLane(t, builds.executable)
	finishKeyFill(t, builds)
	noteRoles(t, builds)
	return states
}

// ranAs answers the settings of the role that requests took while act ran, those of a write that the database refused
// included. A request that did not begin as the owner can also hold a step as the owner, which is none.
func (s *roleStates) ranAs(t *testing.T, act func()) []string {
	t.Helper()
	const counts = `select sequencename || ' ' || coalesce(last_value, 0) from pg_sequences
		where schemaname = 'twobuild_harness' and sequencename like 'ran\_as\_%' order by 1`
	before := queryRows(t, s.builds, "count the statements of each role", counts)
	act()
	var roles []string
	for _, count := range queryRows(t, s.builds, "count the statements of each role", counts) {
		if !slices.Contains(before, count) {
			role, _, _ := strings.Cut(strings.TrimPrefix(count, "ran_as_"), " ")
			roles = append(roles, role)
		}
	}
	return roles
}

func (s *roleStates) comments(t *testing.T, p *dispatchProcess) func() {
	return func() {
		p.send(t, http.MethodPost, "/api/v1/issues/"+s.shown.ids["issue"]+"/comments", `{"body":"Which role writes this?"}`, asUser(dispatchTestLogin))
	}
}

var roleEventType = regexp.MustCompile(`"type":"[a-z_]+\.[a-z_]+"`)

// showsHidden answers each read that shows login a text of the hidden project, with that text and, for an event, its type.
func (s *roleStates) showsHidden(t *testing.T, login string) []string {
	t.Helper()
	var shows []string
	for _, path := range s.reads {
		body := string(s.builds.previous().send(t, http.MethodGet, path, "", asUser(login)).body)
		if at := strings.Index(body, roleHiddenWord); at >= 0 {
			from := max(0, at-300)
			if types := roleEventType.FindAllStringIndex(body[:at], -1); len(types) > 0 {
				from = min(from, types[len(types)-1][0])
			}
			shows = append(shows, fmt.Sprintf("%s: …%s…", path, body[from:min(len(body), at+100)]))
		}
	}
	return shows
}

func (s *roleStates) nameRole(t *testing.T, definition string) {
	t.Helper()
	migrateSQL(t, s.builds.database, definition)
}

func roleFunction(t *testing.T) string {
	t.Helper()
	text, err := store.MigrationText(rolloutThisRelease.replaces)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func changedRoleFunction(t *testing.T, from, to string) string {
	t.Helper()
	text := roleFunction(t)
	if strings.Count(text, from) != 1 {
		t.Fatalf("migration %d holds %q %d times, want once", rolloutThisRelease.replaces, from, strings.Count(text, from))
	}
	return strings.Replace(text, from, to, 1)
}

type hidingState struct {
	what, begin, end string
	hides            bool
}

// hidingStates are the states in which the policies judge, or something is hidden. The test writes each by SQL, since the
// store's functions refuse to hide anything while the switch is off.
func hidingStates() []hidingState {
	const project, person = `where key = '` + roleHiddenProject + `'`, `where email = '` + roleReader + `'`
	return []hidingState{
		{"the policies are switched on", `update row_security_switch set turned_on_at = now()`, `update row_security_switch set turned_on_at = null`, false},
		{"a project is being prepared", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('` + roleHiddenProject + `', 1, 'preparing', '` + dispatchTestLogin + `', now()) on conflict (project_key, revision) do update set state = 'preparing'`,
			`update project_privacy_preparations set state = 'cancelled'`, false},
		{"a project is private", `update projects set visibility = 'private', owner = '` + dispatchTestLogin + `' ` + project, `update projects set visibility = 'public' ` + project, true},
		{"a person is limited", `update people set member_kind = 'restricted' ` + person, `update people set member_kind = 'full' ` + person, true},
	}
}

// faults puts the database into each state, one after another from one that hides nothing, and answers what the build
// before then does that it must not.
func (s *roleStates) faults(t *testing.T, states ...hidingState) []string {
	t.Helper()
	name, p := s.builds.previousName(), s.builds.previous()
	faults := rolloutThisRelease.stepFaults(t, s.builds.database, "while nothing is hidden", false)
	for _, state := range states {
		if roles := s.ranAs(t, s.comments(t, p)); !slices.Equal(roles, []string{"none"}) {
			t.Fatalf("before the state in which %s, the %s writes as %q, want none, the owner, alone", state.what, name, roles)
		}
		if shows := s.showsHidden(t, roleReader); len(shows) != len(s.reads) {
			t.Fatalf("before the state in which %s, %d of the %d reads show the project's words, so the others could not tell a hidden row: %q", state.what, len(shows), len(s.reads), shows)
		}
		migrateSQL(t, s.builds.database, state.begin)
		faults = append(faults, rolloutThisRelease.stepFaults(t, s.builds.database, "while "+state.what, true)...)
		if roles := s.ranAs(t, s.comments(t, p)); !slices.Contains(roles, store.RequestRole) {
			faults = append(faults, fmt.Sprintf("while %s, the %s writes as %q, want %s", state.what, name, roles, store.RequestRole))
		}
		if state.hides {
			for _, path := range s.showsHidden(t, roleReader) {
				faults = append(faults, fmt.Sprintf("while %s, the %s shows a hidden row at GET %s", state.what, name, path))
			}
		}
		migrateSQL(t, s.builds.database, state.end)
	}
	return faults
}

// TestTheEarlierBuildShowsNothingHiddenOnThisReleasesSchema: the build before does not know what this release hides, so
// the database gives it the owner's rights only while there is nothing to hide.
func TestTheEarlierBuildShowsNothingHiddenOnThisReleasesSchema(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 2)
	states := newRoleStates(t, builds)
	if faults := states.faults(t, hidingStates()...); len(faults) > 0 {
		t.Error(strings.Join(faults, "\n"))
	}

	for _, control := range []struct{ name, from, to, want string }{
		{"the earlier step does not ask for the switch", "(select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch)",
			"(build_step = 1 or (select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch))",
			"while the policies are switched on, the " + builds.previousName() + " writes as"},
		{"a step that the function does not know gets the owner's role", "when build_step in (1, 2) then 'none'", "when build_step <> 3 then 'none'", "while nothing is hidden, a call with step 4 answers none"},
		{"only private projects count", "and not exists (select from public.people where member_kind is distinct from 'full')", "", "while a person is limited, the " + builds.previousName() + " writes as"},
		{"private projects do not count", "and not exists (select from public.projects where visibility is distinct from 'public')", "", "while a project is private, the " + builds.previousName() + " shows a hidden row"},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			states.nameRole(t, changedRoleFunction(t, control.from, control.to))
			concerned := slices.DeleteFunc(hidingStates(), func(state hidingState) bool { return !strings.Contains(control.want, state.what) })
			faults := states.faults(t, concerned...)
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.HasPrefix(fault, control.want) }) {
				t.Errorf("the states answer %q, want a line that begins with %q", faults, control.want)
			}
		})
	}

	t.Run("control: the function that the earlier build asks for a session answers by this build's rule", func(t *testing.T) {
		states.nameRole(t, roleFunction(t))
		migrateSQL(t, builds.database, `create or replace function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
			language sql stable security definer set search_path = pg_catalog, public, pg_temp as 'select public.dispatch_session_visible($1, $2)'`)
		private := slices.DeleteFunc(hidingStates(), func(state hidingState) bool { return state.what != "a project is private" })
		want := "while a project is private, the " + builds.previousName() + " shows a hidden row at GET /api/v2/search-records"
		if faults := states.faults(t, private...); len(faults) != 1 || !strings.HasPrefix(faults[0], want) {
			t.Errorf("the states answer %q, want one line that begins with %q", faults, want)
		}
	})

	states.nameRole(t, `create or replace function public.dispatch_role_for_build(build_step integer) returns text
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$ select null::text $$`)
	current := builds.startCurrent(t, rolloutEnv(currentRolloutApplication))
	for _, process := range []*dispatchProcess{builds.previous(), current} {
		if roles := states.ranAs(t, states.comments(t, process)); !slices.Contains(roles, store.RequestRole) || slices.Contains(roles, store.OpenRole) {
			t.Errorf("where the function answers null, the %s writes as %q, want %s", builds.buildName(process), roles, store.RequestRole)
		}
	}
}
