// The production check a merge opens follows the plan the issue ran: the role the project checks
// production with takes the check's look in the session that worked the task where the plan ran
// that role, and in a fresh session where it did not. Each test boots the whole daemon over the
// real Dispatch of this package's tests and walks each issue from its owner's plan to its merge
// (ownerStepsRig, owner_steps_rig_test.go).
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A production check after one merge: under `production_check: tester`, an issue whose plan is
// `implementer tester` waits in verifying at its merge, and the check of its merge gives its first
// look to the tester's own session, the one that tested the task: the claim takes it where its pane
// still runs, and a resume of that session where an idle release has stopped it. An issue whose
// plan is `implementer` runs no tester, and the check's first look opens on a fresh tester session,
// a spawn that resumes none. Each issue waits in verifying while its check is open, and each check
// ends with the tester's report. The control is `production_check: off`, under which the same walk
// opens no check.
func TestAProductionCheckFollowsAPlan(t *testing.T) {
	t.Parallel()
	t.Run("a plan with a tester and a plan with none", func(t *testing.T) {
		r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 2,
			config.Project{ProductionCheck: claim.RoleTester})
		r.givePlan("implementer", "tester")
		r.openGate(phase.Implementing)
		r.walkSteps([]string{"implementer", "tester"})
		tester := r.worker(claim.RoleTester)
		session := tester.session
		opened, lookID := r.lookOpens(tester)
		if got := r.d.claim(tester.token).Session; got != session {
			t.Fatalf("%s's tester holds the session %q at the check's look, want %q, the one that tested the task", r.key, got, session)
		}
		r.reportLook(tester, opened, lookID)

		r.on(r.issues[1].key)
		r.givePlan("implementer")
		r.openGate(phase.Implementing)
		r.walkSteps([]string{"implementer"})
		fresh := r.worker(claim.RoleTester)
		if launches := r.launchesOfRole(claim.RoleTester); len(launches) != 1 || launches[0] != "Spawn" || lastLaunch(t, r.rt, fresh.token).ResumeSessionFile != "" {
			t.Fatalf("%s's tester was launched %v, want one Spawn that resumes no session: no tester ran on the plan implementer, so the check opens on a fresh session", r.key, launches)
		}
		freshOpened, freshLookID := r.lookOpens(fresh)
		r.reportLook(fresh, freshOpened, freshLookID)
	})

	t.Run("control: production_check off opens none", func(t *testing.T) {
		r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
		r.givePlan("implementer", "tester")
		r.openGate(phase.Implementing)
		r.walkSteps([]string{"implementer", "tester"})
		for deadline := time.Now().Add(liveSettle); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if r.checkOpened() {
				t.Fatalf("%s's merge opened a production check under production_check: off", r.key)
			}
		}
	})
}

// checkOpened is whether the walk's issue has a production check in the daemon's store.
func (r *ownerStepsRig) checkOpened() bool {
	r.t.Helper()
	var open bool
	if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from production_checks where issue = $1)`, r.key).Scan(&open); err != nil {
		r.t.Fatalf("read whether %s has a production check: %v", r.key, err)
	}
	return open
}

// lookOpens waits for the merge of the walk's issue to open its production check, the first look
// open for the tester while the issue stands in verifying, its close waiting for the check, and
// for c, the tester's claimant, to be told that look, which its turn then takes up. It answers the
// check's opening time and the look's id, each as the look's task gives it. A launch of c's claim
// after the one its pane came up in is the look's start resuming the claim, which the close had
// suspended: that launch must resume c's own session, and its pane comes up in it (reattach).
func (r *ownerStepsRig) lookOpens(c *stepClaimant) (time.Time, string) {
	t := r.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the merge to open "+r.key+"'s production check", r.checkOpened)
	if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); check.Role != claim.RoleTester || check.Looks != 1 || !check.LookOpen || !check.Open() {
		t.Fatalf("the check the merge of %s opened is %+v, want look 1 open for the tester", r.key, check)
	}
	if got := string(r.d.state().Issues[r.key].Phase); got != string(phase.Verifying) {
		t.Fatalf("%s stands in %s while its production check is open, want verifying: its close waits for the check", r.key, got)
	}
	prompt, told := c.receiveWithin(stepRecordsWait, r.reattach)
	if !told {
		held := r.d.claim(c.token)
		t.Fatalf("%s's tester was told nothing within %s: its claim is %s, and the daemon launched it %v",
			r.key, stepRecordsWait, held.State, r.launchesOfRole(claim.RoleTester))
	}
	// A resumed session is first told why its process ended, and the check's task follows.
	if lead := "Production check of " + r.key + ":"; !strings.HasPrefix(prompt.Message, lead) && !strings.Contains(prompt.Message, "\n\n"+lead) {
		t.Fatalf("%s's tester was told %q, want the first look of the production check", r.key, prompt.Message)
	}
	c.answer()
	c.startTurn(prompt)
	opened, err := checkOpenedAt(prompt.Message)
	if err != nil {
		t.Fatalf("the production check task %v: %s", err, prompt.Message)
	}
	lookID, err := lookIDOf(prompt.Message)
	if err != nil {
		t.Fatalf("the production check task %v: %s", err, prompt.Message)
	}
	return opened, lookID
}

// lookIDOf is the look id that the task of a look of a production check gives (intake.LookIDLine),
// which the look's report gives back, or why the task gives none.
func lookIDOf(task string) (string, error) {
	_, value, found := strings.Cut(task, intake.LookIDLineOpen)
	id, _, closed := strings.Cut(value, intake.LookIDLineClose)
	if !found || !closed || id == "" {
		return "", errors.New("gives no look id")
	}
	return id, nil
}

// checkOpenedAt is the check's opening that the task of a look of a production check names
// (check_opened_at), which the look's report names, or why the task names none.
func checkOpenedAt(task string) (time.Time, error) {
	_, value, found := strings.Cut(task, "check_opened_at `")
	value, _, closed := strings.Cut(value, "`")
	if !found || !closed {
		return time.Time{}, errors.New("names no check_opened_at")
	}
	opened, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("names a check_opened_at that is no RFC 3339 instant: %w", err)
	}
	return opened, nil
}

// reattach is c's pane coming up in its claim's latest launch (attach), which must resume c's own
// session.
func (r *ownerStepsRig) reattach(c *stepClaimant) {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, c.token)
	if file := "/sessions/" + c.session + ".jsonl"; launch.ResumeSessionFile != file {
		t.Fatalf("the daemon launched %s again with the session file %q, want a resume of %s, its own session's", c.token, launch.ResumeSessionFile, file)
	}
	c.attach(launch)
}

// reportLook is c's report of pass on the look its turn took up, which ends the check, and the wait
// for the check to end and for the read of the checks its close queues to close the issue. opened
// and lookID are the check's opening time and the look's id, as the look's task gives them.
func (r *ownerStepsRig) reportLook(c *stepClaimant, opened time.Time, lookID string) {
	t := r.t
	t.Helper()
	if status, body := r.complete(c, api.HandoffCompleteRequest{Summary: "production holds every requirement", Verdict: "pass", CheckOpenedAt: &opened, LookID: lookID}); status != http.StatusOK {
		t.Fatalf("the tester's report on %s's look = %d %s, want 200", r.key, status, body)
	}
	c.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the report to end "+r.key+"'s production check", func() bool {
		return !readProductionCheck(t, r.st.Pool(), r.records, r.key).Open()
	})
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the read after the check's close to close "+r.key, func() bool {
		return string(r.d.state().Issues[r.key].Phase) == string(phase.Done)
	})
}

