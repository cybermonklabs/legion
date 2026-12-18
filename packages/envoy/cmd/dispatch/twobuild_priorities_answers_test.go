//go:build twobuild

// The priorities read half of the two-build suite: this build's GET /api/v1/priorities and GET
// /api/v2/priorities answer what the pull request's merge base answers, on one fixture with its
// times held fixed, before and after each kind of write that changes a member issue, which the
// check c-same-answers reads. twobuild_harness_test.go holds the harness every half starts its
// builds with.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// prioritiesFixtureVariable names the fixture TestTwoBuildsAnswerThePrioritiesReadAlike runs on,
// one of prioritiesFixtures. Unset, the test skips: CI's two-build targets set none.
const prioritiesFixtureVariable = "DISPATCH_TWOBUILD_PRIORITIES_FIXTURE"

// prioritiesCopyVariable names the disposable scratch copy of a copy of production's database the
// existing fixture makes both databases from, as
// TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite in the api package makes a
// database of its own from it.
const prioritiesCopyVariable = "DISPATCH_PRIORITIES_FIXTURE_URL"

// prioritiesFixtures are the fixtures the test runs on: small, which both builds' routes write
// alike; corpus, the corpus of production's counts; and existing, two copies of a copy of
// production's database.
var prioritiesFixtures = []string{"small", "corpus", "existing"}

// priorityFills are the boot fills of priority_members, each with one progress row whose done says
// whether it has finished: of the membership, of the fields, of the order and of the chains it
// stores. This tree's schema holds all four; a merge base before the chains' fill holds the other
// three (awaitTheFills).
var priorityFills = []*store.CursorFill{
	&store.PriorityMembersFill, &store.PriorityMembersFieldsFill, &store.PriorityMembersOrderFill, &store.PriorityMembersChainFill,
}

