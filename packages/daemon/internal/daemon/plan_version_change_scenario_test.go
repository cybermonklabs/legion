package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestPlanVersionsChangeTasksAroundRunningWorkAndCancelOnlyWhatTheyName runs task plans on real
// Dispatch and the daemon with its controlled runtime, one rig for each case.
//
// In the first case, implementation A starts with its own role, text, model and agent key, beside
// its tester T and the unrelated U. The second version adds F, changes the unstarted G and removes
// the unstarted K: F starts, G starts with its changed model and text once U reports, and K never
// starts. The third version changes A's model and text and adds reviewer R of A. Through both
// versions A and U keep their attempts, launches and turns, and neither agent is told anything.
// R reviews the attempt and revision A reported and fails it, and A returns on its own agent key
// with the new model and text. Once the corrected A reports and R runs again, the fourth version
// cancels R with a reason. Before the launcher is asked to stop anything, R's assignment has ended
// and T, F and G still run; the launcher is then asked to stop R's worker alone, at R's launch.
// R's session receives the reason once, R's late pass is historical, gives R no new work and
// stands as no evidence, and T passes through its original launch.
//
// In the second case, W reports unmerged work while an approved check has no result. A later
// version whose reviews wait, through ordinary tasks, for each other's merged work is refused with
// the waits named. Cancelling W without an archive, and then with a tag of another revision, is
// refused; each time the first version stays selected. A tag of W's exact revision is accepted,
// Dispatch keeps that archive on W's slot, W gains no pass and no delivery, the repository's tags
// stay as they were, and the approved check still holds the close.
//
// In the third case, the issue is stopped while it stays in the workflow, and a new plan version
// that adds a task starts no worker.
func TestPlanVersionsChangeTasksAroundRunningWorkAndCancelOnlyWhatTheyName(t *testing.T) {
	t.Parallel()
	nats := workflowNATS(t)
	t.Run("running work keeps its attempts and the cancelled reviewer leaves no evidence", func(t *testing.T) {
		t.Parallel()
		planChangeRunningWork(t, nats)
	})
	t.Run("unmerged work needs its exact archive while a cyclic version and a pending check hold", func(t *testing.T) {
		t.Parallel()
		planChangeRetainedWork(t, nats)
	})
	t.Run("a plan edit starts nothing on a stopped issue", func(t *testing.T) {
		t.Parallel()
		planChangeStoppedIssue(t, nats)
	})
}

