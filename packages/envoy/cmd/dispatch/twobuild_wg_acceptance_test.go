//go:build twobuild

package main

// Acceptance of INFRA-6722's write-path task w-g (INFRA-7306 R3) at cybermonklabs/legion#10292's
// heads 99d01523 and a1ede139, with two builds side by side: the previous release
// (DISPATCH_PREVIOUS_BUILD, legion-envoy-v40.14.0) and this tree. Four readings:
//
//   - Every kind of owner-lock write, one of each build on one owner at once, decides as the same
//     two writes sent one after the other decide (TestWGAcceptOwnerLockWritesAcrossBuildsDecideAsInSeries).
//     Its control installs an owner_lock that takes exclusive keys shared.
//   - The roll itself: the previous build serves and writes one issue while this tree's boot
//     migrates the database under it, in each of the four schedules of INFRA-7306's c-gate-retired
//     ((1) a call of the old owner_lock body paused mid-body, (2a) the retired-build read, (2b) a
//     heartbeat, (2c) a deregistration), each staged with the previous build's real statements, and
//     then both builds write the issue at once (TestWGAcceptTheRollMigratesUnderThePreviousBuild).
//     Each schedule's control is this tree built with that schedule's faulty migration
//     (go build -overlay), and must fail.
//   - The rollback: the previous release starts and writes on the database this tree migrated and
//     wrote (TestWGAcceptTheRollbackToThePreviousReleaseStarts). Its control starts a build below
//     the rollback floor, which must not start.
//   - The guard's third window (a1ede139): a protocol-0 build that published within the hour and
//     has not registered holds the migration off, and one beyond the hour does not
//     (TestWGAcceptTheGateRetirementWaitsOutAProtocolZeroPublish). Its control is this tree with
//     99d01523's two-window guard.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// ───── shared helpers ───────────────────────────────────────────────────────

// wgGateMigration is the migration that retires the gate, and wgGateVersion its version.
const (
	wgGateMigration = "20261218025416_owner_lock_gate_retired.up.sql"
	wgGateVersion   = 20261218025416
)

// wgPauseKey is the transaction advisory key a staged variant of the migration waits on, which the
// test holds until the previous build's statement stands where the schedule needs it.
const wgPauseKey = 0x57475041 // "WGPA"

// wgPause is the statement a staged variant waits on. Its own lock_timeout keeps the runner's
// 5 s bound (pgmigrate.LockTimeout) from ending the wait while the test stages the schedule.
var wgPause = fmt.Sprintf("set local lock_timeout = '60s';\nselect pg_catalog.pg_advisory_xact_lock(%d);\n", wgPauseKey)

// wgGateLock is the migration's one table lock, which the variants move.
const wgGateLock = "lock table public.server_processes, public.dashboard_builds in share row exclusive mode;\n"

// wgWebBuild is the page build a burst's live sockets name: an entry chunk no build serves, so
// retiredBuild reads it.
const wgWebBuild = "/assets/index-wgburst.js"

func wgGateSQL(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(testcheckout.In(t, filepath.Join("..", "..", "internal", "dispatch", "store", "migrations", wgGateMigration)))
	if err != nil {
		t.Fatalf("read the gate retirement: %v", err)
	}
	if !strings.Contains(string(text), wgGateLock) {
		t.Fatalf("the gate retirement no longer holds the lock line the variants move: %q", wgGateLock)
	}
	return string(text)
}

// wgVariant is this tree's server built with the gate retirement's text replaced by sql (go build
// -overlay), so the variant's migration runs through this tree's own runner at its boot.
func wgVariant(t *testing.T, control, sql string) twoBuildExecutable {
	t.Helper()
	dir := t.TempDir()
	source := testcheckout.In(t, filepath.Join("..", "..", "internal", "dispatch", "store", "migrations", wgGateMigration))
	replacement := filepath.Join(dir, wgGateMigration)
	if err := os.WriteFile(replacement, []byte(sql), 0o644); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {source: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
		t.Fatal(err)
	}
	current := currentTwoBuildExecutable(t)
	command := cmdtest.StampedCommand("envoy-dispatch-wg-"+control, current.stamp)
	command.Flags = append(command.Flags, "-overlay", overlayFile)
	current.path = cmdtest.BuildCommand(t, command)
	current.input.Control = "wg-" + control
	return current
}

// The variants of the migration: the real text with the pause before or after its lock, and each
// schedule's faulty migration from INFRA-7306's c-gate-retired negative controls, paused where the
// previous build's statement must meet it.
func wgPausedBeforeLock(t *testing.T) string {
	return strings.Replace(wgGateSQL(t), wgGateLock, wgPause+wgGateLock, 1)
}

func wgPausedAfterLock(t *testing.T) string {
	return strings.Replace(wgGateSQL(t), wgGateLock, wgGateLock+wgPause, 1)
}

// (2a)'s control: ACCESS EXCLUSIVE on server_processes, then on dashboard_builds (the 6a2aa510
// order), paused before both.
func wgAccessExclusiveOrder(t *testing.T) string {
	return strings.Replace(wgGateSQL(t), wgGateLock, wgPause+
		"lock table public.server_processes in access exclusive mode;\nlock table public.dashboard_builds in access exclusive mode;\n", 1)
}

// (2b)'s control: SHARE ROW EXCLUSIVE first, then ACCESS EXCLUSIVE on server_processes at a
// trigger drop, paused between the two.
func wgTriggerDropUpgrade(t *testing.T) string {
	return strings.Replace(wgGateSQL(t), wgGateLock, wgGateLock+wgPause+
		"drop trigger server_processes_owner_lock_legacy_arrival on public.server_processes;\n"+
		"create trigger server_processes_owner_lock_legacy_arrival before insert on public.server_processes\n"+
		"  for each row when (new.owner_lock_protocol = 0) execute function public.owner_lock_legacy_registration();\n", 1)
}

// (2c)'s control: dashboard_builds before server_processes, paused between the two.
func wgDashboardFirst(t *testing.T) string {
	return strings.Replace(wgGateSQL(t), wgGateLock,
		"lock table public.dashboard_builds in share row exclusive mode;\n"+wgPause+
			"lock table public.server_processes in share row exclusive mode;\n", 1)
}

// (1)'s control: the real text with the three objects the last release's body still needs dropped.
func wgDropsLegacyObjects(t *testing.T) string {
	return wgGateSQL(t) + `
drop function public.owner_lock_fleet(double precision, double precision);
drop function public.owner_lock_fleet_read(double precision, double precision);
drop table public.owner_lock_legacy_mark;
`
}

// wgUntil polls condition every 5 ms for at most within, and reports whether it held.
func wgUntil(within time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(within)
	for {
		if condition() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// wgDeadlocks is the database's count of deadlocks Postgres has broken (pg_stat_database).
func wgDeadlocks(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var deadlocks int64
	if err := database.Pool.QueryRow(context.Background(), `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&deadlocks); err != nil {
		t.Fatalf("read the database's deadlock count: %v", err)
	}
	return deadlocks
}

// wgNewDeadlocks waits out the statistics' flush (a backend reports its counts once idle, at most
// every 10 s) and answers how many deadlocks the database counted since before.
func wgNewDeadlocks(t *testing.T, database *store.Store, before int64) int64 {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for {
		if got := wgDeadlocks(t, database) - before; got > 0 || time.Now().After(deadline) {
			return got
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// wgFaultLines is each line of output, from offset on, that reports a deadlock or a relation gone.
func wgFaultLines(output string, offset int) []string {
	var faults []string
	for line := range strings.Lines(output[min(offset, len(output)):]) {
		if strings.Contains(line, "40P01") || strings.Contains(line, "deadlock detected") || strings.Contains(line, "42P01") {
			faults = append(faults, strings.TrimSpace(line))
		}
	}
	return faults
}

// wgWaiter is a backend waiting for a lock on a relation.
type wgWaiter struct {
	PID         int32
	Mode        string
	Query       string
	Application string
}

func wgWaiters(t *testing.T, database *store.Store, relation string) []wgWaiter {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select l.pid, l.mode, coalesce(a.query, ''), coalesce(a.application_name, '')
		from pg_locks l left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'relation' and l.relation = to_regclass($1) and not l.granted
			and l.database = (select oid from pg_database where datname = current_database())`, relation)
	if err != nil {
		t.Fatalf("read the waits on %s: %v", relation, err)
	}
	waiters, err := pgx.CollectRows(rows, pgx.RowToStructByPos[wgWaiter])
	if err != nil {
		t.Fatalf("read the waits on %s: %v", relation, err)
	}
	return waiters
}

// wgPaused reports whether a backend waits on wgPauseKey: a staged variant reached its pause.
func wgPaused(t *testing.T, database *store.Store) bool {
	t.Helper()
	var paused bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from pg_locks where locktype = 'advisory' and classid = 0 and objid::bigint = $1
			and objsubid = 1 and not granted
			and database = (select oid from pg_database where datname = current_database()))`, wgPauseKey).Scan(&paused); err != nil {
		t.Fatalf("read whether the migration waits on its pause: %v", err)
	}
	return paused
}

// wgHoldPause holds wgPauseKey on a transaction of the test's until the returned function lets it go.
func wgHoldPause(t *testing.T, database *store.Store) func() {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), `select pg_advisory_xact_lock($1)`, int64(wgPauseKey)); err != nil {
		t.Fatalf("hold the migration's pause: %v", err)
	}
	return func() { _ = tx.Rollback(context.Background()) }
}

// wgMigrated reports whether the gate retirement is applied.
func wgMigrated(t *testing.T, database *store.Store) bool {
	t.Helper()
	var applied bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from schema_migrations where version = $1)`, wgGateVersion).Scan(&applied); err != nil {
		t.Fatalf("read whether the gate retirement is applied: %v", err)
	}
	return applied
}