// TestTwoBuildsAnswerThePrioritiesReadAlike is c-same-answers: a server built at the base and one
// built at the head read the priorities on the same fixture with its times held fixed, as a reader
// of every project (the shared agent bearer), and answer alike. One database under both builds
// could not show the check's negative control, since the base build reads the rows this build's
// triggers write (twobuild_priority_members_test.go); so each build serves a database of its own,
// both made from one fixture, each with a pair of its own (newTwoBuildsOn). The previous build, the
// merge base DISPATCH_PREVIOUS_BUILD names (packages/envoy/scripts/build-dispatch-build.sh --commit
// <merge base>), migrates the first database alone and serves it (soloDatabase); this build serves
// the second, which the previous build migrated first and this build forward, as a rollout does
// (migrateForTheRead). The second is not the lane's database (laneDatabase), which holds rows the
// previous build writes through its API between the two boots (seedThroughTheEarlierBuild) and
// the first would lack, so neither holds a project, an issue or a priority the fixture did not
// write. Each build serves once the boot fills of priority_members its schema holds record
// themselves done.
//
// The fixture is the one DISPATCH_TWOBUILD_PRIORITIES_FIXTURE names: small, the api package's small
// fixture written through both builds' routes alike (writeTheSmallFixture); corpus, the projects
// and their first issues written through both builds' routes and the api package's
// testdata/priorities-read-corpus.sql run into each database after them (writeTheCorpusFixture);
// or existing, two databases made by create database … template from the disposable scratch copy
// DISPATCH_PRIORITIES_FIXTURE_URL names, which nothing here writes (priorityAnswerDatabases). The
// corpus and the copy move each close within 12 hours of the seven-day edge to 12 hours past it
// (holdClosesFromTheWeekEdge), and the small fixture writes none there, so no close leaves the last
// seven days between the two builds' reads of one case. Unset, the test skips: CI's two-build
// targets run every twobuild test beside the newest release or beside this tree's own build, and
// this check compares with the merge base, so a build Job runs it.
//
// After the fixture and after each write kind of the api package's
// TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite, each on the targets
// prioritytest.PickWriteTargets names and made on both servers (the move to another project, the
// event appended as a process of the release before 20261125143901 appends one
// (prioritytest.AppendLeavingThePairBehind) and the priority's return to live in SQL on both
// databases, since no route makes any of them), the test holds the times (holdTheTimes): both
// databases hold the same events by (issue_key, seq, type), the same issues by key and the same
// priorities by id, or it fails naming the first row that differs; then the base's times of each
// are written onto this build's database. It then reads GET
// /api/v1/priorities, ?summary=true, GET /api/v2/priorities?limit=200&include=fault_issues and
// ?limit=0 from both servers, holds each pair equal byte for byte and each answer's counts to the
// counts prioritytest computes from its own database's base tables (prioritytest.ExpectedWork), and
// prints `c-same-answers: case=<write> fixture=<fixture> equal=<true|false>`. It fails naming the
// first case that differs.
//
// Negative control: this build made from a scratch copy of the head whose migrations also drop the
// trigger issues_priority_members_fields (20261206010101) fails at the first case after a status,
// close or claim of a member issue, which is the fixture where the fixture makes one and `status`
// otherwise: this build's rows of priority_members keep the status they had, so its answer differs
// from the base's and its counts from its database's base tables.
func TestTwoBuildsAnswerThePrioritiesReadAlike(t *testing.T) {
	fixture := os.Getenv(prioritiesFixtureVariable)
	if fixture == "" {
		t.Skipf("%s names no fixture (one of %s): it is set for the check c-same-answers, which a build Job runs with %s naming a build of the pull request's merge base; CI's two-build targets, whose previous build is the newest release or this tree's own, set none",
			prioritiesFixtureVariable, strings.Join(prioritiesFixtures, ", "), previousBuildVariable)
	}
	if !slices.Contains(prioritiesFixtures, fixture) {
		t.Fatalf("%s=%q names no fixture: name one of %s", prioritiesFixtureVariable, fixture, strings.Join(prioritiesFixtures, ", "))
	}
	t.Parallel()
	build := openBuild(t, previousBuildVariable, "--commit <the pull request's merge base>")
	baseDatabase, headDatabase := priorityAnswerDatabases(t, fixture, build)
	base, head := newTwoBuildsOn(t, build, baseDatabase), newTwoBuildsOn(t, build, headDatabase)
	dispatchSlots.reserve(t, 2)
	sides := answerSides{
		{name: base.previousName(), process: base.startPrevious(t, nil), database: baseDatabase},
		{name: head.currentName(), process: head.startCurrent(t, nil), database: headDatabase},
	}
	awaitTheFills(t, sides[baseSide], false)
	awaitTheFills(t, sides[headSide], true)

	switch fixture {
	case "small":
		writeTheSmallFixture(t, sides)
	case "corpus":
		writeTheCorpusFixture(t, sides)
	}
	if fixture != "small" {
		holdClosesFromTheWeekEdge(t, sides)
	}
	answers := &sameAnswers{sides: sides, fixture: fixture}
	answers.compare(t, "fixture")

	raw := prioritytest.ReadRawRows(t, sides[baseSide].database.Pool)
	target := prioritytest.PickWriteTargets(t, sides[baseSide].database.Pool, raw, prioritytest.ExpectedMembers(raw))
	if fixture == "small" && target.ChainDepth != 32 {
		t.Fatalf("the small fixture's longest chain has %d links, want 32", target.ChainDepth)
	}
	t.Logf("the writes' targets on the %s fixture: %+v", fixture, target)
	var askIDs [2]string
	var newOrigin string
	for _, row := range []struct {
		name  string
		write func()
	}{
		{"parent-set", func() { sides.send(t, moveUnder(target.Unplaced, target.Member)) }},
		{"parent-moved", func() { sides.send(t, moveUnder(target.Moving, target.NewParent)) }},
		{"parent-cleared", func() { sides.send(t, moveUnder(target.Unplaced, "")) }},
		{"status", func() { sides.send(t, moveStatus(target.Member, "icebox")) }},
		{"close", func() { sides.send(t, moveStatus(target.Member, "done")) }},
		{"reopen", func() { sides.send(t, moveStatus(target.Member, "in_progress")) }},
		{"advance", func() { sides.send(t, stateAdvances(target.Subtree, target.Priority)) }},
		{"retract", func() { sides.send(t, stateAdvances(target.Subtree)) }},
		{"advance-on-create", func() {
			newOrigin = sides.create(t, newIssue(target.Project, "New own relation", "", target.Priority))
		}},
		{"create-under-member", func() { sides.create(t, newIssue(target.Project, "New inherited relation", newOrigin)) }},
		{"move-to-another-project", func() {
			if moved := sides.exec(t, "move "+target.ProjectMove+" to "+target.OtherProject,
				`update issues set project_key = $1 where key = $2`, target.OtherProject, target.ProjectMove); moved != 1 {
				t.Fatalf("the move of %s to %s changed %d rows of issues in each database, want 1", target.ProjectMove, target.OtherProject, moved)
			}
		}},
		{"claim", func() {
			sides.send(t, sourceWrite{what: "claim " + target.Member, method: http.MethodPost, path: "/api/v1/issues/" + target.Member + "/claim",
				body: map[string]any{}, status: http.StatusOK})
		}},
		{"release", func() {
			sides.send(t, sourceWrite{what: "release " + target.Member, method: http.MethodDelete, path: "/api/v1/issues/" + target.Member + "/claim",
				body: map[string]any{}, status: http.StatusOK})
		}},
		{"ask-open", func() {
			opened := sides.send(t, sourceWrite{what: "ask on " + target.Member, method: http.MethodPost, path: "/api/v1/issues/" + target.Member + "/asks",
				body: map[string]string{"question": "Which revision should we ship?"}, status: http.StatusCreated})
			for i, body := range opened {
				askIDs[i] = askIDOf(t, body)
			}
		}},
		{"ask-answer", func() {
			// Each build answers the ask it opened: an ask's id is its database's own. The answer
			// names the wording it answers, null for the ask's unedited one, which the answer route
			// requires (ASK_REVISION_REQUIRED).
			for i, side := range sides {
				side.write(t, sourceWrite{what: "answer the ask " + askIDs[i], method: http.MethodPost, path: "/api/v1/asks/" + askIDs[i] + "/answer",
					body: map[string]any{"text": "Ship the latest revision.", "expected_edited_at": nil}, status: http.StatusOK})
			}
		}},
		{"event", func() {
			sides.send(t, sourceWrite{what: "comment on " + target.Member, method: http.MethodPost, path: "/api/v1/issues/" + target.Member + "/comments",
				body: map[string]string{"body": "The revision is ready."}, status: http.StatusCreated})
		}},
		{"event-pair-behind", func() {
			for _, side := range sides {
				behind := prioritytest.AppendLeavingThePairBehind(t, side.database.Pool, target.Member, "the "+side.name+"'s database")
				t.Logf("%d rows of priority_members of %s in the %s's database hold their newest-event pair behind their last_seq", behind, target.Member, side.name)
			}
		}},
		{"priority-gone", func() {
			sides.send(t, sourceWrite{what: "delete the priority " + target.Priority, method: http.MethodDelete, path: "/api/v1/priorities/" + target.Priority,
				body: map[string]any{}, status: http.StatusNoContent})
		}},
		{"priority-live", func() { sides.restorePriority(t, target.Priority) }},
		{"parked-origin", func() { sides.send(t, moveStatus(newOrigin, "backlog")) }},
		{"chain-at-cap", func() { sides.send(t, stateAdvances(target.ChainRoot, target.ChainAdvances...)) }},
	} {
		row.write()
		answers.compare(t, row.name)
	}
	if answers.first != "" {
		t.Fatalf("c-same-answers: the %s's and the %s's answers first differ after %s on the %s fixture",
			sides[baseSide].name, sides[headSide].name, answers.first, fixture)
	}
}