func planChangeRunningWork(t *testing.T, nats string) {
	r, client := newPlanChangeRig(t, nats)
	s := newPlanChangeRun(r, client)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	const firstA, nextA = "Build part A.", "Rebuild part A with its manual."
	const firstG, nextG = "Build part G.", "Build part G with its tests."
	implementation := func(model, text string) string {
		return planChangeTask("a", fmt.Sprintf(`role="implementer" agent="builder" model=%q merges="false"`, model), text)
	}
	unstarted := func(model, text string) string {
		return planChangeTask("g", fmt.Sprintf(`role="implementer" model=%q needs=%q merges="false"`, model, s.ref("u")), text)
	}
	tester := planChangeTask("t", fmt.Sprintf(`role="tester" needs=%[1]q attests=%[1]q`, s.ref("a")), "Test part A. When it fails, name task a.")
	unrelated := planChangeTask("u", `role="implementer" merges="false"`, "Build the unrelated part U.")
	removed := planChangeTask("k", fmt.Sprintf(`role="implementer" needs=%q merges="false"`, s.ref("u")), "Build part K.")
	added := planChangeTask("f", `role="implementer" merges="false"`, "Build the added part F.")
	reviewer := planChangeTask("r", fmt.Sprintf(`role="reviewer" needs=%[1]q attests=%[1]q`, s.ref("a")), "Review part A.")

	s.plan(implementation("model-one", firstA), tester, unrelated, unstarted("model-one", firstG), removed)
	running := s.take("A and the unrelated U", 2, "a", "u")
	a, u := running["a"], running["u"]
	s.requireDefinition("A's first launch", a, "implementer", "builder", "model-one", firstA)
	first := view()

	s.upload(2, implementation("model-one", firstA), tester, unrelated, unstarted("model-two", nextG), added)
	status, body := s.register(2, nil, nil)
	var registered api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal([]byte(body), &registered) != nil || registered.Plan.Added == nil ||
		!slices.Equal(*registered.Plan.Added, []string{"f"}) {
		t.Fatalf("select the second version, which adds f, changes the unstarted g and removes the unstarted k: %d %s, want 200 adding f alone", status, body)
	}
	second := view()
	if second.Plan == nil || second.Plan.Version == nil || *second.Plan.Version != 2 {
		t.Fatalf("after the second version Dispatch selects %+v, want version 2", second.Plan)
	}
	s.requireUntouched("the second version", first, second, a, u)
	if slot := typedPlanSlot(t, second, "g"); slot.Attempt != "" {
		t.Fatalf("the second version started the unstarted g: %+v", slot)
	}
	s.requireNeverStarted("the second version", second, "k")
	f := s.take("the added F", 1, "f")["f"]
	s.requireDefinition("the added F", f, "implementer", "", "", "Build the added part F.")

	s.upload(3, implementation("model-two", nextA), tester, unrelated, unstarted("model-two", nextG), added, reviewer)
	if status, body := s.register(3, nil, nil); status != http.StatusOK {
		t.Fatalf("select the third version, which changes the running a's model and text for its next attempt and adds reviewer r: %d %s, want 200", status, body)
	}
	third := view()
	if third.Plan == nil || third.Plan.Version == nil || *third.Plan.Version != 3 {
		t.Fatalf("after the third version Dispatch selects %+v, want version 3", third.Plan)
	}
	s.requireUntouched("the third version", second, third, a, u)
	if running := attestationAttempt(t, third, a.start.Run).Definition; running.Model != "model-one" || running.Agent != "builder" {
		t.Fatalf("the third version changed the running attempt of a to %+v, want model model-one on agent builder until its next attempt", running)
	}

	s.report(u, report.Facts{Summary: "Part U is built.", Commit: s.build("u", "part u"), Body: "{}"})
	g := s.take("G once U reported", 1, "g")["g"]
	s.requireDefinition("g, changed before it started", g, "implementer", "", "model-two", nextG, firstG)
	s.requireNeverStarted("u's report", view(), "k")

	headA := s.build("a", "part a")
	a.submit(t, client, report.Facts{Summary: "Part A is built.", Commit: headA, Body: "{}"})
	s.end(a)
	checks := s.take("T and R of A's report", 2, "t", "r")
	firstTest, firstReview := checks["t"], checks["r"]
	s.requireReviewOf("r's first review", firstReview, a, headA)
	s.report(firstTest, report.Facts{Summary: "Part A passes its test.", Commit: headA, Verdict: "pass", Body: "{}"})
	r.ended[a.worker.token] = true
	r.pod.holdEffects(func(_ context.Context, method string, token claim.Token) error {
		if token == a.worker.token && (method == "Stop" || method == "Spawn") {
			a.worker.closeConn()
		}
		return nil
	})
	failure := firstReview.submit(t, client, report.Facts{Summary: "Part A lacks its manual: rebuild it with the manual.",
		Commit: headA, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
	s.end(firstReview)
	if kept := attestationAttempt(t, view(), firstReview.start.Run); kept.Report == nil || kept.Report.ID != failure.ID ||
		kept.Report.Commit != headA || !slices.ContainsFunc(kept.Inputs, func(in dispatch.WorkflowInput) bool { return in.Attempt == a.start.Run && in.Attests }) {
		t.Fatalf("r's failed review is not the report of its check of a's attempt %s at %s: %+v", a.start.Run, headA, kept)
	}

	back := s.take("A's return after R failed it", 1, "a")["a"]
	returned := attestationAttempt(t, view(), back.start.Run)
	if back.start.Run == a.start.Run || returned.Previous != a.start.Run || !slices.Contains(returned.Findings, failure.ID) ||
		back.saved.Task != a.saved.Task || back.worker.token != a.worker.token {
		t.Fatalf("a's return %s (attempt %+v) on task %s as %s, want the next attempt after %s on task %s as %s, carrying r's finding %s",
			back.start.Run, returned, back.saved.Task, back.worker.token, a.start.Run, a.saved.Task, a.worker.token, failure.ID)
	}
	s.requireDefinition("a's return", back, "implementer", "builder", "model-two", nextA, firstA)

	headNext := s.build("a", "part a with its manual")
	s.report(back, report.Facts{Summary: "Part A is rebuilt with its manual.", Commit: headNext, Body: "{}"})
	again := s.take("T and R of the corrected A", 2, "t", "r")
	test, review := again["t"], again["r"]
	s.requireReviewOf("r's second review", review, back, headNext)

	stops := newPlanChangeStops(t, r, review.worker.token)
	const reason = "Independent testing supplies the evidence this review was to give."
	s.upload(4, implementation("model-two", nextA), tester, unrelated, unstarted("model-two", nextG), added)
	if status, body := s.register(4, []report.PlanTaskCancellation{{Task: "r", Reason: reason}}, nil); status != http.StatusOK {
		t.Fatalf("select the fourth version, which cancels the running reviewer r with a reason: %d %s, want 200", status, body)
	}
	cancelled := view()
	if applied := stops.applied(); len(applied) != 0 {
		t.Fatalf("the launcher stopped %v before the assignments were read, want no stop applied yet", applied)
	}
	if slot := typedPlanSlot(t, cancelled, "r"); !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason ||
		attestationAttempt(t, cancelled, review.start.Run).Current {
		t.Fatalf("the fourth version left r's slot %+v and attempt %+v, want r's assignment ended for %q",
			slot, attestationAttempt(t, cancelled, review.start.Run), reason)
	}
	for _, kept := range []struct {
		name string
		task attestationTask
	}{{"tester t", test}, {"added f", f}, {"changed g", g}} {
		attempt := attestationAttempt(t, cancelled, kept.task.start.Run)
		launch := planChangeLaunch(attempt, kept.task.start.Launch)
		if !attempt.Current || typedPlanSlot(t, cancelled, attempt.Definition.ID).Attempt != attempt.ID || launch == nil || launch.Retired || launch.EndedAt != nil {
			t.Fatalf("cancelling r changed the %s = %+v, want its original active launch %d", kept.name, attempt, kept.task.start.Launch)
		}
	}

	testwait.Receive(t, "the daemon to ask the launcher to stop r's worker", stops.reached)
	if asked := stops.asked(); !slices.Equal(asked, []claim.Token{review.worker.token}) {
		t.Fatalf("after the cancellation the daemon asked the launcher to stop %v, want r's worker %s alone", asked, review.worker.token)
	}
	told := s.toldOf(reason)
	if len(told) != 1 || told[0].session != review.worker.session || told[0].body != "Task `r` was cancelled. Reason: "+reason {
		t.Fatalf("the cancellation told %+v, want one message to r's session %s with its reason", told, review.worker.session)
	}
	stops.release()
	var stopped []fake.Call
	testwait.WithinPolling(t, planChangeWait, testwait.Poll, "the launcher to stop r's worker", func() bool {
		stopped = stops.applied()
		return len(stopped) != 0
	})
	if len(stopped) != 1 || !reflect.DeepEqual(stopped[0].Locator, *review.saved.ProcessLocator) {
		t.Fatalf("the launcher stopped %+v, want r's launch at %+v alone", stopped, *review.saved.ProcessLocator)
	}
	for _, kept := range []attestationTask{test, f, g} {
		if held := r.d.claim(kept.worker.token); !claimHeldIn(held, supervise.StateWorking, nil) {
			t.Fatalf("stopping r's worker ended %s: it is %s (in turn %t), want it still working", kept.worker.token, held.State, held.InTurn)
		}
	}

	late, err := review.send(t, client, report.Facts{Summary: "Part A passes review.", Commit: headNext, Verdict: "pass", Body: "{}"})
	if err != nil || late.Status != report.Historical {
		t.Fatalf("r's late pass after its cancellation = %+v, %v, want a historical receipt", late, err)
	}
	if moved := testwait.Holds(1500*time.Millisecond, 100*time.Millisecond, func() bool {
		s.drain()
		return len(taskAttempts(view(), "r")) != 2 || slices.ContainsFunc(s.held, func(h planChangeBrief) bool { return h.agent.token == review.worker.token })
	}); moved {
		t.Fatalf("r's late pass gave new work: r's attempts %+v, briefs held %+v", taskAttempts(view(), "r"), s.held)
	}
	if historical := attestationAttempt(t, view(), review.start.Run); historical.Current || historical.PassStands || len(historical.Independent) != 0 {
		t.Fatalf("r's late pass stands as current evidence: %+v", historical)
	}
	if told := s.toldOf(reason); len(told) != 1 {
		t.Fatalf("r's late pass told the reason again: %+v", told)
	}

	passed := test.submit(t, client, report.Facts{Summary: "The corrected part A passes its test.", Commit: headNext, Verdict: "pass", Body: "{}"})
	s.end(test)
	if tested := attestationAttempt(t, view(), test.start.Run); !tested.PassStands || tested.Report == nil || tested.Report.ID != passed.ID ||
		!slices.ContainsFunc(tested.Inputs, func(in dispatch.WorkflowInput) bool { return in.Attempt == back.start.Run && in.Attests }) {
		t.Fatalf("t's pass of the corrected a %s is not its standing evidence: %+v", back.start.Run, tested)
	}
}

func planChangeRetainedWork(t *testing.T, nats string) {
	r, client := newPlanChangeRig(t, nats)
	s := newPlanChangeRun(r, client)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	work := planChangeTask("w", `role="implementer" merges="false"`, "Build part W.")
	approveAttestationCheck(r)
	s.plan(work)
	w := s.take("W", 1, "w")["w"]
	head := s.build("w", "part w")
	receipt := w.submit(t, client, report.Facts{Summary: "Part W is built.", Commit: head, Body: "{}"})
	s.end(w)
	before := view()
	slot := typedPlanSlot(t, before, "w")
	if reported := attestationAttempt(t, before, w.start.Run); reported.Report == nil || reported.Report.ID != receipt.ID || reported.Delivered {
		t.Fatalf("w does not hold its unmerged report %s: %+v", receipt.ID, reported)
	}
	selected := func(stage string) {
		t.Helper()
		after := view()
		kept := attestationAttempt(t, after, w.start.Run)
		if after.Plan == nil || after.Plan.Version == nil || *after.Plan.Version != 1 || !reflect.DeepEqual(after.Plan.Tasks, before.Plan.Tasks) ||
			!reflect.DeepEqual(typedPlanSlot(t, after, "w"), slot) || kept.Report == nil || kept.Report.ID != receipt.ID || kept.Delivered || len(after.Attempts) != len(before.Attempts) {
			t.Fatalf("%s: Dispatch selects %+v with w's slot %+v and attempt %+v, want version 1 as before", stage, after.Plan, typedPlanSlot(t, after, "w"), kept)
		}
	}

	s.upload(2, work,
		planChangeTask("merge-p", `role="implementer" merges="true"`, "Build part P and merge it."),
		planChangeTask("merge-q", `role="implementer" merges="true"`, "Build part Q and merge it."),
		planChangeTask("use-p", fmt.Sprintf(`role="implementer" needs=%q merges="false"`, s.ref("merge-p")), "Use the merged part P."),
		planChangeTask("use-q", fmt.Sprintf(`role="implementer" needs=%q merges="false"`, s.ref("merge-q")), "Use the merged part Q."),
		planChangeTask("check-p", fmt.Sprintf(`role="reviewer" needs=%q attests=%q`, s.ref("use-q"), s.ref("merge-p")), "Review part P."),
		planChangeTask("check-q", fmt.Sprintf(`role="reviewer" needs=%q attests=%q`, s.ref("use-p"), s.ref("merge-q")), "Review part Q."),
	)
	status, body := s.register(2, nil, nil)
	if status != http.StatusConflict || !strings.Contains(body, "cycle") || slices.ContainsFunc([]string{"check-p", "use-q", "merge-q", "check-q", "use-p", "merge-p"},
		func(id string) bool { return !strings.Contains(body, id) }) {
		t.Fatalf("select the later version whose reviews wait for each other's merged work = %d %s, want 409 naming each wait of the cycle", status, body)
	}
	selected("after the refused cyclic version")
	var held struct {
		State string `json:"state"`
	}
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		r.person(http.MethodGet, "/api/v2/issues/"+r.key+"/close", nil, http.StatusOK, &held)
		return held.State != "open"
	}) {
		t.Fatalf("the approved check %s has no result, and the issue is %s, want it open", attestationCheck, held.State)
	}

	const retain = "Part W moves to another change; keep its unmerged revision."
	const wrongTag, archiveTag = "retained/w-wrong", "retained/w"
	s.upload(3)
	cancel := []report.PlanTaskCancellation{{Task: "w", Reason: retain}}
	if status, body := s.register(3, cancel, nil); status != http.StatusConflict || !strings.Contains(body, "needs its verified remote archive") {
		t.Fatalf("cancel w with its local revision alone = %d %s, want 409 naming the archive it needs", status, body)
	}
	selected("after the cancellation with no archive")
	r.git.Run(r.repo.Dir(), "git", "tag", wrongTag, r.repo.Head(t, "main"))
	r.git.Run(r.repo.Dir(), "git", "tag", archiveTag, head)
	tags := func() string {
		return r.git.Run(r.repo.Dir(), "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/tags")
	}
	tagged := tags()
	archive := report.TaskArchive{Task: slot.Key, Repository: liveRepo, Tag: wrongTag, Commit: head}
	if status, body := s.register(3, cancel, []report.TaskArchive{archive}); status != http.StatusConflict || !strings.Contains(body, "does not reach") || !strings.Contains(body, head) {
		t.Fatalf("cancel w with a remote tag of another revision = %d %s, want 409 naming w's revision %s", status, body, head)
	}
	selected("after the cancellation with the wrong tag")
	archive.Tag = archiveTag
	if status, body := s.register(3, cancel, []report.TaskArchive{archive}); status != http.StatusOK {
		t.Fatalf("cancel w with a remote tag of its exact revision = %d %s, want 200", status, body)
	}
	var disposed struct {
		Tasks []struct {
			dispatch.WorkflowTaskSlot
			Archive *report.TaskArchive `json:"archive"`
		} `json:"tasks"`
	}
	r.person(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &disposed)
	at := slices.IndexFunc(disposed.Tasks, func(held struct {
		dispatch.WorkflowTaskSlot
		Archive *report.TaskArchive `json:"archive"`
	}) bool {
		return held.Key == slot.Key
	})
	if at < 0 || !disposed.Tasks[at].Cancelled || disposed.Tasks[at].CancelReason == nil || *disposed.Tasks[at].CancelReason != retain ||
		disposed.Tasks[at].Attempt != w.start.Run || disposed.Tasks[at].Archive == nil || *disposed.Tasks[at].Archive != archive {
		t.Fatalf("Dispatch's disposition of w is %+v, want its slot cancelled for %q on attempt %s with the archive %+v", disposed.Tasks, retain, w.start.Run, archive)
	}
	after := view()
	if retained := attestationAttempt(t, after, w.start.Run); retained.Current || retained.PassStands || retained.Delivered ||
		retained.Report == nil || retained.Report.ID != receipt.ID || len(after.Attempts) != len(before.Attempts) {
		t.Fatalf("cancelling w changed its work: %+v, want its report %s kept with no pass and no delivery", retained, receipt.ID)
	}
	if now := tags(); now != tagged {
		t.Fatalf("the cancellation changed the repository's tags from %q to %q", tagged, now)
	}

	var closing struct {
		Revision *int64 `json:"revision"`
		Blockers []struct {
			Rule string   `json:"rule"`
			Keys []string `json:"keys"`
		} `json:"blockers"`
	}
	var refused struct {
		Outcome string  `json:"outcome"`
		Code    *string `json:"code"`
	}
	var answer []byte
	for try := 0; try == 0 || try < 3 && refused.Code != nil && *refused.Code == "CLOSE_REVISION_STALE"; try++ {
		r.person(http.MethodGet, "/api/v2/issues/"+r.key+"/close", nil, http.StatusOK, &closing)
		refused.Outcome, refused.Code = "", nil
		status, answer = r.dispatchRequest(http.MethodPost, "/api/v2/issues/"+r.key+"/close", map[string]any{
			"request_id": uuid.NewString(), "expected_revision": closing.Revision,
		}, "X-Dispatch-User", "step-records")
		_ = json.Unmarshal(answer, &refused)
	}
	if status != http.StatusConflict || json.Unmarshal(answer, &refused) != nil || refused.Outcome != "refused" || refused.Code == nil || *refused.Code != "CLOSE_CHECK_PENDING" {
		t.Fatalf("the close with every task cancelled and the approved check %s unmet answered %d %s, want 409 refused CLOSE_CHECK_PENDING", attestationCheck, status, answer)
	}
	if len(closing.Blockers) != 1 || closing.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(closing.Blockers[0].Keys, []string{attestationCheck}) {
		t.Fatalf("with every task cancelled the close is held by %+v, want the approved check %s with no result alone", closing.Blockers, attestationCheck)
	}
	if after := view(); after.Plan == nil || after.Plan.Version == nil || *after.Plan.Version != 3 {
		t.Fatalf("the refused close changed the selected plan to %+v", after.Plan)
	}
}