func wgLabels(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	var labels []string
	if err := database.Pool.QueryRow(context.Background(), `select labels from issues where key = $1`, issue).Scan(&labels); err != nil {
		t.Fatalf("read the labels of %s: %v", issue, err)
	}
	slices.Sort(labels)
	return labels
}

// ───── (A) every owner-lock write across the builds ─────────────────────────

// wgTarget is what one pair's writes write: an issue of the pair's project, and an open ask on it.
type wgTarget struct {
	project, issue, ask string
}

type wgRequest struct {
	method, path, body string
}

// wgPair is one kind of owner-lock write beside another, as one write of each build.
type wgPair struct {
	name string
	// projectOwner says the writes serialise on the project's owner lock, not the issue's.
	projectOwner, ask bool
	writes            func(t *testing.T, builds *twoBuilds, target wgTarget) (first, second wgRequest)
	state             func(t *testing.T, builds *twoBuilds, target wgTarget) string
}

func wgSequence(t *testing.T, builds *twoBuilds, issue string) int64 {
	t.Helper()
	var sequence int64
	if err := builds.database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	return sequence
}

func wgTitle(t *testing.T, builds *twoBuilds, target wgTarget) string {
	t.Helper()
	var title string
	if err := builds.database.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, target.issue).Scan(&title); err != nil {
		t.Fatal(err)
	}
	return "title " + title
}

func wgCommentBodies(t *testing.T, builds *twoBuilds, target wgTarget) string {
	t.Helper()
	var comments []struct {
		Body string `json:"body"`
	}
	getJSON(t, builds.current(), "/api/v1/issues/"+target.issue+"/comments", &comments)
	bodies := make([]string, len(comments))
	for i, comment := range comments {
		bodies[i] = comment.Body
	}
	return "comments " + strings.Join(bodies, " | ")
}

func wgAskState(t *testing.T, builds *twoBuilds, target wgTarget) string {
	t.Helper()
	var read struct {
		Ask struct {
			State  string          `json:"state"`
			Answer json.RawMessage `json:"answer"`
		} `json:"ask"`
	}
	getJSON(t, builds.current(), "/api/v1/asks/"+target.ask, &read)
	var answer struct {
		Text     string   `json:"text"`
		Selected []string `json:"selected"`
	}
	_ = json.Unmarshal(read.Ask.Answer, &answer)
	return fmt.Sprintf("ask %s, answer %q %v", read.Ask.State, answer.Text, answer.Selected)
}

func wgUserState(t *testing.T, builds *twoBuilds, target wgTarget) string {
	t.Helper()
	var pinned bool
	var lastReadSeq int
	var seq int64
	err := builds.database.Pool.QueryRow(context.Background(), `
		select pinned, last_read_seq, seq from user_issue_state where login = $1 and issue_key = $2`,
		dispatchTestLogin, target.issue).Scan(&pinned, &lastReadSeq, &seq)
	if err == pgx.ErrNoRows {
		return "user state: no row"
	}
	if err != nil {
		t.Fatalf("read the user state of %s: %v", target.issue, err)
	}
	return fmt.Sprintf("user state pinned %t, last_read_seq %d, seq %d", pinned, lastReadSeq, seq)
}

var wgPairs = []wgPair{
	{
		name: "a PATCH, then a PATCH conditional on the sequence before it",
		writes: func(t *testing.T, builds *twoBuilds, target wgTarget) (wgRequest, wgRequest) {
			sequence := wgSequence(t, builds, target.issue)
			return wgRequest{http.MethodPatch, "/api/v1/issues/" + target.issue, `{"title":"Retitled first"}`},
				wgRequest{http.MethodPatch, "/api/v1/issues/" + target.issue, fmt.Sprintf(`{"title":"Retitled second","expected_sequence":%d}`, sequence)}
		},
		state: wgTitle,
	},
	{
		name: "a labels_add, then a labels_add",
		writes: func(t *testing.T, builds *twoBuilds, target wgTarget) (wgRequest, wgRequest) {
			return wgRequest{http.MethodPatch, "/api/v1/issues/" + target.issue, `{"labels_add":["first"]}`},
				wgRequest{http.MethodPatch, "/api/v1/issues/" + target.issue, `{"labels_add":["second"]}`}
		},
		state: func(t *testing.T, builds *twoBuilds, target wgTarget) string {
			return fmt.Sprintf("labels %v", wgLabels(t, builds.database, target.issue))
		},
	},
	{
		name: "a comment, then a comment",
		writes: func(t *testing.T, builds *twoBuilds, target wgTarget) (wgRequest, wgRequest) {
			return wgRequest{http.MethodPost, "/api/v1/issues/" + target.issue + "/comments", `{"body":"first"}`},
				wgRequest{http.MethodPost, "/api/v1/issues/" + target.issue + "/comments", `{"body":"second"}`}
		},
		state: wgCommentBodies,
	},
	{
		name: "a comment, then a PATCH conditional on the sequence before it",
		writes: func(t *testing.T, builds *twoBuilds, target wgTarget) (wgRequest, wgRequest) {
			sequence := wgSequence(t, builds, target.issue)
			return wgRequest{http.MethodPost, "/api/v1/issues/" + target.issue + "/comments", `{"body":"first"}`},
				wgRequest{http.MethodPatch, "/api/v1/issues/" + target.issue, fmt.Sprintf(`{"title":"Retitled second","expected_sequence":%d}`, sequence)}
		},
		state: func(t *testing.T, builds *twoBuilds, target wgTarget) string {
			return wgTitle(t, builds, target) + "; " + wgCommentBodies(t, builds, target)
		},
	},
	{
		name: "an answer of an ask, then a decline of it",
		ask:  true,
		writes: func(t *testing.T, builds *twoBuilds, target wgTarget) (wgRequest, wgRequest) {
			return wgRequest{http.MethodPost, "/api/v1/asks/" + target.ask + "/answer", `{"selected":["Yes"],"text":"Answered first","expected_edited_at":null}`},
				wgRequest{http.MethodPost, "/api/v1/asks/" + target.ask + "/decline", `{"note":"Declined second"}`}
		},
		state: wgAskState,
	},
	{
		name: "a decline of an ask, then an answer of it",
		ask:  true,
		writes: func(t *testing.T, builds *twoBuilds, target wgTarget) (wgRequest, wgRequest) {
			return wgRequest{http.MethodPost, "/api/v1/asks/" + target.ask + "/decline", `{"note":"Declined first"}`},
				wgRequest{http.MethodPost, "/api/v1/asks/" + target.ask + "/answer", `{"selected":["No"],"text":"Answered second","expected_edited_at":null}`}
		},
		state: wgAskState,
	},
	{
		name:         "a read mark at seq 1, then another read mark at seq 1",
		projectOwner: true,
		writes: func(t *testing.T, builds *twoBuilds, target wgTarget) (wgRequest, wgRequest) {
			return wgRequest{http.MethodPut, "/api/v1/me/issues/" + target.issue + "/state", `{"last_read_seq":1,"seq":1}`},
				wgRequest{http.MethodPut, "/api/v1/me/issues/" + target.issue + "/state", `{"pinned":true,"seq":1}`}
		},
		state: wgUserState,
	},
}

