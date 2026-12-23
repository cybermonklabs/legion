//go:build taskprogressroll

// These rows run two stamped builds on a database they migrated in production's order. The old
// build is the captured main, never a moving release. The source is seeded by a fixture hook,
// not by a version writer of the old build: its own startup reconciliation writes the old count.
// Neither reconciliation writes a version. The shared harness is untagged so either this bare
// tag or twobuild can use it (TaggedFilter in tools/bazelci/configurations/tagged.go), and the
// two-build lane leaves these rows out by their own tag.
//
// The rows run this checkout's own commit, built and stamped by scripts/build-dispatch-build.sh,
// beside the build of main at taskProgressCapturedMain, whose reader counted a box that opens a
// heading as a task, and no other: each fails a DISPATCH_PREVIOUS_BUILD of another commit and a
// DISPATCH_CURRENT_BUILD that is not of the commit `git rev-parse HEAD` names. They drive the
// head's task progress worker through its test hooks (taskProgressWorkerPath). From
// packages/envoy:
//
//	bash scripts/build-dispatch-build.sh --commit f6e969538d9747d457ad3cf40e39593b7e7e07c6 --out "$TMPDIR/dispatch-pinned"
//	bash scripts/build-dispatch-build.sh --commit "$(git rev-parse HEAD)" --out "$TMPDIR/dispatch-head"
//	DISPATCH_PREVIOUS_BUILD="$TMPDIR/dispatch-pinned" DISPATCH_CURRENT_BUILD="$TMPDIR/dispatch-head" \
//	  go test -tags 'twobuild taskprogressroll' -count=1 -timeout 30m -v \
//	  -run '^TestTaskProgress(RuleUpgradeFromCapturedMain|LateOldReconciliationDuringRollout)$' ./cmd/dispatch
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const taskProgressCapturedMain = "f6e969538d9747d457ad3cf40e39593b7e7e07c6"
const taskProgressWorkerPath = "/api/v1/issues/_test/task-progress-worker"
const taskProgressRecountLine = `msg="dispatch: reconciled issue task progress"`

