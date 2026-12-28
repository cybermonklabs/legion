//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// rolloutThisRelease is this release's step of dispatch_role_for_build, and the first table that its migrations close.
var rolloutThisRelease = rolloutStep{
	own: 3, ownOpen: "dispatch_app", older: []int{2},
	replaces: 20261225163015, waits: 20261225163016, closes: 20261225204640,
	table: "backlink_count_epochs", write: `insert into backlink_count_epochs (epoch) values (1)`,
}

const (
	rolloutOutsider = "bob"
	// rolloutHiddenWord stands in the texts of project ROLLHUSH and in no other.
	rolloutHiddenWord = "heliotrope"
)

// The steps are split over rolloutParts tests because each step sends every request, and a test case in CI has 60 seconds, of
// which the start of a part takes about 25. All names begin alike, so that -run with the first of them runs the whole check.
const rolloutParts = 8

func TestAServerOfTheReleaseBeforeKeepsItsAnswers(t *testing.T)      { testRolloutSteps(t, 1) }
func TestAServerOfTheReleaseBeforeKeepsItsAnswersPart2(t *testing.T) { testRolloutSteps(t, 2) }
func TestAServerOfTheReleaseBeforeKeepsItsAnswersPart3(t *testing.T) { testRolloutSteps(t, 3) }
func TestAServerOfTheReleaseBeforeKeepsItsAnswersPart4(t *testing.T) { testRolloutSteps(t, 4) }
func TestAServerOfTheReleaseBeforeKeepsItsAnswersPart5(t *testing.T) { testRolloutSteps(t, 5) }
func TestAServerOfTheReleaseBeforeKeepsItsAnswersPart6(t *testing.T) { testRolloutSteps(t, 6) }
func TestAServerOfTheReleaseBeforeKeepsItsAnswersPart7(t *testing.T) { testRolloutSteps(t, 7) }
func TestAServerOfTheReleaseBeforeKeepsItsAnswersPart8(t *testing.T) {
	testRolloutSteps(t, rolloutParts)
}

func rolloutOlderBuild(t *testing.T) previousBuild {
	t.Helper()
	older := openPreviousBuild(t)
	if _, commit := twoBuildCurrentSource(t); older.commit == commit {
		t.Skipf("%s holds this source's own build, which sends this release's own step", previousBuildVariable)
	}
	t.Logf("the release before is %s", older.commit)
	return older
}

func testRolloutSteps(t *testing.T, part int) {
	t.Parallel()
	builds := newRolloutBuilds(t, rolloutOlderBuild(t), rolloutThisRelease)
	seedRollout(t, builds.database)
	rights := rolloutRights(t, builds.database)
	rolling := startRollout(t, builds, rolloutThisRelease)
	builds.previous().call(t, http.MethodPost, "/api/v1/issues/ROLL-1/artifacts", rolloutVerification, http.StatusCreated)
	activity := rolloutActivity(t, builds.database)
	rounds := &rolloutRounds{uses: rolloutUses(time.Now())}
	rounds.send(t, builds.previous(), "before the first step")
	requireRolloutTimeline(t, builds)
	requireRolloutReaches(t, builds.database, activity, rolloutReached(rounds.uses))

	pending := rolling.pending(t)
	from, to := (part-1)*len(pending)/rolloutParts, part*len(pending)/rolloutParts
	rolling.apply(t, rolloutVersions(pending[:from])...)
	began := time.Now()
	for _, step := range pending[from:to] {
		rolling.requireRounds(t, []pgmigrate.Migration{step})
		rounds.send(t, builds.previous(), fmt.Sprintf("after %d_%s", step.Version, step.Name))
	}
	t.Logf("%d steps, each with its round, took %v", to-from, time.Since(began))
	requireRolloutTimeline(t, builds)
	if to != len(pending) {
		return
	}
	missing, stale := rolloutUnnamed(rolloutDiffering(rights, rolloutRights(t, builds.database)), rolloutNamed(rounds.uses))
	if len(missing) > 0 {
		t.Errorf("this release changes what dispatch_app may do with %v, and no request and no reason names them", missing)
	}
	if len(stale) > 0 {
		t.Errorf("this release changes nothing for dispatch_app on %v, which a request or a reason names", stale)
	}
}