// A production failure has its own evidence. Results and phase work cannot stand in for a
// delivered reassessment, including while the next change waits for a child's unfinished work.
func TestAProductionReasonRequiresAFreshAssessment(t *testing.T) {
	t.Parallel()
	for _, children := range []bool{false, true} {
		name := "planner working"
		if children {
			name = "awaiting an open child"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hold, deferred, watched := &outboxHold{}, &productionEventGate{}, &watchedKey{}
			r, checks, tester, oldOpening, oldID := productionRecoveryRig(t, func(r *ownerStepsRig) {
				deferred.proxy(t, r, watched)
				r.tune = func(o *overrides) {
					o.holdOutbox = hold.holds
				}
			})
			watched.watch(r.key)
			resultEvent := func(result string) doneByChecksEvent {
				return productionResultEvent(t, checks, result)
			}
			var faultPresent atomic.Bool
			faultPresent.Store(true)
			production := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if faultPresent.Load() {
					http.Error(w, "the outside fault still stands", http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(production.Close)
			observe := func() string {
				t.Helper()
				response, err := production.Client().Get(production.URL)
				if err != nil {
					t.Fatal(err)
				}
				_ = response.Body.Close()
				switch response.StatusCode {
				case http.StatusOK:
					return "pass"
				case http.StatusServiceUnavailable:
					return "fail"
				default:
					t.Fatalf("outside observation = %s", response.Status)
					return ""
				}
			}
			// A result can queue close_read before its report starts the change. Defer that
			// work without a lease while both acknowledged writes precede the fail report.
			hold.hold(r.key, record.OutboxKindCloseRead)
			ownFail := deferred.deferResult(t, checks, "c-sibling", observe())
			siblingPass := deferred.deferResult(t, checks, doneByChecksCheck, "pass")
			checks.reportLook(tester, oldOpening, 1, oldID, observe(), nil)
			tester.endTurn()
			r.waitPhase(phase.Planning)
			planner := r.worker(claim.RolePlanner)
			checks.taskOf(planner)
			generation := checks.issueRow(r.key).Generation
			if generation != 2 || checks.issueRow(r.key).NextChange != generation {
				t.Fatalf("production failure did not start next change 2: %+v", checks.issueRow(r.key))
			}
			if children {
				checks.childFiled(doneByChecksIssueSpec{title: "The child keeps working", number: r.number + 1, head: doneByChecksGearsHead})
				r.waitPhase(phase.AwaitingChildren)
			}
			parent := checks.issueRow(r.key)
			taskState := func(key string, gen uint64) string {
				t.Helper()
				var tasks strings.Builder
				tasks.WriteByte('[')
				if plan := r.storedPlan(key, gen); plan != nil {
					for _, task := range plan.Tasks {
						fmt.Fprintf(&tasks, "%s %q %v;", task.Task, task.State, task.Place)
					}
				}
				tasks.WriteByte(']')
				return tasks.String()
			}
			work := taskState(r.key, generation)
			if work == "[]" || strings.Contains(work, `"done"`) {
				t.Fatalf("next change has no unfinished task: %s", work)
			}
			childWork := ""
			child := ""
			var childGeneration uint64
			if children {
				child = checks.issues[len(checks.issues)-1].key
				childGeneration = checks.issueRow(child).Generation
				childWork = taskState(child, childGeneration)
			}
			preserved := func(assertion string) {
				t.Helper()
				now := checks.issueRow(r.key)
				if now.Generation != generation || now.NextChange != generation || now.NextChanges != 1 ||
					now.Phase != parent.Phase || !reflect.DeepEqual(now.Merge, parent.Merge) ||
					!reflect.DeepEqual(now.ChildrenWait, parent.ChildrenWait) || taskState(r.key, generation) != work {
					t.Fatalf("%s: unchanged production failure cancelled work: phase %s, generation %d, change %d, tasks %s; want %s, %d, %d, %s",
						assertion, now.Phase, now.Generation, now.NextChange, taskState(r.key, generation), parent.Phase, generation, generation, work)
				}
				if children && (checks.issueRow(child).Phase != phase.Planning ||
					checks.issueRow(child).Generation != childGeneration || taskState(child, childGeneration) != childWork) {
					t.Fatalf("%s: child work was cancelled", assertion)
				}
				t.Logf("assertion %s: change %d and unfinished parent/child work preserved", assertion, generation)
			}
			wait := checks.storedWait(r.key)
			if wait.NextChange == nil || len(wait.NextChange.Reasons) != 1 ||
				wait.NextChange.Reasons[0].Kind != record.DefectKindProduction || wait.NextChange.Reasons[0].Text == "" {
				t.Fatalf("the change names no carried production failure: %+v", wait.NextChange)
			}
			failure := wait.NextChange.Reasons[0]
			receiveLook := func(assertion string, look int, take bool) (time.Time, string) {
				t.Helper()
				prompt, told := tester.receiveWithin(stepRecordsWait, checks.relaunched)
				if !told {
					t.Fatalf("%s: reassessment task was not delivered", assertion)
				}
				opening, openingErr := checkOpenedAt(prompt.Message)
				id, idErr := lookIDOf(prompt.Message)
				current := readProductionCheck(t, r.st.Pool(), r.records, r.key)
				if openingErr != nil || idErr != nil || id != current.CurrentLookID() || !current.OpenedAt.Equal(opening) ||
					current.Looks != look || !current.LookOpen || !current.Open() || current.Generation != generation ||
					current.MergeSHA != parent.Merge.SHA || !current.Reassesses(checks.issueRow(r.key)) ||
					!slices.ContainsFunc(current.ReassessmentReasons(checks.issueRow(r.key)), func(d record.WaitReason) bool { return d.ID == failure.ID }) {
					t.Fatalf("%s: task does not identify its current assessment and carried failure: %s; check %+v; errors %v, %v",
						assertion, prompt.Message, current, openingErr, idErr)
				}
				if !strings.Contains(prompt.Message, failure.Text) {
					t.Fatalf("%s: task does not name carried failure %d's text %q: %s", assertion, failure.ID, failure.Text, prompt.Message)
				}
				if take {
					tester.answer()
					tester.startTurn(prompt)
				}
				t.Logf("assertion %s: look %d delivered for failure %d at generation %d and retained merge %s",
					assertion, look, failure.ID, generation, parent.Merge.SHA)
				return opening, id
			}
			readOnly := func(label string) {
				t.Helper()
				// An artifact.version of the Verification document queues a close read without
				// recording a result. Append only prose, leaving every check block unchanged.
				artifact, versions, err := checks.documentListing(r.key, "verification-md")
				if err != nil || len(versions) == 0 {
					t.Fatalf("find the Verification document for %s: versions %v, error %v", label, versions, err)
				}
				version := versions[len(versions)-1]
				markdown, err := checks.versionMarkdown(artifact, version)
				if err != nil {
					t.Fatal(err)
				}
				architect := r.worker(claim.RoleArchitect)
				checks.awaitHolds(architect)
				if status, body := checks.editDocument(r.key, architect, "verification.md", markdown+"\n\n"+label+"\n"); status != http.StatusCreated {
					t.Fatalf("append Verification prose for %s = %d %s, want 201", label, status, body)
				}
				at := checks.awaitApplied("the Verification prose edit for "+label, r.key, func(event doneByChecksEvent) bool {
					var payload struct {
						ArtifactID string `json:"artifact_id"`
						Version    struct {
							Number int `json:"number"`
						} `json:"version"`
					}
					return event.Type == "artifact.version" && json.Unmarshal(event.Payload, &payload) == nil &&
						payload.ArtifactID == artifact && payload.Version.Number == version+1
				})
				checks.awaitCloseRead(r.key, label, at, eachPasses(doneByChecksCheck))
			}
			replayResult := func(result, label string) {
				t.Helper()
				event := resultEvent(result)
				at := deferred.replay(t, checks, event)
				checks.awaitCloseRead(r.key, label, at, eachPasses(doneByChecksCheck))
			}
			freshRead := func(what string) string {
				t.Helper()
				result := checks.record("pass", doneByChecksMergeCommit)
				at := checks.awaitResultFact(result)
				checks.awaitCloseRead(r.key, what, at, eachPasses(doneByChecksCheck))
				return result
			}
			removeAssessment := func(opened time.Time) {
				t.Helper()
				if _, err := r.st.Pool().Exec(t.Context(), "delete from production_checks where issue = $1 and opened_at = $2", r.key, opened); err != nil {
					t.Fatal(err)
				}
			}
			unchangedByLateResults := func(label string, results ...string) {
				t.Helper()
				before := readProductionCheck(t, r.st.Pool(), r.records, r.key)
				var rows, looks int
				counts := func() (int, int) {
					t.Helper()
					var rows, looks int
					if err := r.st.Pool().QueryRow(t.Context(), `select count(*), coalesce(sum(looks), 0)
						from production_checks where issue = $1`, r.key).Scan(&rows, &looks); err != nil {
						t.Fatal(err)
					}
					return rows, looks
				}
				rows, looks = counts()
				for _, result := range results {
					event := resultEvent(result)
					if event.Seq > before.ResultFloor || before.ResultFloor == 0 {
						t.Fatalf("%s: acknowledged result %s at %d is outside closing floor %d", label, result, event.Seq, before.ResultFloor)
					}
					at := deferred.replay(t, checks, event)
					checks.awaitCloseRead(r.key, label, at, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
				}
				after := readProductionCheck(t, r.st.Pool(), r.records, r.key)
				gotRows, gotLooks := counts()
				if !reflect.DeepEqual(before, after) || gotRows != rows || gotLooks != looks {
					t.Fatalf("%s: late results started an assessment: before %+v (%d rows/%d looks), after %+v (%d rows/%d looks)",
						label, before, rows, looks, after, gotRows, gotLooks)
				}
				preserved(label)
			}
			hold.release(r.key)
			unchangedByLateResults("original failed generation's delayed own and sibling results", ownFail, siblingPass)
			// An adversarial legacy pass belongs to this generation but predates the failure.
			// Plant only this input; the daemon still consumes the real result and read.
			old := readCheckOpenedAt(t, r.st.Pool(), r.records, record.ProductionCheck{Issue: r.key, OpenedAt: oldOpening})
			stale := old
			stale.Generation, stale.OpenedGeneration = generation, generation
			stale.OpenedAt = old.OpenedAt.Add(-time.Microsecond)
			stale.Outcome = record.CheckRecorded
			putProductionCheck(t, r.st.Pool(), r.records, stale)
			// The real ordering probe must not add an independent CHECK reason to the
			// production-only refusals. Retract it through Dispatch, keeping its event.
			// The stale assessment suppresses a new look while that check gains its pass;
			// neither action resolves the reported production failure or clears the fault.
			retractProductionResults(t, checks, ownFail)
			neutral := checks.recordCheck("c-sibling", "pass", doneByChecksMergeCommit)
			neutralAt := checks.awaitResultFact(neutral)
			checks.awaitCloseRead(r.key, "the ordering probe no longer holds the production-only assertions", neutralAt,
				eachPasses(doneByChecksCheck, "c-sibling"))
			freshRead("an unrelated result with an old pass")
			preserved("unchanged-failure preservation (old-pass refusal)")
			removeAssessment(stale.OpenedAt)

			openingResult := freshRead("an unrelated result requests a real assessment")
			preserved("unchanged-failure preservation")
			if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); check.RelookSeq == 0 {
				t.Fatal("the opening result was not consumed by its reassessment")
			}
			opened, firstID := receiveLook("initial reassessment delivery", 1, true)
			if opened.Equal(oldOpening) {
				t.Fatal("reassessment reused the failed assessment's opening")
			}
			if status, body := r.complete(tester, api.HandoffCompleteRequest{Summary: "another assessment's pass", Verdict: "pass",
				CheckOpenedAt: &opened, LookID: oldID}); status != http.StatusConflict || !strings.Contains(body, `"CHECK_LOOK_NOT_OPEN"`) {
				t.Fatalf("different-assessment refusal: got %d %s, want 409 CHECK_LOOK_NOT_OPEN", status, body)
			}
			checks.reportRefused(tester, oldOpening, 1, "pass")
			preserved("different-assessment refusal")

			// A newer pass of another merge cannot answer this failure at M.
			wrong := readProductionCheck(t, r.st.Pool(), r.records, r.key)
			wrong.OpenedAt = time.Now().UTC().Truncate(time.Microsecond)
			wrong.MergeSHA = doneByChecksSecondMerge
			closed := wrong.OpenedAt
			wrong.ClosedAt, wrong.LookOpen, wrong.Outcome = &closed, false, record.CheckRecorded
			putProductionCheck(t, r.st.Pool(), r.records, wrong)
			freshRead("a pass of another merge")
			preserved("wrong-merge refusal")
			removeAssessment(wrong.OpenedAt)

			wake := time.Now().Add(time.Hour)
			checks.reportLook(tester, opened, 1, firstID, "pending", &wake)
			tester.endTurn()
			pendingResult := freshRead("pending")
			preserved("pending preservation")
			// Bring forward only the durable timer, as the existing look-ID proof does.
			wakeNow := func() {
				t.Helper()
				if _, err := r.st.Pool().Exec(t.Context(), "update outbox set next_at = now() where issue = $1 and kind = 'check_wake'", r.key); err != nil {
					t.Fatal(err)
				}
			}
			wakeNow()
			again, secondID := receiveLook("pending wake delivery", 2, true)
			if !again.Equal(opened) || secondID == firstID {
				t.Fatal("pending wake changed assessment identity")
			}
			if status, body := r.complete(tester, api.HandoffCompleteRequest{Summary: "superseded look's pass", Verdict: "pass",
				CheckOpenedAt: &opened, LookID: firstID}); status != http.StatusConflict || !strings.Contains(body, `"CHECK_LOOK_NOT_OPEN"`) {
				t.Fatalf("superseded-look refusal: got %d %s, want 409 CHECK_LOOK_NOT_OPEN", status, body)
			}
			preserved("superseded-look refusal")

			// The fake runtime loses the actual checking process. Its one-death budget makes the
			// real supervisor emit ClaimFailedOf with this look's opening.
			r.rt.ScriptProbeOf(tester.token, fake.ProbeResult{Kind: runtime.Gone})
			tester.closeConn()
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the checking claim to fail", func() bool {
				return r.d.claim(tester.token).State == string(supervise.StateFailed)
			})
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "claim-failure look attribution", func() bool {
				check := readProductionCheck(t, r.st.Pool(), r.records, r.key)
				return !check.LookOpen && check.FailedLooks == 1
			})
			failed := readProductionCheck(t, r.st.Pool(), r.records, r.key)
			if failed.Generation != generation || !failed.OpenedAt.Equal(opened) || failed.Looks != 2 ||
				!failed.Open() || failed.WakeAt == nil {
				t.Fatalf("claim-failure look attribution: %+v, want current-generation look 2 ended with its supported retry", failed)
			}
			preserved("claim-failure unchanged step")
			wakeNow()
			retryOpening, retryID := receiveLook("claim-failure supported retry", 3, true)
			if !retryOpening.Equal(opened) {
				t.Fatal("the claim retry changed the assessment's opening")
			}
			if _, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now() where issue = $1 and kind = 'check_look'
				and (payload->>'look')::int = 3`, r.key); err != nil {
				t.Fatal(err)
			}
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the current look's timeout", func() bool {
				return !readProductionCheck(t, r.st.Pool(), r.records, r.key).LookOpen
			})
			// A timed-out current look still reports until a later look replaces it.
			checks.reportLook(tester, retryOpening, 3, retryID, "pending", &wake)
			tester.endTurn()
			readOnly("claim-failure retry report preservation")
			preserved("claim-failure retry report preservation")

			// Make the existing whole-check bound due, with no look open. Its own outbox row
			// must deliver the final look, not apply an ordinary rerun's not_run shortcut.
			if _, err := r.st.Pool().Exec(t.Context(), `update production_checks set bound_at = now()
				where issue = $1 and opened_at = $2`, r.key, opened); err != nil {
				t.Fatal(err)
			}
			if _, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now()
				where issue = $1 and kind = 'check_bound' and (payload->>'openedAt')::timestamptz = $2`, r.key, opened); err != nil {
				t.Fatal(err)
			}
			finalOpening, finalID := receiveLook("final-bound look delivery", 4, true)
			if !finalOpening.Equal(opened) || !readProductionCheck(t, r.st.Pool(), r.records, r.key).Last {
				t.Fatal("final-bound look delivery: the bound did not deliver this assessment's last look")
			}
			finalSibling := deferred.deferResult(t, checks, doneByChecksCheck, "pass")
			checks.reportLook(tester, finalOpening, 4, finalID, "pending", nil)
			tester.endTurn()
			readOnly("final pending preservation")
			final := readProductionCheck(t, r.st.Pool(), r.records, r.key)
			if final.Open() || final.Outcome != record.CheckNotRun || final.Looks != 4 {
				t.Fatalf("final pending outcome: %+v, want not_run at look 4", final)
			}
			preserved("final pending preservation")
			unchangedByLateResults("final pending's delayed sibling result", finalSibling)
			replayResult(openingResult, "opening result redelivered after the bound")
			replayResult(pendingResult, "a result consumed during the look redelivered after the bound")
			for i := range 2 {
				readOnly(fmt.Sprintf("a repeated read after the bound %d", i))
			}
			if current := readProductionCheck(t, r.st.Pool(), r.records, r.key); current.Open() || current.Looks != 4 {
				t.Fatalf("duplicate-result/read loop protection: %+v, want no look after final pending", current)
			}
			preserved("duplicate-result/read loop protection")

			laterResult := freshRead("a later result requests reassessment after not_run")
			laterOpening, laterID := receiveLook("later result-triggered reassessment delivery", 5, true)
			if !laterOpening.Equal(opened) {
				t.Fatal("later result-triggered reassessment lost its failure binding")
			}
			laterFail := deferred.deferResult(t, checks, "c-sibling", observe())
			laterSibling := deferred.deferResult(t, checks, doneByChecksCheck, "pass")
			reported := checks.reportLook(tester, laterOpening, 5, laterID, observe(), nil)
			tester.endTurn()
			checks.awaitCloseRead(r.key, "failed reassessment", reported, eachPasses(doneByChecksCheck))
			unchangedByLateResults("failed reassessment's delayed own and sibling results", laterFail, laterSibling)
			// Keep the delayed-failure proof above, then remove only its code-check reason.
			// With both checks passing, the failed production report alone must hold work.
			retractedAt := retractProductionResults(t, checks, laterFail)
			checks.awaitCloseRead(r.key, "the later ordering probe no longer masks the failed assessment", retractedAt,
				eachPasses(doneByChecksCheck, "c-sibling"))
			preserved("failed-assessment preservation")
			replayResult(laterResult, "the later result redelivered after its look ended")
			readOnly("a repeated read after the later look")
			if current := readProductionCheck(t, r.st.Pool(), r.records, r.key); current.Open() || current.Looks != 5 ||
				!current.OpenedAt.Equal(opened) {
				t.Fatalf("later-result redelivery protection: %+v, want no second look of the same result", current)
			}

			freshRead("a supported assessment after the failed one")
			repeatedOpening, repeatedID := receiveLook("supported reassessment after a failure", 6, true)
			checks.reportLook(tester, repeatedOpening, 6, repeatedID, "pending", nil)
			tester.endTurn()
			readOnly("a repeated final pending assessment")
			if current := readProductionCheck(t, r.st.Pool(), r.records, r.key); current.Open() ||
				current.Outcome != record.CheckNotRun || !current.OpenedAt.Equal(opened) {
				t.Fatalf("repeated final pending outcome: %+v, want the same assessment not_run", current)
			}
			preserved("repeated final pending preservation")
			freshRead("a later result requests fresh recovery after not_run")
			recoveredOpening, recoveryID := receiveLook("fresh-session held reassessment", 7, false)
			if !recoveredOpening.Equal(opened) {
				t.Fatal("the result-triggered look lost its assessment identity")
			}
			if pending := r.d.claim(tester.token).Pending; pending == nil || pending.Phase != "" {
				t.Fatalf("fresh-session held reassessment: the claim holds no pending look task: %+v", pending)
			}
			// The operator's view of the claim withholds the look id (api's withheldTask), so the
			// claim's stored task is where it is read.
			current := readProductionCheck(t, r.st.Pool(), r.records, r.key).CurrentLookID()
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the claim's stored task to name the current look and carried failure's text", func() bool {
				var task string
				if err := r.st.Pool().QueryRow(t.Context(), `select task from pending_task_deliveries where claim_token = $1`,
					string(tester.token)).Scan(&task); err != nil {
					return false
				}
				id, err := lookIDOf(task)
				return err == nil && id == current && strings.Contains(task, failure.Text)
			})
			session := tester.session
			if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(tester.token)+"/retry",
				api.RetryRequest{FreshSession: true}, true); status != http.StatusOK && status != http.StatusAccepted {
				t.Fatalf("reassessment fresh-session request: %d %s, want 200 or 202", status, body)
			}
			recoveredOpening, recoveryID = receiveLook("reassessment fresh-session task delivery", 7, true)
			if tester.session == session {
				t.Fatal("reassessment fresh-session task delivery: the old session was resumed")
			}
			preserved("fresh-session unchanged step")
			r.restartWith(func() {
				if _, err := r.st.Pool().Exec(t.Context(), `update production_checks set opened_generation = null
					where issue = $1 and opened_at = $2`, r.key, opened); err != nil {
					t.Fatal(err)
				}
			})
			if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); !check.Open() || check.Looks != 7 ||
				check.CurrentLookID() != recoveryID || !check.OpenedAt.Equal(opened) ||
				check.Generation != generation || check.OpenedGeneration != generation {
				t.Fatalf("daemon recovery changed the current assessment: %+v", check)
			}
			preserved("daemon recovery")
			faultPresent.Store(false)
			siblingRecovery := checks.recordCheck("c-sibling", observe(), doneByChecksMergeCommit)
			recoveredAt := checks.awaitResultFact(siblingRecovery)
			checks.awaitCloseRead(r.key, "fresh results before the production report", recoveredAt, eachPasses(doneByChecksCheck, "c-sibling"))
			preserved("fresh results still need a production report")
			reported = checks.reportLook(tester, recoveredOpening, 7, recoveryID, observe(), nil)
			tester.endTurn()
			checks.awaitCloseRead(r.key, "fresh production recovery", reported, eachPasses(doneByChecksCheck, "c-sibling"))
			checks.awaitIssue(r.key, "fresh recovery ends the no-PR change", inPhase(phase.Verifying))
			ended := checks.issueRow(r.key)
			if ended.Generation != generation || ended.NextChange != 0 || ended.NextChanges != 1 ||
				!strings.Contains(taskState(r.key, generation), `"done"`) {
				t.Fatalf("fresh-recovery end: generation %d, change %d of %d, tasks %s", ended.Generation, ended.NextChange, ended.NextChanges, taskState(r.key, generation))
			}
			// A merge's end marks the carried failure merged (workflow's changeMerged); the end with no
			// pull request leaves it unmerged and the retained merge as it stood.
			var carried *record.Defect
			if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				carried, err = r.records.Defect(ctx, tx, r.key, failure.ID)
				return err
			}); err != nil {
				t.Fatalf("read the carried failure %d: %v", failure.ID, err)
			}
			if carried == nil || carried.MergedAt != nil || ended.Merge.SHA != parent.Merge.SHA || ended.Merge.Number != parent.Merge.Number {
				t.Fatalf("fresh-recovery end: carried failure %+v, retained merge %+v, want the failure unmerged and the merge %+v kept: an end with no pull request",
					carried, ended.Merge, parent.Merge)
			}
			planner.endTurn()
			freshRead("another result after the end")
			if now := checks.issueRow(r.key); now.Generation != generation || now.NextChange != 0 || now.NextChanges != 1 {
				t.Fatalf("ended work started another change: %+v", now)
			}
			if children && (checks.issueRow(child).Phase != phase.Planning ||
				checks.issueRow(child).Generation != childGeneration || taskState(child, childGeneration) != childWork) {
				t.Fatal("fresh recovery cancelled child work")
			}
			if held := r.d.claim(planner.token); held.Pending != nil {
				t.Fatalf("ended task has further planner work: %+v", held.Pending)
			}
			t.Logf("assertion fresh-recovery end: verifying at generation %d, no pull request, no extra change or child cancellation", generation)
		})
	}
}