func planChangeStoppedIssue(t *testing.T, nats string) {
	r, client := newPlanChangeRig(t, nats)
	s := newPlanChangeRun(r, client)
	first := planChangeTask("s", `role="implementer" merges="false"`, "Build part S.")
	s.plan(first)
	s.take("S", 1, "s")
	if _, err := r.st.Pool().Exec(t.Context(), `update issues set stopped_by = $1 where key = $1`, r.key); err != nil {
		t.Fatalf("stop %s: %v", r.key, err)
	}
	if stoppedBy, err := r.st.IssueStopSource(t.Context(), r.key); err != nil || stoppedBy != r.key {
		t.Fatalf("the stop of %s reads as %q, %v, want it stopped by itself", r.key, stoppedBy, err)
	}
	starts := planChangeStarts(r)
	current := readTypedPlan(t, client, r.key)
	tasks := slices.Clone(current.Plan.Tasks)
	if len(tasks) != 1 || tasks[0].ID != "s" {
		t.Fatalf("the stopped %s selects the tasks %+v, want s alone", r.key, tasks)
	}
	s.upload(2, first, planChangeTask("e", `role="implementer" merges="false"`, "Build the added part E."))
	document, err := client.PlanDocument(t.Context(), s.artifact, 2)
	at := slices.IndexFunc(document.Blocks, func(block dispatch.DocumentBlock) bool { return block.ID == "e" })
	if err != nil || at < 0 {
		t.Fatalf("read version 2 of the plan of the stopped %s: %+v, %v, want the block of e", r.key, document, err)
	}
	added := tasks[0]
	added.ID, added.BlockID, added.Text = "e", document.Blocks[at].BlockID, document.Blocks[at].Text
	tasks = append(tasks, added)
	for i := range tasks {
		tasks[i].DependencyInputs = nil
		if tasks[i].Needs == nil {
			tasks[i].Needs = []string{}
		}
	}
	write := dispatch.TaskPlanWrite{Generation: uint64(current.Plan.Generation), Source: "owner", Group: current.Plan.Group,
		PlanDocument: &dispatch.PlanDocument{ArtifactID: s.artifact, Version: 2}, Tasks: tasks}
	if held := current.PlanTask; held != nil && held.Attempt != "" {
		write.PlanAttempt, write.ArchitectSession = held.Attempt, r.worker(claim.RoleArchitect).session
	}
	if plan, err := client.PutTaskPlan(t.Context(), r.key, current.Plan.ID, write); err != nil || plan.Version == nil || *plan.Version != 2 {
		t.Fatalf("edit the selected plan of the stopped %s: %+v, %v, want version 2 selected", r.key, plan, err)
	}
	if edited := readTypedPlan(t, client, r.key); edited.Plan == nil || edited.Plan.Version == nil || *edited.Plan.Version != 2 ||
		!slices.ContainsFunc(edited.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "e" && !slot.Cancelled }) {
		t.Fatalf("the edit of the stopped %s selects %+v with tasks %+v, want version 2 with e", r.key, edited.Plan, edited.Tasks)
	}
	if testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool { return len(planChangeStarts(r)) != len(starts) }) {
		t.Fatalf("the runtime started %v after the plan edit of the stopped %s, want no start beyond %v", planChangeStarts(r), r.key, starts)
	}
}

