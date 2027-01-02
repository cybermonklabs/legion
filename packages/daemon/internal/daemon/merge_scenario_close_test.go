package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const postMergeCheck = "post-merge"

// TestTwoTopLevelProducersMergeApartAndTheIssueClosesOnceEachDeliveryHasItsPass gives two top-level
// producers their own reviews and merges. Both mergers start before either protected write, each
// merge has one merger and one retro and no tester, and each write lands while its retro has not
// reported. With a required post-merge check, a pass at the first merge covers only that delivery:
// the daemon's close request is refused while the second delivery has no pass, and Dispatch closes
// the issue once, verified, after the pass at the second merge.
func TestTwoTopLevelProducersMergeApartAndTheIssueClosesOnceEachDeliveryHasItsPass(t *testing.T) {
	t.Parallel()
	s := newMergeScenario(t)
	s.approveVerification(fmt.Sprintf(":::check{#%s when=\"after_merge\" surface=\"cli\" run=\"check the protected build\""+
		" negative_control=\"Build main without the change and require a failure.\"}\nThe protected build serves each delivered change.\n:::\n", postMergeCheck))
	s.selectPlan(
		scenarioTask{id: "p", role: "implementer", merges: true, reviewed: true},
		scenarioTask{id: "q", role: "implementer", merges: true, reviewed: true},
	)
	ids := []string{"p", "q"}
	work, heads, pulls := map[string]attestationTask{}, map[string]string{}, map[string]int{}
	for _, id := range ids {
		work[id] = s.take(id, claim.RoleImplementer, s.base)
	}
	for _, id := range ids {
		heads[id] = s.produce(id, work[id], id+".txt")
		pulls[id] = s.openPull(s.branchOf(work[id]), heads[id])
		s.review(id, s.finish(work[id], heads[id], pulls[id]), pulls[id])
	}
	mergers, retros := map[string]attestationTask{}, map[string]attestationTask{}
	for _, id := range ids {
		mergers[id] = s.mergerOf(work[id], heads[id], pulls[id])
		retros[id] = s.retroOf(work[id], heads[id], pulls[id])
	}
	if writes := s.github.written(); len(writes) != 0 {
		t.Fatalf("protected writes %+v before both mergers started, want none", writes)
	}
	s.noTester("before the protected writes")

	merges := map[string]string{}
	first, second := "q", "p"
	for _, id := range []string{first, second} {
		merges[id], _ = s.protectedMerge(mergers[id], heads[id], pulls[id])
		if retro := attestationAttempt(t, s.view(), retros[id].start.Run); retro.Report != nil {
			t.Fatalf("%s's retro reported before its merge was written: %+v", id, retro)
		}
	}
	view := s.view()
	for _, id := range ids {
		for role, task := range map[claim.Role]attestationTask{claim.RoleMerger: mergers[id], claim.RoleRetro: retros[id]} {
			if attempts := taskAttempts(view, task.saved.Task); len(attempts) != 1 || attempts[0].ID != task.start.Run || len(attempts[0].Launches) != 1 {
				t.Fatalf("the merge of %s has %s attempts %+v, want its one launch of %s", id, role, attempts, task.start.Run)
			}
		}
		if !attestationAttempt(t, view, work[id].start.Run).Delivered {
			t.Fatalf("%s's protected merge %s did not deliver it", id, merges[id])
		}
	}
	for role, want := range map[claim.Role]int{claim.RoleMerger: 2, claim.RoleRetro: 2} {
		if starts := taskRoleRuntimeStarts(s.r, role); starts != want {
			t.Fatalf("the runtime started %d %s processes for the two merges, want %d", starts, role, want)
		}
	}
	s.noTester("after both protected writes")

	s.recordResult(postMergeCheck, merges[first], "pass")
	held := s.refusedAfter("the pass at the first merge only", s.closeState().Revision)
	if len(held.Blockers) != 1 || held.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || len(held.Blockers[0].Checks) != 1 ||
		held.Blockers[0].Checks[0].Check != postMergeCheck || !strings.EqualFold(held.Blockers[0].Checks[0].Repository, liveRepo) ||
		held.Blockers[0].Checks[0].PullRequest != pulls[second] || held.Blockers[0].Checks[0].MergeCommit != merges[second] {
		t.Fatalf("with a pass at %s's merge %s only, the close is held by %+v, want only %s's delivery %s pending",
			first, merges[first], held.Blockers, second, merges[second])
	}
	s.recordResult(postMergeCheck, merges[second], "pass")
	closed := s.closed()
	if closed.Disposition != "verified" || closed.Request == nil || closed.Request.Outcome != "closed" {
		t.Fatalf("the issue closed as %+v, want a verified close", closed)
	}
	var closes int
	if err := s.provider.QueryRow(t.Context(), `select count(*) from issue_close_requests where issue_key = $1 and outcome = 'closed'`,
		s.r.key).Scan(&closes); err != nil || closes != 1 {
		t.Fatalf("Dispatch recorded %d closing requests (%v), want one", closes, err)
	}
	if events := slices.DeleteFunc(scratchEventsOf(t, s.r.dispatch.base, s.r.key), func(event scratchEvent) bool {
		return event.Type != "issue.closed"
	}); len(events) != 1 {
		t.Fatalf("Dispatch recorded %d issue.closed events, want one: %+v", len(events), events)
	}
}

