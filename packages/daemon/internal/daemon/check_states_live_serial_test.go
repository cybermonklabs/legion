//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The case group serial-less-completion: a tester's completion of testing whose test record
// carries no check states serial, as every test record this release's Dispatch writes holds it, so
// its verdict decides the move: refused with no verdict and taken with one, a completion the
// release before recorded, sent again where it left the issue, and the way back of this release's
// migrations over a completion the verdict moved. Each row runs on an issue of its own, and each
// test record a row writes carries no serial, in Dispatch's answer and in its database
// (no-serial). In this order:
//
//   - refusal: on its first issue, the tester is the driver, registered over the daemon's routes on
//     this release's plugin contract (statesPlayedTester), which posts the completion to the
//     daemon's own route as a client of the route's own builds it. Its pull request is not opened,
//     so Dispatch stores no state of the issue. It records a pass of k1 and of k2 and writes its
//     test record. Its completion, which carries no verdict, is answered 400
//     TESTER_VERDICT_REQUIRED, naming the record, why its verdict decides and the verdict to send
//     (refused), and records nothing (records-nothing): the daemon's row of the tester holds no
//     completion, no key of it is processed, and the architect is told nothing. The same
//     completion with the verdict pass is taken (taken), its row holds the record
//     (row-holds-pass), and that verdict moves the issue to reviewing (moves-on-verdict), Dispatch
//     storing no state of it and the daemon holding none. On its second issue the tester is a real
//     pane, and its `legion` tool sends the same completion with no verdict: the daemon answers it
//     400 TESTER_VERDICT_REQUIRED, naming that record, and the tool relays that refusal with its
//     remedy (pane-refused); it records nothing (records-nothing); then the same completion with
//     the verdict pass, taken, and the same move follow.
//   - resend: the tester is a real pane, its issue in testing. The daemon's processed events hold
//     the keys the release before's route gave the tester's completion of the issue naming its test
//     record, its pass and its fail (that route's spelling, whose verdict segment holds the verdict
//     the tester sent), as that release's intake writes them, by plain SQL. Dispatch's newest test
//     record of the issue is still that record, at its version, with no serial (unchanged); the
//     same completion through this release's route, with no verdict, from the pane's real `legion`
//     tool, is answered 409 HANDOFF_ALREADY_RECORDED by the daemon, naming that record at that
//     version, before any refusal of its verdict, and the tool relays it (already-recorded). It
//     records nothing: the issue stays in testing, the tester's row holds no completion, the
//     processed events hold those two keys of the issue's completions and no other, the newest test
//     record is the same one, and the architect is told nothing (records-nothing).
//   - resend-after-pass and resend-after-fail: the tester is a real pane. It records a pass of k1
//     and of k2 (resend-after-pass) or a pass of k1 and a fail of k2 (resend-after-fail), writes
//     its test record and completes with the verdict pass or fail, which moves the issue: to
//     reviewing, or back to implementing with its pass raised (moved). The daemon keys that
//     completion as the release before keyed it, where the issue stood when the tester completed
//     (testing, the pass before the move, the verdict), and the tester's row holds the completion
//     of the record at its version, the verdict, and no serial. Then the run leaves the row as the
//     release before left it: the serial 0 this release's migration gives every row that release
//     wrote. The newest test record is still that record (unchanged), and the completion sent again
//     from the pane's real tool with no verdict is answered 409 HANDOFF_ALREADY_RECORDED naming it
//     (already-recorded), and records nothing: the issue stays where the move put it, the tester's
//     row is as it stood, the processed events hold that one key of the issue's completions, the
//     newest test record is the same one, and the architect is told no notice beyond the move's
//     (records-nothing).
//   - rollback: the tester is a real pane, started when the row starts. It records a pass of k1 and
//     of k2, writes its test record and completes with the verdict pass, which moves the issue to
//     reviewing; its row holds the completion, the verdict and no serial (moved). Then the daemon
//     stops, and the way back each of this release's migrations carries in its header
//     (migrations.WayBack) runs, newest first, as an operator runs it: the tester's row keeps its
//     completion, since its task no longer stands at the tester's step, its verdict is emptied, and
//     the column states_serial and each migration's row are gone (kept). The roll-forward's Migrate
//     then adds them again, and the tester's row keeps its completion, its serial 0
//     (rolled-forward). The daemon stays stopped: the row is the run's last.
//
// In each row no phase-finished notice of the tester holds the key verdict (no-verdict).

// statesSerialGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesSerialGroup = "serial-less-completion"

// statesSerialRows is the rows of the group, in the order a run makes them.
var statesSerialRows = []string{"refusal", "resend", "resend-after-pass", "resend-after-fail", "rollback"}

// statesSerialIssues is each issue of the group, by its row.
var statesSerialIssues = []statesIssueSpec{
	{row: "refusal", title: "A completion with no verdict on a test record with no serial is refused, and its pass moves the issue", document: statesVerification, tester: statesPlayedTester},
	{row: "refusal", title: "The daemon refuses the tester's tool a completion with no verdict on a test record with no serial", document: statesVerification, tester: statesPaneTester},
	{row: "resend", title: "A completion the release before recorded is not recorded again", document: statesVerification, tester: statesLatePaneTester},
	{row: "resend-after-pass", title: "A completion the release before passed is not recorded again in reviewing", document: statesVerification, tester: statesLatePaneTester},
	{row: "resend-after-fail", title: "A completion the release before failed is not recorded again in implementing", document: statesVerification, tester: statesLatePaneTester},
	{row: "rollback", title: "The way back keeps the completion of a tester whose verdict moved its issue", document: statesVerification, tester: statesLatePaneTester},
}

// statesCheckStatesMigrations is each migration of this release, newest
// first, the order their ways back run in.
var statesCheckStatesMigrations = []int{20261207134406, 20261207134405, 20261207134404}