func newPlanChangeRig(t *testing.T, nats string) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
	r.repo.Identify(attestationRepositoryID)
	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	roleContents := repository + "/contents/" + repositoryRolesDir
	routes.HandleFunc("GET "+roleContents, func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "ls-tree", "--name-only", req.URL.Query().Get("ref")+":"+repositoryRolesDir)
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		var entries []map[string]string
		for name := range strings.Lines(out) {
			entries = append(entries, map[string]string{"name": strings.TrimSpace(name), "type": "file"})
		}
		app.write(w, http.StatusOK, entries)
	})
	routes.HandleFunc("GET "+roleContents+"/{name}", func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "show", "--no-ext-diff", req.URL.Query().Get("ref")+":"+repositoryRolesDir+"/"+req.PathValue("name"))
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		_, _ = fmt.Fprint(w, out)
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/access_tokens") {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, "read the token request", http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			var asked struct {
				Permissions map[string]string `json:"permissions"`
			}
			if json.Unmarshal(body, &asked) != nil || !maps.Equal(asked.Permissions, map[string]string{"contents": "read"}) {
				routes.ServeHTTP(w, req)
				return
			}
			app.write(w, http.StatusCreated, map[string]any{
				"token": doneByChecksAppToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				"permissions": map[string]string{"contents": "read"}, "repository_selection": "selected",
				"repositories": []map[string]any{{"id": attestationRepositoryID, "full_name": liveRepo}},
			})
			return
		}
		if tag, isTag := strings.CutPrefix(req.URL.Path, repository+"/git/ref/tags/"); isTag && req.Method == http.MethodGet {
			out, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/tags/"+tag+"^{commit}")
			if err != nil {
				app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			app.write(w, http.StatusOK, map[string]any{"ref": "refs/tags/" + tag, "object": map[string]string{"type": "commit", "sha": strings.TrimSpace(out)}})
			return
		}
		if suffix, onPull := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); req.Method == http.MethodGet && onPull && !strings.Contains(suffix, "/") {
			r.pullAnswers(w, req)
			return
		}
		if r.repo.Handler(w, req) {
			return
		}
		if ref, commit := strings.CutPrefix(req.URL.Path, repository+"/commits/"); req.Method == http.MethodGet && commit {
			out, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
			if err != nil {
				http.NotFound(w, req)
				return
			}
			sha := strings.TrimSpace(out)
			if strings.Contains(req.Header.Get("Accept"), "vnd.github.sha") {
				_, _ = fmt.Fprint(w, sha)
				return
			}
			app.write(w, http.StatusOK, map[string]string{"sha": sha})
			return
		}
		routes.ServeHTTP(w, req)
	}})
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: slices.Clone(createsStaged)})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	r.cfg.Models = []string{"model-one", "model-two"}
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client
}