// TestARefusedMergeReturnsOnlyTheNamedWorkAndTheRetryStartsOnlyTheMerger has the GitHub stand-in
// refuse the merger's protected write once while the required build fails at the pull's head. The
// merger reports that cause and names the work, Dispatch returns only that work, and after the
// corrected head passes the build and a new review, only a second merger starts. The merge's one
// retro keeps its attempt, and the retry's write delivers the corrected head.
func TestARefusedMergeReturnsOnlyTheNamedWorkAndTheRetryStartsOnlyTheMerger(t *testing.T) {
	t.Parallel()
	s := newMergeScenario(t)
	if _, err := s.provider.Exec(t.Context(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fixture', 'event-fixture', now() - interval '1 hour', 0, 0, 'lane-control:1:event-fixture', '{}', true, now())`); err != nil {
		t.Fatalf("activate the scratch CI event record: %v", err)
	}
	s.approveVerification(fmt.Sprintf(":::check{#%s when=\"before_merge\" surface=\"cli\" negative_control=\"A broken build fails.\" ci_check=\"build\"}\n"+
		"The change builds.\n:::\n", attestationCheck))
	if _, err := s.provider.Exec(t.Context(), `update merge_window_repositories set required_checks = array['build'] where repo = $1`, liveRepo); err != nil {
		t.Fatalf("require the build on main: %v", err)
	}
	s.selectPlan(scenarioTask{id: "w", role: "implementer", merges: true, reviewed: true})
	w := s.take("w", claim.RoleImplementer, s.base)
	branch := s.branchOf(w)
	head := s.produce("w", w, "w.txt")
	pull := s.openPull(branch, head)
	s.review("w", s.finish(w, head, pull), pull)
	s.build(1, head, branch, "success")
	merger := s.mergerOf(w, head, pull)
	retro := s.retroOf(w, head, pull)

	s.build(2, head, branch, "failure")
	const cause = "Required status check \"build\" is failing."
	s.github.refuse = func(_ int, refused string) (int, string) {
		if refused == head {
			return http.StatusMethodNotAllowed, cause
		}
		return 0, ""
	}
	if status, answer := s.github.write(merger.saved.Session, pull, head); status != http.StatusMethodNotAllowed || answer != cause {
		t.Fatalf("the stand-in answered the merger's write of #%d at %s with %d %q, want the refusal %q", pull, head, status, answer, cause)
	}
	if main := s.r.repo.Head(t, "main"); main != s.base {
		t.Fatalf("the refused write moved main from %s to %s", s.base, main)
	}
	returned := merger.submit(t, s.client, report.Facts{Summary: "The protected merge refused #" + fmt.Sprint(pull) + ": " + cause,
		Commit: head, Verdict: "fail", FailedTasks: []string{w.saved.Task}})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to settle the merger's launch from its report", func() bool {
		launch, err := s.r.st.ReadTaskLaunch(t.Context(), merger.saved.TaskLaunch, merger.saved.TeamRun)
		if err != nil {
			t.Fatalf("read the merger's launch: %v", err)
		}
		return launch.Settled
	})
	merger.worker.waitState(supervise.StateWorking)
	merger.worker.endTurn()
	s.r.rt.Emit(runtime.Observation{Locator: *merger.saved.ProcessLocator, Kind: runtime.Gone, At: time.Now().UTC().Truncate(time.Microsecond)})
	merger.worker.closeConn()
	s.r.ended[merger.worker.token] = true

	var fixID string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to return w after the merger's end", func() bool {
		fixID = typedPlanSlot(t, s.view(), "w").Attempt
		return fixID != "" && fixID != w.start.Run
	})
	view := s.view()
	var returns []string
	for _, attempt := range view.Attempts {
		if attempt.Previous != "" {
			returns = append(returns, attempt.Definition.ID)
		}
	}
	if fix := attestationAttempt(t, view, fixID); fix.Previous != w.start.Run || fix.FixCheck != attestationCheck || !slices.Equal(returns, []string{"w"}) ||
		!slices.ContainsFunc(view.FailureRounds, func(round dispatch.WorkflowFailureRound) bool {
			return slices.Contains(round.Reports, returned.ID) && slices.Equal(round.Failed, []string{w.start.Run})
		}) {
		t.Fatalf("the merger's report %s did not return only w: fix %+v, returned tasks %v, rounds %+v", returned.ID, fix, returns, view.FailureRounds)
	}
	s.oneRetro("after the return", retro)
	retro.submit(t, s.client, report.Facts{Summary: "Reviewed how the refused merge went.", Rating: new(4),
		RatingReason: new("The refusal named its cause and the work it returned.")})
	retro.worker.endTurn()

	s.r.ended[w.worker.token] = true
	fix := s.take("w", claim.RoleImplementer, "", pull, 0)
	if fix.start.Run != fixID {
		t.Fatalf("the daemon started attempt %s, want the returned fix %s", fix.start.Run, fixID)
	}
	fixed := s.r.repo.Commit(t, branch, map[string]string{"w.txt": "the corrected work of w\n"}, "Repair the build of w")
	s.github.push(pull, head)
	s.observed(pull, fixed)
	corrected := s.finish(fix, fixed, pull)
	s.build(3, fixed, branch, "success")
	s.review("w", corrected, pull)
	s.oneRetro("after the corrected work passed its review", retro)

	retry := s.mergerOf(fix, fixed, pull)
	if retry.start.Run == merger.start.Run || !slices.ContainsFunc(attestationAttempt(t, s.view(), retry.start.Run).Inputs, func(input dispatch.WorkflowInput) bool {
		return input.Attempt == fixID
	}) {
		t.Fatalf("the retry %s is not a new merger on the fix %s", retry.start.Run, fixID)
	}
	merge, _ := s.protectedMerge(retry, fixed, pull)
	s.oneRetro("after the retry's protected merge", retro)
	if !attestationAttempt(t, s.view(), fixID).Delivered || !s.holds(merge, "w.txt") {
		t.Fatalf("the retry's merge %s did not deliver the fix %s", merge, fixID)
	}
	for role, want := range map[claim.Role]int{claim.RoleMerger: 2, claim.RoleRetro: 1} {
		if starts := taskRoleRuntimeStarts(s.r, role); starts != want {
			t.Fatalf("the runtime started %d %s processes, want %d", starts, role, want)
		}
	}
	writes := s.github.written()
	if len(writes) != 2 || writes[0].agent != merger.saved.Session || writes[0].head != head || writes[0].status != http.StatusMethodNotAllowed ||
		writes[1].agent != retry.saved.Session || writes[1].head != fixed || writes[1].status != http.StatusOK {
		t.Fatalf("protected writes %+v, want the first merger's refused write of %s and the retry's write of %s", writes, head, fixed)
	}
}