// The pinned old process counts a stored heading box as 1/1 at the latest version. Once it has
// stopped, the head's boot round must replace that already-current-version count with 0/0 and
// this rule's stamp, without appending a version or changing a byte of its markdown.
func TestTaskProgressRuleUpgradeFromCapturedMain(t *testing.T) {
	t.Parallel()
	roll, head := taskProgressRoll(t)
	old := roll.startPrevious(t, nil)
	oldInstance := taskProgressActor(t, roll.database, old, roll.build.commit)
	project := uniqueProjectKey(t, "TPU")
	old.createProject(t, project, "Task progress upgrade")
	key, artifact := old.createIssueIn(t, project, "A captured-main count", "- [ ] ordinary task\n")
	stopTaskProgressActor(t, roll.database, old, oldInstance)

	source := taskProgressHeadingSource(t, head)
	// All serving processes are stopped. This is the head test binary's fixture hook, not an
	// old-build version writer and not a reconciliation.
	seeder := docs.New(docs.Deps{Store: roll.database, Dedicated: storetest.Dedicated(t, roll.database.Pool), Events: events.NewBroker(), Settle: time.Hour})
	version, seedErr := seeder.SeedStoredVersionForTest(testwait.Context(t), artifact, source, nil, docs.SeedUncounted)
	shutdownErr := seeder.Shutdown(testwait.Context(t))
	if seedErr != nil || shutdownErr != nil {
		t.Fatalf("SeedStoredVersionForTest(SeedUncounted): %v; shut fixture service down: %v", seedErr, shutdownErr)
	}
	before := readTaskProgressVersion(t, roll.database, key)
	if before.Artifact != artifact || before.Latest != version.Number || before.Markdown != source {
		t.Fatalf("the fixture hook stored %+v, want artifact %s version %d markdown %q", before, artifact, version.Number, source)
	}
	uncounted := readTaskProgressTuple(t, roll.database, key)
	if uncounted.Done != -1 || uncounted.Total != -1 || uncounted.Version != -1 {
		t.Fatalf("the fixture's count is %+v, want all three columns null", uncounted)
	}
	t.Logf("seed actor=head test binary hook=SeedStoredVersionForTest mode=uncounted issue=%s version=%+v tuple=%+v", key, before, uncounted)

	old = roll.startPrevious(t, nil)
	oldInstance = taskProgressActor(t, roll.database, old, roll.build.commit)
	oldTuple := awaitOldTaskProgress(t, roll.database, old, key, before.Latest)
	requireTaskProgressAPI(t, old, key, "1/1", "")
	requireTaskProgressVersion(t, roll.database, key, before)
	t.Logf("count actor=old reconcileTaskProgressBatch instance=%s pid=%d tuple=%+v log=%q", oldInstance, old.Cmd.Process.Pid, oldTuple, old.logLines(taskProgressRecountLine))
	stopTaskProgressActor(t, roll.database, old, oldInstance)

	current := roll.startCurrent(t, nil)
	instance := taskProgressActor(t, roll.database, current, head.commit)
	boot := testwait.Until(t, "the head's boot reconciliation to finish", func() (docs.TaskProgressWorkerState, bool) {
		state := taskProgressState(t, current)
		return state, state.BootDone
	})
	if boot.LastRound == nil || boot.LastRound.DriftLeft {
		t.Fatalf("the boot barrier reports %+v, want a completed round with no drift", boot)
	}
	requireHeadTaskProgress(t, roll.database, key, before.Latest)
	requireTaskProgressAPI(t, current, key, "null", "")
	requireTaskProgressVersion(t, roll.database, key, before)
	t.Logf("count actor=head boot instance=%s pid=%d barrier=%s tuple=%+v unchanged_version=%+v", instance, current.Cmd.Process.Pid, jsonBody(t, boot), readTaskProgressTuple(t, roll.database, key), before)
	stopTaskProgressActor(t, roll.database, current, instance)
}