// ───── the two databases ────────────────────────────────────────────────────

// priorityAnswerDatabases are the base's database and this build's, made from one fixture. For the
// small and the corpus fixtures each is a clone of a template the builds migrated once in the test
// binary: the base's by the previous build alone (soloDatabase), this build's by the previous build
// and then this one (migrateForTheRead). For the existing fixture each is a copy of the scratch
// copy DISPATCH_PRIORITIES_FIXTURE_URL names, migrated the same way (copiedDatabase). A failure
// names the variable and never its URL, which carries a credential.
func priorityAnswerDatabases(t *testing.T, fixture string, build previousBuild) (base, head *store.Store) {
	t.Helper()
	previous, migrationOrder := build.executable(), unstampedTwoBuildExecutable(t, "migration-order")
	if fixture != "existing" {
		return soloDatabase(t, "solo previous "+build.dir, previous),
			storetest.OpenFrom(t, "the priorities read after "+build.dir, func(url string) error {
				return migrateForTheRead(t, url, previous, migrationOrder)
			})
	}
	copyURL := os.Getenv(prioritiesCopyVariable)
	if copyURL == "" {
		t.Fatalf("the existing fixture makes both databases from the disposable scratch copy %s names, and it names none", prioritiesCopyVariable)
	}
	server, err := url.Parse(copyURL)
	if err != nil {
		t.Fatalf("%s does not parse as a URL", prioritiesCopyVariable)
	}
	template := strings.TrimPrefix(server.Path, "/")
	if template == "" {
		t.Fatalf("%s names no database", prioritiesCopyVariable)
	}
	// Postgres copies a database only while nothing is connected to it, so the copies are made
	// over a connection to the server's own postgres database.
	admin := testdb.DatabaseURL(*server, "postgres")
	return copiedDatabase(t, admin, template, previous), copiedDatabase(t, admin, template, previous, migrationOrder)
}

// migrateForTheRead boots each of binaries in turn on the database url names (migrateInOrder),
// with no row of its own written between them, and clears the arrival mark of an earlier build as
// laneDatabase clears it.
func migrateForTheRead(t *testing.T, url string, binaries ...twoBuildExecutable) error {
	t.Helper()
	migrateInOrder(t, url, binaries...)
	ctx := context.Background()
	config, err := store.ConnConfig(url)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, "delete from owner_lock_legacy_mark")
	return err
}

