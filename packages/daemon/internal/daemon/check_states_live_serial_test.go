//go:build e2e

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The case group serial-less-completion (scripts/e2e/docs/check-states/serial-less-completion.md):
// a tester's completion of testing whose test record carries no check states serial, as every test
// record this Dispatch writes holds it, so its verdict decides the move. Each row runs on issues of
// its own, none of whose pull requests opens at Dispatch, in this order:
//
//   - refusal: on its first issue the tester is the driver, registered over the daemon's routes on
//     this build's plugin contract (playTester), which posts the completion to the daemon's route as
//     the `legion` tool posts one. Its completion with no verdict is answered 400
//     TESTER_VERDICT_REQUIRED (refused) and records nothing (records-nothing): the tester's row holds
//     no completion, no key of it is processed, the architect is told nothing and Dispatch holds no
//     test record of the issue. The same completion with the verdict pass is taken (taken), the
//     issue moves to reviewing within 10 seconds (moves, moves-within), the answer names no
//     VERDICT_NOT_TAKEN (no-notice), the tester's row holds the test record the daemon wrote, the
//     head, the verdict and no serial (row-holds), and Dispatch holds no state of the issue
//     (no-state). On its second issue the tester is a real pane, whose `legion` tool sends the same
//     two completions in one turn: the first is answered 400 TESTER_VERDICT_REQUIRED and the tool
//     relays it (pane-refused), it records nothing, and the second is taken and moves the issue as
//     the first issue's did.
//   - resend: the tester is a real pane, its issue in testing. The run leaves what the release
//     before left of a completion it took: the daemon's processed events hold the key that release's
//     route gave the tester's completion of the issue with the verdict pass (releaseBeforeKey), and
//     Dispatch holds the test record the daemon wrote under that key's Idempotency-Key. The same
//     completion, which names no handoff id or version, sent through this build's route by the
//     pane's real tool, is answered 409 HANDOFF_ALREADY_RECORDED by its stored key and the tool
//     relays it (already-recorded). It records nothing: the issue stays in testing, the tester's row
//     holds no completion, the processed events hold that one key of the issue's completions, and the
//     architect is told nothing (records-nothing); Dispatch's test record is the one written before,
//     at its version (not-rewritten).
//   - rollback: the tester is a real pane. Its completion with the verdict pass moves the issue to
//     reviewing, and the tester's row holds the completion, the verdict and no serial (moved). Then
//     the daemon stops, and the way back each migration of this release carries in its header
//     (migrations.WayBack) runs, newest first, as an operator runs it: the issue stays in reviewing
//     and the tester's row keeps its completion and its verdict, and the column states_serial, the
//     tables check_state_serials and check_state_through and each migration's version row are gone
//     (kept). The roll-forward's
//     Migrate adds them again, and the row keeps its completion and its verdict with no serial
//     (rolled-forward). The daemon stays stopped, so the group comes after every other case.
//
// In each row no phase-finished notice of the tester holds the key verdict (no-verdict).

// statesSerialGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesSerialGroup = "serial-less-completion"

// statesTestingMoveMigrations is each migration of the release whose testing move follows
// Dispatch's check states, newest first, the order a rollback runs their ways back in.
var statesTestingMoveMigrations = []int{20261223131850, 20261222042725, 20261220145251, 20261220145250, 20261220145249}

func init() {
	registerStatesCase(statesCase{Name: statesSerialGroup, Order: 90, Bound: 15 * time.Minute, Stack: []string{statesTesterPaneStack}, Repo: liveRepo,
		Issues: []statesIssueSpec{
			{row: "refusal", title: "A completion with no verdict on a test record with no serial is refused, and its pass moves the issue", verification: statesTesterVerification, tester: true},
			{row: "refusal", title: "The daemon refuses the tester's tool a completion with no verdict on a test record with no serial", verification: statesTesterVerification},
			{row: "resend", title: "A completion the release before recorded is not recorded again", verification: statesTesterVerification},
			{row: "rollback", title: "The way back keeps the completion of a tester whose verdict moved its issue", verification: statesTesterVerification},
		},
		Panes: (*statesProof).serialPaneTargets, Run: (*statesProof).serialLessCompletion})
}

