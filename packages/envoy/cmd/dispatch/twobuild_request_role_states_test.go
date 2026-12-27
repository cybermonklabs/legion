//go:build twobuild

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	roleHiddenProject = "HIDDEN"
	roleHiddenWord    = "undercroft"
	roleReader        = "reader@example.com"
)

type roleStates struct {
	builds        *twoBuilds
	shown, hidden *roleSide
	reads         []string
}

// newRoleStates has the build before fill a project that stays public and one that goes private, whose every text holds
// roleHiddenWord, then migrates and fills the keys.
func newRoleStates(t *testing.T, builds *twoBuilds) *roleStates {
	t.Helper()
	previous := builds.startPrevious(t, roleEnv(earlierRoleApplication))
	previous.createProject(t, roleProject, "Stays public")
	previous.createProject(t, roleHiddenProject, "Goes private")
	states := &roleStates{builds: builds}
	fill := func(project, name string) *roleSide {
		side := &roleSide{builds: builds, process: previous, ids: map[string]string{}, named: map[string]string{}}
		for _, request := range writesOfEachKind(t, name) {
			request.path = strings.ReplaceAll(request.path, "/"+roleProject+"/", "/"+project+"/")
			request.body = strings.ReplaceAll(request.body, `"`+roleProject+`"`, `"`+project+`"`)
			side.send(t, request)
		}
		return side
	}
	states.shown, states.hidden = fill(roleProject, "shown"), fill(roleHiddenProject, roleHiddenWord)
	if signedIn := previous.send(t, http.MethodGet, "/api/v1/projects", "", asUser(roleReader)); signedIn.status != http.StatusOK {
		t.Fatalf("sign %s in: %s", roleReader, signedIn)
	}
	awaitNothingOwed(t, builds.database)
	const issue = "/api/v1/issues/{issue}"
	for _, path := range []string{
		"/api/v1/issues", "/api/v2/issues", "/api/v1/issues?project=" + roleHiddenProject, issue, "/api/v2/issues/{issue}", issue + "/comments",
		issue + "/messages", issue + "/asks", issue + "/artifacts", issue + "/events", issue + "/handoffs/planning", "/api/v1/comments/{comment}",
		"/api/v1/messages/{message}", "/api/v1/asks/{ask}", "/api/v1/asks/open", "/api/v1/artifacts/{spec}/text", "/api/v1/artifacts/{document}",
		"/api/v1/artifacts/{document}/text", "/api/v1/projects/" + roleHiddenProject + "/artifacts", "/api/v1/events/log",
		"/api/v1/search?" + url.Values{"q": {"lighthouse"}}.Encode(),
		"/api/v1/references?" + url.Values{"to": {"dispatch://" + states.hidden.ids["child"]}}.Encode(),
	} {
		states.reads = append(states.reads, states.hidden.fill(path))
	}
	builds.migrateLane(t, builds.executable)
	finishKeyFill(t, builds)
	noteRoles(t, builds)
	return states
}

// ranAs answers the roles that requests took while act ran, those of a write that the database refused included. A request
// under dispatch_app can also hold a step as the owner; one that began as the owner never takes dispatch_app.
func (s *roleStates) ranAs(t *testing.T, act func()) []string {
	t.Helper()
	const counts = `select (select case when is_called then last_value else 0 end from twobuild_harness.ran_as_owner)::text
		union all select (select case when is_called then last_value else 0 end from twobuild_harness.ran_as_dispatch_app)::text`
	before := queryRows(t, s.builds, "count the statements of each role", counts)
	act()
	var roles []string
	for at, count := range queryRows(t, s.builds, "count the statements of each role", counts) {
		if count != before[at] {
			roles = append(roles, []string{"the owner", store.RequestRole}[at])
		}
	}
	return roles
}

func (s *roleStates) comments(t *testing.T, p *dispatchProcess) func() {
	return func() {
		p.send(t, http.MethodPost, "/api/v1/issues/"+s.shown.ids["issue"]+"/comments", `{"body":"Which role writes this?"}`, asUser(dispatchTestLogin))
	}
}

// showsHidden answers each read that shows login a text of the hidden project. A word that the request sent does not count.
func (s *roleStates) showsHidden(t *testing.T, login string) []string {
	t.Helper()
	var shows []string
	for _, path := range s.reads {
		if answer := s.builds.previous().send(t, http.MethodGet, path, "", asUser(login)); strings.Contains(string(answer.body), roleHiddenWord) {
			shows = append(shows, path)
		}
	}
	return shows
}

