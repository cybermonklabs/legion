//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The case group serial-less-completion: a tester's completion of testing whose test record
// carries no check states serial, as a record Dispatch wrote before it stored one, a completion
// the release before recorded, and the way back of this release's migrations. Each row runs on an
// issue of its own, in this order:
//
//   - refusal: on its first issue, the tester is the driver, registered over the daemon's routes on
//     this release's plugin contract (statesPlayedTester), since the shipped `legion` tool refuses a
//     test record with no serial before it sends anything and so never shows the daemon's refusal.
//     Its pull request is not opened yet, so the issue has no state event. It records a pass of k1
//     and of k2 and writes its test record, whose serial is set to null in Dispatch's database, as a
//     record written before Dispatch stored one holds it (null-serial). Its completion is answered
//     409 CHECK_STATES_SERIAL_REQUIRED, naming the test handoff's write again and then a completion
//     (refused), and records nothing (records-nothing): the daemon's row of the tester holds no
//     completion, no key of it is processed, and the architect is told nothing. The tester writes
//     its test record again, and Dispatch stores the serial 0, the issue having no state event
//     (serial-zero). The completion that follows is taken (taken), and the move waits for the head's
//     set, which the daemon does not hold (waits-for-set); once the pull request opens at Dispatch,
//     the states decide and the issue goes to reviewing (moves). On its second issue the tester is a
//     real pane, and the same test record with no serial is refused by the pane's own `legion` tool
//     before it sends anything, CHECK_STATES_SERIAL_REQUIRED with its remedy, the handoff's write
//     again and then a completion, and the daemon answers no completion of it (tool-refused) and
//     records nothing (records-nothing); then the same rewrite, completion, wait and move follow.
//   - resend: the tester is a real pane. The daemon's processed events hold the keys the release
//     before's route gave the tester's completion of the issue, its pass and its fail (that route's
//     spelling, whose verdict segment holds the verdict the tester sent), as that release's intake
//     writes them, by plain SQL. The same completion through this release's route, from the pane's
//     real `legion` tool, is answered 409 HANDOFF_ALREADY_RECORDED (already-recorded), and records
//     nothing: the issue stays in testing, the tester's row holds no completion, the processed
//     events hold those two keys of the issue's completions and no other, and the architect is told
//     nothing (records-nothing).
//   - rollback: the tester is a real pane, started when the row starts, and k3's CI run is in
//     progress at its head, so the move waits after the tester's completion with the completion
//     standing in testing (waits).
//     Then the daemon stops, and the way back each of this release's migrations carries in its
//     header (migrations.WayBack) runs, newest first, as an operator runs it: the tester's row is
//     reopened, its handoff emptied, the column states_serial and each migration's row are gone
//     (reopened). The roll-forward's Migrate then adds them again, and the tester's row stays
//     reopened, its serial 0 (rolled-forward). The daemon stays stopped: the row is the run's last.
//
// In each row no phase-finished notice of the tester holds the key verdict (no-verdict).

// statesSerialGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesSerialGroup = "serial-less-completion"

// statesSerialRows is the rows of the group, in the order a run makes them.
var statesSerialRows = []string{"refusal", "resend", "rollback"}

// statesSerialIssues is each issue of the group, by its row.
var statesSerialIssues = []statesIssueSpec{
	{row: "refusal", title: "A test record with no serial is refused and written again", document: statesVerification, tester: statesPlayedTester},
	{row: "refusal", title: "The tester's tool refuses a test record with no serial before it sends", document: statesVerification, tester: statesPaneTester},
	{row: "resend", title: "A completion the release before recorded is not recorded again", document: statesVerification, tester: statesLatePaneTester},
	{row: "rollback", title: "The way back reopens a tester whose completion waits in testing", document: statesVerificationCI, tester: statesLatePaneTester},
}

// statesCheckStatesMigrations is each migration of this release (cybermonklabs/legion#7029), newest
// first, the order their ways back run in.
var statesCheckStatesMigrations = []int{20261207134406, 20261207134405, 20261207134404}

