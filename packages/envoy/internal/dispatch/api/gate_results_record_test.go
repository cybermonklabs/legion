// gate_results_record_test.go holds the merge bot's results read at a head (GateReader.ResultsAt)
// to its CI evidence: a check CI proves is answered from the listener's CI record of the issue's
// pull requests at that head, by the one selection the routes and the settler apply, and no check
// run is listed at GitHub for it. The routes' reads list every head as before.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

// gateHeadOf is the head of pull request number of acme/widgets in the twelve-head rig: #70's is
// headCommit, the head newGateRig stores, and each other's a commit of its own.
func gateHeadOf(number int) string {
	if number == 70 {
		return headCommit
	}
	return fmt.Sprintf("7%039d", number)
}

// gateTwelveHeads are the open pull requests of the twelve-head rig, #70 to #81.
var gateTwelveHeads = []int{70, 71, 72, 73, 74, 75, 76, 77, 78, 79, 80, 81}

// newTwelveHeadGateRig is newGateRig with c1, a check CI proves (ciEachHeadVerification), on an
// issue whose twelve pull requests are open, each at a head of its own whose go-checks run GitHub
// lists as a success: a listing read of the check lists all twelve.
func newTwelveHeadGateRig(t *testing.T) gateRig {
	t.Helper()
	r := newGateRig(t, ciEachHeadVerification)
	for _, number := range gateTwelveHeads {
		if number != 70 {
			writeHead(t, r.served.deps.Store, r.repo, number, gateHeadOf(number), "open", r.issue)
		}
		r.github.set(r.repo, gateHeadOf(number), completedRun(int64(900+number), "go-checks", "success"))
	}
	return r
}

// listed is how many times the rig's GitHub listed the check runs of each of numbers' heads in
// acme/widgets, by number.
func (r gateRig) listed(numbers ...int) map[int]int {
	counts := make(map[int]int, len(numbers))
	for _, number := range numbers {
		counts[number] = r.github.requests(r.repo, gateHeadOf(number))
	}
	return counts
}

// listings is how many listings of the twelve heads the rig's GitHub answered in all.
func (r gateRig) listings() int {
	total := 0
	for _, count := range r.listed(gateTwelveHeads...) {
		total += count
	}
	return total
}

// countedRecords is a server's reader of the listener's CI record that counts each read of a pull
// request's record at a head, by owner/repo#number@sha, and answers err in place of each read
// where err is set.
type countedRecords struct {
	inner delivery.CIRecords
	err   error
	mu    sync.Mutex
	reads map[string]int
}

func (c *countedRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	c.mu.Lock()
	c.reads[fmt.Sprintf("%s/%s#%s@%s", owner, repo, number, sha)]++
	c.mu.Unlock()
	if c.err != nil {
		return cistore.State{}, false, c.err
	}
	return c.inner.Head(ctx, owner, repo, number, sha)
}

// counted is the rig with a gate whose server reads the listener's record through a countedRecords
// over the rig's own record, answering err where err is set, and writes its log lines, as JSON,
// into the buffer it answers beside that reader.
func (r gateRig) counted(err error) (gateRig, *countedRecords, *logtest.Buffer) {
	records := &countedRecords{inner: r.served.deps.CIRecords, err: err, reads: map[string]int{}}
	logs := &logtest.Buffer{}
	deps := r.served.deps
	deps.CIRecords, deps.Logger = records, slog.New(slog.NewJSONHandler(logs, nil))
	r.gate = NewGateReader(deps, nil)
	return r, records, logs
}

// logged is the rig with a gate whose server writes its log lines, as JSON, into the buffer it
// answers.
func (r gateRig) logged() (gateRig, *logtest.Buffer) {
	logs := &logtest.Buffer{}
	deps := r.served.deps
	deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	r.gate = NewGateReader(deps, nil)
	return r, logs
}