// A real old process writes a late 1/1 during a rollout while the head's worker is paused. The
// uncounted version the fixture hook stored owed the issue at its commit (task_progress_owed) and
// notified the head, which takes the notification once it is resumed; a resume runs no round of
// its own. While the paused worker leaves the late count standing, both present issue reads answer
// it, and the head's read at a cut counts the version at the cut again: the late count names the
// latest version, but no stamp vouches for it, since the old build stamps nothing and the stamp
// the head's create wrote still names version 1. The round the resumed pass runs must correct the
// old process's count while the old process still serves. That round serves the old process's
// registration too, so it does not show which wake ran it: the registration's insert into
// server_processes notified the registry's membership (processes.MembershipChannel, migration
// 20261222175300) while the worker was paused, and a membership signal earns a round as an owed
// one does. Once that round has run, a second uncounted version, stored while the worker is paused
// again and the old process still serves, owes the issue again, and only its owed notification can
// run the round that counts it: no membership change is pending, and the last round left no drift,
// so no retry is due. The old process's normal drain and deregistration, which notify the
// registry's membership, then wake another round with no drift.
//
// Control: with the read at a cut trusting every stored count that names the version at the cut
// (the stamp test left out of api's tasksAtTheCutStatement), that read answers the late 1/1 and
// this test fails on it.
//
// Control: configureWakes leaving the task progress loop's owed wake nil (`var
// taskProgressOwedWake <-chan struct{}` in startup_wakes.go): the resumed pass still runs the round
// that corrects the late count, on the old process's registration, but the second version's
// notification wakes nothing, and the row fails 30 s before the test binary's deadline, waiting for
// the round that counts that version.
func TestTaskProgressLateOldReconciliationDuringRollout(t *testing.T) {
	t.Parallel()
	roll, head := taskProgressRoll(t)
	// The head and the old process serve at once.
	dispatchSlots.reserve(t, 2)
	current := roll.startCurrent(t, nil)
	instance := taskProgressActor(t, roll.database, current, head.commit)
	project := uniqueProjectKey(t, "TPL")
	current.createProject(t, project, "Late task progress")
	key, artifact := current.createIssueIn(t, project, "A late captured-main count", "- [ ] ordinary task\n")
	booted := testwait.Until(t, "the head's boot reconciliation to finish", func() (docs.TaskProgressWorkerState, bool) {
		state := taskProgressState(t, current)
		return state, state.BootDone
	})
	requireHeadTaskProgressCount(t, roll.database, key, 0, 1, 1)
	requireTaskProgressOwed(t, roll.database, key, false)
	paused := taskProgressControl(t, current, http.MethodPut)
	if paused.Pause != docs.TaskProgressPaused || !paused.BootDone || paused.LastRound == nil || paused.LastRound.DriftLeft {
		t.Fatalf("pause acknowledged %+v, want a completed boot and a held, drift-free worker", paused)
	}
	headWrites := len(current.logLines(taskProgressRecountLine))
	source := taskProgressHeadingSource(t, head)
	seeded := seedUncountedTaskProgress(t, current, artifact, source)
	before := readTaskProgressVersion(t, roll.database, key)
	if before.Artifact != artifact || before.Latest != seeded || before.Latest != 2 || before.Markdown != source {
		t.Fatalf("the fixture hook stored %+v, want artifact %s version 2 markdown %q", before, artifact, source)
	}
	uncounted := readTaskProgressTuple(t, roll.database, key)
	if uncounted.Done != -1 || uncounted.Total != -1 || uncounted.Version != -1 || uncounted.Stamped != 1 {
		t.Fatalf("the uncounted fixture's tuple is %+v, want null count columns and the stale version-1 stamp", uncounted)
	}
	requireTaskProgressOwed(t, roll.database, key, true)
	t.Logf("seed actor=head hook=POST artifacts/%s/_test/stored-version mode=uncounted boot_barrier=%s pause_barrier=%s tuple=%+v version=%+v owed=true", artifact, jsonBody(t, booted), jsonBody(t, paused), uncounted, before)

	old := roll.startPrevious(t, nil)
	oldInstance := taskProgressActor(t, roll.database, old, roll.build.commit)
	late := awaitOldTaskProgress(t, roll.database, old, key, before.Latest)
	if state := taskProgressState(t, current); state.Pause != docs.TaskProgressPaused || state.Rounds != paused.Rounds {
		t.Fatalf("the head advanced while paused: %+v, pause was %+v", state, paused)
	}
	if writes := len(current.logLines(taskProgressRecountLine)); writes != headWrites {
		t.Fatalf("the head logged %d recount writes while paused, had %d", writes, headWrites)
	}
	requireTaskProgressAPI(t, old, key, "1/1", "")
	requireTaskProgressAPI(t, current, key, "1/1", "")
	requireTaskProgressVersion(t, roll.database, key, before)
	requireTaskProgressOwed(t, roll.database, key, true)
	var cut time.Time
	if err := roll.database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatalf("read the database's cut while the late count stands: %v", err)
	}
	requireTaskProgressAPI(t, current, key, "null", "?as_of="+url.QueryEscape(cut.UTC().Format(time.RFC3339Nano)))
	if stands := readTaskProgressTuple(t, roll.database, key); stands != late {
		t.Fatalf("the stored count is %+v after the read at a cut, want the late count %+v still standing", stands, late)
	}
	t.Logf("late count actor=old reconcileTaskProgressBatch instance=%s pid=%d tuple=%+v log=%q as_of=%s", oldInstance, old.Cmd.Process.Pid, late, old.logLines(taskProgressRecountLine), cut.Format(time.RFC3339Nano))

	resumed := taskProgressControl(t, current, http.MethodDelete)
	if resumed.Pause != docs.TaskProgressRunning {
		t.Fatalf("resume answered %+v, want an unpaused worker", resumed)
	}
	corrected := awaitTaskProgressOwed(t, current, paused.Rounds)
	requireHeadTaskProgress(t, roll.database, key, before.Latest)
	requireTaskProgressVersion(t, roll.database, key, before)
	requireTaskProgressOwed(t, roll.database, key, false)
	if got := taskProgressActor(t, roll.database, old, roll.build.commit); got != oldInstance {
		t.Fatalf("the old process's instance changed from %s to %s during correction", oldInstance, got)
	}
	requireTaskProgressAPI(t, current, key, "null", "")
	requireTaskProgressAPI(t, old, key, "null", "")
	var listed []displaymodel.IssueSummary
	list := getJSON(t, current, "/api/v1/issues?project="+url.QueryEscape(project), &listed)
	if len(listed) != 1 || listed[0].Key != key || listed[0].Progress.Tasks != nil {
		t.Fatalf("current list after the correction: %s, want just %s with progress.tasks null", list, key)
	}
	t.Logf("correction actor=head instance=%s pid=%d owed_barrier=%s tuple=%+v old_still_live=%s list=%s unchanged_version=%+v", instance, current.Cmd.Process.Pid, jsonBody(t, corrected), readTaskProgressTuple(t, roll.database, key), oldInstance, list, before)

	// The round above served the old process's registration, and the old process still serves. A
	// second uncounted version, stored while the worker is paused again, owes the issue again; with
	// no membership change pending and no retry due, only that version's owed notification can run
	// the round that counts it.
	repaused := taskProgressControl(t, current, http.MethodPut)
	if repaused.Pause != docs.TaskProgressPaused || repaused.LastRound == nil || repaused.LastRound.DriftLeft {
		t.Fatalf("the second pause acknowledged %+v, want a held worker whose last round left no drift", repaused)
	}
	if number := seedUncountedTaskProgress(t, current, artifact, source); number != before.Latest+1 {
		t.Fatalf("the fixture hook stored version %d, want version %d", number, before.Latest+1)
	}
	second := readTaskProgressVersion(t, roll.database, key)
	if second.Artifact != artifact || second.Latest != before.Latest+1 || second.Rows != before.Rows+1 || second.Markdown != source {
		t.Fatalf("the fixture hook stored %+v, want artifact %s version %d of %d rows, markdown %q", second, artifact, before.Latest+1, before.Rows+1, source)
	}
	if recount := readTaskProgressTuple(t, roll.database, key); recount.Done != -1 || recount.Total != -1 || recount.Version != -1 || recount.Stamped != before.Latest {
		t.Fatalf("the second uncounted fixture's tuple is %+v, want null count columns and the head's version-%d stamp", recount, before.Latest)
	}
	requireTaskProgressOwed(t, roll.database, key, true)
	if again := taskProgressControl(t, current, http.MethodDelete); again.Pause != docs.TaskProgressRunning {
		t.Fatalf("the second resume answered %+v, want an unpaused worker", again)
	}
	recounted := awaitTaskProgressOwed(t, current, repaused.Rounds)
	requireHeadTaskProgress(t, roll.database, key, second.Latest)
	requireTaskProgressVersion(t, roll.database, key, second)
	requireTaskProgressOwed(t, roll.database, key, false)
	if got := taskProgressActor(t, roll.database, old, roll.build.commit); got != oldInstance {
		t.Fatalf("the old process's instance changed from %s to %s during the owed recount", oldInstance, got)
	}
	t.Logf("owed recount actor=head instance=%s pid=%d pause_barrier=%s owed_barrier=%s tuple=%+v version=%+v old_still_live=%s", instance, current.Cmd.Process.Pid, jsonBody(t, repaused), jsonBody(t, recounted), readTaskProgressTuple(t, roll.database, key), second, oldInstance)

	// The round count before the old process's deregistration, which notifies the registry's
	// membership and so wakes the round the next barrier waits for.
	last := taskProgressState(t, current)
	stopTaskProgressActor(t, roll.database, old, oldInstance)
	final := awaitTaskProgressOwed(t, current, last.Rounds)
	requireHeadTaskProgress(t, roll.database, key, second.Latest)
	requireTaskProgressVersion(t, roll.database, key, second)
	var drift bool
	if err := roll.database.Pool.QueryRow(testwait.Context(t), `select exists(select 1 from issues i where `+docs.TaskProgressDrift+`)`).Scan(&drift); err != nil || drift {
		t.Fatalf("after the round the old process's deregistration woke drift=%t (%v), want none", drift, err)
	}
	t.Logf("old drained and deregistered instance=%s final_head_round=%s tuple=%+v unchanged_version=%+v", oldInstance, jsonBody(t, final), readTaskProgressTuple(t, roll.database, key), second)
	stopTaskProgressActor(t, roll.database, current, instance)
}