const planChangeWait = 40 * time.Second

type planChangeRun struct {
	r        *tasksRig
	client   *dispatch.HTTPClient
	artifact string
	held     []planChangeBrief
	tasks    map[string]string
	busy     map[claim.Token]bool
	db       *pgx.Conn
}

type planChangeBrief struct {
	agent  *stepClaimant
	prompt shimwire.Prompt
	task   string
	start  reportTaskIdentity
}

type planChangeMessage struct {
	session, body string
}

func newPlanChangeRun(r *tasksRig, client *dispatch.HTTPClient) *planChangeRun {
	db, err := pgx.Connect(r.t.Context(), r.dispatch.database)
	if err != nil {
		r.t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	r.t.Cleanup(func() { _ = db.Close(testwait.Context(r.t)) })
	return &planChangeRun{r: r, client: client, tasks: map[string]string{}, busy: map[claim.Token]bool{}, db: db}
}

func planChangeTask(id, attributes, text string) string {
	return fmt.Sprintf(":::plan_task{#%s %s}\n%s\n:::\n", id, attributes, text)
}

func (s *planChangeRun) ref(ids ...string) string {
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = "dispatch://" + s.r.key + "/artifact/plan-md#b-" + id
	}
	return strings.Join(refs, " ")
}

func (s *planChangeRun) plan(tasks ...string) {
	r := s.r
	r.t.Helper()
	s.artifact = r.document("plan.md", strings.Join(tasks, "\n"))
	if status, body := r.registerPlan(s.artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register the first version of the plan of %s = %d %s, want 200", r.key, status, body)
	}
	approveTypedPlan(r)
}