// serialPaneTargets is the group's three panes: the refusal row's second issue, whose testing turn
// sends the completion with no verdict and then with the verdict pass, and the resend and rollback
// rows' issues, whose turns send it with the verdict pass.
func (r *statesProof) serialPaneTargets() []statesPaneTarget {
	target := func(issue *statesIssue, verdicts ...string) statesPaneTarget {
		pull := issue.pullAt(issue.head("opened"), time.Now())
		pull.repo = liveRepo
		var calls []map[string]any
		for _, verdict := range verdicts {
			calls = append(calls, statesCompletion(issue, pull.head, verdict))
		}
		return statesPaneTarget{issue: issue, pull: pull, calls: calls}
	}
	return []statesPaneTarget{target(r.issues["refusal"][1], "", "pass"), target(r.issues["resend"][0], "pass"), target(r.issues["rollback"][0], "pass")}
}

// serialLessCompletion makes the group: each row in order, each after the one before whatever it
// did, and the group's own line.
func (r *statesProof) serialLessCompletion() {
	started := time.Now()
	fmt.Printf("== %s\n", statesSerialGroup)
	failed := len(r.failed)
	r.row("refusal", r.serialRefusal)
	r.row("resend", r.serialResend)
	r.row("rollback", r.serialRollback)
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesSerialGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesSerialGroup, int(time.Since(started).Seconds()))
}

// serialRefusal is the row refusal (the group's comment).
func (r *statesProof) serialRefusal() {
	played, paned := r.issues["refusal"][0], r.issues["refusal"][1]
	pull := played.pullAt(played.opened.head, time.Now())
	pull.repo = liveRepo
	r.github.pull(pull)
	tester := r.playTester(played)
	status, _, failure, _ := r.completePlayed(played, tester, "")
	if status != http.StatusBadRequest || failure.Code != "TESTER_VERDICT_REQUIRED" {
		r.fail("refused", "the completion of %s with no verdict was answered %d %s %q, want 400 TESTER_VERDICT_REQUIRED", played.key, status, failure.Code, failure.Error)
	}
	time.Sleep(liveSettle)
	r.recordsNothing(played)
	status, answer, failure, posted := r.completePlayed(played, tester, "pass")
	if status != http.StatusOK {
		r.fail("taken", "the completion of %s with the verdict pass was answered %d %s %q, want 200", played.key, status, failure.Code, failure.Error)
	}
	notice := ""
	if answer.Notice != nil {
		notice = answer.Notice.Code + ": " + answer.Notice.Message
	}
	r.takenOnItsVerdict(played, posted, notice)

	pane := r.paneFor(paned)
	from := r.daemonLog.count()
	result, _ := r.releaseCall(pane.calls[0])
	if !result.isError || !strings.Contains(result.text, "TESTER_VERDICT_REQUIRED") {
		r.fail("pane-refused", "the tester's legion tool answered its completion of %s with no verdict (error %t): %q, want the daemon's TESTER_VERDICT_REQUIRED", paned.key, result.isError, result.text)
	}
	if line := r.answered(pane.token, from, "pane-refused"); !answeredAs(line, http.StatusBadRequest, "TESTER_VERDICT_REQUIRED") {
		r.fail("pane-refused", "the daemon answered the pane's completion of %s with status %v code %v, want 400 TESTER_VERDICT_REQUIRED", paned.key, line.Attrs["status"], line.Attrs["code"])
	}
	r.note("read back: the daemon answered the pane's completion of %s with no verdict 400 TESTER_VERDICT_REQUIRED, and the tool relayed it: %s", paned.key, result.text)
	time.Sleep(liveSettle)
	r.recordsNothing(paned)
	result, moment := r.releaseCall(pane.calls[1])
	if result.isError {
		r.fail("taken", "the tester's legion tool answered its completion of %s with the verdict pass: %q, want it taken", paned.key, result.text)
	}
	notice = ""
	if strings.Contains(result.text, statesVerdictNotTaken) {
		notice = result.text
	}
	r.takenOnItsVerdict(paned, moment, notice)
}