// taskProgressRoll opens both complete build directories. The baseline is a fixed full SHA and
// the head is exactly the checkout the run manifest supplies. An absent variable follows
// openBuild's skip convention; a supplied but wrong build fails, never skips. Both processes use
// these stamped binaries, including the later side of laneDatabase's old-then-new migration.
func taskProgressRoll(t *testing.T) (*twoBuilds, previousBuild) {
	t.Helper()
	old := openBuild(t, previousBuildVariable, "--commit "+taskProgressCapturedMain)
	head := openBuild(t, "DISPATCH_CURRENT_BUILD", "--commit HEAD")
	if old.commit != taskProgressCapturedMain {
		t.Fatalf("DISPATCH_PREVIOUS_BUILD COMMIT=%q, require pinned captured main %s; do not substitute the previous release", old.commit, taskProgressCapturedMain)
	}
	checkout := defectsCheckoutCommit(t)
	if head.commit != checkout || len(head.commit) != 40 || head.commit == old.commit {
		t.Fatalf("DISPATCH_CURRENT_BUILD COMMIT=%q, require exact head checkout %s, distinct from baseline %s", head.commit, checkout, old.commit)
	}
	for _, build := range []previousBuild{old, head} {
		binary, err := os.Open(build.path("envoy-dispatch"))
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.New()
		_, copied := io.Copy(digest, binary)
		closed := binary.Close()
		if copied != nil || closed != nil {
			t.Fatalf("hash %s: %v; close: %v", build.dir, copied, closed)
		}
		t.Logf("run manifest build_dir=%s COMMIT=%s envoy-dispatch_sha256=%x", build.dir, build.commit, digest.Sum(nil))
	}
	current := head.executable()
	database := laneDatabase(t, "task progress roll from "+old.dir+" to "+head.dir, old.executable(), current)
	roll := &twoBuilds{dispatchPair: newPairOn(t, database), build: old, executable: current}
	requireEarlierBuildFirst(t, roll.database, old.commit)
	return roll, head
}