// serialLessCompletion makes the group: every row, in statesSerialRows, each after the one before
// whatever it did, and the group's own line.
func (r *statesProof) serialLessCompletion() {
	started := time.Now()
	fmt.Printf("== %s\n", statesSerialGroup)
	failed := len(r.failed)
	rows := map[string]func(){"refusal": r.serialRefusal, "resend": r.serialResend,
		"resend-after-pass": func() { r.serialResendAfter("pass") }, "resend-after-fail": func() { r.serialResendAfter("fail") },
		"rollback": r.serialRollback}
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

// serialRefusal is the row refusal (the group's comment): the daemon's refusal of a completion
// with no verdict naming a test record with no serial, shown to the driver's own tester on the
// row's first issue, then to a real pane's `legion` tool on its second, which sends the completion
// and relays it; then the same completion with the verdict pass, which the daemon takes and the
// issue moves on.
func (r *statesProof) serialRefusal() {
	played, pane := r.issues["refusal"][0], r.issues["refusal"][1]
	r.playTester(played)
	r.record(played, played.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(played)
	status, failure, _ := r.completePlayed(played, statesSummary, "")
	if status != http.StatusBadRequest || failure.Code != "TESTER_VERDICT_REQUIRED" {
		r.fail("refused", "the completion of %s naming the test record with no serial, with no verdict, was answered %d %s %q, want 400 TESTER_VERDICT_REQUIRED",
			played.key, status, failure.Code, failure.Error)
	}
	for _, said := range []string{played.testRecord, "carries no check states serial", "publishes no check states", "verdict pass or fail", "nothing was recorded"} {
		if !strings.Contains(failure.Error, said) {
			r.fail("refused", "the refusal of %s does not say %q: %q", played.key, said, failure.Error)
		}
	}
	r.note("read back: the refusal names the record, why its verdict decides, and the verdict to send: %s", failure.Error)
	time.Sleep(liveSettle)
	r.recordsNothing(played)
	r.takenOnItsVerdict(played, func() time.Time {
		status, failure, posted := r.completePlayed(played, statesSummary, "pass")
		if status != http.StatusOK {
			r.fail("taken", "the completion of %s with the verdict pass was answered %d %s %q, want 200", played.key, status, failure.Code, failure.Error)
		}
		return posted
	})

	r.readyTester(pane)
	r.record(pane, pane.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(pane)
	token := r.token(pane.key, claim.RoleTester)
	from := r.daemon.count()
	result, _ := r.completeAnswer(pane, statesSummary, "")
	for _, said := range []string{"TESTER_VERDICT_REQUIRED", "carries no check states serial", "publishes no check states", "verdict pass or fail"} {
		if !result.isError || !strings.Contains(result.text, said) {
			r.fail("pane-refused", "the tester's legion tool answered the completion of %s naming the test record with no serial, with no verdict (error %t): %q, want the daemon's refusal saying %q",
				pane.key, result.isError, result.text, said)
		}
	}
	line := r.answered(token, from, "pane-refused")
	if !answeredAs(line, http.StatusBadRequest, "TESTER_VERDICT_REQUIRED", pane.testRecord) {
		r.fail("pane-refused", "the daemon answered the pane's completion of %s %s, want 400 TESTER_VERDICT_REQUIRED naming %s", pane.key, answeredLine(line), pane.testRecord)
	}
	r.note("read back: the tool sent the completion, the daemon refused it (%s), and the tool relayed that refusal", answeredLine(line))
	time.Sleep(liveSettle)
	r.recordsNothing(pane)
	r.takenOnItsVerdict(pane, func() time.Time {
		result, posted := r.completeAnswer(pane, statesSummary, "pass")
		if result.isError {
			r.fail("taken", "the tester's legion tool answered the completion of %s with the verdict pass: %q, want it taken", pane.key, result.text)
		}
		return posted
	})
}

// answered is the completion route's line answering a completion of the claim token after the
// daemon log's line from (lateCompletionAnswered), which the daemon writes once it has answered:
// it waits up to statesWithin for it, and fails the row at assertion where the daemon answered
// none, as where the tool sent nothing.
func (r *statesProof) answered(token claim.Token, from int, assertion string) loggedRecord {
	r.t.Helper()
	var line *loggedRecord
	r.until(assertion, "the daemon's answer of a completion of "+string(token), statesWithin, func() bool {
		line = r.daemon.firstAfter(from, func(l loggedRecord) bool {
			return l.Message == lateCompletionAnswered && l.Attrs["claim"] == string(token)
		})
		return line != nil
	})
	return *line
}

// answeredAs says whether line, a line of the completion route's (answered), is its answer with
// status and code to a completion naming the handoff record id.
func answeredAs(line loggedRecord, status int, code, id string) bool {
	return fmt.Sprint(line.Attrs["status"]) == strconv.Itoa(status) && line.Attrs["code"] == code && line.Attrs["handoffId"] == id
}

// takenOnItsVerdict is the end of the row refusal on issue, whose pull request is not opened:
// complete sends the same completion with the verdict pass, which must be taken (taken) and
// answers when; the verdict moves the issue to reviewing within statesWithin of it
// (moves-on-verdict), Dispatch storing no state of the issue and the daemon holding none
// (storedNotSent); and the daemon's row of the tester holds that completion (row-holds-pass). No
// notice of the tester holds the key verdict (no-verdict).
func (r *statesProof) takenOnItsVerdict(issue *statesIssue, complete func() time.Time) {
	r.t.Helper()
	posted := complete()
	r.movesWithin(issue, phase.Reviewing, "moves-on-verdict", posted, "the completion with the verdict pass")
	row := r.testerRow(issue)
	if row.record != issue.testRecord || row.open {
		r.fail("row-holds-pass", "the daemon's row of %s's tester holds %+v after the completion with the verdict pass, want the record %s completed", issue.key, row, issue.testRecord)
	}
	r.note("read back: the completion of %s with the verdict pass is taken, and its tester's row holds the record %s", issue.key, issue.testRecord)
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

// testerVerdict is the verdict the daemon's phases row of issue's tester holds, and its check states
// serial, nil where it holds none, read by plain SQL.
func (r *statesProof) testerVerdict(issue *statesIssue) (string, *int64) {
	r.t.Helper()
	var verdict string
	var serial *int64
	if err := r.st.Pool().QueryRow(context.Background(), `select verdict, states_serial from phases where issue = $1 and role = 'tester'`,
		issue.key).Scan(&verdict, &serial); err != nil {
		r.t.Fatalf("read the verdict and the serial of %s's tester: %v", issue.key, err)
	}
	return verdict, serial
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
// testing of issue naming its test record with verdict, while the issue stands where it stands at
// this read: the issue, its tree's run and its own generation, the serving run (the issue's
// generation, the one a completion the route takes serves), the role, the issue's phase, the task
// of its plan where it has plan rows (each issue of this proof has a plan of one task), that task's
// pass (record.Store.ReturnCounts), the handoff record and the verdict, pass or fail, which that route
// required of a tester. This release's route keys a completion its tester's verdict decides the
// same way (api's answerCompletion).
func (r *statesProof) releaseBeforeKey(issue *statesIssue, verdict string) string {
	r.t.Helper()
	var key string
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.Issue(ctx, tx, issue.key)
		if err != nil || held == nil {
			return fmt.Errorf("read %s: %v", issue.key, err)
		}
		stored, err := r.records.Plan(ctx, tx, issue.key, held.Generation)
		if err != nil {
			return err
		}
		task := ""
		if stored != nil {
			if len(stored.Tasks) != 1 {
				return fmt.Errorf("the plan of %s holds %d tasks, want the one this proof gives each issue", issue.key, len(stored.Tasks))
			}
			task = stored.Tasks[0].Task
		}
		counts, err := r.records.ReturnCounts(ctx, tx, issue.key, held.Generation, task)
		if err != nil {
			return err
		}
		segment := ""
		if task != "" {
			segment = task + ":"
		}
		key = fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%s%d:%s:%s", issue.key, held.TreeRun(), held.Generation, held.Generation, claim.RoleTester,
			held.Phase, segment, counts.Pass, issue.testRecord, verdict)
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
	original := r.dispatch.latest(issue.key, "test")
	// A tester of the release before could send a pass and then a fail naming one test record, each
	// a completion of its own key, so its processed events may hold both.
	before := []string{r.releaseBeforeKey(issue, "fail"), r.releaseBeforeKey(issue, "pass")}
	for _, key := range before {
		if _, err := r.st.Pool().Exec(context.Background(), `insert into processed_events (source, event_id) values ('api', $1)`, key); err != nil {
			r.t.Fatalf("record the release before's completion of %s: %v", issue.key, err)
		}
	}
	r.note("recorded the release before's completions of %s in the daemon's processed events under its keys %q", issue.key, before)
	done := r.resent(issue, original)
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
	r.sameNewestRecord(issue, original)
	if notices := r.testerNotices(issue.key); len(notices) != 0 {
		r.fail("records-nothing", "%s's architect was told %+v after the resent completion, want nothing", issue.key, notices)
	}
	r.note("read back: %s stays in %s, its tester's row holds no handoff, the processed events hold only the release before's keys, its newest test record is the one resent, and its architect was told nothing",
		issue.key, phase.Testing)
	r.noVerdictKey(issue)
}

// serialResendAfter is the row resend-after-pass (verdict pass) or resend-after-fail (verdict fail)
// (the group's comment): the completion the tester's verdict moved the issue at, keyed as the
// release before keyed it, sent again once the run has left its row as that release left it.
func (r *statesProof) serialResendAfter(verdict string) {
	issue := r.issues["resend-after-"+verdict][0]
	results, moved := []statesResult{{"k1", "pass"}, {"k2", "pass"}}, phase.Reviewing
	if verdict == "fail" {
		results, moved = []statesResult{{"k1", "pass"}, {"k2", "fail"}}, phase.Implementing
	}
	r.readyTester(issue)
	r.opened(issue)
	r.record(issue, issue.session, "tester", results...)
	r.writeTestRecord(issue)
	original := r.dispatch.latest(issue.key, "test")
	// Where the issue stands as the tester completes: testing, at the pass before the move.
	before := r.releaseBeforeKey(issue, verdict)
	done := r.complete(issue, statesSummary, verdict)
	r.movesWithin(issue, moved, "moved", done, statesCompletion)
	r.until("moved", "the tester's phase-finished notice of "+issue.key+" on its architect's topic", statesWithin, func() bool {
		return len(r.testerNotices(issue.key)) > 0
	})
	if keys := r.completionKeys(issue); !slices.Equal(keys, []string{before}) {
		r.fail("moved", "the daemon's processed events hold the completion keys %q of %s after its completion, want the release before's [%q]", keys, issue.key, before)
	}
	took := r.testerRow(issue)
	held, serial := r.testerVerdict(issue)
	if took.record != original.ID || took.version != original.Version || took.commit != issue.h1() || took.open || held != verdict || serial != nil {
		r.fail("moved", "the daemon's row of %s's tester holds %+v with the verdict %q and the serial %v after the move, want the completion of %s version %d at %s with the verdict %s and no serial",
			issue.key, took, held, serial, original.ID, original.Version, issue.h1(), verdict)
	}
	r.note("read back: %s moved to %s, its tester's completion keyed %q, its row holding the completion of %s version %d with the verdict %s and no serial (%+v)",
		issue.key, moved, before, original.ID, original.Version, verdict, took)
	r.leaveAsBefore(issue)
	told := len(r.testerNotices(issue.key))
	r.resent(issue, original)
	time.Sleep(liveSettle)
	if got := r.phaseOf(issue, "records-nothing"); got != moved {
		r.fail("records-nothing", "GET /legion/v1/state shows %s in %s after the resent completion, want %s", issue.key, got, moved)
	}
	if row := r.testerRow(issue); row != took {
		r.fail("records-nothing", "the daemon's row of %s's tester holds %+v after the resent completion, want it as it stood, %+v", issue.key, row, took)
	}
	if keys := r.completionKeys(issue); !slices.Equal(keys, []string{before}) {
		r.fail("records-nothing", "the daemon's processed events hold the completion keys %q of %s, want only the release before's [%q]", keys, issue.key, before)
	}
	r.sameNewestRecord(issue, original)
	if notices := r.testerNotices(issue.key); len(notices) != told {
		r.fail("records-nothing", "%s's architect was told %+v after the resent completion, want the %d notices of the move alone", issue.key, notices, told)
	}
	r.note("read back: %s stays in %s, its tester's row is as it stood, the processed events hold only the release before's key, its newest test record is the one resent, and its architect was told nothing more",
		issue.key, moved)
	r.noVerdictKey(issue)
}

// leaveAsBefore leaves the row of issue's tester as the release before left a completion it took:
// the serial 0 this release's migration gives every row that release wrote, beside the verdict
// that release wrote there, which this release wrote too.
func (r *statesProof) leaveAsBefore(issue *statesIssue) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `update phases set states_serial = 0 where issue = $1 and role = 'tester'`, issue.key); err != nil {
		r.t.Fatalf("leave the tester's row of %s as the release before left it: %v", issue.key, err)
	}
	r.note("left the tester's row of %s as the release before left it: the serial 0 beside its verdict", issue.key)
}

// resent has issue's tester send its completion again, with no verdict, through its pane's real
// `legion` tool, and answers the moment of the completion (completeAnswer). Before it sends,
// Dispatch's newest test record of issue must still be original, at its version and with no
// serial, which the tool names (unchanged). The tool must answer HANDOFF_ALREADY_RECORDED, and the
// daemon must have answered the claim's completion 409 HANDOFF_ALREADY_RECORDED naming original at
// its version (already-recorded).
func (r *statesProof) resent(issue *statesIssue, original handoffRecord) time.Time {
	r.t.Helper()
	latest := r.dispatch.latest(issue.key, "test")
	if latest.ID != issue.testRecord || latest.ID != original.ID || latest.Version != original.Version {
		r.fail("unchanged", "Dispatch's newest test record of %s is %s version %d, want the original %s version %d", issue.key, latest.ID, latest.Version, original.ID, original.Version)
	}
	if serial := r.recordSerial(original.ID); serial != nil {
		r.fail("unchanged", "Dispatch answers %s's test record %s with the check states serial %d, want none", issue.key, original.ID, *serial)
	}
	r.note("read back: Dispatch's newest test record of %s is still %s version %d, with no serial", issue.key, original.ID, original.Version)
	token := r.token(issue.key, claim.RoleTester)
	from := r.daemon.count()
	result, done := r.completeAnswer(issue, statesSummary, "")
	if !strings.Contains(result.text, "HANDOFF_ALREADY_RECORDED") {
		r.fail("already-recorded", "the tester's legion tool answered the resent completion of %s (error %t): %q, want the daemon's 409 HANDOFF_ALREADY_RECORDED",
			issue.key, result.isError, result.text)
	}
	line := r.answered(token, from, "already-recorded")
	if !answeredAs(line, http.StatusConflict, "HANDOFF_ALREADY_RECORDED", original.ID) || fmt.Sprint(line.Attrs["handoffVersion"]) != strconv.Itoa(original.Version) {
		r.fail("already-recorded", "the daemon answered the resent completion of %s %s, want 409 HANDOFF_ALREADY_RECORDED naming %s version %d",
			issue.key, answeredLine(line), original.ID, original.Version)
	}
	r.note("read back: the daemon answered the resent completion %s, and the tool relayed it (error %t): %s", answeredLine(line), result.isError, result.text)
	return done
}

// sameNewestRecord holds that Dispatch's newest test record of issue is still original, by id and
// version, after the resent completion: nothing wrote the test handoff again (records-nothing).
func (r *statesProof) sameNewestRecord(issue *statesIssue, original handoffRecord) {
	r.t.Helper()
	if latest := r.dispatch.latest(issue.key, "test"); latest.ID != original.ID || latest.Version != original.Version {
		r.fail("records-nothing", "Dispatch's newest test record of %s is %s version %d after the resent completion, want %s version %d", issue.key, latest.ID, latest.Version, original.ID, original.Version)
	}
}

// serialRollback is the row rollback (the group's comment).
func (r *statesProof) serialRollback() {
	issue := r.issues["rollback"][0]
	done := r.testerRun(issue, []statesResult{{"k1", "pass"}, {"k2", "pass"}}, statesSummary, "pass")
	r.movesWithin(issue, phase.Reviewing, "moved", done, statesCompletion)
	took := r.testerRow(issue)
	held, serial := r.testerVerdict(issue)
	if took.record != issue.testRecord || took.commit != issue.h1() || took.open || held != "pass" || serial != nil {
		r.fail("moved", "%s's tester's row holds %+v with the verdict %q and the serial %v after the move, want the completion naming %s at %s with the verdict pass and no serial",
			issue.key, took, held, serial, issue.testRecord, issue.h1())
	}
	r.note("read back: %s moved to %s, its tester's row holding the completion %+v with the verdict pass and no serial", issue.key, phase.Reviewing, took)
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
			r.fail("kept", "the way back of %d failed: %v", version, err)
		}
		r.note("ran the way back of %d, as an operator runs it:\n%s", version, indentOutput(block))
	}
	kept := r.testerRow(issue)
	var verdict string
	if err := r.st.Pool().QueryRow(ctx, `select verdict from phases where issue = $1 and role = 'tester'`, issue.key).Scan(&verdict); err != nil {
		r.t.Fatalf("read the verdict of %s's tester after the way back: %v", issue.key, err)
	}
	if kept != took || verdict != "" {
		r.fail("kept", "after the way back the daemon's row of %s's tester holds %+v with the verdict %q, want it as the move left it, %+v, with no verdict", issue.key, kept, verdict, took)
	}
	var serialColumn bool
	var versions int
	if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from information_schema.columns where table_name = 'phases' and column_name = 'states_serial'),
		(select count(*) from schema_version where version = any($1))`, statesCheckStatesMigrations).Scan(&serialColumn, &versions); err != nil {
		r.t.Fatalf("read the schema after the way back: %v", err)
	}
	if serialColumn || versions != 0 {
		r.fail("kept", "after the way back phases.states_serial stands (%t) and schema_version holds %d of the rows %v, want neither", serialColumn, versions, statesCheckStatesMigrations)
	}
	r.note("read back: the tester's row of %s keeps its completion (%+v) with no verdict, phases.states_serial is gone, and schema_version holds none of %v", issue.key, kept, statesCheckStatesMigrations)

	if _, err := r.st.Migrate(ctx); err != nil {
		r.fail("rolled-forward", "the roll-forward's Migrate failed: %v", err)
	}
	var rolled *int64
	if err := r.st.Pool().QueryRow(ctx, `select states_serial from phases where issue = $1 and role = 'tester'`, issue.key).Scan(&rolled); err != nil {
		r.fail("rolled-forward", "read the serial of %s's tester after the roll-forward: %v", issue.key, err)
	}
	if after := r.testerRow(issue); after != took || rolled == nil || *rolled != 0 {
		r.fail("rolled-forward", "after the roll-forward the daemon's row of %s's tester holds %+v with the serial %v, want its completion kept with the serial 0", issue.key, after, rolled)
	}
	r.note("read back: the roll-forward's Migrate added phases.states_serial again, and the tester's row of %s keeps its completion, its serial 0", issue.key)
}