// productionRecoveryRig walks the existing owner-plan rig through a real merge and delivers its
// production task. The extra unobserved check keeps verifying visible after a no-PR recovery.
// Its daemon sweeps its outbox lanes every doneByChecksOutboxSweep, and then takes any tune
// configure sets: the tests on it bring a look's wake, timeout or bound due by SQL, and the lane's
// own timer still waits for the time the row was queued for, so the row runs at the next sweep,
// which at the daemon's own outboxLease is up to 30 s of the wall clock per row.
func productionRecoveryRig(t *testing.T, configure ...func(*ownerStepsRig)) (*ownerStepsRig, *doneByChecksRig, *stepClaimant, time.Time, string) {
	t.Helper()
	natsURL := workflowNATS(t)
	github := newDoneByChecksGitHub(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL),
		startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github.url}), 1,
		config.Project{ProductionCheck: claim.RoleTester}, func(r *ownerStepsRig) {
			r.github.url = github.url
			r.cfg.LaunchFailureLimit = 1
			for _, setup := range configure {
				setup(r)
			}
			tune := r.tune
			r.tune = func(o *overrides) {
				o.outboxSweep = doneByChecksOutboxSweep
				if tune != nil {
					tune(o)
				}
			}
		})
	checks := &doneByChecksRig{stepRecordsRig: r.stepRecordsRig, standIn: github}
	r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, http.StatusOK, nil)
	r.document("verification.md", doneByChecksVerification+
		"\n:::check{#c-observation surface=\"cli\" when=\"before_merge\" run=\"go test ./internal/widgets/\"}\nA separate observation is recorded.\n:::\n"+
		"\n:::check{#c-sibling surface=\"cli\" when=\"after_merge\" run=\"go test ./internal/widgets/\"}\nA sibling production observation is recorded.\n:::\n")
	github.open(r.number, claim.IssueBranch(r.key), stepRecordsHead)
	checks.awaitProcessed("github", checks.publishPull(r.number, "opened"))
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	r.runStep("implementer", answerPass, phase.Testing)
	r.runStep("tester", answerPass, phase.Merging)
	r.retro()
	merged, status, body := checks.mergeAndComplete(r.number, doneByChecksMergeCommit)
	if status != http.StatusOK {
		t.Fatalf("merger completion = %d %s, want 200", status, body)
	}
	checks.awaitCloseRead(r.key, "merge M", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	tester := r.worker(claim.RoleTester)
	opened, id, _ := checks.lookOf(tester, 1, stepRecordsWait)
	return r, checks, tester, opened, id
}