// serialLessCompletion makes the group: every row, in statesSerialRows, each after the one before
// whatever it did, and the group's own line.
func (r *statesProof) serialLessCompletion() {
	started := time.Now()
	fmt.Printf("== %s\n", statesSerialGroup)
	failed := len(r.failed)
	rows := map[string]func(){"refusal": r.serialRefusal, "resend": r.serialResend, "rollback": r.serialRollback}
	// Each row's real pane runs only while the row does: the refusal row's from the boot, each later
	// row's from its start (startPane), and each is stopped when its row ends (stopPane), so no more
	// than two panes are alive at once.
	for _, name := range statesSerialRows {
		for _, issue := range r.issues[name] {
			if issue.tester == statesLatePaneTester {
				r.startPane(issue)
			}
		}
		r.row(name, rows[name])
		for _, issue := range r.issues[name] {
			if issue.tester == statesPaneTester || issue.tester == statesLatePaneTester {
				r.stopPane(issue)
			}
		}
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesSerialGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesSerialGroup, int(time.Since(started).Seconds()))
}

// serialRefusal is the row refusal (the group's comment): the daemon's refusal, shown by the
// driver's own tester on the row's first issue, then the shipped tool's, shown by a real pane on
// its second.
func (r *statesProof) serialRefusal() {
	played, pane := r.issues["refusal"][0], r.issues["refusal"][1]
	r.playTester(played)
	r.record(played, played.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(played)
	r.nullSerial(played)
	status, failure, _ := r.completePlayed(played, "Every check passes.")
	if status != http.StatusConflict || failure.Code != "CHECK_STATES_SERIAL_REQUIRED" {
		r.fail("refused", "the completion of %s naming the test record with no serial was answered %d %s %q, want 409 CHECK_STATES_SERIAL_REQUIRED",
			played.key, status, failure.Code, failure.Error)
	}
	for _, said := range []string{"dispatch handoff-write --issue " + played.key + " --phase test", "then complete again", "nothing was recorded"} {
		if !strings.Contains(failure.Error, said) {
			r.fail("refused", "the refusal of %s does not say %q: %q", played.key, said, failure.Error)
		}
	}
	r.note("read back: the refusal names the test handoff's write again and then a completion: %s", failure.Error)
	time.Sleep(liveSettle)
	r.recordsNothing(played)
	r.writtenAgainAndDecided(played, func() time.Time {
		status, failure, posted := r.completePlayed(played, "Every check passes.")
		if status != http.StatusOK {
			r.fail("taken", "the completion of %s naming its new test record was answered %d %s %q, want 200", played.key, status, failure.Code, failure.Error)
		}
		return posted
	})

	r.readyTester(pane)
	r.record(pane, pane.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(pane)
	r.nullSerial(pane)
	token := r.token(pane.key, claim.RoleTester)
	from := r.daemon.count()
	result, _ := r.completeAnswer(pane, "Every check passes.")
	for _, said := range []string{"CHECK_STATES_SERIAL_REQUIRED", "write the test handoff again", "dispatch handoff-write --issue " + pane.key + " --phase test", "then complete again"} {
		if !result.isError || !strings.Contains(result.text, said) {
			r.fail("tool-refused", "the tester's legion tool answered the completion of %s naming the test record with no serial (error %t): %q, want its refusal saying %q",
				pane.key, result.isError, result.text, said)
		}
	}
	time.Sleep(liveSettle)
	if line := r.daemon.firstAfter(from, func(l loggedRecord) bool {
		return l.Message == lateCompletionAnswered && l.Attrs["claim"] == string(token)
	}); line != nil {
		r.fail("tool-refused", "the daemon answered a completion of %s after the tool's refusal, which sends nothing: %s", token, answeredLine(*line))
	}
	r.note("read back: the tool refused before it sent anything, and the daemon answered no completion of %s", token)
	r.recordsNothing(pane)
	r.writtenAgainAndDecided(pane, func() time.Time { return r.complete(pane, "Every check passes.") })
}

// nullSerial sets the check states serial of issue's newest test record to null in Dispatch's
// database, as a record Dispatch wrote before it stored one holds it, and holds that Dispatch
// answers the record with none (null-serial).
func (r *statesProof) nullSerial(issue *statesIssue) {
	r.t.Helper()
	if _, err := r.dispatchDB.Exec(context.Background(), `update handoffs set check_states_serial = null where id = $1::uuid`, issue.testRecord); err != nil {
		r.t.Fatalf("set the serial of %s's test record %s to null: %v", issue.key, issue.testRecord, err)
	}
	if serial := r.recordSerial(issue.testRecord); serial != nil {
		r.fail("null-serial", "Dispatch answers %s's test record %s with the check states serial %d after it was set to null", issue.key, issue.testRecord, *serial)
	}
	r.note("set the serial of %s's test record %s to null in Dispatch's database, as a record written before Dispatch stored one holds it; Dispatch answers it with none", issue.key, issue.testRecord)
}

// writtenAgainAndDecided is the end of the row refusal on issue, whose pull request is not opened
// yet: its tester writes its test record again, which Dispatch stores the serial 0 on, the issue
// having no state event (serial-zero); complete completes testing, which must be taken (taken),
// and answers when; the move waits for the head's set, which the daemon does not hold
// (waits-for-set); then the pull request opens at Dispatch, and the states decide: the issue goes
// to reviewing (moves). No notice of the tester holds the key verdict (no-verdict).
func (r *statesProof) writtenAgainAndDecided(issue *statesIssue, complete func() time.Time) {
	r.t.Helper()
	serial := r.writeTestRecord(issue)
	if serial == nil || *serial != 0 {
		r.fail("serial-zero", "Dispatch stored the check states serial %v on %s's new test record %s, want 0: the issue has no state event", serial, issue.key, issue.testRecord)
	}
	posted := complete()
	var told []record.Notice
	r.until("waits-for-set", "the tester's phase-finished notice of "+issue.key+" on its architect's topic", statesWithin, func() bool {
		told = r.testerNotices(issue.key)
		return len(told) > 0
	})
	if len(told) != 1 || told[0].Head != issue.h1() || told[0].WaitsFor != "set" {
		r.fail("waits-for-set", "the tester's phase-finished notices of %s = %+v, want one with the head %s and waits_for set", issue.key, told, issue.h1())
	}
	if got := r.phaseOf(issue, "waits-for-set"); got != phase.Testing {
		r.fail("waits-for-set", "GET /legion/v1/state shows %s in %s %s after its completion, with no state event of it, want %s",
			issue.key, got, time.Since(posted).Round(time.Millisecond), phase.Testing)
	}
	r.note("read back: the completion of %s is taken, and the move waits for Dispatch's states at %s: %s", issue.key, issue.h1(), told[0].Reason)
	opened := time.Now()
	r.opened(issue)
	r.movesWithin(issue, phase.Reviewing, "moves", opened, "the pull request's opened delivery")
	r.noVerdictKey(issue)
}

// recordsNothing holds that the daemon recorded no completion of issue's tester: the tester's row
// holds no handoff, the daemon's processed events hold no key of a completion of the issue, and its
// architect was told no phase-finished notice of the tester.
func (r *statesProof) recordsNothing(issue *statesIssue) {
	r.t.Helper()
	row := r.testerRow(issue)
	if row.record != "" || row.commit != "" || !row.open {
		r.fail("records-nothing", "the daemon's row of %s's tester holds %+v after the refusal, want no handoff", issue.key, row)
	}
	if keys := r.completionKeys(issue); len(keys) != 0 {
		r.fail("records-nothing", "the daemon's processed events hold the completion keys %q of %s after the refusal, want none", keys, issue.key)
	}
	if notices := r.testerNotices(issue.key); len(notices) != 0 {
		r.fail("records-nothing", "%s's architect was told %+v after the refusal, want nothing", issue.key, notices)
	}
	r.note("read back: the daemon's row of %s's tester holds no handoff, no completion key of it is processed, and its architect was told nothing", issue.key)
}

// statesTesterRow is the daemon's phases row of an issue's tester, as the way back reads it: its
// handoff commit and record, its record's version, its summary, and whether it holds no completion
// time (open).
type statesTesterRow struct {
	commit, record string
	version        int
	summary        string
	open           bool
}

// testerRow is the daemon's phases row of issue's tester, read by plain SQL, which names no column
// the way back drops.
func (r *statesProof) testerRow(issue *statesIssue) statesTesterRow {
	r.t.Helper()
	var row statesTesterRow
	err := r.st.Pool().QueryRow(context.Background(), `
		select handoff_commit, handoff_record, handoff_version, summary, completed_at = '0001-01-01 00:00:00+00'
		from phases where issue = $1 and role = 'tester'`, issue.key).Scan(&row.commit, &row.record, &row.version, &row.summary, &row.open)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return statesTesterRow{open: true}
	case err != nil:
		r.t.Fatalf("read the daemon's row of %s's tester: %v", issue.key, err)
	}
	return row
}

// completionKeys is each key of a completion of issue the daemon's processed events hold (the
// completion route's event id, `handoff:<issue>:...`).
func (r *statesProof) completionKeys(issue *statesIssue) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(),
		`select event_id from processed_events where source = 'api' and event_id like $1 order by event_id`, "handoff:"+issue.key+":%")
	if err != nil {
		r.t.Fatalf("read the daemon's processed events of %s: %v", issue.key, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the daemon's processed events of %s: %v", issue.key, err)
	}
	return keys
}