func taskProgressHeadingSource(t *testing.T, head previousBuild) string {
	t.Helper()
	bytes, err := os.ReadFile(head.path("pmdoc", "testdata", "corpus", "task-heading-box-atx.md"))
	if err != nil {
		t.Fatalf("read the head's exact task-heading-box-atx source: %v", err)
	}
	if string(bytes) != "- # [x] words\n" {
		t.Fatalf("task-heading-box-atx source is %q, want the captured heading-box bytes", bytes)
	}
	return string(bytes)
}

// seedUncountedTaskProgress stores markdown as a new version of artifact through process's fixture
// hook, which counts nothing (docs.SeedUncounted), and answers the version's number. The version's
// insert owes its issue the count at its commit and notifies docs.TaskProgressOwedChannel.
func seedUncountedTaskProgress(t *testing.T, process *dispatchProcess, artifact, markdown string) int {
	t.Helper()
	body := process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/_test/stored-version",
		jsonBody(t, map[string]any{"markdown": markdown, "task_progress": "uncounted"}), http.StatusOK)
	var seeded struct {
		Version model.Version `json:"version"`
	}
	if err := json.Unmarshal(body, &seeded); err != nil {
		t.Fatalf("decode the fixture hook: %v: %s", err, body)
	}
	return seeded.Version.Number
}