// A look and a testing step can use the same tester claim, but only one task owns its failure.
// After a delivered assessment pends, failing the later phase must leave that phase's work where it
// stands, not charge the retired look. Since the workflow core's worker_lost (INFRA-3570 S6) a
// failed claim holds nothing: the core owes the testing step's entry again, so the claim is started
// again for that step, holding its interrupted testing-phase task. A due assessment wake must then
// neither take that task nor start the claim again for the look.
func TestAReassessmentDoesNotOwnItsTestersLaterPhaseFailure(t *testing.T) {
	t.Parallel()
	r, checks, tester, opening, id := productionRecoveryRig(t)
	checks.reportLook(tester, opening, 1, id, "fail", nil)
	tester.endTurn()
	r.waitPhase(phase.Planning)
	// The next change uses the default line: its planner hands off to implementing.
	r.runStep("planner", answerPass, phase.Implementing)
	result := checks.record("pass", doneByChecksMergeCommit)
	at := checks.awaitResultFact(result)
	checks.awaitCloseRead(r.key, "the retained merge's assessment", at, eachPasses(doneByChecksCheck))
	opening, id, _ = checks.lookOf(tester, 1, stepRecordsWait)
	wake := time.Now().Add(time.Hour)
	checks.reportLook(tester, opening, 1, id, "pending", &wake)
	tester.endTurn()
	before := readProductionCheck(t, r.st.Pool(), r.records, r.key)
	// Open the corrective PR only after the assessment began.
	r.number++
	checks.standIn.open(r.number, claim.IssueBranch(r.key), stepRecordsHead)
	checks.awaitProcessed("github", checks.publishPull(r.number, "opened"))
	implementer := r.worker(claim.RoleImplementer)
	checks.taskOf(implementer)
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	checks.taskOf(tester)
	takenWork := r.d.claim(tester.token).Pending
	if takenWork == nil || takenWork.Phase != phase.Testing {
		t.Fatalf("the tester did not take its testing-phase task: %+v", takenWork)
	}
	launchesBefore := len(r.launchesOfRole(claim.RoleTester))
	r.rt.ScriptProbeOf(tester.token, fake.ProbeResult{Kind: runtime.Gone})
	tester.closeConn()
	tester.waitState(supervise.StateFailed)
	failed := r.d.claim(tester.token).Generation
	checks.awaitProcessed(terminalSource, fmt.Sprintf("supervise:%s:%d:failed", tester.token, failed))
	stands := checks.issueRow(r.key)
	if stands.Phase != phase.Testing || stands.Hold != nil || stands.NextChange != stands.Generation {
		t.Fatalf("same-role phase failure moved the wrong work: %+v", stands)
	}
	if after := readProductionCheck(t, r.st.Pool(), r.records, r.key); !reflect.DeepEqual(after, before) {
		t.Fatalf("same-role phase failure was charged to the retired assessment: before %+v, after %+v", before, after)
	}
	// The core owes the testing step's entry again (worker_lost), so the claim is started again for
	// that step before any look: wait for that start and its launch, so the wake below is measured
	// against both. The start raises the claim's generation before it calls the runtime
	// (supervise's writeTry), so the generation alone can be read before the launch is counted.
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the testing step's owed entry to start and launch the failed tester again", func() bool {
		return r.d.claim(tester.token).Generation > failed && len(r.launchesOfRole(claim.RoleTester)) > launchesBefore
	})
	// A death takes the confirmed task back under a fresh delivery ID before failing the claim
	// (supervise.takeBackInterrupted), and the step's start finds the claim holding it (not delivered
	// again). Keep that durable held task and the launches so far as the wake's baseline.
	phaseWork := r.d.claim(tester.token).Pending
	if phaseWork == nil || phaseWork.Phase != takenWork.Phase || phaseWork.Task != takenWork.Task ||
		!phaseWork.QueuedAt.Equal(takenWork.QueuedAt) || phaseWork.ConfirmedAt != nil || !phaseWork.Interrupted {
		t.Fatalf("the tester started again for its step lost its interrupted testing-phase task: took %+v, held %+v", takenWork, phaseWork)
	}
	restarted := r.d.claim(tester.token).Generation
	launches := len(r.launchesOfRole(claim.RoleTester))
	if _, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now()
		where issue = $1 and kind = 'check_wake'`, r.key); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the assessment wake to open its next look", func() bool {
		return readProductionCheck(t, r.st.Pool(), r.records, r.key).Looks == 2
	})
	// Observe the start's attempted delivery or a new process, not a delay in which it might
	// simply not have run yet. A faulty retry is then an immediate state assertion failure.
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the reassessment start to be attempted", func() bool {
		var attempted bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox
			where issue = $1 and kind = 'supervise' and (payload->>'checkLook')::int = 2 and attempts > 0)`, r.key).Scan(&attempted); err != nil {
			t.Fatal(err)
		}
		return attempted || len(r.launchesOfRole(claim.RoleTester)) > launches
	})
	if c := r.d.claim(tester.token); c.Generation != restarted || len(r.launchesOfRole(claim.RoleTester)) != launches || c.Pending == nil ||
		c.Pending.Phase != phase.Testing || c.Pending.ID != phaseWork.ID || !reflect.DeepEqual(c.Pending, phaseWork) {
		t.Fatalf("an assessment wake retried the phase worker or took its task: claim %+v (generation %d, launches %d, want %d and %d), pending %+v, want %+v",
			c, c.Generation, len(r.launchesOfRole(claim.RoleTester)), restarted, launches, c.Pending, phaseWork)
	}
	if now := checks.issueRow(r.key); now.Phase != phase.Testing || now.Hold != nil || now.Generation != stands.Generation ||
		now.NextChange != stands.NextChange {
		t.Fatalf("an assessment wake changed the failed phase work: %+v", now)
	}
}