// wgNewTarget creates an issue of project, and an open ask on it when the pair needs one.
func wgNewTarget(t *testing.T, builds *twoBuilds, project string, pair wgPair) wgTarget {
	t.Helper()
	issue, _ := builds.current().createIssueIn(t, project, "Written by both builds", "A spec.\n")
	target := wgTarget{project: project, issue: issue}
	if pair.ask {
		created := builds.current().send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", jsonBody(t, map[string]any{
			"question": "Ship it?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
			"actor": map[string]string{"kind": "session", "id": "wg-acceptance"},
		}), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
		if created.status != http.StatusCreated {
			t.Fatalf("ask on %s: %s", issue, created)
		}
		var ask struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(created.body, &ask); err != nil || ask.ID == "" {
			t.Fatalf("read the ask's id: %v: %s", err, created.body)
		}
		target.ask = ask.ID
	}
	return target
}

func wgOwner(pair wgPair, target wgTarget) store.Owner {
	if pair.projectOwner {
		return store.ProjectOwner(target.project)
	}
	return store.IssueOwner(target.issue)
}

func wgOutcome(a httpAnswer) string {
	if code := a.code(); code != "" {
		return fmt.Sprintf("%d %s", a.status, code)
	}
	return fmt.Sprint(a.status)
}

// wgRace holds owner's lock with the write phase's own statement on a connection of the test's,
// sends first and waits until it queues behind that lock, sends second and waits until it queues
// too, then lets the lock go, and answers both answers. Both must wait on an advisory lock.
func wgRace(t *testing.T, builds *twoBuilds, owner store.Owner, first crossBuildWrite, firstApplications []string, second crossBuildWrite, secondApplications []string) (httpAnswer, httpAnswer, []string) {
	t.Helper()
	ctx := context.Background()
	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2::text))`, store.OwnerLockNamespace, owner.LockKey()); err != nil {
		t.Fatalf("hold %s: %v", owner.LockKey(), err)
	}
	firstAnswered := first.send()
	firstPID, _ := queuedBackend(t, builds.database, holder, firstApplications, ownerLockStatement, 20*time.Second)
	secondAnswered := second.send()
	secondPID, _ := queuedBackend(t, builds.database, holder, secondApplications, ownerLockStatement, 20*time.Second, firstPID)
	var problems []string
	for _, pid := range []uint32{firstPID, secondPID} {
		if lockType := awaitedLockType(t, builds.database, pid); lockType != "advisory" {
			problems = append(problems, fmt.Sprintf("backend %d waits on a %s lock, want advisory", pid, lockType))
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return awaitAnswer(t, firstAnswered, "the race's first write"), awaitAnswer(t, secondAnswered, "the race's second write"), problems
}

// wgRunPairs runs every pair in both directions on builds' two running processes: the two writes
// one after the other on a target of their own, then the same two writes queued on one owner lock
// and let go at once on another target. It answers each pair whose race decided otherwise than the
// series: another answer to either write, or another state of the target.
func wgRunPairs(t *testing.T, builds *twoBuilds, project string) []string {
	t.Helper()
	var problems []string
	directions := []struct {
		name          string
		previousFirst bool
	}{{"the previous build's write first", true}, {"this build's write first", false}}
	for _, pair := range wgPairs {
		for _, direction := range directions {
			name := pair.name + ", " + direction.name
			first, second := builds.current(), builds.previous()
			firstApplications, secondApplications := currentWriters, previousWriters
			if direction.previousFirst {
				first, second = second, first
				firstApplications, secondApplications = secondApplications, firstApplications
			}
			serialTarget := wgNewTarget(t, builds, project, pair)
			f, s := pair.writes(t, builds, serialTarget)
			serialFirst := <-crossBuildWrite{process: first, method: f.method, path: f.path, body: f.body}.send()
			serialSecond := <-crossBuildWrite{process: second, method: s.method, path: s.path, body: s.body}.send()
			serialState := pair.state(t, builds, serialTarget)

			raceTarget := wgNewTarget(t, builds, project, pair)
			f, s = pair.writes(t, builds, raceTarget)
			raceFirst, raceSecond, waits := wgRace(t, builds, wgOwner(pair, raceTarget),
				crossBuildWrite{process: first, method: f.method, path: f.path, body: f.body}, firstApplications,
				crossBuildWrite{process: second, method: s.method, path: s.path, body: s.body}, secondApplications)
			raceState := pair.state(t, builds, raceTarget)
			t.Logf("%s: in series %s, %s, %s; at once %s, %s, %s", name,
				wgOutcome(serialFirst), wgOutcome(serialSecond), serialState, wgOutcome(raceFirst), wgOutcome(raceSecond), raceState)
			for _, wait := range waits {
				problems = append(problems, name+": "+wait)
			}
			if wgOutcome(raceFirst) != wgOutcome(serialFirst) || wgOutcome(raceSecond) != wgOutcome(serialSecond) || raceState != serialState {
				problems = append(problems, fmt.Sprintf("%s: at once the writes answered %s and %s and left %q; one after the other they answer %s and %s and leave %q (race answers: %s / %s)",
					name, wgOutcome(raceFirst), wgOutcome(raceSecond), raceState, wgOutcome(serialFirst), wgOutcome(serialSecond), serialState, raceFirst, raceSecond))
			}
		}
	}
	return problems
}

// One write of each build on one owner at once decides as the two decide one after the other, for
// each kind of owner-lock write and in both orders: a conditional PATCH, a labels_add, a comment,
// a comment beside a conditional PATCH, an ask's answer and decline both ways, and the read mark's
// conditional write on the project's owner lock. Both builds' writes wait on the owner's advisory
// lock, never on a row. The control installs an owner_lock whose 'exclusive' takes keys shared,
// as a body that merged its two blocking branches would, and must fail.
func TestWGAcceptOwnerLockWritesAcrossBuildsDecideAsInSeries(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, install string) []string {
		builds := newTwoBuilds(t)
		if install != "" {
			if _, err := builds.database.Pool.Exec(t.Context(), install); err != nil {
				t.Fatalf("install the control's owner_lock: %v", err)
			}
		}
		dispatchSlots.reserve(t, 2)
		previous := builds.startNamed(t, true, previousApplication)
		if protocol := registeredOwnerLockProtocol(t, builds.database, previous, builds.previousName()); protocol != store.OwnerLockProtocol {
			t.Fatalf("the %s registered owner lock protocol %d, want %d", builds.previousName(), protocol, store.OwnerLockProtocol)
		}
		builds.startNamed(t, false, currentApplication)
		project := uniqueProjectKey(t, "WGA")
		builds.current().createProject(t, project, "Owner locks across builds")
		return wgRunPairs(t, builds, project)
	}
	t.Run("both builds on the retired owner_lock", func(t *testing.T) {
		t.Parallel()
		if problems := run(t, ""); len(problems) > 0 {
			t.Errorf("%d races decided otherwise than the same writes in series:\n%s", len(problems), strings.Join(problems, "\n"))
		}
	})
	t.Run("control: an owner_lock that takes exclusive keys shared", func(t *testing.T) {
		t.Parallel()
		problems := run(t, wgSharedOwnerLockSQL)
		t.Logf("the control's mismatches (%d):\n%s", len(problems), strings.Join(problems, "\n"))
		if len(problems) == 0 {
			t.Errorf("every race decided as in series over an owner_lock that takes exclusive keys shared: the check cannot see two writers of one owner run together")
		}
	})
}

// wgSharedOwnerLockSQL is the control's owner_lock (store's wgSharedOwnerLock): the retired body
// with every blocking lock taken shared.
const wgSharedOwnerLockSQL = `
create or replace function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
    legacy_window_secs double precision, mark_window_secs double precision)
returns table (locked_key text, legacy_fleet boolean)
language plpgsql as $$
declare
  key_hash integer;
begin
  legacy_fleet := false;
  if lock_mode = 'try' then
    for locked_key in
      select listed.lock_key
      from pg_catalog.unnest(lock_keys) with ordinality as listed(lock_key, place)
      order by listed.place
    loop
      if pg_catalog.pg_try_advisory_xact_lock(lock_namespace, pg_catalog.hashtext(locked_key)) then
        return next;
      end if;
    end loop;
    return;
  end if;
  for key_hash in
    select distinct pg_catalog.hashtext(keyed.lock_key)
    from pg_catalog.unnest(lock_keys) as keyed(lock_key)
    order by 1
  loop
    perform pg_catalog.pg_advisory_xact_lock_shared(lock_namespace, key_hash);
  end loop;
  return next;