// taskProgressActor reads identity, not completion. A successful /healthz must name the stamped
// serving commit and the registry must name exactly one live instance of that commit. The count
// tuple, worker barriers and the old process's reconciliation log establish count provenance.
func taskProgressActor(t *testing.T, database *store.Store, process *dispatchProcess, commit string) string {
	t.Helper()
	if reported := defectsServerCommit(t, process); reported != commit {
		t.Fatalf("pid=%d /healthz commit=%q, want stamped build %s", process.Cmd.Process.Pid, reported, commit)
	}
	instances := testwait.Until(t, "the stamped process to register", func() ([]string, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("process %s exited before identity could be read:\n%s", commit, process.Output.String())
		default:
		}
		var found []string
		if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(instance::text order by instance), '{}') from server_processes where commit = $1`, commit).Scan(&found); err != nil {
			t.Fatalf("read process identity: %v", err)
		}
		if len(found) > 1 {
			t.Fatalf("commit %s has %d instances, want the one process this row started: %v", commit, len(found), found)
		}
		return found, len(found) == 1
	})
	t.Logf("serving actor commit=%s instance=%s pid=%d health_commit=%s", commit, instances[0], process.Cmd.Process.Pid, commit)
	return instances[0]
}

func stopTaskProgressActor(t *testing.T, database *store.Store, process *dispatchProcess, instance string) {
	t.Helper()
	stop(t, process)
	var remains bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists(select 1 from server_processes where instance = $1::uuid)`, instance).Scan(&remains); err != nil || remains {
		t.Fatalf("after normal drain instance %s remains=%t (%v), want deregistered", instance, remains, err)
	}
	t.Logf("normal drain deregistered instance=%s pid=%d", instance, process.Cmd.Process.Pid)
}

type taskProgressTuple struct {
	Done, Total, Version, Stamped int
	Rule                          string
}

func readTaskProgressTuple(t *testing.T, database *store.Store, key string) taskProgressTuple {
	t.Helper()
	var tuple taskProgressTuple
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(i.tasks_done, -1), coalesce(i.tasks_total, -1), coalesce(i.tasks_version, -1),
		       coalesce(r.counted_version, -1), coalesce(r.rule, '')
		from issues i left join issue_task_progress_rules r on r.issue_key = i.key where i.key = $1
	`, key).Scan(&tuple.Done, &tuple.Total, &tuple.Version, &tuple.Stamped, &tuple.Rule); err != nil {
		t.Fatalf("read stored count and stamp of %s: %v", key, err)
	}
	return tuple
}

func awaitOldTaskProgress(t *testing.T, database *store.Store, old *dispatchProcess, key string, version int) taskProgressTuple {
	t.Helper()
	tuple := testwait.Until(t, "the old process's real startup reconciliation to store 1/1", func() (withOutput[taskProgressTuple], bool) {
		got := readTaskProgressTuple(t, database, key)
		return readWith(got, old.Output), got.Done == 1 && got.Total == 1 && got.Version == version
	}).read
	if tuple.Stamped == version {
		t.Fatalf("the old count unexpectedly has a stamp at version %d: %+v", version, tuple)
	}
	old.awaitLog(t, taskProgressRecountLine, "issues=1")
	return tuple
}

func requireHeadTaskProgress(t *testing.T, database *store.Store, key string, version int) {
	t.Helper()
	requireHeadTaskProgressCount(t, database, key, 0, 0, version)
}

func requireHeadTaskProgressCount(t *testing.T, database *store.Store, key string, done, total, version int) {
	t.Helper()
	want := taskProgressTuple{Done: done, Total: total, Version: version, Stamped: version, Rule: docs.TaskProgressRule}
	if got := readTaskProgressTuple(t, database, key); got != want {
		t.Fatalf("stored tuple for %s = %+v, want %+v", key, got, want)
	}
}

type taskProgressVersion struct {
	Artifact     string
	Latest, Rows int
	Markdown     string
}

func readTaskProgressVersion(t *testing.T, database *store.Store, key string) taskProgressVersion {
	t.Helper()
	var version taskProgressVersion
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select a.id::text, (select max(number) from artifact_versions where artifact_id = a.id),
		       (select count(*) from artifact_versions where artifact_id = a.id),
		       (select markdown from artifact_versions where artifact_id = a.id order by number desc limit 1)
		from artifacts a where a.issue_key = $1 and a.is_primary
	`, key).Scan(&version.Artifact, &version.Latest, &version.Rows, &version.Markdown); err != nil {
		t.Fatalf("read exact version evidence of %s: %v", key, err)
	}
	return version
}