// recordsNothing holds that nothing of issue's tester's completion was recorded: the tester's row
// holds no completion, the daemon's processed events hold no key of a completion of the issue, its
// architect was told no phase-finished notice of the tester, and Dispatch holds no test record of
// it.
func (r *statesProof) recordsNothing(issue *statesIssue) {
	r.t.Helper()
	if row, held := r.testerRow(issue, "records-nothing"); held && (row.record != "" || row.commit != "" || row.done) {
		r.fail("records-nothing", "the daemon's row of %s's tester holds %+v after the refusal, want no completion", issue.key, row)
	}
	if keys := r.completionKeys(issue); len(keys) != 0 {
		r.fail("records-nothing", "the daemon's processed events hold the completion keys %q of %s after the refusal, want none", keys, issue.key)
	}
	if notices := r.testerNotices(issue); len(notices) != 0 {
		r.fail("records-nothing", "%s's architect was told %v after the refusal, want nothing", issue.key, notices)
	}
	if records := r.testRecords(issue); len(records) != 0 {
		r.fail("records-nothing", "Dispatch holds %d test records of %s after the refusal, want none", len(records), issue.key)
	}
	r.note("read back: the daemon's row of %s's tester holds no completion, no completion key of it is processed, its architect was told nothing, and Dispatch holds no test record of it", issue.key)
}

// takenOnItsVerdict is the end of a refusal row's issue, whose completion with the verdict pass was
// taken at from, its answer naming notice, "" for none: the verdict moves the issue to reviewing
// within statesWithin (moves), the answer names no VERDICT_NOT_TAKEN (no-notice), the tester's row
// holds the test record the daemon wrote, the head, the verdict pass and no serial (row-holds), and
// Dispatch holds no state of the issue (no-state).
func (r *statesProof) takenOnItsVerdict(issue *statesIssue, from time.Time, notice string) {
	r.t.Helper()
	r.movesTo(issue, phase.Reviewing, "moves", from)
	if strings.Contains(notice, statesVerdictNotTaken) {
		r.fail("no-notice", "the answer to the completion of %s with the verdict pass names %s: %s", issue.key, statesVerdictNotTaken, notice)
	}
	records := r.testRecords(issue)
	row, held := r.testerRow(issue, "row-holds")
	if len(records) != 1 || !held || row.record != records[0].ID || row.version != records[0].Version || row.commit != issue.opened.head || row.verdict != "pass" || !row.done {
		r.fail("row-holds", "the daemon's row of %s's tester holds %+v (held %t) beside Dispatch's test records %+v, want the one record's completion at %.12s with the verdict pass",
			issue.key, row, held, records, issue.opened.head)
	}
	if serial := r.testerSerial(issue); serial != nil {
		r.fail("row-holds", "the daemon's row of %s's tester holds the serial %d, want none", issue.key, *serial)
	}
	r.note("read back: the tester's row of %s holds the test record %s version %d at %.12s with the verdict pass and no serial", issue.key, row.record, row.version, row.commit)
	var states, sets int
	if err := r.dispatchDB.QueryRow(context.Background(), `select (select count(*) from check_states where issue_key = $1), (select count(*) from check_state_sets where issue_key = $1)`,
		issue.key).Scan(&states, &sets); err != nil {
		r.t.Fatalf("read Dispatch's states of %s: %v", issue.key, err)
	}
	if states != 0 || sets != 0 {
		r.fail("no-state", "Dispatch holds %d states and %d sets of %s, whose pull request never opened there, want none", states, sets, issue.key)
	}
	r.note("read back: Dispatch holds no state and no set of %s", issue.key)
	r.noVerdictKey(issue)
}