end $$`

// ───── (C) the roll: this tree migrates under the previous build ───────────

// wgRoll is a database the previous build alone migrated from empty, as production's stands
// before this change rolls out, with this tree's server as the current build.
func newWGRoll(t *testing.T) *twoBuilds {
	t.Helper()
	build := openPreviousBuild(t)
	database := storetest.OpenFrom(t, "w-g acceptance: the previous build alone, "+build.dir, func(url string) error {
		migrateInOrder(t, url, build.executable())
		return nil
	})
	builds := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: currentTwoBuildExecutable(t)}
	if wgMigrated(t, database) {
		t.Fatalf("the roll's database already holds the gate retirement: the previous build (%s) carries it", shortCommit(build.commit))
	}
	return builds
}

// wgStartPrevious starts a process of the previous build serving its web app, its connections
// named application, and returns once it is healthy.
func (b *twoBuilds) wgStartPrevious(t *testing.T, application string) *dispatchProcess {
	t.Helper()
	options := b.options(nil)
	options.WebDist = b.build.path("web")
	p := b.build.executable().start(t, b.databaseURL(t)+"&application_name="+application, options)
	waitTwoBuildHealthy(t, p)
	return p
}

// wgStartCurrent starts binary, this tree's server or a variant of it, and returns at once: its
// boot runs the migration.
func (b *twoBuilds) wgStartCurrent(t *testing.T, binary twoBuildExecutable) *dispatchProcess {
	t.Helper()
	return binary.start(t, b.databaseURL(t)+"&application_name="+currentApplication, b.options(nil))
}

// wgLoop is what a writer loop sent and what went wrong.
type wgLoop struct {
	labels, comments []string
	sent             int
	failures         []string
}

// wgWriteLoop sends from p, until stop closes or 60 rounds, a labels_add of one of five labels of
// its own (an issue holds at most 20) and a comment on issue, one after another, and delivers what
// it sent and each answer other than 200 and 201.
func wgWriteLoop(p *dispatchProcess, issue, tag string, stop <-chan struct{}) <-chan wgLoop {
	done := make(chan wgLoop, 1)
	go func() {
		var loop wgLoop
		for round := range 60 {
			select {
			case <-stop:
				done <- loop
				return
			default:
			}
			label := fmt.Sprintf("%s-%d", tag, round%5)
			comment := fmt.Sprintf("%s comment %d", tag, round)
			for _, write := range []struct {
				method, path, body string
				status             int
			}{
				{http.MethodPatch, "/api/v1/issues/" + issue, `{"labels_add":["` + label + `"]}`, http.StatusOK},
				{http.MethodPost, "/api/v1/issues/" + issue + "/comments", `{"body":"` + comment + `"}`, http.StatusCreated},
			} {
				loop.sent++
				answer, err := p.trySend(write.method, write.path, write.body, asUser(dispatchTestLogin))
				switch {
				case err != nil:
					loop.failures = append(loop.failures, fmt.Sprintf("%s %s %s: %v", tag, write.method, write.path, err))
				case answer.status != write.status:
					loop.failures = append(loop.failures, fmt.Sprintf("%s %s %s: %s", tag, write.method, write.path, answer))
				case write.method == http.MethodPatch:
					loop.labels = append(loop.labels, label)
				default:
					loop.comments = append(loop.comments, comment)
				}
			}
		}
		done <- loop
	}()
	return done
}

// wgLost answers each label and comment loop's writes answered 200 or 201 for that issue no
// longer holds.
func wgLost(t *testing.T, builds *twoBuilds, issue string, loops ...wgLoop) []string {
	t.Helper()
	held := wgLabels(t, builds.database, issue)
	rows, err := builds.database.Pool.Query(context.Background(), `select body from comments where issue_key = $1`, issue)
	if err != nil {
		t.Fatalf("read the comments of %s: %v", issue, err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the comments of %s: %v", issue, err)
	}
	var problems []string
	for _, loop := range loops {
		for _, label := range loop.labels {
			if !slices.Contains(held, label) {
				problems = append(problems, "the issue lost the label "+label+", which a labels_add answered 200 for")
			}
		}
		for _, comment := range loop.comments {
			if !slices.Contains(bodies, comment) {
				problems = append(problems, "the issue lost the comment "+comment+", which answered 201")
			}
		}
	}
	return problems
}

// wgBothWrite has previous and current write issue at once for d (wgWriteLoop each), and answers
// each failed write and each label or comment a 2xx wrote that the issue no longer holds.
func wgBothWrite(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess, issue string, d time.Duration) []string {
	t.Helper()
	stop := make(chan struct{})
	fromPrevious := wgWriteLoop(previous, issue, "previous", stop)
	fromCurrent := wgWriteLoop(current, issue, "current", stop)
	time.Sleep(d)
	close(stop)
	loops := []wgLoop{<-fromPrevious, <-fromCurrent}
	var problems []string
	sent := 0
	for _, loop := range loops {
		sent += loop.sent
		problems = append(problems, loop.failures...)
	}
	problems = append(problems, wgLost(t, builds, issue, loops...)...)
	if sent == 0 {
		problems = append(problems, "neither build sent a write while both served: the instrument saw nothing")
	}
	t.Logf("both builds wrote %s at once: %d writes (previous %d, current %d), %d problems", issue, sent, loops[0].sent, loops[1].sent, len(problems))
	return problems
}

// wgQuiet answers the deadlocks the database counted since before and each line of the named
// processes' output that reports a deadlock or a relation gone.
func wgQuiet(t *testing.T, builds *twoBuilds, before int64, processes map[string]*dispatchProcess) []string {
	t.Helper()
	var problems []string
	if deadlocks := wgNewDeadlocks(t, builds.database, before); deadlocks != 0 {
		problems = append(problems, fmt.Sprintf("Postgres broke %d deadlocks in the roll's database", deadlocks))
	}
	for name, p := range processes {
		for _, line := range wgFaultLines(p.Output.String(), 0) {
			problems = append(problems, name+" logged: "+line)
		}
	}
	return problems
}

// wgIssue creates a project and an issue through p.
func wgIssue(t *testing.T, p *dispatchProcess) string {
	t.Helper()
	project := uniqueProjectKey(t, "WGR")
	p.createProject(t, project, "The roll")
	issue, _ := p.createIssueIn(t, project, "Written through the roll", "A spec.\n")
	return issue
}

// wgRollNatural: this tree's real boot migrates while the previous build writes the issue, reads
// retired builds and heartbeats, with no staging, then both builds write the issue at once.
func wgRollNatural(t *testing.T) []string {
	builds := newWGRoll(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.wgStartPrevious(t, previousApplication)
	builds.a = previous
	issue := wgIssue(t, previous)
	before := wgDeadlocks(t, builds.database)
	stop := make(chan struct{})
	loop := wgWriteLoop(previous, issue, "during", stop)
	bursts := wgBurst(previous, 8, stop)
	current := builds.wgStartCurrent(t, builds.executable)
	builds.b = current
	var problems []string
	if err := current.healthy(t); err != nil {
		problems = append(problems, "this build did not boot over the previous build's writes: "+err.Error())
	}
	time.Sleep(time.Second)
	close(stop)
	during := <-loop
	problems = append(append(problems, during.failures...), wgLost(t, builds, issue, during)...)
	burst := <-bursts
	t.Logf("while this build migrated: the previous build sent %d writes and %d live sockets (%d answered 5xx)", during.sent, burst.sent, burst.serverErrors)
	if burst.serverErrors > 0 {
		problems = append(problems, fmt.Sprintf("%d of the previous build's live sockets answered 5xx", burst.serverErrors))
	}
	if !wgMigrated(t, builds.database) {
		problems = append(problems, "the gate retirement is not applied after this build's boot")
	} else {
		problems = append(problems, wgBothWrite(t, builds, previous, current, issue, 5*time.Second)...)
	}
	return append(problems, wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
}

// wgBurstResult is what a burst of live sockets sent.
type wgBurstResult struct {
	sent, serverErrors int
}

// wgBurst opens n goroutines that each ask p for its live socket naming wgWebBuild, as a plain GET
// that is no WebSocket handshake, until stop closes: each request runs retiredBuild's two reads
// (processes.Live, then dashboard_builds b with server_processes in its target list) and is then
// refused the upgrade.
func wgBurst(p *dispatchProcess, n int, stop <-chan struct{}) <-chan wgBurstResult {
	done := make(chan wgBurstResult, 1)
	var sent, serverErrors atomic.Int64
	var group sync.WaitGroup
	client := &http.Client{Timeout: 30 * time.Second}
	for range n {
		group.Add(1)
		go func() {
			defer group.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				request, err := http.NewRequest(http.MethodGet, p.url("/ws/live?web_build="+wgWebBuild), nil)
				if err != nil {
					return
				}
				request.Header = asUser(dispatchTestLogin)
				response, err := client.Do(request)
				sent.Add(1)
				if err != nil {
					continue
				}
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
				if response.StatusCode >= 500 {
					serverErrors.Add(1)
				}
			}
		}()
	}
	go func() {
		group.Wait()
		done <- wgBurstResult{sent: int(sent.Load()), serverErrors: int(serverErrors.Load())}
	}()
	return done
}

// wgRetiredBuildSightings samples pg_stat_activity every 2 ms until stop closes and counts the
// previous build's backends seen running retiredBuild's read.
func wgRetiredBuildSightings(database *store.Store, stop <-chan struct{}) <-chan int {
	done := make(chan int, 1)
	go func() {
		seen := 0
		for {
			select {
			case <-stop:
				done <- seen
				return
			default:
			}
			var running int
			_ = database.Pool.QueryRow(context.Background(), `
				select count(*) from pg_stat_activity
				where datname = current_database() and application_name = $1 and query like '%from dashboard_builds b%'`,
				previousApplication).Scan(&running)
			seen += running
			time.Sleep(2 * time.Millisecond)
		}
	}()
	return done
}

// (1): a write of the previous build whose call of the old owner_lock body stands paused inside
// the fleet read (the test holds owner_lock_legacy_mark ACCESS EXCLUSIVE) while this tree's boot
// migrates and serves, and this tree writes the same issue; let go, the paused write answers 200.
func wgRollPausedMidBody(t *testing.T, binary twoBuildExecutable) []string {
	builds := newWGRoll(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.wgStartPrevious(t, previousApplication)
	builds.a = previous
	issue := wgIssue(t, previous)
	before := wgDeadlocks(t, builds.database)
	ctx := context.Background()
	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table public.owner_lock_legacy_mark in access exclusive mode`); err != nil {
		t.Fatalf("hold owner_lock_legacy_mark: %v", err)
	}
	paused := crossBuildWrite{process: previous, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"labels_add":["previous-mid-body"]}`}.send()
	if !wgUntil(20*time.Second, func() bool {
		return slices.ContainsFunc(wgWaiters(t, builds.database, "public.owner_lock_legacy_mark"), func(w wgWaiter) bool {
			return w.Mode == "AccessShareLock" && strings.Contains(w.Query, "owner_lock(")
		})
	}) {
		t.Fatalf("staging (1): the previous build's owner lock call never queued on owner_lock_legacy_mark; waits: %+v", wgWaiters(t, builds.database, "public.owner_lock_legacy_mark"))
	}
	var problems []string
	current := builds.wgStartCurrent(t, binary)
	builds.b = current
	if err := current.healthy(t); err != nil {
		return append(append(problems, "this build did not boot while the previous build's call stood paused mid-body: "+err.Error()),
			wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
	}
	if !wgMigrated(t, builds.database) {
		problems = append(problems, "this build serves without the gate retirement applied")
	}
	select {
	case answer := <-paused:
		t.Fatalf("staging (1): the previous build's paused write answered %s before the mark was let go", answer)
	default:
	}
	if answer := awaitAnswer(t, crossBuildWrite{process: current, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"labels_add":["current-while-paused"]}`}.send(), "this build's write while the previous build's call stands paused"); answer.status != http.StatusOK {
		problems = append(problems, "this build's write while the previous build's call stood paused answered "+answer.String())
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if answer := awaitAnswer(t, paused, "the previous build's write paused mid-body"); answer.status != http.StatusOK {
		problems = append(problems, "the previous build's write, paused mid-body across the migration, answered "+answer.String())
	}
	labels := wgLabels(t, builds.database, issue)
	if !slices.Contains(labels, "previous-mid-body") || !slices.Contains(labels, "current-while-paused") {
		problems = append(problems, fmt.Sprintf("the issue holds the labels %v, want both builds' labels", labels))
	}
	problems = append(problems, wgBothWrite(t, builds, previous, current, issue, 5*time.Second)...)
	return append(problems, wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
}

// (1), behind a DROP: the test holds owner_lock_legacy_mark ACCESS SHARE while this tree's boot
// migrates. A migration that drops the mark queues its DROP behind the holder, and the previous
// build's write, sent then, queues its fleet read behind the DROP; let go, the write must still
// answer 200. The real migration never touches the mark, commits, and the write runs on the
// retired body.
func wgRollBehindTheDrop(t *testing.T, binary twoBuildExecutable) []string {
	builds := newWGRoll(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.wgStartPrevious(t, previousApplication)
	builds.a = previous
	issue := wgIssue(t, previous)
	before := wgDeadlocks(t, builds.database)
	ctx := context.Background()
	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table public.owner_lock_legacy_mark in access share mode`); err != nil {
		t.Fatalf("hold owner_lock_legacy_mark: %v", err)
	}
	current := builds.wgStartCurrent(t, binary)
	builds.b = current
	dropQueued := false
	if !wgUntil(60*time.Second, func() bool {
		dropQueued = slices.ContainsFunc(wgWaiters(t, builds.database, "public.owner_lock_legacy_mark"), func(w wgWaiter) bool { return w.Mode == "AccessExclusiveLock" })
		return dropQueued || wgMigrated(t, builds.database)
	}) {
		t.Fatalf("staging (1): this build's migration neither committed nor queued a DROP of the mark")
	}
	t.Logf("this build's migration %s", map[bool]string{true: "queued a DROP of owner_lock_legacy_mark behind the holder", false: "committed without touching owner_lock_legacy_mark"}[dropQueued])
	written := crossBuildWrite{process: previous, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"labels_add":["previous-behind-drop"]}`}.send()
	if dropQueued && !wgUntil(20*time.Second, func() bool {
		return slices.ContainsFunc(wgWaiters(t, builds.database, "public.owner_lock_legacy_mark"), func(w wgWaiter) bool {
			return w.Mode == "AccessShareLock" && strings.Contains(w.Query, "owner_lock(")
		})
	}) {
		t.Fatalf("staging (1): the previous build's owner lock call never queued behind the DROP")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var problems []string
	if answer := awaitAnswer(t, written, "the previous build's write behind the migration"); answer.status != http.StatusOK {
		problems = append(problems, "the previous build's write, sent while the migration ran, answered "+answer.String())
	}
	if err := current.healthy(t); err != nil {
		return append(append(problems, "this build did not boot: "+err.Error()),
			wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
	}
	problems = append(problems, wgBothWrite(t, builds, previous, current, issue, 5*time.Second)...)
	return append(problems, wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
}

// (2a): a burst of the previous build's retired-build reads runs while this tree's migration takes
// its table locks. The migration waits on its pause until the burst runs; a test transaction holds
// server_processes ACCESS SHARE throughout. A migration whose lock conflicts with that read
// therefore queues on server_processes, and the reads that had taken dashboard_builds by then
// queue behind it while they hold dashboard_builds, which the test waits to see before it lets
// server_processes go: the schedule INFRA-7306's store test stages by hand, made of the previous
// build's own statement. The real migration's lock conflicts with no read and queues nowhere.
func wgRollRetiredBuildReads(t *testing.T, binary twoBuildExecutable) []string {
	builds := newWGRoll(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.wgStartPrevious(t, previousApplication)
	builds.a = previous
	issue := wgIssue(t, previous)
	ctx := context.Background()
	release := wgHoldPause(t, builds.database)
	reader, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(ctx)
	if _, err := reader.Exec(ctx, `lock table public.server_processes in access share mode`); err != nil {
		t.Fatalf("hold server_processes ACCESS SHARE: %v", err)
	}
	before := wgDeadlocks(t, builds.database)
	current := builds.wgStartCurrent(t, binary)
	builds.b = current
	if !wgUntil(60*time.Second, func() bool { return wgPaused(t, builds.database) }) {
		t.Fatalf("staging (2a): this build's migration never reached its pause:\n%s", current.Output.String())
	}
	stop := make(chan struct{})
	bursts := wgBurst(previous, 64, stop)
	sightings := wgRetiredBuildSightings(builds.database, stop)
	time.Sleep(500 * time.Millisecond)
	release()
	queued := false
	if !wgUntil(30*time.Second, func() bool {
		queued = slices.ContainsFunc(wgWaiters(t, builds.database, "public.server_processes"), func(w wgWaiter) bool { return w.Mode == "AccessExclusiveLock" })
		return queued || wgMigrated(t, builds.database)
	}) {
		t.Fatalf("staging (2a): this build's migration neither committed nor queued on server_processes; waits: %+v", wgWaiters(t, builds.database, "public.server_processes"))
	}
	if queued {
		if !wgUntil(10*time.Second, func() bool {
			var held bool
			if err := builds.database.Pool.QueryRow(ctx, `
				select exists (
					select 1 from pg_locks w
					join pg_locks h on h.pid = w.pid
					join pg_stat_activity a on a.pid = w.pid
					where w.locktype = 'relation' and w.relation = 'public.server_processes'::regclass and not w.granted
						and h.locktype = 'relation' and h.relation = 'public.dashboard_builds'::regclass and h.granted
						and a.application_name = $1)`, previousApplication).Scan(&held); err != nil {
				t.Fatalf("read the retired-build reads' locks: %v", err)
			}
			return held
		}) {
			t.Fatalf("staging (2a): no retired-build read of the previous build held dashboard_builds while it queued behind the migration on server_processes")
		}
		t.Logf("staging (2a): the migration queued ACCESS EXCLUSIVE on server_processes, and a retired-build read holds dashboard_builds behind it")
	} else {
		t.Logf("staging (2a): the migration committed with the burst running and server_processes held ACCESS SHARE")
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var problems []string
	booted := current.healthy(t)
	time.Sleep(time.Second)
	close(stop)
	burst, seen := <-bursts, <-sightings
	t.Logf("the previous build's burst: %d live sockets, %d answered 5xx; retiredBuild's read seen running %d times", burst.sent, burst.serverErrors, seen)
	if seen == 0 {
		problems = append(problems, "no sample saw the previous build run retiredBuild's read: the burst never exercised the schedule")
	}
	if burst.serverErrors > 0 {
		problems = append(problems, fmt.Sprintf("%d of the previous build's live sockets answered 5xx", burst.serverErrors))
	}
	for _, line := range previous.logLines("could not read whether its page's build is retired") {
		problems = append(problems, "the previous build logged: "+strings.TrimSpace(line))
	}
	if booted != nil {
		return append(append(problems, "this build did not boot: "+booted.Error()),
			wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
	}
	problems = append(problems, wgBothWrite(t, builds, previous, current, issue, 5*time.Second)...)
	return append(problems, wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
}

// (2b): a heartbeat of the previous build (Registration.renew: its SELECT of server_processes,
// then its UPDATE) stands between the two while this tree's migration holds its table locks: the
// migration waits on its pause, after its lock, until the heartbeat's UPDATE queues behind it.
func wgRollHeartbeat(t *testing.T, binary twoBuildExecutable) []string {
	builds := newWGRoll(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.wgStartPrevious(t, previousApplication)
	builds.a = previous
	issue := wgIssue(t, previous)
	var instance string
	if err := builds.database.Pool.QueryRow(context.Background(), `select instance::text from server_processes`).Scan(&instance); err != nil {
		t.Fatalf("read the previous build's registration: %v", err)
	}
	release := wgHoldPause(t, builds.database)
	before := wgDeadlocks(t, builds.database)
	stop := make(chan struct{})
	loop := wgWriteLoop(previous, issue, "during", stop)
	current := builds.wgStartCurrent(t, binary)
	builds.b = current
	if !wgUntil(60*time.Second, func() bool { return wgPaused(t, builds.database) }) {
		t.Fatalf("staging (2b): this build's migration never reached its pause:\n%s", current.Output.String())
	}
	offset := len(previous.Output.String())
	if !wgUntil(15*time.Second, func() bool {
		return slices.ContainsFunc(wgWaiters(t, builds.database, "public.server_processes"), func(w wgWaiter) bool {
			return w.Mode == "RowExclusiveLock" && strings.Contains(w.Query, "update server_processes set heartbeat_at")
		})
	}) {
		t.Fatalf("staging (2b): no heartbeat of the previous build queued behind the migration's table lock; waits: %+v", wgWaiters(t, builds.database, "public.server_processes"))
	}
	released := time.Now()
	release()
	var problems []string
	booted := current.healthy(t)
	// Past the heartbeat's own 2 s bound, and the next beat 5 s on.
	if !wgUntil(15*time.Second, func() bool {
		var beat time.Time
		if err := builds.database.Pool.QueryRow(context.Background(), `select heartbeat_at from server_processes where instance = $1::uuid`, instance).Scan(&beat); err != nil {
			return false
		}
		return beat.After(released)
	}) {
		problems = append(problems, "the previous build's heartbeat did not stamp its row after the migration let it go")
	}
	close(stop)
	during := <-loop
	problems = append(append(problems, during.failures...), wgLost(t, builds, issue, during)...)
	for _, line := range strings.Split(previous.Output.String()[offset:], "\n") {
		if strings.Contains(line, "dispatch: server process heartbeat") {
			problems = append(problems, "the previous build logged a failed heartbeat: "+strings.TrimSpace(line))
		}
	}
	if booted != nil {
		return append(append(problems, "this build did not boot: "+booted.Error()),
			wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
	}
	problems = append(problems, wgBothWrite(t, builds, previous, current, issue, 5*time.Second)...)
	return append(problems, wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current})...)
}

// (2c): a second process of the previous build deregisters (DELETE FROM server_processes, whose
// server_processes_last_live trigger updates dashboard_builds) while this tree's migration holds
// its first table lock, and the first process of the previous build writes the issue throughout.
func wgRollDeregistration(t *testing.T, binary twoBuildExecutable) []string {
	builds := newWGRoll(t)
	dispatchSlots.reserve(t, 3)
	previous := builds.wgStartPrevious(t, previousApplication)
	builds.a = previous
	issue := wgIssue(t, previous)
	ctx := context.Background()
	var first string
	if err := builds.database.Pool.QueryRow(ctx, `select instance::text from server_processes`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	leaving := builds.wgStartPrevious(t, previousApplication+"-leaving")
	var instance, dashboardBuild string
	if err := builds.database.Pool.QueryRow(ctx, `select instance::text, dashboard_build from server_processes where instance <> $1::uuid`, first).Scan(&instance, &dashboardBuild); err != nil {
		t.Fatalf("read the leaving process's registration: %v", err)
	}
	var liveBefore *time.Time
	if err := builds.database.Pool.QueryRow(ctx, `select last_live_at from dashboard_builds where build = $1`, dashboardBuild).Scan(&liveBefore); err != nil {
		t.Fatalf("read the leaving process's dashboard build: %v", err)
	}
	release := wgHoldPause(t, builds.database)
	before := wgDeadlocks(t, builds.database)
	stop := make(chan struct{})
	loop := wgWriteLoop(previous, issue, "during", stop)
	current := builds.wgStartCurrent(t, binary)
	builds.b = current
	if !wgUntil(60*time.Second, func() bool { return wgPaused(t, builds.database) }) {
		t.Fatalf("staging (2c): this build's migration never reached its pause:\n%s", current.Output.String())
	}
	if err := leaving.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	isDelete := func(w wgWaiter) bool { return strings.Contains(w.Query, "delete from server_processes") }
	if !wgUntil(30*time.Second, func() bool {
		return slices.ContainsFunc(wgWaiters(t, builds.database, "public.server_processes"), isDelete) ||
			slices.ContainsFunc(wgWaiters(t, builds.database, "public.dashboard_builds"), isDelete)
	}) {
		t.Fatalf("staging (2c): the leaving process's deregistration never queued behind the migration; it logged:\n%s", leaving.Output.String())
	}
	release()
	var problems []string
	select {
	case <-leaving.Exited:
	case <-time.After(60 * time.Second):
		problems = append(problems, "the leaving process did not exit within 60 s of its SIGTERM")
	}
	if code := leaving.Cmd.ProcessState.ExitCode(); code != 0 {
		problems = append(problems, fmt.Sprintf("the leaving process exited %d", code))
	}
	for _, line := range leaving.logLines("deregister server process") {
		problems = append(problems, "the leaving process logged: "+strings.TrimSpace(line))
	}
	booted := current.healthy(t)
	var registered bool
	if err := builds.database.Pool.QueryRow(ctx, `select exists (select 1 from server_processes where instance = $1::uuid)`, instance).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	if registered {
		problems = append(problems, "the leaving process's row is still in server_processes")
	}
	var liveAfter *time.Time
	if err := builds.database.Pool.QueryRow(ctx, `select last_live_at from dashboard_builds where build = $1`, dashboardBuild).Scan(&liveAfter); err != nil {
		t.Fatal(err)
	}
	if liveAfter == nil || (liveBefore != nil && !liveAfter.After(*liveBefore)) {
		problems = append(problems, fmt.Sprintf("the deregistration did not stamp its dashboard build's last_live_at (before %v, after %v)", liveBefore, liveAfter))
	}
	close(stop)
	during := <-loop
	problems = append(append(problems, during.failures...), wgLost(t, builds, issue, during)...)
	if booted != nil {
		return append(append(problems, "this build did not boot: "+booted.Error()),
			wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current, "the leaving previous-build process": leaving})...)
	}
	problems = append(problems, wgBothWrite(t, builds, previous, current, issue, 5*time.Second)...)
	return append(problems, wgQuiet(t, builds, before, map[string]*dispatchProcess{"the previous build": previous, "this build": current, "the leaving previous-build process": leaving})...)
}

// The roll migrates under the previous build with no deadlock and no failed write, in each schedule
// of c-gate-retired staged with the previous build's own statements, and both builds then write
// one issue at once. Each schedule's control is this tree with that schedule's faulty migration,
// staged the same way, and must fail.
func TestWGAcceptTheRollMigratesUnderThePreviousBuild(t *testing.T) {
	t.Parallel()
	positive := func(name string, run func(t *testing.T) []string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if problems := run(t); len(problems) > 0 {
				t.Errorf("%d problems:\n%s", len(problems), strings.Join(problems, "\n"))
			}
		})
	}
	control := func(name string, run func(t *testing.T) []string) {
		t.Run("control: "+name, func(t *testing.T) {
			t.Parallel()
			problems := run(t)
			t.Logf("the control's problems (%d):\n%s", len(problems), strings.Join(problems, "\n"))
			if len(problems) == 0 {
				t.Errorf("the faulty migration passed this schedule: the check cannot see the fault it stands for")
			}
		})
	}
	head := func(t *testing.T) twoBuildExecutable { return currentTwoBuildExecutable(t) }
	positive("natural: this build's boot migrates while the previous build writes, reads and heartbeats", wgRollNatural)
	positive("(1) a previous-build owner_lock call paused mid-body across this build's migration", func(t *testing.T) []string {
		return wgRollPausedMidBody(t, head(t))
	})
	positive("(1) a previous-build owner_lock call sent while the mark is held, this build's migration", func(t *testing.T) []string {
		return wgRollBehindTheDrop(t, head(t))
	})
	control("(1) a migration that drops the three legacy objects", func(t *testing.T) []string {
		return wgRollBehindTheDrop(t, wgVariant(t, "drops-legacy-objects", wgDropsLegacyObjects(t)))
	})
	positive("(2a) retired-build reads across this build's migration, paused before its lock", func(t *testing.T) []string {
		return wgRollRetiredBuildReads(t, wgVariant(t, "paused-before-lock", wgPausedBeforeLock(t)))
	})
	control("(2a) ACCESS EXCLUSIVE on server_processes, then dashboard_builds", func(t *testing.T) []string {
		return wgRollRetiredBuildReads(t, wgVariant(t, "access-exclusive-order", wgAccessExclusiveOrder(t)))
	})
	positive("(2b) a heartbeat between its SELECT and UPDATE across this build's migration, paused after its lock", func(t *testing.T) []string {
		return wgRollHeartbeat(t, wgVariant(t, "paused-after-lock", wgPausedAfterLock(t)))
	})
	control("(2b) SHARE ROW EXCLUSIVE, then ACCESS EXCLUSIVE at a trigger drop", func(t *testing.T) []string {
		return wgRollHeartbeat(t, wgVariant(t, "trigger-drop-upgrade", wgTriggerDropUpgrade(t)))
	})
	positive("(2c) a deregistration across this build's migration, paused after its lock", func(t *testing.T) []string {
		return wgRollDeregistration(t, wgVariant(t, "paused-after-lock", wgPausedAfterLock(t)))
	})
	control("(2c) dashboard_builds locked before server_processes", func(t *testing.T) []string {
		return wgRollDeregistration(t, wgVariant(t, "dashboard-first", wgDashboardFirst(t)))
	})
}

// ───── (F) the guard's third window: a protocol-0 publish not yet registered ─

// wgThirdWindow is the window round 2 of #10292 (9a351e12) added to the gate retirement's guard:
// a protocol-0 build that published within the hour and has not left since.
const wgThirdWindow = `    union all
    select pg_catalog.format('dashboard_builds build %L (last_started_at %s, no departure since): window ends %s',
        build, last_started_at, last_started_at + interval '1 hour'), last_started_at + interval '1 hour'
    from public.dashboard_builds
    where owner_lock_protocol = 0 and last_started_at > pg_catalog.now() - interval '1 hour'
      and (last_live_at is null or last_live_at < last_started_at)
`

// wgTwoWindows is the gate retirement with the guard 99d01523 shipped: its first two windows only.
func wgTwoWindows(t *testing.T) string {
	sql := wgGateSQL(t)
	if !strings.Contains(sql, wgThirdWindow) {
		t.Fatalf("the gate retirement holds no third window as 9a351e12 wrote it:\n%s", wgThirdWindow)
	}
	return strings.Replace(sql, wgThirdWindow, "", 1)
}

// wgRegistryLock is processes.registryLock of the first-rollout build (edb69e0d7588), which its
// registration takes first (tryRegister).
const wgRegistryLock int64 = 0x4450524F43524547

// wgPublishWithoutRegistering has the protocol-0 build publish its dashboard on builds' database,
// which stands at the previous release's schema, and end before it registers: the test holds the
// registry's lock, which the build's registration waits for, kills the build there and lets the
// lock go. It answers the build id its publish recorded, which nothing has stamped as departed.
func wgPublishWithoutRegistering(t *testing.T, builds *twoBuilds, legacy previousBuild) string {
	t.Helper()
	ctx := context.Background()
	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, wgRegistryLock); err != nil {
		t.Fatalf("hold the registry's lock: %v", err)
	}
	options := builds.options(nil)
	options.WebDist = legacy.path("web")
	p := legacy.executable().start(t, builds.databaseURL(t)+"&application_name=wg-protocol-zero", options)
	if !wgUntil(120*time.Second, func() bool {
		select {
		case <-p.Exited:
			t.Fatalf("staging (F): the protocol-0 build exited before its registration waited on the registry's lock:\n%s", p.Output.String())
		default:
		}
		var waiting bool
		if err := builds.database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_locks where locktype = 'advisory' and not granted
				and classid::bigint = $1 and objid::bigint = $2 and objsubid = 1
				and database = (select oid from pg_database where datname = current_database()))`,
			wgRegistryLock>>32, wgRegistryLock&0xffffffff).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	}) {
		t.Fatalf("staging (F): the protocol-0 build's registration never waited on the registry's lock:\n%s", p.Output.String())
	}
	var build string
	if err := builds.database.Pool.QueryRow(ctx, `select build from dashboard_builds where owner_lock_protocol = 0 and commit = $1`, legacy.commit).Scan(&build); err != nil {
		t.Fatalf("staging (F): read the protocol-0 build's publish: %v\n%s", err, p.Output.String())
	}
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the protocol-0 build to exit once killed", p.Exited)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var registered int
	var departed, fresh bool
	if err := builds.database.Pool.QueryRow(ctx, `
		select (select count(*) from server_processes where owner_lock_protocol = 0),
			last_live_at is not null, last_started_at > now() - interval '5 minutes'
		from dashboard_builds where build = $1`, build).Scan(&registered, &departed, &fresh); err != nil {
		t.Fatal(err)
	}
	if registered != 0 || departed || !fresh {
		t.Fatalf("staging (F): the protocol-0 build left %d registered rows, departed %t, published within 5 minutes %t; want 0, false, true", registered, departed, fresh)
	}
	t.Logf("staging (F): the protocol-0 build %s published dashboard build %s and was killed before it registered", shortCommit(legacy.commit), build)
	return build
}

// wgRefusedNaming answers why current's boot did not refuse to retire the gate naming build in the
// third window's words: it served, it exited otherwise than 1, its log lacks a line, or the
// migration applied.
func wgRefusedNaming(t *testing.T, builds *twoBuilds, current *dispatchProcess, build string) []string {
	t.Helper()
	if err := current.healthy(t); err == nil {
		problems := []string{"this build migrated and served over a protocol-0 build that published within the hour and has not registered"}
		if wgMigrated(t, builds.database) {
			problems = append(problems, "the gate retirement is applied")
		}
		return problems
	}
	var problems []string
	if code := current.Cmd.ProcessState.ExitCode(); code != 1 {
		problems = append(problems, fmt.Sprintf("this build exited %d, want 1", code))
	}
	output := current.Output.String()
	for _, want := range []string{
		"dispatch: migrate database",
		"cannot retire the owner lock gate: builds at owner-lock protocol 0 can still return.",
		"dashboard_builds build '" + build + "' (last_started_at ",
		"no departure since): window ends ",
	} {
		if !strings.Contains(output, want) {
			problems = append(problems, fmt.Sprintf("this build's output lacks %q", want))
		}
	}
	if wgMigrated(t, builds.database) {
		problems = append(problems, "the gate retirement is applied")
	}
	if len(problems) > 0 {
		problems = append(problems, "this build's output:\n"+output)
	}
	return problems
}

// The guard's third window, with the first-rollout build's own publish: a protocol-0 build that
// published within the hour and has not registered holds the migration off, and this build's boot
// refuses naming that build; the same publish aged past the hour does not. The control is this tree
// with 99d01523's guard, which has no third window: it migrates over the fresh publish.
func TestWGAcceptTheGateRetirementWaitsOutAProtocolZeroPublish(t *testing.T) {
	t.Parallel()
	t.Run("a publish within the hour, not registered: the migration refuses and names it", func(t *testing.T) {
		t.Parallel()
		builds := newWGRoll(t)
		build := wgPublishWithoutRegistering(t, builds, openFirstRolloutBuild(t))
		current := builds.wgStartCurrent(t, builds.executable)
		if problems := wgRefusedNaming(t, builds, current, build); len(problems) > 0 {
			t.Errorf("%d problems:\n%s", len(problems), strings.Join(problems, "\n"))
		}
	})
	t.Run("a publish beyond the hour, not registered: the migration applies", func(t *testing.T) {
		t.Parallel()
		builds := newWGRoll(t)
		build := wgPublishWithoutRegistering(t, builds, openFirstRolloutBuild(t))
		if _, err := builds.database.Pool.Exec(context.Background(), `
			update dashboard_builds set last_started_at = now() - interval '61 minutes'
			where build = $1`, build); err != nil {
			t.Fatalf("age the publish past the hour: %v", err)
		}
		current := builds.wgStartCurrent(t, builds.executable)
		if err := current.healthy(t); err != nil {
			t.Fatalf("this build did not boot over a protocol-0 publish 61 minutes old: %v", err)
		}
		if !wgMigrated(t, builds.database) {
			t.Errorf("this build serves without the gate retirement applied")
		}
		if problems := wgRefusedNaming(t, builds, current, build); len(problems) == 0 {
			t.Errorf("the refusal check passed a boot that migrated: it cannot tell a refusal from a boot")
		}
	})
	t.Run("control: 99d01523's guard, with two windows, over a publish within the hour", func(t *testing.T) {
		t.Parallel()
		builds := newWGRoll(t)
		build := wgPublishWithoutRegistering(t, builds, openFirstRolloutBuild(t))
		current := builds.wgStartCurrent(t, wgVariant(t, "two-windows", wgTwoWindows(t)))
		problems := wgRefusedNaming(t, builds, current, build)
		t.Logf("the control's problems (%d):\n%s", len(problems), strings.Join(problems, "\n"))
		if len(problems) == 0 {
			t.Errorf("99d01523's guard refused the fresh publish: the row cannot see the window round 2 added")
		}
	})
}

// ───── (E) the rollback ─────────────────────────────────────────────────────

// wgStartsAndWrites starts binary alone on builds' database, serving web, and answers why it does
// not serve: it did not start, it registered another owner lock protocol than this tree's, or one
// of its owner-lock writes on issue failed.
func wgStartsAndWrites(t *testing.T, builds *twoBuilds, binary twoBuildExecutable, web, issue string) []string {
	t.Helper()
	options := builds.options(nil)
	options.WebDist = web
	p := binary.start(t, builds.databaseURL(t)+"&application_name=wg-rollback", options)
	if err := p.healthy(t); err != nil {
		return []string{"it did not start: " + err.Error()}
	}
	defer stop(t, p)
	var problems []string
	if protocol := registeredOwnerLockProtocol(t, builds.database, p, "rolled-back build"); protocol != store.OwnerLockProtocol {
		problems = append(problems, fmt.Sprintf("it registered owner lock protocol %d, want %d", protocol, store.OwnerLockProtocol))
	}
	var published bool
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from dashboard_builds where commit = $1 and owner_lock_protocol = $2 and last_started_at > now() - interval '5 minutes')`,
		binary.stamp, store.OwnerLockProtocol).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if !published {
		problems = append(problems, "it did not publish its dashboard build at owner lock protocol 1 as it started")
	}
	for _, write := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPatch, "/api/v1/issues/" + issue, `{"labels_add":["after-rollback"]}`, http.StatusOK},
		{http.MethodPost, "/api/v1/issues/" + issue + "/comments", `{"body":"After the rollback."}`, http.StatusCreated},
		{http.MethodPut, "/api/v1/me/issues/" + issue + "/state", `{"pinned":true}`, http.StatusOK},
		{http.MethodPatch, "/api/v1/issues/" + issue, `{"title":"Retitled after the rollback"}`, http.StatusOK},
	} {
		if answer := p.send(t, write.method, write.path, write.body, asUser(dispatchTestLogin)); answer.status != write.status {
			problems = append(problems, fmt.Sprintf("%s %s answered %s, want %d", write.method, write.path, answer, write.status))
		}
	}
	labels := wgLabels(t, builds.database, issue)
	if !slices.Contains(labels, "before-rollback") || !slices.Contains(labels, "after-rollback") {
		problems = append(problems, fmt.Sprintf("the issue holds the labels %v, want this tree's and the rolled-back build's", labels))
	}
	for _, line := range wgFaultLines(p.Output.String(), 0) {
		problems = append(problems, "it logged: "+line)
	}
	return problems
}

// The rollback to the previous release still starts: once this tree has migrated the database,
// served and written, and stopped, the previous release starts alone on it, registers and
// publishes at owner lock protocol 1, and its owner-lock writes on what this tree wrote answer.
// The control starts the first-rollout build, below the rollback floor, the same way: it must not
// start.
func TestWGAcceptTheRollbackToThePreviousReleaseStarts(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	current := builds.startNamed(t, false, currentApplication)
	project := uniqueProjectKey(t, "WGB")
	current.createProject(t, project, "Rollback")
	issue, _ := current.createIssueIn(t, project, "Written before the rollback", "A spec.\n")
	current.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"labels_add":["before-rollback"]}`, http.StatusOK)
	current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"Before the rollback."}`, http.StatusCreated)
	stop(t, current)
	if problems := wgStartsAndWrites(t, builds, builds.build.executable(), builds.build.path("web"), issue); len(problems) > 0 {
		t.Errorf("the rollback to the %s does not serve:\n%s", builds.previousName(), strings.Join(problems, "\n"))
	}
	t.Run("control: a build below the rollback floor", func(t *testing.T) {
		legacy := openFirstRolloutBuild(t)
		problems := wgStartsAndWrites(t, builds, legacy.executable(), legacy.path("web"), issue)
		t.Logf("the control's problems (%d):\n%s", len(problems), strings.Join(problems, "\n"))
		if len(problems) == 0 {
			t.Errorf("the start check passed the first-rollout build, which the database refuses")
		}
	})
}

// api is imported for IssuePatchApplicationName, which previousWriters and currentWriters name.
var _ = api.IssuePatchApplicationName