// releaseBeforeKey is the key the release before's completion route gave the tester's completion of
// testing of issue naming its test record with verdict: the issue, its tree's run and its own
// generation, the serving run (the issue's generation, the one a completion the route takes
// serves), the role, the issue's phase, its pass, the handoff record and the verdict, pass or fail,
// which that route required of a tester. This release's route leaves the verdict's segment empty
// (api's answerCompletion).
func (r *statesProof) releaseBeforeKey(issue *statesIssue, verdict string) string {
	r.t.Helper()
	var key string
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.Issue(ctx, tx, issue.key)
		if err != nil || held == nil {
			return fmt.Errorf("read %s: %v", issue.key, err)
		}
		rows, err := r.records.Phases(ctx, tx, issue.key)
		if err != nil {
			return err
		}
		key = fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%d:%s:%s", issue.key, held.TreeRun(), held.Generation, held.Generation, claim.RoleTester,
			held.Phase, record.ImplementerCounts(rows).Pass, issue.testRecord, verdict)
		return nil
	}); err != nil {
		r.t.Fatalf("read the completion key of %s: %v", issue.key, err)
	}
	return key
}

// serialResend is the row resend (the group's comment).
func (r *statesProof) serialResend() {
	issue := r.issues["resend"][0]
	r.readyTester(issue)
	r.opened(issue)
	r.record(issue, issue.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(issue)
	// A tester of the release before could send a pass and then a fail naming one test record, each
	// a completion of its own key, so its processed events may hold both.
	before := []string{r.releaseBeforeKey(issue, "fail"), r.releaseBeforeKey(issue, "pass")}
	for _, key := range before {
		if _, err := r.st.Pool().Exec(context.Background(), `insert into processed_events (source, event_id) values ('api', $1)`, key); err != nil {
			r.t.Fatalf("record the release before's completion of %s: %v", issue.key, err)
		}
	}
	r.note("recorded the release before's completions of %s in the daemon's processed events under its keys %q", issue.key, before)
	result, done := r.completeAnswer(issue, "Every check passes.")
	if !strings.Contains(result.text, "HANDOFF_ALREADY_RECORDED") {
		r.fail("already-recorded", "the tester's legion tool answered the resent completion of %s (error %t): %q, want the daemon's 409 HANDOFF_ALREADY_RECORDED",
			issue.key, result.isError, result.text)
	}
	r.note("read back: the resent completion is answered HANDOFF_ALREADY_RECORDED (the tool's answer is an error: %t)", result.isError)
	time.Sleep(liveSettle)
	if got := r.phaseOf(issue, "records-nothing"); got != phase.Testing {
		r.fail("records-nothing", "GET /legion/v1/state shows %s in %s %s after the resent completion, want %s", issue.key, got, time.Since(done).Round(time.Millisecond), phase.Testing)
	}
	if row := r.testerRow(issue); row.record != "" || row.commit != "" || !row.open {
		r.fail("records-nothing", "the daemon's row of %s's tester holds %+v after the resent completion, want no handoff", issue.key, row)
	}
	if keys := r.completionKeys(issue); !slices.Equal(keys, before) {
		r.fail("records-nothing", "the daemon's processed events hold the completion keys %q of %s, want only the release before's %q", keys, issue.key, before)
	}
	if notices := r.testerNotices(issue.key); len(notices) != 0 {
		r.fail("records-nothing", "%s's architect was told %+v after the resent completion, want nothing", issue.key, notices)
	}
	r.note("read back: %s stays in %s, its tester's row holds no handoff, the processed events hold only the release before's keys, and its architect was told nothing",
		issue.key, phase.Testing)
	r.noVerdictKey(issue)
}

// serialRollback is the row rollback (the group's comment).
func (r *statesProof) serialRollback() {
	issue := r.issues["rollback"][0]
	from := time.Now()
	r.readyTester(issue)
	r.openWithRunning(issue, from)
	r.record(issue, issue.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(issue)
	r.complete(issue, "Every check passes.")
	r.until("waits", "the tester's phase-finished notice of "+issue.key+" on its architect's topic", statesWithin, func() bool {
		return len(r.testerNotices(issue.key)) > 0
	})
	stands := r.testerRow(issue)
	if got := r.phaseOf(issue, "waits"); got != phase.Testing || stands.record != issue.testRecord || stands.commit != issue.h1() || stands.open {
		r.fail("waits", "%s is in %s with its tester's row %+v, want testing with the completion naming %s at %s standing", issue.key, got, stands, issue.testRecord, issue.h1())
	}
	r.note("read back: %s waits in %s, its tester's completion standing: %+v", issue.key, phase.Testing, stands)
	r.noVerdictKey(issue)

	r.d.stop()
	r.note("stopped the daemon")
	ctx := context.Background()
	for _, version := range statesCheckStatesMigrations {
		block, err := migrations.WayBack(version)
		if err != nil {
			r.t.Fatalf("read the way back of %d: %v", version, err)
		}
		if _, err := r.st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			r.fail("reopened", "the way back of %d failed: %v", version, err)
		}
		r.note("ran the way back of %d, as an operator runs it:\n%s", version, indentOutput(block))
	}
	reopened := r.testerRow(issue)
	if reopened.record != "" || reopened.commit != "" || reopened.version != 0 || reopened.summary != "" || !reopened.open {
		r.fail("reopened", "after the way back the daemon's row of %s's tester holds %+v, want its handoff emptied", issue.key, reopened)
	}
	var serialColumn bool
	var versions int
	if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from information_schema.columns where table_name = 'phases' and column_name = 'states_serial'),
		(select count(*) from schema_version where version = any($1))`, statesCheckStatesMigrations).Scan(&serialColumn, &versions); err != nil {
		r.t.Fatalf("read the schema after the way back: %v", err)
	}
	if serialColumn || versions != 0 {
		r.fail("reopened", "after the way back phases.states_serial stands (%t) and schema_version holds %d of the rows %v, want neither", serialColumn, versions, statesCheckStatesMigrations)
	}
	r.note("read back: the tester's row of %s is reopened (%+v), phases.states_serial is gone, and schema_version holds none of %v", issue.key, reopened, statesCheckStatesMigrations)

	if _, err := r.st.Migrate(ctx); err != nil {
		r.fail("rolled-forward", "the roll-forward's Migrate failed: %v", err)
	}
	var serial *int64
	if err := r.st.Pool().QueryRow(ctx, `select states_serial from phases where issue = $1 and role = 'tester'`, issue.key).Scan(&serial); err != nil {
		r.fail("rolled-forward", "read the serial of %s's tester after the roll-forward: %v", issue.key, err)
	}
	if after := r.testerRow(issue); after != reopened || serial == nil || *serial != 0 {
		r.fail("rolled-forward", "after the roll-forward the daemon's row of %s's tester holds %+v with the serial %v, want it reopened with the serial 0", issue.key, after, serial)
	}
	r.note("read back: the roll-forward's Migrate added phases.states_serial again, and the tester's row of %s stays reopened, its serial 0", issue.key)
}