// serialResend is the row resend (the group's comment).
func (r *statesProof) serialResend() {
	ctx := context.Background()
	issue := r.issues["resend"][0]
	pane := r.paneFor(issue)
	head := pane.target.pull.head
	key := r.releaseBeforeKey(issue, pane.token, head, "pass")
	original, err := r.daemonDispatch().WriteHandoff(ctx,
		dispatch.HandoffWrite{Issue: issue.key, Phase: "test", Session: pane.session, Body: string(headBody(issue.key, "test", head)), Key: statesHandoffRecordKey(key)})
	if err != nil {
		r.t.Fatalf("write the release before's test record of %s: %v", issue.key, err)
	}
	if _, err := r.st.Pool().Exec(ctx, `insert into processed_events (source, event_id) values ('api', $1)`, key); err != nil {
		r.t.Fatalf("record the release before's completion of %s: %v", issue.key, err)
	}
	r.note("left the release before's completion of %s: the processed key %q, and the test record %s version %d the daemon wrote under it",
		issue.key, key, original.ID, original.Version)

	from := r.daemonLog.count()
	result, _ := r.releaseCall(pane.calls[0])
	if !strings.Contains(result.text, "HANDOFF_ALREADY_RECORDED") {
		r.fail("already-recorded", "the tester's legion tool answered the completion of %s sent again (error %t): %q, want the daemon's HANDOFF_ALREADY_RECORDED", issue.key, result.isError, result.text)
	}
	if line := r.answered(pane.token, from, "already-recorded"); !answeredAs(line, http.StatusConflict, "HANDOFF_ALREADY_RECORDED") {
		r.fail("already-recorded", "the daemon answered the completion of %s sent again with status %v code %v, want 409 HANDOFF_ALREADY_RECORDED", issue.key, line.Attrs["status"], line.Attrs["code"])
	}
	r.note("read back: the daemon answered the completion of %s sent again 409 HANDOFF_ALREADY_RECORDED, and the tool relayed it: %s", issue.key, result.text)
	time.Sleep(liveSettle)
	if got := r.d.state().Issues[issue.key].Phase; got != phase.Testing {
		r.fail("records-nothing", "GET /legion/v1/state shows %s in %q after the completion sent again, want %s", issue.key, got, phase.Testing)
	}
	if row, held := r.testerRow(issue, "records-nothing"); held && (row.record != "" || row.commit != "" || row.done) {
		r.fail("records-nothing", "the daemon's row of %s's tester holds %+v after the completion sent again, want no completion", issue.key, row)
	}
	if keys := r.completionKeys(issue); !slices.Equal(keys, []string{key}) {
		r.fail("records-nothing", "the daemon's processed events hold the completion keys %q of %s, want only the release before's %q", keys, issue.key, key)
	}
	if notices := r.testerNotices(issue); len(notices) != 0 {
		r.fail("records-nothing", "%s's architect was told %v after the completion sent again, want nothing", issue.key, notices)
	}
	if records := r.testRecords(issue); len(records) != 1 || records[0].ID != original.ID || records[0].Version != original.Version {
		r.fail("not-rewritten", "Dispatch holds the test records %+v of %s, want only %s version %d", records, issue.key, original.ID, original.Version)
	}
	r.note("read back: %s stays in testing, its tester's row holds no completion, the processed events hold only the release before's key, its architect was told nothing, and its one test record is %s version %d",
		issue.key, original.ID, original.Version)
	r.noVerdictKey(issue)
}