// gateCheckAt is the check block of the rig's issue as the gate's read at head answers it, its ci
// and its pass_stands there.
func (r gateRig) gateCheckAt(t *testing.T, head, blockID string) displaymodel.CheckBlock {
	t.Helper()
	body, _, _, err := r.gate.s.readIssueChecks(t.Context(), r.issue, head, &ciGate{judged: ciHeadKeyOf(r.repo, head)}, nil)
	if err != nil {
		t.Fatalf("the gate's read of %s at %s: %v", r.issue, head, err)
	}
	for _, check := range body.Checks {
		if check.BlockID == blockID {
			return check
		}
	}
	t.Fatalf("the gate's read of %s at %s holds no check %s", r.issue, head, blockID)
	return displaymodel.CheckBlock{}
}

// TestTheGateAnswersCIFromTheRecordAndListsNothing reads c1 at three of twelve open heads, each
// head's record holding the run of the row. The answer comes from the record: a success passes,
// and a failure or a run still running fails, while GitHub, which lists a success at every head, is
// asked nothing. A read that lists the check's heads lists all twelve each time and answers each
// row from GitHub's success.
func TestTheGateAnswersCIFromTheRecordAndListsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		run     func(number int) map[string]any
		failing []string
	}{
		{"a success in the record", func(number int) map[string]any { return completedRun(int64(900+number), "go-checks", "success") }, nil},
		{"a failure in the record", func(number int) map[string]any { return completedRun(int64(900+number), "go-checks", "failure") }, []string{"c1"}},
		{"a run the record holds running", func(number int) map[string]any { return pendingRun(int64(900+number), "go-checks", "in_progress") }, []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newTwelveHeadGateRig(t)
			for _, number := range []int{70, 71, 72} {
				deliverCIRuns(t, r.github.record, r.repo, number, gateHeadOf(number), []map[string]any{row.run(number)})
			}
			for _, number := range []int{70, 71, 72} {
				got, err := r.gate.ResultsAt(t.Context(), r.issue, gateHeadOf(number), r.repo, r.base, number)
				if err != nil || !got.Read || !slices.Equal(got.Failing, row.failing) {
					t.Errorf("#%d at its head: the gate answers %+v (%v); want read, failing %v", number, got, err, row.failing)
				}
			}
			if r.listings() != 0 {
				t.Fatalf("three reads at a head listed GitHub's check runs %v, by pull request; want no listing", r.listed(gateTwelveHeads...))
			}
		})
	}
}

