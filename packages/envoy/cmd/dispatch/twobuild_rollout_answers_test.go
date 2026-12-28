//go:build twobuild

package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rolloutThisRelease is this release's step of dispatch_role_for_build. A policy can let dispatch_open into a closed table, so
// the table is one whose rights are taken from dispatch_app too: dispatch_open has no other rights.
var rolloutThisRelease = rolloutStep{
	own: 3, ownOpen: rolloutOpenRole, older: []int{1, rolloutStepBefore},
	replaces: 20261225163016, waits: 20261225163017, closes: 20261225204610,
	table: "backlink_pending", write: `insert into backlink_pending (kind, key) values ('everything', '')`,
}

const (
	rolloutStepBefore = 2 // the step by which the release before asks for its role
	rolloutOpenRole   = "dispatch_open"
	rolloutOwnerRole  = "the tables' owner"
	rolloutOutsider   = "bob@example.com"
	// rolloutHiddenWord stands in the texts of project ROLLHUSH and in no other.
	rolloutHiddenWord = "heliotrope"
)

// rolloutWorld is a state of the database, and the role that the requests of the release before work as in it.
type rolloutWorld struct{ name, role string }

var (
	rolloutBeforeTheStep = rolloutWorld{"as released, before this release's step", rolloutOpenRole}
	rolloutAsReleased    = rolloutWorld{"as released, with this release's step", rolloutOwnerRole}
)

// roleFault has the release before write, and answers a line where current_user is not the world's role in the transaction
// of that request. A comparison of answers in another role than the one it names would prove nothing.
func (w rolloutWorld) roleFault(t *testing.T, builds *twoBuilds) string {
	t.Helper()
	before := migrateRead[int64](t, builds.database, `select coalesce(max(seq), 0) from twobuild_harness.roles`)
	builds.previous().call(t, http.MethodPut, "/api/v1/me/issues/ROLL-1/state", `{"pinned":true}`, http.StatusOK)
	role := migrateRead[string](t, builds.database, `
		select coalesce(string_agg(distinct case when noted.role = owned.tableowner then $2 else noted.role end, ', '), 'no role')
		from twobuild_harness.roles noted
		join pg_tables owned on owned.schemaname = 'public' and owned.tablename = noted.relation
		where noted.seq > $1 and noted.relation = 'user_issue_state'`, before, rolloutOwnerRole)
	if role == w.role {
		return ""
	}
	return fmt.Sprintf("%s: a request of the %s works as %s, want %s", w.name, builds.previousName(), role, w.role)
}

func (w rolloutWorld) requireRole(t *testing.T, builds *twoBuilds) {
	t.Helper()
	if fault := w.roleFault(t, builds); fault != "" {
		t.Fatal(fault)
	}
}

// openRollout starts the release before on its own schema, with a row in each table that its requests read.
func openRollout(t *testing.T) (*twoBuilds, *rollout) {
	t.Helper()
	older := openPreviousBuild(t)
	t.Logf("the release before is %s", older.commit)
	builds := newRolloutBuilds(t, older, rolloutThisRelease)
	storeRollout(t, builds.database, rolloutRows)
	noteRoles(t, builds)
	return builds, startRollout(t, builds, rolloutThisRelease)
}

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