func (s *planChangeRun) upload(version int, tasks ...string) {
	r := s.r
	r.t.Helper()
	body := strings.Join(tasks, "\n")
	if len(tasks) == 0 {
		body = "No task is left.\n"
	}
	if stored := r.upload("plan.md", body, r.live(s.artifact).Token); stored.id != s.artifact || stored.version != version {
		r.t.Fatalf("upload version %d of the plan: got %+v for artifact %s", version, stored, s.artifact)
	}
}

func (s *planChangeRun) register(version int, cancellations []report.PlanTaskCancellation, archives []report.TaskArchive) (int, string) {
	r := s.r
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, ArtifactID: s.artifact, Version: version,
		Cancellations: cancellations, Archives: archives,
	}, false)
	return status, string(body)
}

func (s *planChangeRun) build(id, content string) string {
	s.r.t.Helper()
	return s.r.repo.Commit(s.r.t, claim.IssueBranch(s.r.key), map[string]string{id + ".txt": content + "\n"}, "Build "+content)
}

func (s *planChangeRun) report(task attestationTask, facts report.Facts) {
	s.r.t.Helper()
	task.submit(s.r.t, s.client, facts)
	s.end(task)
}

func (s *planChangeRun) end(task attestationTask) {
	task.worker.endTurn()
	delete(s.busy, task.worker.token)
}

func (s *planChangeRun) begin(c *stepClaimant, p shimwire.Prompt) {
	if before, begun := c.begunAt(p); begun {
		c.awaitTurn(p, before)
	} else {
		c.startTurn(p)
	}
}

func (s *planChangeRun) brief(c *stepClaimant, p shimwire.Prompt) planChangeBrief {
	t := s.r.t
	t.Helper()
	h := planChangeBrief{agent: c, prompt: p}
	text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
	if !ok || planChangeTaskLine(text) == "" {
		return h
	}
	body, _, _ = strings.Cut(body, "\n")
	if err := json.Unmarshal([]byte(body), &h.start); err != nil || h.start.Run == "" || h.start.Launch == 0 || h.start.BindingID != p.DeliveryID {
		t.Fatalf("the brief %s to %s lacks its task's launch identity: %+v (%v)", p.DeliveryID, c.token, h.start, err)
	}
	task, known := s.tasks[h.start.Run]
	if !known {
		task = attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), h.start.Run).Definition.ID
		s.tasks[h.start.Run] = task
	}
	h.task = task
	return h
}