func requireTaskProgressVersion(t *testing.T, database *store.Store, key string, before taskProgressVersion) {
	t.Helper()
	if after := readTaskProgressVersion(t, database, key); after != before {
		t.Fatalf("recount changed document/version/row count/markdown: after %+v, before %+v", after, before)
	}
}

func requireTaskProgressAPI(t *testing.T, process *dispatchProcess, key, want, query string) {
	t.Helper()
	var issue struct {
		Key      string              `json:"key"`
		Progress model.IssueProgress `json:"progress"`
	}
	body := getJSON(t, process, "/api/v1/issues/"+key+query, &issue)
	got := "null"
	if tasks := issue.Progress.Tasks; tasks != nil {
		got = fmt.Sprintf("%d/%d", tasks.Done, tasks.Total)
	}
	if issue.Key != key || got != want || !strings.Contains(string(body), `"tasks":`) {
		t.Fatalf("pid=%d GET issue %s%s tasks=%s, want %s: %s", process.Cmd.Process.Pid, key, query, got, want, body)
	}
	t.Logf("api actor_pid=%d issue=%s query=%q progress.tasks=%s", process.Cmd.Process.Pid, key, query, got)
}

func taskProgressState(t *testing.T, process *dispatchProcess) docs.TaskProgressWorkerState {
	t.Helper()
	var state docs.TaskProgressWorkerState
	getJSON(t, process, taskProgressWorkerPath, &state)
	return state
}

func taskProgressControl(t *testing.T, process *dispatchProcess, method string) docs.TaskProgressWorkerState {
	t.Helper()
	body := process.call(t, method, taskProgressWorkerPath+"/pause", "", http.StatusOK)
	var state docs.TaskProgressWorkerState
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode %s task progress pause: %v: %s", method, err, body)
	}
	return state
}

func awaitTaskProgressOwed(t *testing.T, process *dispatchProcess, after int) docs.TaskProgressWorkerState {
	t.Helper()
	state := testwait.Until(t, "the head to complete a woken reconciliation round", func() (docs.TaskProgressWorkerState, bool) {
		state := taskProgressState(t, process)
		return state, state.Rounds > after
	})
	if state.LastRound == nil || state.LastRound.Cause != docs.TaskProgressOwed || state.LastRound.DriftLeft {
		t.Fatalf("after round %d the worker completed %+v, require the owed cause and no remaining drift", after, state)
	}
	return state
}

// requireTaskProgressOwed fails unless task_progress_owed holds the issue key exactly when owed.
func requireTaskProgressOwed(t *testing.T, database *store.Store, key string, owed bool) {
	t.Helper()
	var holds bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists(select 1 from task_progress_owed where issue_key = $1)`, key).Scan(&holds); err != nil {
		t.Fatalf("read whether %s is owed its task count: %v", key, err)
	}
	if holds != owed {
		t.Fatalf("task_progress_owed holds %s: %t, want %t", key, holds, owed)
	}
}