// releaseBeforeKey is the key the completion route of the release before gives the completion of
// testing that token's claim sends with the report of head and verdict while the issue stands where
// it stands at this read, which this build's route gives it too (api's answerCompletion keeps it):
// the issue, its tree's run, its generation, the run and the entry the claim serves
// (supervise.Claim.ServingAt), the tester's role, the phase of the run the claim runs
// (record.Run.Phase), that run's task and the task's pass, the commit and the verdict.
func (r *statesProof) releaseBeforeKey(issue *statesIssue, token claim.Token, head, verdict string) string {
	r.t.Helper()
	var key string
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.Issue(ctx, tx, issue.key)
		if err != nil || held == nil {
			return fmt.Errorf("read %s: %v", issue.key, err)
		}
		root, err := r.records.Issue(ctx, tx, held.Tree)
		if err != nil || root == nil {
			return fmt.Errorf("read the root %s of %s: %v", held.Tree, issue.key, err)
		}
		run, ran, err := r.records.RunOfClaim(ctx, tx, issue.key, held.Generation, token)
		if err != nil {
			return err
		}
		of, known := run.Phase()
		if !ran || !known {
			return fmt.Errorf("the claim %s runs no run of a known phase at generation %d", token, held.Generation)
		}
		stored, err := r.records.Plan(ctx, tx, issue.key, held.Generation)
		if err != nil {
			return err
		}
		counted := ""
		if stored == nil {
			rows, err := r.records.Phases(ctx, tx, issue.key)
			if err != nil {
				return err
			}
			counted = fmt.Sprint(record.ImplementerCounts(rows).Pass)
		} else {
			task, ok := stored.TaskOf(run.Ref.Task().String())
			if !ok {
				return fmt.Errorf("the plan of %s holds no task %q", issue.key, run.Ref.Task())
			}
			counted = task.Task + ":" + fmt.Sprint(task.Counts.Pass)
		}
		served, err := store.ClaimTx(ctx, tx, token)
		if err != nil {
			return err
		}
		serving, entry := served.ServingAt(held.Generation, phase.Testing, claim.RoleTester)
		key = fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%s:%d:%s:%s", issue.key, root.TreeRun(), held.Generation, serving, claim.RoleTester, of, counted,
			entry, head, verdict)
		return nil
	}); err != nil {
		r.t.Fatalf("read the completion key of %s: %v", issue.key, err)
	}
	return key
}

// daemonDispatch is a Dispatch client that writes as the run's daemon writes: the daemon's own
// client (daemonDispatchClient) over the credential its boot trades at the package's broker for the
// daemon's session (daemonBrokerClient), with the machine identity the boot gives a daemon on
// dispatch_token_broker (bootEnviron).
func (r *statesProof) daemonDispatch() *dispatch.HTTPClient {
	r.t.Helper()
	environ := sharedScratchBroker().withDaemonIdentity(os.Environ())
	getenv := func(name string) string {
		for _, pair := range environ {
			if value, ok := strings.CutPrefix(pair, name+"="); ok {
				return value
			}
		}
		return ""
	}
	broker, _, err := daemonBrokerClient(r.cfg, "the driver writes the release before's test record as the daemon", getenv, quietLogger())
	if err != nil {
		r.t.Fatalf("make the daemon's broker client: %v", err)
	}
	return daemonDispatchClient(r.cfg, cipherclient.NewTokenTransport(broker, http.DefaultTransport), "", quietLogger())
}

// statesHandoffRecordKey is the Idempotency-Key the daemon writes a completion's handoff record
// under: legion-handoff- and the lower-case hex SHA-256 of the completion's key (api's
// handoffRecordKey).
func statesHandoffRecordKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "legion-handoff-" + hex.EncodeToString(sum[:])
}