func planChangeTaskLine(message string) string {
	for line := range strings.Lines(message) {
		if strings.HasPrefix(line, "Work on task ") {
			return strings.TrimSuffix(line, "\n")
		}
	}
	return ""
}

func (s *planChangeRun) drain() {
	r, t := s.r, s.r.t
	t.Helper()
	r.attach()
	for _, c := range r.claims {
		if c.issue != r.key {
			continue
		}
		for more := true; more; {
			select {
			case p := <-c.prompts:
				s.held = append(s.held, s.brief(c, p))
			default:
				more = false
			}
		}
	}
	var kept []planChangeBrief
	for _, h := range s.held {
		switch {
		case r.claims[h.agent.token] != h.agent:
		case h.task == "" && !s.busy[h.agent.token]:
			s.begin(h.agent, h.prompt)
			h.agent.endTurn()
		default:
			kept = append(kept, h)
		}
	}
	s.held = kept
}

func (s *planChangeRun) take(what string, want int, ids ...string) map[string]attestationTask {
	r, t := s.r, s.r.t
	t.Helper()
	got := map[string]attestationTask{}
	if !testwait.Holds(planChangeWait, 100*time.Millisecond, func() bool {
		s.drain()
		var rest []planChangeBrief
		for _, h := range s.held {
			if _, taken := got[h.task]; h.task == "" || taken || len(got) >= want || !slices.Contains(ids, h.task) {
				rest = append(rest, h)
				continue
			}
			got[h.task] = s.accept(h)
		}
		s.held = rest
		return len(got) >= want
	}) {
		var held []string
		for _, h := range s.held {
			held = append(held, fmt.Sprintf("%s to %s in session %s", cmp.Or(h.task, "a daemon message"), h.agent.token, h.agent.session))
		}
		t.Fatalf("%s: within %s the agents of %s were given the briefs of %v, want %d of %v; the briefs they hold untaken: %v",
			what, planChangeWait, r.key, slices.Sorted(maps.Keys(got)), want, ids, held)
	}
	return got
}

func (s *planChangeRun) accept(h planChangeBrief) attestationTask {
	r, t := s.r, s.r.t
	t.Helper()
	view := readTypedPlan(t, s.client, r.key)
	attempt := attestationAttempt(t, view, h.start.Run)
	slot := typedPlanSlot(t, view, h.task)
	launch := planChangeLaunch(attempt, h.start.Launch)
	if !attempt.Current || slot.Attempt != h.start.Run || launch == nil || launch.Retired || launch.Session != h.agent.session || launch.Placement == nil {
		t.Fatalf("the brief of task %s to %s in session %s names attempt %s launch %d, and Dispatch holds the task's current attempt %s with the launches %+v",
			h.task, h.agent.token, h.agent.session, h.start.Run, h.start.Launch, slot.Attempt, attempt.Launches)
	}
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, h.start.Run)
	if err != nil || !found || saved.Launch != h.start.Launch || saved.Claim != h.agent.token || saved.Session != h.agent.session || saved.ProcessLocator == nil {
		t.Fatalf("the daemon saved the launch of task %s as %+v (found %t, %v), want launch %d on %s in session %s",
			h.task, saved, found, err, h.start.Launch, h.agent.token, h.agent.session)
	}
	s.begin(h.agent, h.prompt)
	s.busy[h.agent.token] = true
	return attestationTask{worker: h.agent, start: h.start, saved: saved, placement: *launch.Placement, message: h.prompt.Message}
}

func planChangeLaunch(attempt dispatch.WorkflowAttempt, number uint64) *dispatch.WorkflowLaunch {
	for i := range attempt.Launches {
		if attempt.Launches[i].Number == number {
			return &attempt.Launches[i]
		}
	}
	return nil
}

func (s *planChangeRun) lastStart(token claim.Token) fake.Call {
	t := s.r.t
	t.Helper()
	var last fake.Call
	for _, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			last = call
		}
	}
	if last.Method == "" {
		t.Fatalf("the runtime started no process of %s", token)
	}
	return last
}

func (s *planChangeRun) requireDefinition(what string, task attestationTask, role, agent, model, text string, absent ...string) {
	t := s.r.t
	t.Helper()
	attempt := attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), task.start.Run)
	launch := planChangeLaunch(attempt, task.start.Launch)
	started := s.lastStart(task.worker.token).Spec
	_, key, _ := task.worker.token.Cut()
	line := planChangeTaskLine(task.message)
	wantLine := fmt.Sprintf("Work on task %s of %s as %s.", task.saved.Task, s.r.key, role)
	if attempt.Definition.Role != role || line != wantLine || !strings.Contains(task.message, text) ||
		slices.ContainsFunc(absent, func(other string) bool { return strings.Contains(task.message, other) }) ||
		agent != "" && (attempt.Definition.Agent != agent || string(key) != agent || launch == nil || launch.Agent != agent) ||
		model != "" && (attempt.Definition.Model != model || started.Model != model) {
		t.Fatalf("%s: attempt %s has the definition %+v and launch %+v, its process started with model %q on claim %s, and its brief opens %q; "+
			"want role %s, agent %q, model %q and the text %q without %q; the brief:\n%s",
			what, task.start.Run, attempt.Definition, launch, started.Model, task.worker.token, line, role, agent, model, text, absent, task.message)
	}
}