// copiedDatabase is a database of the test's own on the server admin names, a file copy of
// template (testdb.DatabaseOn) that each of binaries boots on in turn (migrateForTheRead).
func copiedDatabase(t *testing.T, admin, template string, binaries ...twoBuildExecutable) *store.Store {
	t.Helper()
	databaseURL := testdb.DatabaseOn(t, admin, template, "twobuild_priorities")
	if err := migrateForTheRead(t, databaseURL, binaries...); err != nil {
		t.Fatalf("clear the arrival mark of an earlier build on a copy of the scratch copy %s names: %v", prioritiesCopyVariable, err)
	}
	database, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open a copy of the scratch copy %s names: %v", prioritiesCopyVariable, err)
	}
	t.Cleanup(database.Pool.Close)
	return database
}

// awaitTheFills waits for the boot fills of priority_members whose progress table that side's
// schema holds (priorityFills) to record themselves done, so each build's first read of the
// priorities reads the stored membership as a filled deployment's does. every is whether the schema
// must hold all of them, as this tree's does; a merge base's may hold fewer.
func awaitTheFills(t *testing.T, side answerSide, every bool) {
	t.Helper()
	ctx := context.Background()
	tables := make([]string, 0, len(priorityFills))
	byTable := make(map[string]*store.CursorFill, len(priorityFills))
	for _, fill := range priorityFills {
		tables = append(tables, fill.Table())
		byTable[fill.Table()] = fill
	}
	var held []string
	if err := side.database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(name order by name), '{}')
		from unnest($1::text[]) as name
		where to_regclass('public.' || name) is not null`, tables).Scan(&held); err != nil {
		t.Fatalf("read which records of the fills of priority_members the %s's database holds: %v", side.name, err)
	}
	want := "at least one of"
	if every {
		want = "all of"
	}
	if len(held) == 0 || every && len(held) != len(tables) {
		t.Fatalf("the %s's database holds the records %q of the fills of priority_members, want %s %q", side.name, held, want, tables)
	}
	testwait.Until(t, "the "+side.name+"'s boot fills of priority_members to record themselves done", func() (string, bool) {
		var pending []string
		for _, table := range held {
			done, err := byTable[table].Done(ctx, side.database)
			if err != nil {
				t.Fatalf("read the record %s on the %s's database: %v", table, side.name, err)
			}
			if !done {
				pending = append(pending, table)
			}
		}
		return "not done: " + strings.Join(pending, ", "), len(pending) == 0
	})
}

// ───── the fixtures ─────────────────────────────────────────────────────────

// writeTheSmallFixture writes the api package's small fixture (seedSmallPriorityWriteFixture)
// through both builds' routes alike: five live priorities and a gone one with members, issues in
// every status, a claim and an ask on a member, issues in flight under no priority and a chain of
// 32 links. Its one close the routes cannot date is moved nine days back in SQL on both databases
// at one moment, two days past the seven-day edge.
func writeTheSmallFixture(t *testing.T, sides answerSides) {
	t.Helper()
	core, sideProject := uniqueProjectKey(t, "CORE"), uniqueProjectKey(t, "SIDE")
	for _, key := range []string{core, sideProject} {
		sides.send(t, sourceWrite{what: "make the project " + key, method: http.MethodPost, path: "/api/v1/projects",
			body: map[string]string{"key": key, "name": key}, status: http.StatusCreated})
	}
	ids := []string{"compiler", "delivery", "editor", "runner", "storage", "retired"}
	for _, id := range ids {
		sides.send(t, sourceWrite{what: "make the priority " + id, method: http.MethodPost, path: "/api/v1/priorities",
			body: map[string]string{"id": id, "title": id, "description": "# Why\n\nWork for " + id + "."}, status: http.StatusCreated})
	}
	// issue makes one issue on both builds and moves it to status where status is not empty: a
	// create carries no status, so the status is a write of its own, which also records the
	// issue.updated event the parked fault reads.
	issue := func(project, title, status, parent string, advances ...string) string {
		t.Helper()
		key := sides.create(t, newIssue(project, title, parent, advances...))
		if status != "" {
			sides.send(t, moveStatus(key, status))
		}
		return key
	}
	root := issue(core, "Compiler root", "in_progress", "", ids[0])
	child := issue(core, "Compiler child", "todo", root, ids[0])
	issue(core, "Compiler next step", "in_progress", child)
	issue(core, "Compiler finished recently", "done", root)
	for _, item := range []struct{ project, title, status, id string }{
		{sideProject, "Delivery root", "testing", "delivery"},
		{sideProject, "Editor root", "retro", "editor"},
		{core, "Runner root", "icebox", "runner"},
		{core, "Storage root", "backlog", "storage"},
		{core, "Retired root", "in_progress", "retired"},
	} {
		issue(item.project, item.title, item.status, "", item.id)
	}
	issue(core, "Compiler in review", "needs_review", root)
	old := issue(core, "Compiler finished long ago", "done", root)
	aged := time.Now().Add(-9 * 24 * time.Hour).UTC()
	if dated := sides.exec(t, "date "+old+" nine days back", `
		update issues
		set created_at = $2::timestamptz, updated_at = $2::timestamptz,
		    closed_at = case when closed_at is null then null else $2::timestamptz end,
		    last_event_at = case when last_event_at is null then null else $2::timestamptz end
		where key = $1`, old, aged); dated != 1 {
		t.Fatalf("dating %s changed %d rows of issues in each database, want 1", old, dated)
	}
	sides.exec(t, "date "+old+"'s events nine days back", `update events set created_at = $2 where issue_key = $1`, old, aged)
	sides.send(t, sourceWrite{what: "claim " + child, method: http.MethodPost, path: "/api/v1/issues/" + child + "/claim",
		body: map[string]any{}, status: http.StatusOK})
	sides.send(t, sourceWrite{what: "ask on " + child, method: http.MethodPost, path: "/api/v1/issues/" + child + "/asks",
		body: map[string]string{"question": "Which compiler?"}, status: http.StatusCreated})
	sides.send(t, sourceWrite{what: "delete the priority retired", method: http.MethodDelete, path: "/api/v1/priorities/retired",
		body: map[string]any{}, status: http.StatusNoContent})
	issue(core, "Unplaced in-flight leaf", "in_progress", "")
	independent := issue(core, "Unplaced subtree root", "triage", "")
	issue(core, "Unplaced subtree child", "todo", independent)
	parent := issue(core, "Depth boundary root", "todo", "")
	for depth := 1; depth <= 32; depth++ {
		parent = issue(core, fmt.Sprintf("Depth boundary issue %d", depth), "", parent)
	}
}

// writeTheCorpusFixture writes the corpus of production's counts into both databases: the 23
// projects that hold issues and the 2 that hold none, and the first issue of each of the 23,
// through both builds' routes alike, then the api package's testdata/priorities-read-corpus.sql
// with its setting of those projects, largest first, on one connection of each database, since the
// file keeps its working tables as temporary ones of one session. The file writes through the
// triggers each database's migrations hold, so each build's priority_members follows it.
func writeTheCorpusFixture(t *testing.T, sides answerSides) {
	t.Helper()
	corpus, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "priorities-read-corpus.sql"))
	if err != nil {
		t.Fatalf("read the corpus of production's counts: %v", err)
	}
	holding := make([]string, 0, 23)
	for i := range 23 {
		holding = append(holding, fmt.Sprintf("PRD%c", 'A'+i))
	}
	for _, key := range append(slices.Clone(holding), "PRDX", "PRDY") {
		sides.send(t, sourceWrite{what: "make the project " + key, method: http.MethodPost, path: "/api/v1/projects",
			body: map[string]string{"key": key, "name": key + " project"}, status: http.StatusCreated})
	}
	for _, key := range holding {
		if first := sides.create(t, newIssue(key, "The first issue of "+key, "")); first != key+"-1" {
			t.Fatalf("the first issue of %s is %s, want %s-1, the issue the corpus numbers the rest after", key, first, key)
		}
	}
	ctx := context.Background()
	for _, side := range sides {
		began := time.Now()
		connection, err := side.database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("take the connection the corpus is written on in the %s's database: %v", side.name, err)
		}
		if _, err := connection.Exec(ctx, `select set_config('priorities_read_corpus.projects', $1, false)`, strings.Join(holding, ",")); err != nil {
			connection.Release()
			t.Fatalf("name the corpus's projects in the %s's database: %v", side.name, err)
		}
		if _, err := connection.Exec(ctx, string(corpus)); err != nil {
			connection.Release()
			t.Fatalf("write the corpus into the %s's database: %v", side.name, err)
		}
		connection.Release()
		t.Logf("wrote the corpus of production's counts into the %s's database in %s", side.name, time.Since(began).Round(time.Second))
	}
}

// holdClosesFromTheWeekEdge moves each close within 12 hours of the seven-day edge to 12 hours past
// it, on both databases (prioritytest.HoldClosesFromTheWeekEdge), so no close of the corpus or the
// copy leaves the last seven days between the two builds' reads of one case; a run takes less than
// those 12 hours. Dispatch has no clock setting both builds read.
func holdClosesFromTheWeekEdge(t *testing.T, sides answerSides) {
	t.Helper()
	for _, side := range sides {
		moved := prioritytest.HoldClosesFromTheWeekEdge(t, side.database.Pool, "the "+side.name+"'s database")
		t.Logf("moved %d closes of the %s's database to 12 hours past the seven-day edge", moved, side.name)
	}
}

// ───── the two sides ────────────────────────────────────────────────────────

// answerSide is one build serving a database of its own: what a failure calls it, its process and
// its database.
type answerSide struct {
	name     string
	process  *dispatchProcess
	database *store.Store
}

// answerSides are the previous build's side (baseSide) and this build's (headSide).
type answerSides [2]answerSide

const (
	baseSide = 0
	headSide = 1
)

// write sends w to side's process as the test's login and answers its body, failing the test
// naming the build where the process answers w otherwise than with its status.
func (s answerSide) write(t *testing.T, w sourceWrite) []byte {
	t.Helper()
	answer, err := w.send(s.process)
	if err != nil {
		t.Fatalf("through the %s: %v", s.name, err)
	}
	return answer
}

// send makes w on both builds, the previous build's first, and answers each build's body.
func (s answerSides) send(t *testing.T, w sourceWrite) [2][]byte {
	t.Helper()
	var answers [2][]byte
	for i, side := range s {
		answers[i] = side.write(t, w)
	}
	return answers
}

// create makes the issue w creates on both builds and answers its key, which both builds must
// number alike: a key that differs leaves the two databases holding two fixtures.
func (s answerSides) create(t *testing.T, w sourceWrite) string {
	t.Helper()
	answers := s.send(t, w)
	base, head := issueKeyOf(t, answers[baseSide]), issueKeyOf(t, answers[headSide])
	if base != head {
		t.Fatalf("%s: the %s made %s and the %s %s, so the two databases no longer hold one fixture", w.what, s[baseSide].name, base, s[headSide].name, head)
	}
	return base
}

// exec runs one statement in SQL on both databases and answers how many rows it changed in each,
// failing the test where the two counts differ.
func (s answerSides) exec(t *testing.T, what, sql string, args ...any) int64 {
	t.Helper()
	var changed [2]int64
	for i, side := range s {
		tag, err := side.database.Pool.Exec(context.Background(), sql, args...)
		if err != nil {
			t.Fatalf("%s in the %s's database: %v", what, side.name, err)
		}
		changed[i] = tag.RowsAffected()
	}
	if changed[baseSide] != changed[headSide] {
		t.Fatalf("%s changed %d rows in the %s's database and %d in the %s's", what, changed[baseSide], s[baseSide].name, changed[headSide], s[headSide].name)
	}
	return changed[baseSide]
}

// restorePriority makes the priority id live again on both databases at one moment, as the api
// package's priority-live write does: no route restores a priority that has gone, so each database
// takes it from prioritystore.SetState in a transaction of its own.
func (s answerSides) restorePriority(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	at := time.Now()
	for _, side := range s {
		tx, err := side.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the restore of %s in the %s's database: %v", id, side.name, err)
		}
		if err := prioritystore.SetState(ctx, tx, id, prioritystore.StateLive, model.Actor{Kind: "user", ID: dispatchTestLogin}, at); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("restore the priority %s in the %s's database: %v", id, side.name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the restore of %s in the %s's database: %v", id, side.name, err)
		}
	}
}

// eventMarks are how many events each database holds and the greatest id among them: a write
// appends to both, and the marks of one database move only where something appended to it.
func (s answerSides) eventMarks(t *testing.T) [2]string {
	t.Helper()
	var marks [2]string
	for i, side := range s {
		if err := side.database.Pool.QueryRow(context.Background(),
			`select count(*)::text || ' events to id ' || coalesce(max(id), 0)::text from public.events`).Scan(&marks[i]); err != nil {
			t.Fatalf("read the events of the %s's database: %v", side.name, err)
		}
	}
	return marks
}

// askIDOf is the id of the ask an ask's create answered.
func askIDOf(t *testing.T, created []byte) string {
	t.Helper()
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &ask); err != nil || ask.ID == "" {
		t.Fatalf("read the id of an opened ask: %v: %s", err, created)
	}
	return ask.ID
}

// ───── one case ─────────────────────────────────────────────────────────────

// sameAnswers is the run of c-same-answers over one fixture: the two sides, the fixture's name and
// the first case whose answers differed.
type sameAnswers struct {
	sides   answerSides
	fixture string
	first   string
}

// priorityAnswerReading is one read of the four forms from each build (bodies, by side and then in
// prioritytest.RouteForms' order) and the counts prioritytest computes from each database's base
// tables (work).
type priorityAnswerReading struct {
	bodies [2][][]byte
	work   [2]prioritytest.Work
}

// String is the reading as a failed wait prints it: how long each answer is, not its bytes.
func (r priorityAnswerReading) String() string {
	var lengths [2][]int
	for i, bodies := range r.bodies {
		for _, body := range bodies {
			lengths[i] = append(lengths[i], len(body))
		}
	}
	return fmt.Sprintf("answers of %v bytes from the previous build and %v from this build", lengths[baseSide], lengths[headSide])
}

// compare is one case, after: it holds the times (holdTheTimes), then reads both builds and both
// databases' base tables (read), and takes that reading where no event was appended to either
// database while it was read, since a process's work in the background can append one between
// two reads; otherwise it holds the times and reads again. It then holds each pair of answers
// equal byte for byte and each answer's counts to its database's, reports each difference, prints
// the case's c-same-answers line, and keeps the case as the first that differed where it is.
func (c *sameAnswers) compare(t *testing.T, after string) {
	t.Helper()
	reading := testwait.Until(t, "both builds' reads of the priorities after "+after+", with no event appended to either database while they read",
		func() (priorityAnswerReading, bool) {
			holdTheTimes(t, c.sides, after)
			marks := c.sides.eventMarks(t)
			read := c.read(t)
			return read, c.sides.eventMarks(t) == marks
		})
	alike := true
	for f, form := range prioritytest.RouteForms {
		base, head := reading.bodies[baseSide][f], reading.bodies[headSide][f]
		if !bytes.Equal(base, head) {
			t.Errorf("after %s, GET %s answers %d bytes from the %s and %d from the %s: %s",
				after, form.Target, len(base), c.sides[baseSide].name, len(head), c.sides[headSide].name, firstByteDifference(base, head))
			alike = false
		}
		for i, side := range c.sides {
			if err := prioritytest.CheckReadCounts(reading.bodies[i][f], form.V2, form.Summary, reading.work[i]); err != nil {
				t.Errorf("after %s, GET %s from the %s answers counts its database's base tables do not give: %v", after, form.Target, side.name, err)
				alike = false
			}
		}
	}
	t.Logf("c-same-answers: case=%s fixture=%s equal=%t", after, c.fixture, alike)
	if !alike && c.first == "" {
		c.first = after
	}
}

// read reads the four forms from each build as the shared agent bearer, which reads every project,
// and each database's base tables, of which prioritytest counts what the read answers.
func (c *sameAnswers) read(t *testing.T) priorityAnswerReading {
	t.Helper()
	var reading priorityAnswerReading
	now := time.Now()
	for i, side := range c.sides {
		for _, form := range prioritytest.RouteForms {
			answer := side.process.send(t, http.MethodGet, form.Target, "", agentBearer())
			if answer.status != http.StatusOK {
				t.Fatalf("GET %s from the %s: %s", form.Target, side.name, answer)
			}
			reading.bodies[i] = append(reading.bodies[i], answer.body)
		}
		raw := prioritytest.ReadRawRows(t, side.database.Pool)
		reading.work[i] = prioritytest.ExpectedWork(raw, prioritytest.ExpectedMembers(raw), now)
	}
	return reading
}

// firstByteDifference is where two answers part: the offset of the first byte they differ at, and
// each answer from 40 bytes before it to 80 after, so a failure shows the field that differs.
func firstByteDifference(a, b []byte) string {
	at := 0
	for at < len(a) && at < len(b) && a[at] == b[at] {
		at++
	}
	from := max(0, at-40)
	return fmt.Sprintf("they part at byte %d: %q against %q", at, a[from:min(len(a), at+80)], b[from:min(len(b), at+80)])
}

// ───── the times held ───────────────────────────────────────────────────────

// heldRows are what both databases must hold alike before their times are held: each query
// answers one text per row, in one order on both, so the first row that differs names what the two
// builds wrote apart.
var heldRows = []struct{ what, query string }{
	{"events by (issue_key, seq, type)", `
		select issue_key || ' ' || seq || ' ' || type from public.events
		where issue_key is not null order by issue_key collate "C", seq`},
	{"issues by key", `
		select key || ' project=' || project_key || ' parent=' || coalesce(parent_key, '-') || ' status=' || status
		       || ' closed=' || (closed_at is not null) || ' claimed=' || (claimed_by is not null) || ' last_seq=' || last_seq
		from public.issues order by key collate "C"`},
	{"priorities by id", `
		select id || ' state=' || state from public.priority_nodes
		where kind = '` + prioritystore.KindPriority + `' order by id collate "C"`},
}

// heldTimes are the times each write takes from its server's own clock and the answer carries
// (newest_event_at, a fault row's changed_at, claim.at and moved_at, a priority's made_at): for each
// table, a temporary table of this build's database (create) that the base's values (read) are
// copied into, and the writes that put each value onto the rows of this build's table where it
// differs, one column at a time, so a trigger of that column runs for those rows alone.
var heldTimes = []struct {
	table, create, read string
	columns             []string
	writes              []string
}{
	{
		table:   "held_event_times",
		create:  `create temp table held_event_times (issue_key text, seq integer, created_at timestamptz) on commit drop`,
		read:    `select issue_key, seq, created_at from public.events where issue_key is not null`,
		columns: []string{"issue_key", "seq", "created_at"},
		writes: []string{`
			update public.events e set created_at = h.created_at from held_event_times h
			where e.issue_key = h.issue_key and e.seq = h.seq and e.created_at is distinct from h.created_at`},
	},
	{
		table: "held_issue_times",
		create: `create temp table held_issue_times (key text, updated_at timestamptz, claimed_at timestamptz,
			closed_at timestamptz, last_event_at timestamptz) on commit drop`,
		read:    `select key, updated_at, claimed_at, closed_at, last_event_at from public.issues`,
		columns: []string{"key", "updated_at", "claimed_at", "closed_at", "last_event_at"},
		writes: []string{
			`update public.issues i set updated_at = h.updated_at from held_issue_times h where i.key = h.key and i.updated_at is distinct from h.updated_at`,
			`update public.issues i set claimed_at = h.claimed_at from held_issue_times h where i.key = h.key and i.claimed_at is distinct from h.claimed_at`,
			`update public.issues i set closed_at = h.closed_at from held_issue_times h where i.key = h.key and i.closed_at is distinct from h.closed_at`,
			`update public.issues i set last_event_at = h.last_event_at from held_issue_times h where i.key = h.key and i.last_event_at is distinct from h.last_event_at`,
		},
	},
	{
		table:   "held_priority_times",
		create:  `create temp table held_priority_times (kind text, id text, made_at timestamptz) on commit drop`,
		read:    `select kind, id, made_at from public.priority_nodes`,
		columns: []string{"kind", "id", "made_at"},
		writes: []string{`
			update public.priority_nodes n set made_at = h.made_at from held_priority_times h
			where n.kind = h.kind and n.id = h.id and n.made_at is distinct from h.made_at`},
	},
}

// holdTheTimes holds both databases to one fixture and one set of times. It fails the test unless
// both hold the same rows of heldRows, naming the first that differs: the two builds appended
// different events, or wrote an issue or a priority apart. Then, in one transaction on this build's
// database under no setting that turns a trigger off, it writes the base's value of each time of
// heldTimes onto each row where it differs, so that priority_members follows the issues' times
// through its pair and fields triggers as it follows a write's.
func holdTheTimes(t *testing.T, sides answerSides, after string) {
	t.Helper()
	ctx := context.Background()
	base, head := sides[baseSide], sides[headSide]
	for _, rows := range heldRows {
		if difference := firstDifferentRow(t, sides, rows.what, rows.query); difference != "" {
			t.Fatalf("after %s, the two databases hold different %s: %s", after, rows.what, difference)
		}
	}
	tx, err := head.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the %s's times: %v", head.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written := make([]string, 0, len(heldTimes))
	for _, held := range heldTimes {
		if _, err := tx.Exec(ctx, held.create); err != nil {
			t.Fatalf("make %s: %v", held.table, err)
		}
		rows, err := base.database.Pool.Query(ctx, held.read)
		if err != nil {
			t.Fatalf("read the %s's times for %s: %v", base.name, held.table, err)
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{held.table}, held.columns, rows)
		rows.Close()
		if err != nil {
			t.Fatalf("copy the %s's times into %s: %v", base.name, held.table, err)
		}
		var changed int64
		for _, write := range held.writes {
			tag, err := tx.Exec(ctx, write)
			if err != nil {
				t.Fatalf("write the %s's times from %s: %v", base.name, held.table, err)
			}
			changed += tag.RowsAffected()
		}
		written = append(written, fmt.Sprintf("%d from %s", changed, held.table))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s's times: %v", base.name, err)
	}
	t.Logf("after %s, wrote the %s's times onto the %s's database: %s", after, base.name, head.name, strings.Join(written, ", "))
}

// firstDifferentRow reads query from both databases side by side and answers the first row at
// which they part, or "" where they answer the same rows; what names the rows for a failure.
func firstDifferentRow(t *testing.T, sides answerSides, what, query string) string {
	t.Helper()
	ctx := context.Background()
	var rows [2]pgx.Rows
	for i, side := range sides {
		read, err := side.database.Pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("read the %s's %s: %v", side.name, what, err)
		}
		defer read.Close()
		rows[i] = read
	}
	for row := 1; ; row++ {
		var texts [2]string
		var more [2]bool
		for i := range rows {
			if more[i] = rows[i].Next(); more[i] {
				if err := rows[i].Scan(&texts[i]); err != nil {
					t.Fatalf("read a row of the %s's %s: %v", sides[i].name, what, err)
				}
			} else if err := rows[i].Err(); err != nil {
				t.Fatalf("read the %s's %s: %v", sides[i].name, what, err)
			}
		}
		if !more[baseSide] && !more[headSide] {
			return ""
		}
		for i := range texts {
			if !more[i] {
				texts[i] = "no row"
			}
		}
		if texts[baseSide] != texts[headSide] {
			return fmt.Sprintf("at row %d the %s's database holds %q and the %s's %q", row, sides[baseSide].name, texts[baseSide], sides[headSide].name, texts[headSide])
		}
	}
}