// rolloutReached are the tables that a round and the timeline have to reach.
func rolloutReached(uses []rolloutUse) []string {
	reached := slices.Clone(rolloutLiveTables)
	for _, use := range uses {
		reached = append(reached, strings.Fields(use.tables)...)
	}
	slices.Sort(reached)
	return slices.Compact(reached)
}

func rolloutVersions(migrations []pgmigrate.Migration) []int {
	versions := make([]int, len(migrations))
	for index, migration := range migrations {
		versions[index] = migration.Version
	}
	return versions
}

func requireRolloutTimeline(t *testing.T, builds *twoBuilds) {
	t.Helper()
	deployed := migrateRead[time.Time](t, builds.database, `select deployed_at from deploys where repo = $1 order by id limit 1`, rolloutRepo)
	storageCutoverRequireTimeline(t, builds, builds.previous(), 1, deployed)
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersOnlyWithItsStep leaves this release's step out until the first table is
// closed. The request in between has to fail, and the late step has to repair it.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersOnlyWithItsStep(t *testing.T) {
	t.Parallel()
	builds := newRolloutBuilds(t, rolloutOlderBuild(t), rolloutThisRelease)
	seedRollout(t, builds.database)
	rolling := startRollout(t, builds, rolloutThisRelease)
	previous := builds.previous()
	const asks = "/api/v1/issues/ROLL-1/asks"
	previous.call(t, http.MethodPost, asks, `{"question":"Is its count still read?"}`, http.StatusCreated)
	previous.call(t, http.MethodGet, asks, "", http.StatusOK)

	var early []int
	for _, version := range rolloutVersions(rolling.pending(t)) {
		if version <= rolloutThisRelease.closes && version != rolloutThisRelease.replaces && version != rolloutThisRelease.waits {
			early = append(early, version)
		}
	}
	rolling.apply(t, early...)
	logged := len(previous.Output.String())
	refused := previous.send(t, http.MethodGet, asks, "", asUser(dispatchTestLogin))
	if cause := refusedRelation.FindString(previous.Output.String()[logged:]); refused.status != http.StatusInternalServerError || cause == "" {
		t.Errorf("without migration %d the release before answers GET %s: %s, want 500 for a refused table: the step protects nothing that this check sees", rolloutThisRelease.replaces, asks, refused)
	}
	rolling.apply(t, rolloutThisRelease.replaces, rolloutThisRelease.waits)
	if answered := previous.send(t, http.MethodGet, asks, "", asUser(dispatchTestLogin)); answered.status != http.StatusOK {
		t.Errorf("with migration %d the release before answers GET %s: %s, want 200", rolloutThisRelease.replaces, asks, answered)
	}
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersAndRefusals holds a refusal that main makes while everything is public. The
// release before works as the owner there, so its own code has to make it.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersAndRefusals(t *testing.T) {
	t.Parallel()
	builds := newRolloutBuilds(t, rolloutOlderBuild(t), rolloutThisRelease)
	seedRollout(t, builds.database)
	rolling := startRollout(t, builds, rolloutThisRelease)
	rolling.apply(t, rolloutVersions(rolling.pending(t))...)
	previous := builds.previous()
	var searched struct {
		SearchID string `json:"search_id"`
	}
	getJSON(t, previous, "/api/v1/search?q=shipped", &searched)
	awaitStoredID(t, builds, "the record of the search", `select id::text from search_records where id = $1::uuid and cardinality(result_ids) > 0`, searched.SearchID)
	hit := migrateRead[string](t, builds.database, `select jsonb_build_object('kind', result_kinds[1], 'id', result_ids[1], 'rank', page_offset + 1)::text
		from search_records where id = $1::uuid`, searched.SearchID)
	open := func(login string) httpAnswer {
		return previous.send(t, http.MethodPost, "/api/v2/search-records/"+searched.SearchID+"/opened-hits", hit, asUser(login))
	}
	if own := open(dispatchTestLogin); own.status != http.StatusCreated {
		t.Errorf("the release before answers a hit on the caller's own search %s, want 201", own)
	}
	if other := open(rolloutOutsider); other.code() != "SEARCH_RECORD_NOT_YOURS" {
		t.Errorf("the release before answers a hit on another person's search %s, want SEARCH_RECORD_NOT_YOURS", other)
	}

	// The code of the release before compares the stored caller, so this leaves the record to its policy alone.
	migrateSQL(t, builds.database, `update search_records set caller_id = $2 where id = $1::uuid`, searched.SearchID, rolloutOutsider)
	if other := open(rolloutOutsider); other.status != http.StatusCreated {
		t.Errorf("with that check met the release before answers %s, want 201: the refusal above does not prove the check", other)
	}
}