// A writer can commit between the report's Dispatch snapshot and its local close. That cursor is
// a causal prefix, not an atomic close: delivery after close requests one look, while delivery
// before close is spent without another look. Both use the same actual result and its canonical
// replay envelope, with first delivery deferred before application only in the after-close case.
func TestAProductionReportPrefixKeepsConcurrentResults(t *testing.T) {
	t.Parallel()
	for _, whileOpen := range []bool{false, true} {
		name := "consumed after close"
		if whileOpen {
			name = "consumed while open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var afterSnapshot atomic.Pointer[func(*http.Response) error]
			var pauseOutbox atomic.Bool
			hold, deferred, watched := &outboxHold{}, &productionEventGate{}, &watchedKey{}
			r, checks, tester, originalOpening, originalID := productionRecoveryRig(t, func(r *ownerStepsRig) {
				productionPrefixProxy(t, r, watched, &afterSnapshot)
				deferred.proxy(t, r, watched)
				r.tune = func(o *overrides) {
					o.holdOutbox = func(row record.OutboxRow) bool {
						return hold.holds(row) || pauseOutbox.Load() && row.Issue == r.key
					}
				}
			})
			watched.watch(r.key)
			checks.reportLook(tester, originalOpening, 1, originalID, "fail", nil)
			tester.endTurn()
			r.waitPhase(phase.Planning)
			planner := r.worker(claim.RolePlanner)
			checks.taskOf(planner)
			result := checks.record("pass", doneByChecksMergeCommit)
			at := checks.awaitResultFact(result)
			checks.awaitCloseRead(r.key, "the assessment's opening result", at, eachPasses(doneByChecksCheck))
			opened, lookID, _ := checks.lookOf(tester, 1, stepRecordsWait)
			work := checks.issueRow(r.key)
			plan := r.storedPlan(r.key, work.Generation)
			hold.hold(r.key, record.OutboxKindCloseRead)
			// Drain in-flight work before arming the issue-row hold, so no leased outbox
			// reader can take the report's response barrier. Held rows are deferred unleased.
			pauseOutbox.Store(true)
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the report's outbox readers to be unleased", func() bool {
				var unleased bool
				if err := r.st.Pool().QueryRow(t.Context(), `select not exists
					(select 1 from outbox where issue = $1 and lease_until > now())`, r.key).Scan(&unleased); err != nil {
					t.Fatal(err)
				}
				return unleased
			})

			reached, release := make(chan int64, 1), make(chan struct{})
			open := sync.OnceFunc(func() { close(release) })
			t.Cleanup(open)
			hook := func(response *http.Response) error {
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil {
					return err
				}
				response.Body = io.NopCloser(bytes.NewReader(body))
				var answer struct {
					Key     string `json:"key"`
					LastSeq int64  `json:"last_seq"`
				}
				if err := json.Unmarshal(body, &answer); err != nil || answer.Key != r.key || answer.LastSeq <= 0 {
					return fmt.Errorf("the held Dispatch snapshot has no issue and positive cursor: %s (%v)", body, err)
				}
				reached <- answer.LastSeq
				select {
				case <-release:
					return nil
				case <-response.Request.Context().Done():
					return response.Request.Context().Err()
				}
			}
			afterSnapshot.Store(&hook)
			type answer struct {
				status int
				body   []byte
			}
			reported := make(chan answer, 1)
			req := api.HandoffCompleteRequest{GrantID: tester.grant(), CheckOpenedAt: &opened, LookID: lookID,
				Verdict: "fail", Summary: "the outside production fault remains"}
			go func() {
				status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
				reported <- answer{status, body}
			}()
			floor := testwait.ReceiveWithin(t, stepRecordsWait, "the report's Dispatch snapshot", "the report has not yet applied", reached)
			if !whileOpen {
				deferred.arm(doneByChecksCheck, "fail")
			}
			concurrent := checks.record("fail", doneByChecksMergeCommit)
			if whileOpen {
				checks.awaitResultFact(concurrent)
			} else {
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the concurrent result's first delivery to be deferred", func() bool {
					return deferred.count() == 1
				})
			}
			event := productionResultEvent(t, checks, concurrent)
			if event.Seq <= floor {
				t.Fatalf("the concurrent write has sequence %d, want above captured prefix %d", event.Seq, floor)
			}
			if current := readProductionCheck(t, r.st.Pool(), r.records, r.key); !current.Open() || !current.LookOpen {
				t.Fatalf("the report closed before the concurrent write: %+v", current)
			}
			open()
			if answer := testwait.ReceiveWithin(t, stepRecordsWait, "the closing report", "the captured report must resume", reported); answer.status != http.StatusOK {
				t.Fatalf("the resumed report = %d %s, want 200", answer.status, answer.body)
			}
			tester.endTurn()
			closed := readProductionCheck(t, r.st.Pool(), r.records, r.key)
			if closed.Open() || closed.ResultFloor != floor || closed.Outcome != record.CheckDefect {
				t.Fatalf("the closing report = %+v, want defect at captured prefix %d", closed, floor)
			}
			hold.release(r.key)
			pauseOutbox.Store(false)
			replay := func(label string) {
				t.Helper()
				applied := deferred.replay(t, checks, event)
				checks.awaitCloseRead(r.key, label, applied, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
			}
			replay("the concurrent event after close")
			nextLook := 2
			if whileOpen {
				if current := readProductionCheck(t, r.st.Pool(), r.records, r.key); !reflect.DeepEqual(current, closed) {
					t.Fatalf("a concurrent event consumed while open reopened on replay: before %+v, after %+v", closed, current)
				}
			} else {
				reopened, nextID, _ := checks.lookOf(tester, 2, stepRecordsWait)
				if !reopened.Equal(opened) {
					t.Fatal("the concurrent result lost the assessment's opening")
				}
				replay("the concurrent event redelivered while its look is open")
				if current := readProductionCheck(t, r.st.Pool(), r.records, r.key); current.Looks != 2 {
					t.Fatalf("duplicate concurrent event started another look: %+v", current)
				}
				checks.reportLook(tester, reopened, 2, nextID, "fail", nil)
				tester.endTurn()
				closed = readProductionCheck(t, r.st.Pool(), r.records, r.key)
				replay("the concurrent event redelivered after its own look closed")
				if current := readProductionCheck(t, r.st.Pool(), r.records, r.key); !reflect.DeepEqual(current, closed) {
					t.Fatalf("the concurrent event started a second look after close: %+v", current)
				}
				nextLook = 3
			}
			if current := checks.issueRow(r.key); current.Phase != work.Phase || current.Generation != work.Generation ||
				current.NextChange != work.NextChange || !reflect.DeepEqual(current.ChildrenWait, work.ChildrenWait) ||
				!reflect.DeepEqual(r.storedPlan(r.key, work.Generation), plan) {
				t.Fatalf("the concurrent result cancelled phase work: before %+v, after %+v", work, current)
			}
			result = checks.record("pass", doneByChecksMergeCommit)
			at = checks.awaitResultFact(result)
			checks.awaitCloseRead(r.key, "a pass still contradicts the concurrent failure", at, productionConflict(doneByChecksCheck))
			recovered, recoveryID, _ := checks.lookOf(tester, nextLook, stepRecordsWait)
			at = retractProductionResults(t, checks, concurrent)
			checks.awaitCloseRead(r.key, "the concurrent failure is retracted", at, eachPasses(doneByChecksCheck))
			// A production reason also needs every check the look runs to pass in a fresh read
			// (workflow's productionChecksPass), and c-sibling is one of them.
			sibling := checks.recordCheck("c-sibling", "pass", doneByChecksMergeCommit)
			checks.awaitCloseRead(r.key, "every check the look runs passes", checks.awaitResultFact(sibling),
				eachPasses(doneByChecksCheck, "c-sibling"))
			checks.reportLook(tester, recovered, nextLook, recoveryID, "pass", nil)
			tester.endTurn()
			checks.awaitIssue(r.key, "a genuinely later production recovery", inPhase(phase.Verifying))
		})
	}
}