func testRolloutSteps(t *testing.T, part int) {
	t.Parallel()
	builds, rolling := openRollout(t)
	rights := rolloutRights(t, builds.database)
	builds.previous().call(t, http.MethodPost, "/api/v1/issues/ROLL-1/artifacts", rolloutVerification, http.StatusCreated)
	rolloutBeforeTheStep.requireRole(t, builds)
	activity := rolloutActivity(t, builds.database)
	rounds := &rolloutRounds{rolling: rolling, uses: rolloutUses(time.Now())}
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
	rolloutAsReleased.requireRole(t, builds)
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

// rolloutWithoutTheStep are the pending migrations up to last, but for this release's step and its wait.
func rolloutWithoutTheStep(t *testing.T, rolling *rollout, last int) []int {
	t.Helper()
	step := rolloutThisRelease
	return slices.DeleteFunc(rolloutVersions(rolling.pending(t)), func(version int) bool {
		return version > last || version == step.replaces || version == step.waits
	})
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
	builds, rolling := openRollout(t)
	previous, step := builds.previous(), rolloutThisRelease
	const asks = "/api/v1/issues/ROLL-1/asks"
	previous.call(t, http.MethodPost, asks, `{"question":"Is its count still read?"}`, http.StatusCreated)
	previous.call(t, http.MethodGet, asks, "", http.StatusOK)

	rolling.apply(t, rolloutWithoutTheStep(t, rolling, step.closes)...)
	logged := len(previous.Output.String())
	if refused := previous.send(t, http.MethodGet, asks, "", asUser(dispatchTestLogin)); refused.status != http.StatusInternalServerError {
		t.Errorf("without migration %d the release before answers GET %s: %s, want 500 for a refused table: the step protects nothing that this check sees", step.replaces, asks, refused)
	} else {
		t.Logf("without migration %d GET %s fails: %s", step.replaces, asks, awaitRefusedRelation(t, previous, logged, asks))
	}
	rolling.apply(t, step.replaces, step.waits)
	if answered := previous.send(t, http.MethodGet, asks, "", asUser(dispatchTestLogin)); answered.status != http.StatusOK {
		t.Errorf("with migration %d the release before answers GET %s: %s, want 200", step.replaces, asks, answered)
	}
}

// openRolloutBeforeTheWait applies each step before the first closing one but for the role's step and its wait. Some of
// them change a table that a comment's transaction has locked, and would hold the release up in place of the wait.
func openRolloutBeforeTheWait(t *testing.T) (*twoBuilds, *rollout) {
	t.Helper()
	builds, rolling := openRollout(t)
	rolling.apply(t, rolloutWithoutTheStep(t, rolling, rolloutThisRelease.closes-1)...)
	return builds, rolling
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersInAnOpenTransaction holds a transaction of the release before open while this
// release replaces the role. The first table may be closed only once that transaction has ended.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersInAnOpenTransaction(t *testing.T) {
	t.Parallel()
	builds, rolling := openRolloutBeforeTheWait(t)
	if faults := rolling.heldOpenFaults(t, true); len(faults) > 0 {
		t.Error(strings.Join(faults, "\n"))
	}
	if roles := queryRows(t, builds, "read the role of the held transaction", `select role from twobuild_harness.held_open`); !slices.Equal(roles, []string{rolloutOpenRole}) {
		t.Errorf("the transaction that was held open worked as %q, want %s: another role would show nothing of a closed table", roles, rolloutOpenRole)
	}
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersInAnOpenTransactionOnlyWithTheWait leaves the wait out.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersInAnOpenTransactionOnlyWithTheWait(t *testing.T) {
	t.Parallel()
	_, rolling := openRolloutBeforeTheWait(t)
	faults := strings.Join(rolling.heldOpenFaults(t, false), "\n")
	for _, want := range []string{rolloutThisRelease.table + " is closed while a transaction", `the request role lacks a privilege" table=` + rolloutThisRelease.table} {
		if !strings.Contains(faults, want) {
			t.Errorf("without migration %d the open transaction meets %q, want %q among its faults: the wait protects nothing that this check sees", rolloutThisRelease.waits, faults, want)
		}
	}
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHoldsARestriction: a transaction that the release before began while nothing
// was hidden works as the tables' owner until it ends, also after the policies are switched on. So nobody may be limited
// before that, and a transaction that only reads counts as well.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHoldsARestriction(t *testing.T) {
	t.Parallel()
	builds, _, _ := openHiddenRollout(t)
	ctx, database := testwait.Context(t), builds.database
	migrateSQL(t, database, `insert into people (email) values ($1) on conflict (email) do nothing`, rolloutOutsider)

	reading, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reading.Rollback(ctx) }()
	if _, err := reading.Exec(ctx, `select set_config('dispatch.viewer_person', $1, true), set_config('dispatch.viewer_open', 'true', true)`, rolloutOutsider); err != nil {
		t.Fatal(err)
	}
	var role string
	if err := reading.QueryRow(ctx, `select set_config('role', public.dispatch_role_for_build($1), true)`, rolloutStepBefore).Scan(&role); err != nil || role != "none" {
		t.Fatalf("a transaction of the release before begins as %q (%v), want none, as while nothing is hidden", role, err)
	}
	storetest.TurnRowSecurityOn(t, database)

	limit := func() error {
		within, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return pgx.BeginFunc(within, database.Pool, func(tx pgx.Tx) error {
			_, err := access.SetMemberKind(within, tx, rolloutOutsider, model.MemberRestricted)
			return err
		})
	}
	if err := limit(); err == nil {
		t.Errorf("%s is limited while a transaction of the release before is open that began before the policies were on", rolloutOutsider)
	} else {
		t.Logf("beside the open transaction: %v", err)
	}

	migrateSQL(t, database, `update people set member_kind = 'restricted' where email = $1`, rolloutOutsider)
	var shown int
	if err := reading.QueryRow(ctx, `select count(*) from issues where key = 'ROLLHUSH-1'`).Scan(&shown); err != nil || shown != 1 {
		t.Errorf("limited without the wait, %s reads %d rows of the hidden issue in the open transaction (%v), want 1: the wait protects nothing that this check sees", rolloutOutsider, shown, err)
	}
	migrateSQL(t, database, `update people set member_kind = 'full' where email = $1`, rolloutOutsider)

	if err := reading.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the restriction to go through once the transaction has ended", func() (string, bool) {
		err := limit()
		return fmt.Sprint(err), err == nil
	})
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersAndRefusals holds a refusal that main makes while everything is public. The
// release before works as the owner there, so its own code has to make it.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersAndRefusals(t *testing.T) {
	t.Parallel()
	builds, rolling := openRollout(t)
	rolling.apply(t, rolloutVersions(rolling.pending(t))...)
	rolloutAsReleased.requireRole(t, builds)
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
			`insert into people (email, member_kind) values ('` + rolloutOutsider + `', 'restricted') on conflict (email) do update set member_kind = 'restricted'`,
			`insert into project_access (project_key, principal_kind, principal, added_by) values ('ROLL', 'person', '` + rolloutOutsider + `', '{"kind":"user","id":"alice"}')`,
		},
		unset: []string{`update people set member_kind = 'full' where email = '` + rolloutOutsider + `'`, `delete from project_access where principal = '` + rolloutOutsider + `'`},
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