func (s *mergeScenario) approveVerification(blocks string) {
	s.t.Helper()
	id := s.r.document("verification.md", blocks)
	s.r.person(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
}

func (s *mergeScenario) retroOf(task attestationTask, head string, pull int) attestationTask {
	id := fmt.Sprintf("generated/%s/1/%s", claim.RoleRetro, task.saved.Task)
	s.ready(fmt.Sprintf("after #%d at %s passed its checks", pull, head), id)
	return s.take(id, claim.RoleRetro, head, pull)
}

func (s *mergeScenario) oneRetro(when string, retro attestationTask) {
	t := s.t
	t.Helper()
	view := s.view()
	slot := typedPlanSlot(t, view, retro.saved.Task)
	if attempts := taskAttempts(view, retro.saved.Task); slot.Ready || slot.Attempt != retro.start.Run ||
		len(attempts) != 1 || len(attempts[0].Launches) != 1 {
		t.Fatalf("%s: the merge's retro is ready again or has attempts %+v, want its one launch of %s: %+v", when, attempts, retro.start.Run, slot)
	}
}

func (s *mergeScenario) noTester(when string) {
	t := s.t
	t.Helper()
	for _, slot := range s.view().Tasks {
		if slot.Role == string(claim.RoleTester) && (!slot.Cancelled || slot.Attempt != "") {
			t.Fatalf("%s: the issue has a tester task %+v, want none", when, slot)
		}
	}
	if starts := taskRoleRuntimeStarts(s.r, claim.RoleTester); starts != 0 {
		t.Fatalf("%s: the runtime started %d testers, want none", when, starts)
	}
}

func (s *mergeScenario) recordResult(check, commit, verdict string) {
	t := s.t
	t.Helper()
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	s.r.person(http.MethodPost, "/api/v1/issues/"+s.r.key+"/results", map[string]string{
		"check": check, "verdict": verdict, "commit": commit, "surface": "cli", "run": "check the protected build",
		"observed":         "The check reported " + verdict + " on the protected build.",
		"negative_control": "Build main without the change and see the check fail.",
	}, http.StatusCreated, &recorded)
	if recorded.Result.ID == "" {
		t.Fatalf("Dispatch named no result for %s at %s", check, commit)
	}
}

func (s *mergeScenario) closeState() dispatch.CloseState {
	s.t.Helper()
	state, err := s.client.ReadCloseState(s.t.Context(), s.r.key)
	if err != nil {
		s.t.Fatalf("read the close state of %s: %v", s.r.key, err)
	}
	return state
}

func (s *mergeScenario) refusedAfter(when string, revision int64) dispatch.CloseState {
	t := s.t
	t.Helper()
	var state dispatch.CloseState
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon's close request after "+when, func() bool {
		state = s.closeState()
		if state.State != "open" {
			t.Fatalf("after %s the issue is %s: %+v", when, state.State, state)
		}
		return state.Request != nil && state.Request.ExpectedRevision >= revision && state.Request.Code != dispatch.CloseRevisionStale
	})
	return state
}