// The proxy holds only the next explicitly armed issue-row response, after Dispatch produced its
// snapshot. It changes no bytes and holds no daemon transaction or outbox lease.
func productionPrefixProxy(t *testing.T, r *ownerStepsRig, watched *watchedKey, hook *atomic.Pointer[func(*http.Response) error]) {
	t.Helper()
	target, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	rowRead := func(request *http.Request) bool {
		key, ok := watched.load()
		return ok && request.Method == http.MethodGet && request.URL.Path == "/api/v2/issues/"+key &&
			request.URL.RawQuery == "exclude=artifacts"
	}
	director := proxy.Director
	proxy.Director = func(request *http.Request) {
		director(request)
		if rowRead(request) {
			request.Header.Set("Accept-Encoding", "identity")
		}
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		if rowRead(response.Request) {
			if f := hook.Swap(nil); f != nil {
				return (*f)(response)
			}
		}
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
	// The daemon signs its broker token's proof for the proxy's URL, which Dispatch takes once told.
	r.dispatch.acceptProofsAt(server.URL)
}

// watchedKey is the issue a proxy of the rig's Dispatch reads requests of, set once the rig's
// construction has chosen it (watch): the proxy serves Dispatch on goroutines of its own from
// before then, while the construction writes the rig's issue (stepRecordsRig.on), so a proxy
// that read the rig's field there raced that write.
type watchedKey struct{ key atomic.Pointer[string] }

func (w *watchedKey) watch(key string) { w.key.Store(&key) }

// load is the watched issue, and false before the rig names it.
func (w *watchedKey) load() (string, bool) {
	if key := w.key.Load(); key != nil {
		return *key, true
	}
	return "", false
}

// productionEventGate refuses only the read-back of each selected result until release. Unlike
// dropping a workflow handler, the failed read leaves the stored event unmarked and unacknowledged,
// so its canonical replay still reaches the real consumer and workflow. Other facts, including
// Verification document versions, pass through unchanged.
type productionEventGate struct {
	mu             sync.Mutex
	check, verdict string
	held           map[int64]bool
	deferred       int
}

func (g *productionEventGate) arm(check, verdict string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.check, g.verdict = check, verdict
}

func (g *productionEventGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.deferred
}

func (g *productionEventGate) release(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held == nil {
		g.held = map[int64]bool{}
	}
	g.held[id] = false
}

// deferResult records check's result as verdict at the merge commit with its first delivery
// refused (arm), and answers the result once that delivery was refused: it stays stored in
// Dispatch but unapplied, so the workflow's result floor sees its first delivery at the replay.
func (g *productionEventGate) deferResult(t *testing.T, checks *doneByChecksRig, check, verdict string) string {
	t.Helper()
	before := g.count()
	g.arm(check, verdict)
	result := checks.recordCheck(check, verdict, doneByChecksMergeCommit)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the first delivery of "+result+" to be deferred", func() bool {
		return g.count() == before+1
	})
	return result
}