// TestTheGateReadsTheRecordByTheOneSelection: GitHub lists a go-checks success at #70's head in
// every row, so a listing read that took a run of any App would pass c1. The gate reads the record
// alone, through the selection: a run of another App than the CI App proves nothing, the CI App's
// run passes, a pull request of the issue in another repository at the asked commit is read in its
// own record, a record that lacks the run's suite's facts, one that overflowed, or no record at
// all reads no pass for record_undecided with the results still read, two runs of one suite that
// concluded otherwise with no recorded attempt read ambiguous, and a failed read of the bucket is
// a failed read, read_failed, which leaves the results not read. Each answer the record could not
// decide is logged with the head and the fact it lacks, and no other is; the failed read is logged
// once, with the check, the read that decided it and the CI read's failure. No row lists GitHub.
func TestTheGateReadsTheRecordByTheOneSelection(t *testing.T) {
	t.Parallel()
	const line = "dispatch: merge gate: the listener's CI record cannot decide a check"
	const unreadLine = "dispatch: merge gate: a read that failed decides a check, so the issue's results are not read"
	otherApp := func() map[string]any {
		run := completedRun(81, "go-checks", "success")
		run["app"] = map[string]any{"id": 57789, "slug": "another-app"}
		return run
	}
	inSuite := func(run map[string]any, suite int64) map[string]any {
		run["check_suite"] = map[string]any{"id": suite}
		return run
	}
	for _, row := range []struct {
		name     string
		arrange  func(t *testing.T, r gateRig)
		readErr  error
		read     bool
		failing  []string
		ciCase   string
		reason   string
		fact     string
		infraHit bool
	}{
		{name: "another App's run of the name, and none of the CI App's", read: true, failing: []string{"c1"}, ciCase: ciCaseAbsent,
			arrange: func(t *testing.T, r gateRig) {
				deliverCIRuns(t, r.github.record, r.repo, 70, headCommit, []map[string]any{otherApp()})
			}},
		{name: "the CI App's run of the name", read: true,
			arrange: func(t *testing.T, r gateRig) {
				deliverCIRuns(t, r.github.record, r.repo, 70, headCommit, []map[string]any{completedRun(81, "go-checks", "success")})
			}},
		{name: "a pull request in another repository at the asked commit, whose record holds a failure", read: true, failing: []string{"c1"}, infraHit: true,
			arrange: func(t *testing.T, r gateRig) {
				deliverCIRuns(t, r.github.record, r.repo, 70, headCommit, []map[string]any{completedRun(81, "go-checks", "success")})
				writeHead(t, r.served.deps.Store, "acme/infra", 9, headCommit, "merged", r.issue)
				r.github.set("acme/infra", headCommit, completedRun(82, "go-checks", "success"))
				deliverCIRuns(t, r.github.record, "acme/infra", 9, headCommit, []map[string]any{completedRun(82, "go-checks", "failure")})
			}},
		{name: "a record that lacks the run's suite's facts", read: true, failing: []string{"c1"}, ciCase: ciCaseRecordUndecided, reason: passStandsReasonRecordUndecided,
			fact: "suite facts missing",
			arrange: func(t *testing.T, r gateRig) {
				recordCIRuns(t, r.github.record, r.repo, 70, headCommit, []map[string]any{completedRun(81, "go-checks", "success")})
			}},
		{name: "an overflowed record", read: true, failing: []string{"c1"}, ciCase: ciCaseRecordUndecided, reason: passStandsReasonRecordUndecided,
			fact:    "record overflowed",
			arrange: func(_ *testing.T, r gateRig) { r.github.record.overflow("acme", "widgets", 70, headCommit) }},
		{name: "no record of the head", read: true, failing: []string{"c1"}, ciCase: ciCaseRecordUndecided, reason: passStandsReasonRecordUndecided,
			fact: "no record", arrange: func(*testing.T, gateRig) {}},
		{name: "two runs of one suite that concluded otherwise, with no recorded attempt", read: true, failing: []string{"c1"}, ciCase: cichecks.CaseAmbiguous,
			fact: "earlier attempts not recorded",
			arrange: func(t *testing.T, r gateRig) {
				deliverCIRuns(t, r.github.record, r.repo, 70, headCommit, []map[string]any{
					inSuite(completedRun(81, "go-checks", "failure"), 500), inSuite(completedRun(82, "go-checks", "success"), 500)})
			}},
		{name: "a failed read of the bucket", readErr: errors.New("the bus did not answer"), failing: []string{"c1"},
			ciCase: ciCaseReadFailed, reason: model.PassStandsReasonReadFailed,
			arrange: func(t *testing.T, r gateRig) {
				deliverCIRuns(t, r.github.record, r.repo, 70, headCommit, []map[string]any{completedRun(81, "go-checks", "success")})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, ciEachHeadVerification, "acme/infra")
			r.github.set(r.repo, headCommit, completedRun(81, "go-checks", "success"))
			row.arrange(t, r)
			r, records, logs := r.counted(row.readErr)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
			written := logs.String()
			if err != nil || got.Read != row.read || !slices.Equal(got.Failing, row.failing) {
				t.Errorf("the gate answers %+v (%v); want read %t, failing %v", got, err, row.read, row.failing)
			}
			if row.ciCase != "" {
				check := r.gateCheckAt(t, headCommit, "c1")
				if check.CI == nil || check.CI.Case != row.ciCase {
					t.Errorf("c1's ci at the head is %+v; want the case %s", check.CI, row.ciCase)
				}
				if row.reason != "" && (check.PassStands.Answer != model.PassStandsUnknown || check.PassStands.Reason != row.reason) {
					t.Errorf("c1's pass_stands at the head is %+v; want unknown for %s", check.PassStands, row.reason)
				}
			}
			if infra := records.reads["acme/infra#9@"+headCommit]; row.infraHit && infra != 1 {
				t.Errorf("the gate read acme/infra#9's record at the asked commit %d times; want once", infra)
			}
			if widgets, infra := r.github.requests(r.repo, headCommit), r.github.requests("acme/infra", headCommit); widgets+infra != 0 {
				t.Errorf("the read listed GitHub's check runs %d times in acme/widgets and %d in acme/infra; want no listing", widgets, infra)
			}
			var facts []string
			for _, logged := range logtest.JSONLines(t, written) {
				if logged["msg"] == line && logged["head"] == headCommit && logged["check_run"] == "go-checks" {
					facts = append(facts, fmt.Sprint(logged["fact"]))
				}
			}
			if row.fact == "" && len(facts) != 0 || row.fact != "" && !slices.Equal(facts, []string{row.fact}) {
				t.Errorf("the gate logged %q with the facts %v at the head; want %q", line, facts, row.fact)
			}
			var causes []string
			for _, logged := range logtest.JSONLines(t, written) {
				if logged["msg"] == unreadLine && logged["head"] == headCommit && logged["check"] == "c1" && logged["read"] == gateReadAtHead {
					causes = append(causes, fmt.Sprint(logged["cause"]))
				}
			}
			if row.read && len(causes) != 0 || !row.read && (len(causes) != 1 || !strings.HasPrefix(causes[0], "ci "+string(ciCaseReadFailed)+" at "+headCommit)) {
				t.Errorf("the gate logged %q at the head with the causes %v; want none where the results are read, and one naming the CI read's failure where not", unreadLine, causes)
			}
		})
	}
}