type rolloutState struct {
	name       string
	set, unset []string
	hides      bool
}

var rolloutStates = []rolloutState{
	{
		name:  "being prepared",
		set:   []string{`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('ROLLHUSH', 1, 'preparing', 'alice', now())`},
		unset: []string{`delete from project_privacy_preparations where project_key = 'ROLLHUSH'`},
	},
	{
		name:  "something private",
		set:   []string{`update projects set visibility = 'private', owner = 'alice' where key = 'ROLLHUSH'`},
		unset: []string{`update projects set visibility = 'public' where key = 'ROLLHUSH'`},
		hides: true,
	},
	{
		name: "somebody limited",
		set: []string{
			`insert into people (email, member_kind) values ('bob', 'restricted') on conflict (email) do update set member_kind = 'restricted'`,
			`insert into project_access (project_key, principal_kind, principal, added_by) values ('ROLL', 'person', 'bob', '{"kind":"user","id":"alice"}')`,
		},
		unset: []string{`update people set member_kind = 'full' where email = 'bob'`, `delete from project_access where principal = 'bob'`},
		hides: true,
	},
}

func (s rolloutState) in(t *testing.T, database *store.Store, run func()) {
	t.Helper()
	for _, statement := range s.set {
		migrateSQL(t, database, statement)
	}
	run()
	for _, statement := range s.unset {
		migrateSQL(t, database, statement)
	}
}

var rolloutHiddenRows = []rolloutRow{
	{"api/projects", `insert into projects (key, name, default_assignee, default_repo) values ('ROLLHUSH', 'Blossom heliotrope', 'alice', 'acme/hush')`},
	{"api/issue_create", `insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ('ROLLHUSH-1', 'ROLLHUSH', 1, 'Blossom heliotrope', 'todo', '{"kind":"user","id":"alice"}', 'a3', 'acme/hush')`},
	{"delivery/pull_request_heads", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
		values ('acme/rollout', 7, repeat('5', 40), 'heliotrope', 'main', 'open', 'ROLLHUSH-1', 'link', 'Blossom heliotrope', 'https://github.com/acme/rollout/pull/7', now(), now())`},
	{"delivery/store", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, merge_commit_sha, issue_key)
		values ('acme/rollout', 8, 'Blossom heliotrope', 'https://github.com/acme/rollout/pull/8', 'octocat', now() - interval '20 minutes', repeat('4', 40), 'ROLLHUSH-1')`},
	{"mergebot/mergebotstore/staging", `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, tree, commits, verdict, ended_at)
		values ('acme/rollout', '00000000-0000-4000-8000-0000000000c7', '00000000-0000-4000-8000-0000000000b1', repeat('c', 40), '[{"number":7,"head":"heliotrope","issue_key":"ROLLHUSH-1"}]', repeat('3', 40), repeat('2', 40), '[]', 'passed', now())`},
	{"delivery/window_events", `insert into merge_window_events (repo, number, head, kind, source, event_at, verdict) values ('acme/rollout', 7, 'heliotrope', 'review', 'github', now(), 'held')`},
	{"mergewindow/ci_gate", `insert into merge_window_label_writes (repo, number, head, action, outcome) values ('acme/rollout', 7, 'heliotrope', 'add', 'written')`},
}