func (s *planChangeRun) requireUntouched(stage string, before, after dispatch.WorkflowSnapshot, tasks ...attestationTask) {
	r, t := s.r, s.r.t
	t.Helper()
	s.drain()
	for _, task := range tasks {
		was, is := attestationAttempt(t, before, task.start.Run), attestationAttempt(t, after, task.start.Run)
		if slot := typedPlanSlot(t, after, is.Definition.ID); slot.Attempt != task.start.Run || !is.Current ||
			!reflect.DeepEqual(is.Definition, was.Definition) || !reflect.DeepEqual(is.Launches, was.Launches) {
			t.Fatalf("%s changed the running attempt %s of %s: before %+v, after %+v with slot %+v", stage, task.start.Run, is.Definition.ID, was, is, slot)
		}
		held, found, err := r.st.ReadClaim(t.Context(), task.worker.token)
		if err != nil || !found || held.Pending != nil && held.Pending.ID != task.start.BindingID || !claimHeldIn(r.d.claim(task.worker.token), supervise.StateWorking, nil) ||
			slices.ContainsFunc(s.held, func(h planChangeBrief) bool { return h.agent.token == task.worker.token }) {
			t.Fatalf("%s gave the running %s a new turn: its claim %+v (found %t, %v) owes %+v beside its launch %s, the daemon serves it as %+v, and it holds the briefs %+v",
				stage, task.saved.Task, held, found, err, held.Pending, task.start.BindingID, r.d.claim(task.worker.token), s.held)
		}
		var told int
		if err := s.db.QueryRow(t.Context(), `select count(*) from comments c where c.direct_session_id = $1
			or exists (select 1 from comment_mentions m where m.comment_id = c.id and m.target = 'session:' || $1)`, task.worker.session).Scan(&told); err != nil ||
			told != 0 || len(r.notices.acceptedOn(notify.RoleTopicPrefix+string(task.worker.token))) != 0 {
			t.Fatalf("%s told the running %s's session %s %d messages (%v) and its claim the notices %+v, want none",
				stage, task.saved.Task, task.worker.session, told, err, r.notices.acceptedOn(notify.RoleTopicPrefix+string(task.worker.token)))
		}
	}
}

func (s *planChangeRun) requireNeverStarted(stage string, view dispatch.WorkflowSnapshot, id string) {
	t := s.r.t
	t.Helper()
	for _, slot := range view.Tasks {
		if slot.ID == id && (!slot.Cancelled || slot.Attempt != "" || slot.Ready || slot.LaunchReady) {
			t.Fatalf("after %s the removed %s is held as %+v, want it out of the plan with no attempt", stage, id, slot)
		}
	}
	if attempts := taskAttempts(view, id); len(attempts) != 0 {
		t.Fatalf("after %s the removed %s started %+v, want no attempt", stage, id, attempts)
	}
}

func (s *planChangeRun) requireReviewOf(what string, review, work attestationTask, revision string) {
	t := s.r.t
	t.Helper()
	inputs := attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), review.start.Run).Inputs
	if !slices.ContainsFunc(inputs, func(in dispatch.WorkflowInput) bool { return in.Attempt == work.start.Run && in.Attests }) ||
		review.placement.Revision != revision {
		t.Fatalf("%s checks the inputs %+v at revision %q, want a's reported attempt %s at %s", what, inputs, review.placement.Revision, work.start.Run, revision)
	}
}

func (s *planChangeRun) toldOf(text string) []planChangeMessage {
	t := s.r.t
	t.Helper()
	rows, err := s.db.Query(t.Context(), `select coalesce(direct_session_id, ''), body from comments where strpos(body, $1) <> 0 order by created_at`, text)
	if err != nil {
		t.Fatalf("read the messages that tell %q: %v", text, err)
	}
	told, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (planChangeMessage, error) {
		var m planChangeMessage
		return m, row.Scan(&m.session, &m.body)
	})
	if err != nil {
		t.Fatalf("read the messages that tell %q: %v", text, err)
	}
	return told
}

type planChangeStops struct {
	r       *tasksRig
	mu      sync.Mutex
	tokens  []claim.Token
	before  int
	reached chan struct{}
	open    chan struct{}
	once    sync.Once
}

func newPlanChangeStops(t *testing.T, r *tasksRig, held claim.Token) *planChangeStops {
	stops := &planChangeStops{r: r, before: len(r.rt.CallsOf("Stop")), reached: make(chan struct{}, 1), open: make(chan struct{})}
	t.Cleanup(stops.release)
	r.pod.holdEffects(func(ctx context.Context, method string, token claim.Token) error {
		if method != "Stop" {
			return nil
		}
		stops.mu.Lock()
		stops.tokens = append(stops.tokens, token)
		stops.mu.Unlock()
		if token != held {
			return nil
		}
		select {
		case stops.reached <- struct{}{}:
		default:
		}
		select {
		case <-stops.open:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return stops
}

func (p *planChangeStops) release() { p.once.Do(func() { close(p.open) }) }

func (p *planChangeStops) asked() []claim.Token {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.tokens)
}

func (p *planChangeStops) applied() []fake.Call {
	return slices.Clone(p.r.rt.CallsOf("Stop")[p.before:])
}

func planChangeStarts(r *tasksRig) []string {
	var starts []string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key {
			starts = append(starts, call.Method+" "+string(call.Spec.Claim))
		}
	}
	return starts
}