// TestTheGateReadsAnOldNameThroughTheMap: c1 names ciMapOldJob, a job CI renamed, and #70's record
// holds a passing run of its new name alone. While the CI checks map gives the old name no new one,
// the gate reads c1 absent and fails it; once the map in force gives it ciMapUnit, the new job's
// run passes c1 at the gate, as it does in the routes' reads.
func TestTheGateReadsAnOldNameThroughTheMap(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciMapCheck)
	deliverCIRuns(t, r.github.record, r.repo, 70, headCommit, []map[string]any{completedRun(51, ciMapUnit, "success")})
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with no map the gate answers %+v (%v); want c1 failing, as no run of the old name is recorded", got, err)
	}
	storeCIJobMap(t, r.served.deps.Store, ciMapUnit)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("with the map the gate answers %+v (%v); want c1 passing through the renamed job's run", got, err)
	}
}

// TestTheGateLogsTheRecordReadsOfItsReadAtAHead: #70 and #71 of the issue are both open at
// headCommit, and the listener's record holds #70's runs there alone. Each gate read at that head
// writes one line, which names the head it selected and the reads of the record it made: one watch
// of the keys of each of the two pull requests and one get of the one key the watches found. An
// issue with no check CI proves reads no record and writes no line.
func TestTheGateLogsTheRecordReadsOfItsReadAtAHead(t *testing.T) {
	t.Parallel()
	const line = "dispatch: merge gate: read the listener's CI record at a head"
	r := newGateRig(t, ciEachHeadVerification)
	writeHead(t, r.served.deps.Store, r.repo, 71, headCommit, "open", r.issue)
	r.github.set(r.repo, headCommit, completedRun(81, "go-checks", "success"))
	r.github.deliver(t, r.repo, 70, headCommit)
	r, logs := r.logged()
	for range 2 {
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !got.Read || len(got.Failing) != 0 {
			t.Fatalf("the gate answers %+v (%v); want c1 passing", got, err)
		}
	}
	var lines []map[string]any
	for _, logged := range logtest.JSONLines(t, logs.String()) {
		if logged["msg"] == line {
			lines = append(lines, logged)
		}
	}
	want := map[string]any{"issue": r.issue, "repo": r.repo, "number": float64(70), "head": headCommit,
		"ci_heads": float64(1), "watches": float64(2), "gets": float64(1)}
	if len(lines) != 2 {
		t.Fatalf("two gate reads wrote %d lines %q; want one each: %v", len(lines), line, lines)
	}
	for _, logged := range lines {
		for key, value := range want {
			if logged[key] != value {
				t.Errorf("the line says %s=%v; want %v: %v", key, logged[key], value, logged)
			}
		}
	}

	none, noneLogs := newGateRig(t, gateCheck).logged()
	if _, err := none.gate.ResultsAt(t.Context(), none.issue, headCommit, none.repo, none.base, 70); err != nil {
		t.Fatalf("the gate's answer of an issue with no check CI proves: %v", err)
	}
	if held := noneLogs.Lines(line); held != "" {
		t.Fatalf("an issue with no check CI proves wrote %q", held)
	}
}