// replay lets event's read-back through and replays it with its stored event and canonical
// envelope identity (replayProductionEvent), answering when the consumer applied it.
func (g *productionEventGate) replay(t *testing.T, checks *doneByChecksRig, event doneByChecksEvent) time.Time {
	t.Helper()
	g.release(event.ID)
	return replayProductionEvent(t, checks, event)
}

func (g *productionEventGate) blocks(event doneByChecksEvent) bool {
	if event.Type != "result.recorded" {
		return false
	}
	var result struct {
		Check   string `json:"check_block_id"`
		Verdict string `json:"verdict"`
	}
	if json.Unmarshal(event.Payload, &result) != nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if held, known := g.held[event.ID]; known {
		return held
	}
	if g.check == "" || result.Check != g.check || result.Verdict != g.verdict {
		return false
	}
	if g.held == nil {
		g.held = map[int64]bool{}
	}
	g.held[event.ID] = true
	g.check, g.verdict = "", ""
	g.deferred++
	return true
}

func (g *productionEventGate) proxy(t *testing.T, r *ownerStepsRig, watched *watchedKey) {
	t.Helper()
	target, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	eventRead := func(request *http.Request) bool {
		key, ok := watched.load()
		return ok && request.Method == http.MethodGet && request.URL.Path == "/api/v1/issues/"+key+"/events" &&
			request.URL.Query().Get("ids") != ""
	}
	director := proxy.Director
	proxy.Director = func(request *http.Request) {
		director(request)
		if eventRead(request) {
			request.Header.Set("Accept-Encoding", "identity")
		}
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.StatusCode != http.StatusOK || !eventRead(response.Request) {
			return nil
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		var events []doneByChecksEvent
		if err := json.Unmarshal(body, &events); err != nil {
			return err
		}
		for _, event := range events {
			if g.blocks(event) {
				return fmt.Errorf("the proof defers read-back of stored Dispatch event %d", event.ID)
			}
		}
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.check, g.verdict, g.held = "", "", nil
	})
	r.cfg.DispatchURL = server.URL
	// The daemon signs its broker token's proof for the proxy's URL, which Dispatch takes once told.
	r.dispatch.acceptProofsAt(server.URL)
}