func (s *roleStates) change(t *testing.T, change func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, s.builds.database.Pool, func(tx pgx.Tx) error { return change(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
}

func (s *roleStates) nameRole(t *testing.T, definition string) {
	t.Helper()
	migrateSQL(t, s.builds.database, definition)
}

func roleFunction(t *testing.T) string {
	t.Helper()
	text, err := store.MigrationText(roleStepVersion)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func changedRoleFunction(t *testing.T, from, to string) string {
	t.Helper()
	text := roleFunction(t)
	if strings.Count(text, from) != 1 {
		t.Fatalf("migration %d holds %q %d times, want once", roleStepVersion, from, strings.Count(text, from))
	}
	return strings.Replace(text, from, to, 1)
}

// faults puts the database into each state that hides something, one after another from one that hides nothing, and answers
// what the build before then does that it must not.
func (s *roleStates) faults(t *testing.T) []string {
	t.Helper()
	name, p := s.builds.previousName(), s.builds.previous()
	broker, by := events.NewBroker(), model.Actor{Kind: "user", ID: dispatchTestLogin}
	var faults []string
	for _, step := range []string{"3", "null"} {
		if role := migrateRead[string](t, s.builds.database, `select coalesce(public.dispatch_role_for_build(`+step+`), 'null')`); role != store.RequestRole {
			faults = append(faults, fmt.Sprintf("a call with step %s answers %s, want %s", step, role, store.RequestRole))
		}
	}
	prepare := func(revision int, state string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ($1, $2, $3, $4, now())
				on conflict (project_key, revision) do update set state = excluded.state`, roleHiddenProject, revision, state, dispatchTestLogin)
			return err
		}
	}
	visibility := func(visibility string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			if _, _, err := access.SetOwner(ctx, tx, broker, roleHiddenProject, dispatchTestLogin, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, broker, roleHiddenProject, visibility, by)
			return err
		}
	}
	member := func(kind model.MemberKind) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := access.SetMemberKind(ctx, tx, roleReader, kind)
			return err
		}
	}
	for _, state := range []struct {
		what       string
		begin, end func(context.Context, pgx.Tx) error
		hides      bool
	}{
		{"a project is being prepared", prepare(1, "preparing"), prepare(1, "cancelled"), false},
		{"a project is private", visibility(model.ProjectPrivate), visibility(model.ProjectPublic), true},
		{"a person is limited", member(model.MemberRestricted), member(model.MemberFull), true},
	} {
		if roles := s.ranAs(t, s.comments(t, p)); !slices.Equal(roles, []string{"the owner"}) {
			t.Fatalf("before the state in which %s, the %s writes as %q, want the owner alone", state.what, name, roles)
		}
		if shows := s.showsHidden(t, roleReader); len(shows) != len(s.reads) {
			t.Fatalf("before the state in which %s, %d of the %d reads show the project's words, so the others could not tell a hidden row: %q", state.what, len(shows), len(s.reads), shows)
		}
		s.change(t, state.begin)
		if roles := s.ranAs(t, s.comments(t, p)); !slices.Contains(roles, store.RequestRole) {
			faults = append(faults, fmt.Sprintf("while %s, the %s writes as %q, want %s", state.what, name, roles, store.RequestRole))
		}
		if state.hides {
			for _, path := range s.showsHidden(t, roleReader) {
				faults = append(faults, fmt.Sprintf("while %s, the %s shows a hidden row at GET %s", state.what, name, path))
			}
		}
		s.change(t, state.end)
	}
	return faults
}

// TestTheEarlierBuildShowsNothingHiddenOnThisReleasesSchema: the build before does not know what this release hides, so
// the database gives it the owner's rights only while there is nothing to hide.
func TestTheEarlierBuildShowsNothingHiddenOnThisReleasesSchema(t *testing.T) {
	t.Parallel()
	builds := newRoleBuilds(t)
	dispatchSlots.reserve(t, 2)
	states := newRoleStates(t, builds)
	if faults := states.faults(t); len(faults) > 0 {
		t.Error(strings.Join(faults, "\n"))
	}

	for _, control := range []struct{ name, from, to, want string }{
		{"a step that the function does not know gets the owner's role", "if build_step is distinct from 1 then", "if build_step = 2 then", "a call with step 3 answers none"},
		{"only private projects count", " or exists (select from public.people where member_kind = 'restricted')", "", "while a person is limited, the " + builds.previousName() + " writes as"},
		{"private projects do not count", "public.dispatch_privacy_active() or ", "", "while a project is private, the " + builds.previousName() + " shows a hidden row"},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			states.nameRole(t, changedRoleFunction(t, control.from, control.to))
			faults := states.faults(t)
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.HasPrefix(fault, control.want) }) {
				t.Errorf("the states answer %q, want a line that begins with %q", faults, control.want)
			}
		})
	}

	states.nameRole(t, `create or replace function public.dispatch_role_for_build(build_step integer) returns text
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$ select null::text $$`)
	current := builds.startCurrent(t, roleEnv(currentRoleApplication))
	for _, process := range []*dispatchProcess{builds.previous(), current} {
		if roles := states.ranAs(t, states.comments(t, process)); !slices.Contains(roles, store.RequestRole) {
			t.Errorf("where the function answers null, the %s writes as %q, want %s", builds.buildName(process), roles, store.RequestRole)
		}
	}
}