// TestTheGatesOrdinaryReadReadsARecordGapAsUndecided: on the part rig, whose checks name branches,
// #70's record lacks the facts of its go-checks run's suite. The ordinary read, which decides c1 at
// its subject #70, reads it record_undecided as the read at the head does, so c1 fails and the
// results stay read: a lower pull request that conflicts with #70 is judged. A failed read of the
// bucket leaves the results not read.
func TestTheGatesOrdinaryReadReadsARecordGapAsUndecided(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	r := newPartCIGateRigOf(t, true)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with #70's record lacking its suite's facts the gate answers %+v (%v); want read, c1 failing", got, err)
	}
	failed, _, _ := r.counted(errors.New("the bus did not answer"))
	if got, err := failed.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with the bucket's reads failing the gate answers %+v (%v); want not read, c1 failing", got, err)
	}
}

// TestTheGatesOrdinaryReadReadsTheRecordAtTheAskedHeadAlone: c1 names two parts' branches, so #70
// and #72, open on them, are both its subjects, and only #70's record holds c1's run. Asked at #70's
// head, the gate takes #70's subject alone (gateResultsOf), so it reads no record of #72, neither in
// the read at the head, whose commit #72's is not, nor in the ordinary read, and logs no gap of it.
func TestTheGatesOrdinaryReadReadsTheRecordAtTheAskedHeadAlone(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const first, second = "legion/GATE-1-p1", "legion/GATE-1-p2"
	r := newGateRig(t, ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+first+" "+second+"\"}\n"+
		"Each part's server builds at its head.\n:::\n")
	r.head(t, 70, first, headCommit, nil)
	r.head(t, 72, second, ciEachHeadH3, nil)
	r.github.set(r.repo, headCommit, completedRun(70, "go-checks", "success"))
	r.github.deliver(t, r.repo, 70, headCommit)
	r, records, logs := r.counted(nil)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("at #70's head the gate answers %+v (%v); want read, c1 passing", got, err)
	}
	if read := records.reads[r.repo+"#70@"+headCommit]; read == 0 {
		t.Errorf("the gate read #70's record %d times; want it read: %v", read, records.reads)
	}
	if read := records.reads[r.repo+"#72@"+ciEachHeadH3]; read != 0 {
		t.Errorf("the gate read #72's record %d times; want none, as the gate takes no subject of #72: %v", read, records.reads)
	}
	if held := logs.Lines("dispatch: merge gate: the listener's CI record cannot decide a check"); held != "" {
		t.Errorf("the gate logged a gap of a record it takes no subject from: %s", held)
	}
}

// TestTheRoutesReadsStillListEveryHead: the results routes are no gate's read, so each read of
// c1 on the twelve-head rig lists every open head once, whether it names no commit, names #70's
// head, on either version of the route, or names a commit no pull request heads, where c1's `ci`
// is not_derived_at and names each of the twelve heads.
func TestTheRoutesReadsStillListEveryHead(t *testing.T) {
	t.Parallel()
	r := newTwelveHeadGateRig(t)
	for _, row := range []struct{ name, path string }{
		{"v1 naming no commit", "/api/v1/issues/" + r.issue + "/results"},
		{"v1 at #70's head", "/api/v1/issues/" + r.issue + "/results?at=" + headCommit},
		{"v2 at #70's head", "/api/v2/issues/" + r.issue + "/checks?at=" + headCommit},
		{"v1 at a commit no pull request heads", "/api/v1/issues/" + r.issue + "/results?at=" + mergeCommit},
	} {
		before := r.listed(gateTwelveHeads...)
		if response := dispatchRequest(t, r.handler, http.MethodGet, row.path, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", row.name, response.Code, response.Body.String())
		}
		after := r.listed(gateTwelveHeads...)
		for _, number := range gateTwelveHeads {
			if read := after[number] - before[number]; read != 1 {
				t.Errorf("%s listed #%d's head %d times; want once, as each head of the check", row.name, number, read)
			}
		}
	}
	ci := checkOf(t, readResultsAt(t, r.handler, r.issue, mergeCommit), "c1").CI
	if ci == nil || ci.Case != ciCaseNotDerivedAt {
		t.Fatalf("c1's ci at a commit no pull request heads is %+v; want %s", ci, ciCaseNotDerivedAt)
	}
	for _, number := range gateTwelveHeads {
		if named := fmt.Sprintf("at %s, the head of %s#%d", gateHeadOf(number), r.repo, number); !strings.Contains(ci.Detail, named) {
			t.Errorf("c1's ci at a commit no pull request heads says %q; want it to name %q", ci.Detail, named)
		}
	}
}