// rolloutHiddenIssue is all that a build older than most tables of this check can be asked for.
var rolloutHiddenIssue = []rolloutRow{
	{"api/projects", `insert into projects (key, name, default_assignee, default_repo) values ('ROLLHUSH', 'Blossom heliotrope', 'alice', 'acme/hush')`},
	{"api/issue_create", `insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ('ROLLHUSH-1', 'ROLLHUSH', 1, 'Blossom heliotrope', 'todo', '{"kind":"user","id":"alice"}', 'a3', 'acme/hush')`},
}

var rolloutHiddenRows = []rolloutRow{
	{"specresults/reads", `insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, reason_code, reason, results, read_at)
		values ('acme/rollout', 22, 1, 'ROLL', '.github/workflows/checks.yml', 'push', repeat('c', 40), 'refused', 'REPOSITORY_NOT_THE_PROJECTS',
			'acme/rollout, the repository GitHub names run 22 by, is the default repository of the projects ROLL, ROLLHUSH: heliotrope', 0, now())`},
	{"delivery/pull_request_heads", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
		values ('acme/rollout', 7, repeat('5', 40), 'heliotrope', 'main', 'open', 'ROLLHUSH-1', 'link', 'Blossom heliotrope', 'https://github.com/acme/rollout/pull/7', now(), now())`},
	{"delivery/store", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, merge_commit_sha, issue_key)
		values ('acme/rollout', 8, 'Blossom heliotrope', 'https://github.com/acme/rollout/pull/8', 'octocat', now() - interval '20 minutes', repeat('4', 40), 'ROLLHUSH-1')`},
	{"mergebot/mergebotstore/staging", `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, tree, commits, verdict, ended_at)
		values ('acme/rollout', '00000000-0000-4000-8000-0000000000c7', '00000000-0000-4000-8000-0000000000b1', repeat('c', 40), '[{"number":7,"head":"heliotrope","issue_key":"ROLLHUSH-1"}]', repeat('3', 40), repeat('2', 40), '[]', 'passed', now())`},
	{"delivery/window_events", `insert into merge_window_events (repo, number, head, kind, source, event_at, verdict) values ('acme/rollout', 7, 'heliotrope', 'review', 'github', now(), 'held')`},
	{"mergewindow/ci_gate", `insert into merge_window_label_writes (repo, number, head, action, outcome) values ('acme/rollout', 7, 'heliotrope', 'add', 'written')`},
}

// openHiddenRollout is the release before on this release's schema with rows of project ROLLHUSH, and the paths that a
// reader asks. The rows come after the steps, so that they have their keys: nothing can turn private before every row has.
func openHiddenRollout(t *testing.T) (*twoBuilds, *rollout, []string) {
	t.Helper()
	builds, rolling := openRollout(t)
	rolling.apply(t, rolloutVersions(rolling.pending(t))...)
	storeRollout(t, builds.database, rolloutHiddenIssue)
	storeRollout(t, builds.database, rolloutHiddenRows)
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
	return builds, rolling, paths
}