func (s *mergeScenario) closed() dispatch.CloseState {
	t := s.t
	t.Helper()
	var state dispatch.CloseState
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to close "+s.r.key, func() bool {
		state = s.closeState()
		return state.State == "closed"
	})
	return state
}

func (s *mergeScenario) build(run int, head, branch, conclusion string) {
	t := s.t
	t.Helper()
	recordRetroCI(t, s.provider, s.r.key, head, branch, run, conclusion)
	state := map[string]string{"success": "yes", "failure": "no"}[conclusion]
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		return slices.ContainsFunc(s.view().Checks, func(set dispatch.WorkflowCheckSet) bool {
			return set.Current && set.Repository == liveRepo && set.Head == head && slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
				return check.ID == attestationCheck && check.State == state && check.CI == conclusion && check.Cursor > 0
			})
		})
	}) {
		t.Fatalf("the build %s of %s did not settle as %s: %+v", conclusion, head, state, s.view().Checks)
	}
}

func (s *mergeScenario) observed(number int, head string) {
	t := s.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to observe #%d at %s", number, head), func() bool {
		return slices.ContainsFunc(s.view().PullRequests, func(pull dispatch.WorkflowPull) bool {
			return pull.Number == number && pull.Head == head && pull.State == "open"
		})
	})
}

func (g *protectedGitHub) push(number int, before string) {
	t := g.s.t
	t.Helper()
	pull, err := g.pull(number)
	if err != nil {
		t.Fatal(err)
	}
	headRef, _ := pull["head"].(map[string]any)
	payload, err := json.Marshal(map[string]any{
		"action": "synchronize", "number": number, "before": before, "after": headRef["sha"], "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.post(fmt.Sprintf("push-%s-%d-%s", g.s.r.key, number, strings.TrimSpace(fmt.Sprint(headRef["sha"]))), payload); err != nil {
		t.Fatal(err)
	}
}