// TestTheGateReportsTheHeadsItDidNotList: the gate's read at #70's head answers, as CIHeads, the
// twelve heads a listing read of c1 would have listed, though it lists none; on an issue with no
// check CI proves it answers 0.
func TestTheGateReportsTheHeadsItDidNotList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rig  func(t *testing.T) gateRig
		want int
	}{
		{"twelve open heads of a check CI proves", newTwelveHeadGateRig, 12},
		{"no check CI proves", func(t *testing.T) gateRig { return newGateRig(t, gateCheck) }, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := row.rig(t)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
			if err != nil || got.CIHeads != row.want {
				t.Fatalf("the gate answers %+v (%v); want CIHeads %d", got, err, row.want)
			}
		})
	}
}

// TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails: the owner acceptance's carry from a pass
// at #71's head needs a conflict worker and a base head, and the rig gives the gate neither, so the
// read after the gate's read at #70's head fails. The gate answers that error with CIHeads 12, the
// heads its read at head selected, and nothing else.
func TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails(t *testing.T) {
	t.Parallel()
	r := newTwelveHeadGateRig(t)
	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
	passOwnerAcceptance(t, r, gateHeadOf(71))
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
	if want := (mergebot.IssueResults{CIHeads: 12}); err == nil || !strings.Contains(err.Error(), "read acceptance carry") || !reflect.DeepEqual(got, want) {
		t.Fatalf("the gate answers %+v (%v); want the acceptance carry's error with %+v", got, err, want)
	}
}

// TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone: on the part rig
// (newPartCIGateRig), whose checks name branches, the gate's read at #70's head selects c1's three
// open heads, and the ordinary read then places the checks. Each step of the ordinary read that can
// fail, failed in turn (GateReader.faults), answers an error that carries the planted one, in the
// step's own words, with CIHeads 3 and nothing else, as the failed carry of the owner's acceptance
// does (TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails): the read itself, its comparison, the
// resolve of the issue's repository and the issue's attributed heads.
func TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	r := newPartCIGateRig(t)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !got.Read || got.CIHeads != 3 {
		t.Fatalf("with no step failed the gate answers %+v (%v); want a read with CIHeads 3", got, err)
	}
	for _, row := range []struct {
		step string
		// says is what the step's error says: the planted error's words, and the step's own where it
		// has an error of its own.
		says string
	}{
		{step: "ordinary read", says: "the planted failure of the ordinary read"},
		{step: "comparison", says: "read the checks of " + r.issue + ": the ordinary read answered no comparison\nthe planted failure of the comparison"},
		{step: "resolve", says: "read the repository of " + r.issue + ": the resolve did not answer\nthe planted failure of the resolve"},
		{step: "attributed heads", says: "the planted failure of the attributed heads"},
	} {
		planted := errors.New("the planted failure of the " + row.step)
		r.gate.faults = map[string]error{row.step: planted}
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
		if want := (mergebot.IssueResults{CIHeads: 3}); !errors.Is(err, planted) || err.Error() != row.says || !reflect.DeepEqual(got, want) {
			t.Errorf("with the %s failed the gate answers %+v (%v); want an error that says %q, with %+v", row.step, got, err, row.says, want)
		}
	}
}