// serialRollback is the row rollback (the group's comment).
func (r *statesProof) serialRollback() {
	ctx := context.Background()
	issue := r.issues["rollback"][0]
	pane := r.paneFor(issue)
	head := pane.target.pull.head
	result, moment := r.releaseCall(pane.calls[0])
	if result.isError {
		r.fail("moved", "the tester's legion tool answered its completion of %s with the verdict pass: %q, want it taken", issue.key, result.text)
	}
	r.movesTo(issue, phase.Reviewing, "moved", moment)
	records := r.testRecords(issue)
	took, held := r.testerRow(issue, "moved")
	if len(records) != 1 || !held || took.record != records[0].ID || took.version != records[0].Version || took.commit != head || took.verdict != "pass" || !took.done {
		r.fail("moved", "the daemon's row of %s's tester holds %+v (held %t) beside Dispatch's test records %+v, want the one record's completion at %.12s with the verdict pass",
			issue.key, took, held, records, head)
	}
	if serial := r.testerSerial(issue); serial != nil {
		r.fail("moved", "the daemon's row of %s's tester holds the serial %d after the move, want none", issue.key, *serial)
	}
	r.note("read back: %s moved to reviewing, its tester's row holding the completion %+v with no serial", issue.key, took)
	r.noVerdictKey(issue)

	r.d.stop()
	r.note("stopped the daemon")
	for _, version := range statesTestingMoveMigrations {
		block, err := migrations.WayBack(version)
		if err != nil {
			r.t.Fatalf("read the way back of %d: %v", version, err)
		}
		if _, err := r.st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			r.fail("kept", "the way back of %d failed: %v", version, err)
		}
		r.note("ran the way back of %d, as an operator runs it", version)
	}
	r.keptAsMoved(issue, took, "kept")
	var serialColumn, serialsTable, throughTable bool
	var versions int
	if err := r.st.Pool().QueryRow(ctx, `select
		exists (select 1 from information_schema.columns where table_name = 'phases' and column_name = 'states_serial'),
		to_regclass('check_state_serials') is not null,
		to_regclass('check_state_through') is not null,
		(select count(*) from schema_version where version = any($1))`, statesTestingMoveMigrations).Scan(&serialColumn, &serialsTable, &throughTable, &versions); err != nil {
		r.t.Fatalf("read the schema after the ways back: %v", err)
	}
	if serialColumn || serialsTable || throughTable || versions != 0 {
		r.fail("kept", "after the ways back phases.states_serial stands (%t), check_state_serials stands (%t), check_state_through stands (%t) and schema_version holds %d of %v, want none of them",
			serialColumn, serialsTable, throughTable, versions, statesTestingMoveMigrations)
	}
	r.note("read back: after the ways back phases.states_serial, check_state_serials, check_state_through and the version rows of %v are gone", statesTestingMoveMigrations)

	if _, err := r.st.Migrate(ctx); err != nil {
		r.fail("rolled-forward", "the roll-forward's Migrate failed: %v", err)
	}
	r.keptAsMoved(issue, took, "rolled-forward")
	if serial := r.testerSerial(issue); serial != nil {
		r.fail("rolled-forward", "after the roll-forward the daemon's row of %s's tester holds the serial %d, want none", issue.key, *serial)
	}
	r.note("read back: the roll-forward's Migrate added phases.states_serial again, and the tester's row of %s keeps its completion and its verdict with no serial", issue.key)
}

// keptAsMoved holds that issue stands in reviewing in the daemon's store and its tester's row is
// took, as the verdict's move left it, failing the row at assertion otherwise.
func (r *statesProof) keptAsMoved(issue *statesIssue, took statesTesterRow, assertion string) {
	r.t.Helper()
	var stands string
	if err := r.st.Pool().QueryRow(context.Background(), `select phase from issues where key = $1`, issue.key).Scan(&stands); err != nil {
		r.t.Fatalf("read the phase of %s: %v", issue.key, err)
	}
	if row, held := r.testerRow(issue, assertion); stands != string(phase.Reviewing) || !held || row != took {
		r.fail(assertion, "the daemon's store holds %s in %q and its tester's row as %+v (held %t), want reviewing and the row the move left, %+v", issue.key, stands, row, held, took)
	}
	r.note("read back: %s stands in reviewing and its tester's row is as the move left it, %+v", issue.key, took)
}