// requireRolloutHides sets each state by SQL, since the routes refuse it in this release. In each the release before has to
// work as dispatch_app and to show the outsider no hidden row.
func requireRolloutHides(t *testing.T, builds *twoBuilds, paths []string, how string) {
	t.Helper()
	for _, state := range rolloutStates {
		state.in(t, builds.database, func() {
			when := how + ", " + state.name
			rolloutWorld{when, store.RequestRole}.requireRole(t, builds)
			for _, fault := range rolloutThisRelease.stepFaults(t, builds.database, when, true) {
				t.Error(fault)
			}
			if told := rolloutTold(t, builds.previous(), rolloutOutsider, paths); state.hides && len(told) > 0 {
				t.Errorf("%s: the release before shows the outsider the hidden word at %v", when, told)
			}
			if told := rolloutTold(t, builds.previous(), dispatchTestLogin, []string{"/api/v1/issues/ROLLHUSH-1"}); len(told) != 1 {
				t.Errorf("%s: the member no longer reads the issue of project ROLLHUSH", when)
			}
		})
	}
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHidesRows leaves the policies switched off, so that each state alone has to
// end the owner's role.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHidesRows(t *testing.T) {
	t.Parallel()
	builds, _, paths := openHiddenRollout(t)
	rolloutAsReleased.requireRole(t, builds)
	for _, fault := range rolloutThisRelease.stepFaults(t, builds.database, rolloutAsReleased.name, false) {
		t.Error(fault)
	}
	if told := rolloutTold(t, builds.previous(), rolloutOutsider, paths); len(told) < 6 {
		t.Fatalf("while everything is public the outsider reads the word of project ROLLHUSH at %v alone, so its absence below would prove little", told)
	}
	requireRolloutHides(t, builds, paths, "with the policies off")

	limited := rolloutStates[slices.IndexFunc(rolloutStates, func(state rolloutState) bool { return state.name == "somebody limited" })]
	limited.in(t, builds.database, func() {
		if fault := rolloutAsReleased.roleFault(t, builds); fault == "" {
			t.Errorf("a limited member stands in the world %q, and the proof of its role does not say so", rolloutAsReleased.name)
		}
	})
	migrateSQL(t, builds.database, `create or replace function public.dispatch_role_for_build(build_step integer) returns text
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$ select 'none'::text $$`)
	requireRolloutLeaks(t, builds, paths, "with the owner's role")
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHidesRowsUnderThePolicies switches the policies on, as they have to be
// before anything may become private.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersAndHidesRowsUnderThePolicies(t *testing.T) {
	t.Parallel()
	builds, _, paths := openHiddenRollout(t)
	storetest.TurnRowSecurityOn(t, builds.database)
	const on = "with the policies on"
	rolloutWorld{on, store.RequestRole}.requireRole(t, builds)
	for _, fault := range rolloutThisRelease.stepFaults(t, builds.database, on, true) {
		t.Error(fault)
	}
	requireRolloutHides(t, builds, paths, on)
}

// TestAServerOfTheReleaseBeforeKeepsItsAnswersOnlyIfItAsksForItsRole runs a release that asks the database for no role. It is
// too old for the requests of the other tests, and it starts on the finished schema: its pending migrations are hundreds.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersOnlyIfItAsksForItsRole(t *testing.T) {
	t.Parallel()
	builds := newRankFirstBuilds(t)
	builds.startPrevious(t, nil)
	storeRollout(t, builds.database, rolloutRows[:1])
	storeRollout(t, builds.database, rolloutHiddenIssue)
	requireRolloutLeaks(t, builds, []string{"/api/v1/projects", "/api/v1/issues/ROLLHUSH-1"}, "a release that asks for no role")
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

// refusedRelation finds the relation in the text of an error and in the line that a server logs for a refused request.
var refusedRelation = regexp.MustCompile(`permission denied for (?:table|view|sequence|function) \w+|the request role lacks a privilege" table=\S+`)

// awaitRefusedRelation reads what the database refused from the log of p, whose lines can come after the answer.
func awaitRefusedRelation(t *testing.T, p *dispatchProcess, logged int, path string) string {
	t.Helper()
	return testwait.Until(t, "the log to name the relation that the database refused to GET "+path, func() (string, bool) {
		cause := refusedRelation.FindString(p.Output.String()[logged:])
		return cause, cause != ""
	})
}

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
		if answer.status >= http.StatusInternalServerError {
			t.Logf("GET %s as %s: %d, %s", path, login, answer.status, awaitRefusedRelation(t, p, logged, path))
		}
	}
	return told
}