// rolloutHiddenWorld is a server of older on this release's schema with rows of project ROLLHUSH, and the paths that a
// reader asks. The rows come after the steps, so that they have their keys: nothing can turn private before every row has.
func rolloutHiddenWorld(t *testing.T, older previousBuild) (*twoBuilds, []string) {
	t.Helper()
	builds := newRolloutBuilds(t, older, rolloutThisRelease)
	seedRollout(t, builds.database)
	rolling := startRollout(t, builds, rolloutThisRelease)
	rolling.apply(t, rolloutVersions(rolling.pending(t))...)
	for _, row := range rolloutHiddenRows {
		migrateSQL(t, builds.database, row.statement)
	}
	builds.previous().call(t, http.MethodPost, "/api/v1/issues/ROLLHUSH-1/comments", `{"body":"Blossom heliotrope follows dispatch://ROLL-1."}`, http.StatusCreated)
	// A server of this release settles these marks, and none runs here.
	migrateSQL(t, builds.database, `select settle_pull_request_item_claim_marks(repo, number) from (select distinct repo, number from pull_request_item_claim_marks) marked`)
	paths := []string{
		"/api/v1/projects", "/api/v1/issues/ROLLHUSH-1", "/api/v1/issues/ROLLHUSH-1/events", "/api/v1/issues?project=ROLLHUSH",
		"/api/v1/search?q=blossom", "/api/v1/events/log?after=0",
	}
	for _, use := range rolloutUses(time.Now()) {
		if use.method == http.MethodGet {
			paths = append(paths, strings.ReplaceAll(use.path, "{issue}", "ROLL-1"))
		}
	}
	return builds, paths
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHidesRows sets each state by SQL, since the routes refuse it in this
// release.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHidesRows(t *testing.T) {
	t.Parallel()
	builds, paths := rolloutHiddenWorld(t, rolloutOlderBuild(t))
	previous := builds.previous()
	if told := rolloutTold(t, previous, rolloutOutsider, paths); len(told) < 6 {
		t.Fatalf("while everything is public the outsider reads the word of project ROLLHUSH at %v alone, so its absence below would prove little", told)
	}
	for _, state := range rolloutStates {
		state.in(t, builds.database, func() {
			if role := migrateRead[string](t, builds.database, `select dispatch_role_for_build(2)`); role != store.RequestRole {
				t.Errorf("%s: the release before is told to work as %q, want %q", state.name, role, store.RequestRole)
			}
			if told := rolloutTold(t, previous, rolloutOutsider, paths); state.hides && len(told) > 0 {
				t.Errorf("%s: the release before shows the outsider the hidden word at %v", state.name, told)
			}
			if told := rolloutTold(t, previous, dispatchTestLogin, []string{"/api/v1/issues/ROLLHUSH-1"}); len(told) != 1 {
				t.Errorf("%s: the member no longer reads the issue of project ROLLHUSH", state.name)
			}
		})
	}

	migrateSQL(t, builds.database, `create or replace function public.dispatch_role_for_build(build_step integer) returns text
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$ select 'none'::text $$`)
	requireRolloutLeaks(t, builds, paths, "with the owner's role")
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersOnlyIfItAsksForItsRole runs a release that asks the database for no role.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersOnlyIfItAsksForItsRole(t *testing.T) {
	t.Parallel()
	builds, paths := rolloutHiddenWorld(t, openFirstRolloutBuild(t))
	requireRolloutLeaks(t, builds, paths, "a release that asks for no role")
}

// requireRolloutLeaks is the control of the hidden rows: work as the tables' owner has to show them.
func requireRolloutLeaks(t *testing.T, builds *twoBuilds, paths []string, how string) {
	t.Helper()
	for _, state := range rolloutStates {
		if !state.hides {
			continue
		}
		state.in(t, builds.database, func() {
			if told := rolloutTold(t, builds.previous(), rolloutOutsider, paths); len(told) == 0 {
				t.Errorf("%s, %s: no answer holds the hidden word, so the check of hidden rows proves nothing about the role", state.name, how)
			}
		})
	}
}

var refusedRelation = regexp.MustCompile(`permission denied for (?:table|view|sequence|function) \w+`)

// rolloutTold gives the paths whose answer to login holds the hidden word. An answer that the database refused is no
// fault in the three states, and the log names what it refused.
func rolloutTold(t *testing.T, p *dispatchProcess, login string, paths []string) []string {
	t.Helper()
	var told []string
	for _, path := range paths {
		logged := len(p.Output.String())
		answer := p.send(t, http.MethodGet, path, "", asUser(login))
		if strings.Contains(string(answer.body), rolloutHiddenWord) {
			told = append(told, path)
		}
		if answer.status < http.StatusInternalServerError {
			continue
		}
		cause := refusedRelation.FindString(p.Output.String()[logged:])
		if cause == "" {
			t.Errorf("GET %s as %s: %s, and the log names no refused relation", path, login, answer)
			continue
		}
		t.Logf("GET %s as %s: %d, %s", path, login, answer.status, cause)
	}
	return told
}