// A pass at the same commit does not supersede a code check's earlier failure.
func productionConflict(check string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held || block.PassStands.Answer != dispatch.PassStandsUnknown || block.PassStands.Reason != dispatch.PassStandsReasonPassAndFail {
			return fmt.Errorf("%s answers %+v, want unknown/pass_and_fail before retraction", check, block.PassStands)
		}
		return nil
	}
}

// Withdraw a completed result-ordering probe as standing code evidence, not its historical event
// or the unresolved production report. Consume its real retraction before reading the new state.
func retractProductionResults(t *testing.T, checks *doneByChecksRig, results ...string) time.Time {
	t.Helper()
	var applied time.Time
	for _, result := range results {
		before := productionResultEvent(t, checks, result)
		checks.person(http.MethodPost, "/api/v1/results/"+result+"/retract", map[string]string{
			"reason": "Withdraw this completed ordering probe as a standing code-check failure; the production report still requires reassessment.",
		}, http.StatusCreated, nil)
		applied = checks.awaitApplied("the retraction of result "+result, checks.key, func(event doneByChecksEvent) bool {
			var payload struct {
				ResultID string `json:"result_id"`
			}
			return event.Type == "result.retracted" && json.Unmarshal(event.Payload, &payload) == nil && payload.ResultID == result
		})
		if after := productionResultEvent(t, checks, result); !reflect.DeepEqual(before, after) {
			t.Fatalf("retracting result %s changed its original event: before %+v, after %+v", result, before, after)
		}
	}
	return applied
}

func productionResultEvent(t *testing.T, checks *doneByChecksRig, result string) doneByChecksEvent {
	t.Helper()
	event, found, err := checks.eventOf(checks.key, func(event doneByChecksEvent) bool {
		var payload struct {
			ResultID string `json:"result_id"`
		}
		return event.Type == "result.recorded" && json.Unmarshal(event.Payload, &payload) == nil && payload.ResultID == result
	})
	if err != nil || !found {
		t.Fatalf("find actual Dispatch event for result %s: found %t, error %v", result, found, err)
	}
	return event
}

// replayProductionEvent republishes the exact stored event, including its original actor and
// time, under Dispatch's canonical envelope ID. Intake still reads it back and applies it once.
// A replay of an applied event waits for the consumer's duplicate log, not its old processed row.
func replayProductionEvent(t *testing.T, checks *doneByChecksRig, event doneByChecksEvent) time.Time {
	t.Helper()
	var stored []json.RawMessage
	if err := checks.personRead(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", checks.key, event.ID), &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 {
		t.Fatalf("read stored Dispatch event %d of %s: got %d events, want one", event.ID, checks.key, len(stored))
	}
	id := intake.DispatchEventID(event.ID)
	applied, err := intake.Applied(t.Context(), checks.st.Pool(), "dispatch", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	duplicates := func() int {
		count := 0
		for _, entry := range logLines[struct {
			Source  string `json:"source"`
			EventID string `json:"event_id"`
		}](checks.stepRecordsRig, "an intake fact was delivered again and dropped as already applied") {
			if entry.Source == "dispatch" && entry.EventID == id {
				count++
			}
		}
		return count
	}
	before := duplicates()
	checks.publishEnvelope("notifications.dispatch.issue."+checks.key+"."+event.Type, "dispatch", id, string(stored[0]))
	at := checks.awaitProcessed("dispatch", id)
	if applied[id] {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the consumer to deduplicate "+id, func() bool {
			return duplicates() > before
		})
	}
	return at
}

// Zero on an older check is unknown, not evidence that its result was recorded later. Preserve
// an older release's unfenced trigger once, then prove that the next real closing report
// supplies a floor that suppresses both the older result and its own delayed failure.
func TestALegacyProductionReportGainsAFenceAtItsNextReport(t *testing.T) {
	t.Parallel()
	hold, deferred, watched := &outboxHold{}, &productionEventGate{}, &watchedKey{}
	r, checks, tester, oldOpening, oldID := productionRecoveryRig(t, func(r *ownerStepsRig) {
		deferred.proxy(t, r, watched)
		r.tune = func(o *overrides) {
			o.holdOutbox = hold.holds
		}
	})
	watched.watch(r.key)
	hold.hold(r.key, record.OutboxKindCloseRead)
	legacyResult := deferred.deferResult(t, checks, "c-sibling", "fail")
	checks.reportLook(tester, oldOpening, 1, oldID, "fail", nil)
	tester.endTurn()
	r.waitPhase(phase.Planning)
	planner := r.worker(claim.RolePlanner)
	checks.taskOf(planner)
	work := checks.issueRow(r.key)
	// This row alone models the older release, which wrote no result_floor column.
	if _, err := r.st.Pool().Exec(t.Context(), `update production_checks set result_floor = 0
		where issue = $1 and opened_at = $2`, r.key, oldOpening); err != nil {
		t.Fatal(err)
	}
	hold.release(r.key)
	replay := func(result, label string) {
		t.Helper()
		event := productionResultEvent(t, checks, result)
		at := deferred.replay(t, checks, event)
		checks.awaitCloseRead(r.key, label, at, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	}
	replay(legacyResult, "an older zero-floor failure retains the unfenced trigger")
	opened, id, _ := checks.lookOf(tester, 1, stepRecordsWait)
	current := readProductionCheck(t, r.st.Pool(), r.records, r.key)
	if current.ResultFloor != 0 || current.Generation != work.Generation || current.RelookSeq != productionResultEvent(t, checks, legacyResult).Seq {
		t.Fatalf("the legacy trigger invented ordering: %+v", current)
	}
	ownResult := deferred.deferResult(t, checks, "c-sibling", "fail")
	checks.reportLook(tester, opened, 1, id, "fail", nil)
	tester.endTurn()
	closed := readProductionCheck(t, r.st.Pool(), r.records, r.key)
	if closed.Open() || closed.ResultFloor < productionResultEvent(t, checks, ownResult).Seq {
		t.Fatalf("the new report supplied no positive prefix for its acknowledged result: %+v", closed)
	}
	replay(legacyResult, "the older result after a fenced report")
	replay(ownResult, "the new report's own delayed failure")
	if got := readProductionCheck(t, r.st.Pool(), r.records, r.key); !reflect.DeepEqual(got, closed) {
		t.Fatalf("the new fence permitted repetition: before %+v, after %+v", closed, got)
	}
	if got := checks.issueRow(r.key); got.Generation != work.Generation || got.NextChange != work.NextChange || got.Phase != work.Phase {
		t.Fatalf("the legacy/fenced reports cancelled work: before %+v, after %+v", work, got)
	}
	later := checks.record("pass", doneByChecksMergeCommit)
	checks.awaitResultFact(later)
	opened, id, _ = checks.lookOf(tester, 2, stepRecordsWait)
	recovery := checks.recordCheck("c-sibling", "pass", doneByChecksMergeCommit)
	recoveredAt := checks.awaitResultFact(recovery)
	checks.awaitCloseRead(r.key, "a pass still contradicts the legacy failures", recoveredAt, productionConflict("c-sibling"))
	retractedAt := retractProductionResults(t, checks, legacyResult, ownResult)
	checks.awaitCloseRead(r.key, "the legacy failures are retracted", retractedAt, eachPasses(doneByChecksCheck, "c-sibling"))
	checks.reportLook(tester, opened, 2, id, "pass", nil)
	tester.endTurn()
	checks.awaitIssue(r.key, "recovery after the legacy report gained its fence", inPhase(phase.Verifying))
}
