package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	attestationCheck        = "joined-proof"
	attestationRepositoryID = 3570
)

func TestAttestationLaunchUsesTheJoinedRevisionForEveryAttemptOrder(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const headA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const headB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const headJ = "cccccccccccccccccccccccccccccccccccccccc"
	const headOther = "dddddddddddddddddddddddddddddddddddddddd"
	const issue = "LEG-1"
	const localB = "dispatch://LEG-1/artifact/plan-md#b-input-b"
	orderedAttempts := []string{"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"}
	for _, tc := range []struct {
		name      string
		role      string
		joinNeeds []string
		attests   []string
		otherRepo string
		noBCommit bool
		needsJoin bool
		want      string
	}{
		{name: "direct", role: "tester", joinNeeds: []string{"a", "b"}, attests: []string{"a", "b", "j"}, want: headJ},
		{name: "transitive", role: "reviewer", joinNeeds: []string{"a", "bridge"}, attests: []string{"a", "b", "j"}, want: headJ},
		{name: "qualified need of a transferred task", role: "reviewer", joinNeeds: []string{"a", localB}, attests: []string{"a", "b", "j"}, want: headJ},
		{name: "other repository", role: "tester", joinNeeds: []string{"a"}, attests: []string{"a", "b", "j"}, otherRepo: "acme/other", want: headJ},
		{name: "existing plan without a join", role: "tester", attests: []string{"a", "b"}},
		{name: "independent third input", role: "tester", joinNeeds: []string{"a"}, attests: []string{"a", "j", "b"}},
		{name: "independent input without a commit", role: "tester", joinNeeds: []string{"a"}, attests: []string{"a", "j", "b"}, noBCommit: true, want: headJ},
		{name: "join is a need only", role: "tester", joinNeeds: []string{"a", "b"}, attests: []string{"a", "b"}, needsJoin: true, want: headJ},
		{name: "single input", role: "reviewer", attests: []string{"b"}, want: headB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := dispatch.WorkflowTask{ID: "check", Role: tc.role, Attests: tc.attests}
			if tc.needsJoin {
				check.Needs = []string{"j"}
			}
			a := dispatch.WorkflowTask{ID: "a", Role: "implementer"}
			b := dispatch.WorkflowTask{ID: "b", Role: "implementer", Repository: tc.otherRepo}
			j := dispatch.WorkflowTask{ID: "j", Role: "joiner", Needs: tc.joinNeeds}
			if slices.Contains(j.Needs, localB) {
				j.QualifiedNeeds = []dispatch.WorkflowQualifiedNeed{{Reference: localB, Issue: issue, TaskKey: "input-b"}}
			}
			snapshot := dispatch.WorkflowSnapshot{
				Issue: issue, Repository: new(repo), Tasks: []dispatch.WorkflowTaskSlot{{ID: "b", Key: "input-b"}},
				Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{
					a, b, j, {ID: "bridge", Role: "implementer", Needs: []string{"b"}}, check,
				}},
			}
			tasks := map[byte]dispatch.WorkflowTask{'a': a, 'b': b, 'j': j}
			heads := map[byte]string{'a': headA, 'b': headB, 'j': headJ}
			if tc.otherRepo != "" {
				heads['b'] = headOther
			}
			if tc.noBCommit {
				b.Role = "reviewer"
				tasks['b'] = b
				heads['b'] = ""
			}
			for _, order := range []string{"abj", "ajb", "baj", "bja", "jab", "jba"} {
				t.Run(order, func(t *testing.T) {
					attempt := dispatch.WorkflowAttempt{Task: check.ID, TaskKey: check.ID, Definition: check}
					snapshot := snapshot
					for i := range len(order) {
						key := order[i]
						id := orderedAttempts[i]
						attests := slices.Contains(tc.attests, tasks[key].ID)
						if attests || slices.Contains(check.Needs, tasks[key].ID) {
							attempt.Inputs = append(attempt.Inputs, dispatch.WorkflowInput{Attempt: id, Attests: attests})
						}
						definition := tasks[key]
						taskKey := definition.ID
						if key == 'b' {
							taskKey = "input-b"
							if slices.Contains(tc.joinNeeds, localB) {
								definition.ID = "old-b"
							}
						}
						snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: id, Task: definition.ID,
							TaskKey: taskKey, Definition: definition, Report: &report.Receipt{
								Run: id, Facts: report.Facts{Commit: heads[key]},
							}})
					}
					got := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, tc.role)
					if got.Repository != repo || got.PullRequest != 0 || got.Revision != tc.want {
						t.Fatalf("binding = %s#%d at %q, want %s without a pull request at %q",
							got.Repository, got.PullRequest, got.Revision, repo, tc.want)
					}
					if (got.Hold != nil) != (tc.want == "") {
						t.Fatalf("hold = %v for expected revision %q", got.Hold, tc.want)
					}
				})
			}
		})
	}
}

func TestAttestationLaunchUsesACrossIssueJoinFromDispatch(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const a = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const joined = "cccccccccccccccccccccccccccccccccccccccc"
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEG-1", Repository: new(repo),
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{
			{ID: "a", Role: "implementer"},
			{ID: "j", Role: "joiner", QualifiedNeeds: []dispatch.WorkflowQualifiedNeed{{Issue: "LEG-2", TaskKey: "bridge"}}},
		}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "1", Task: "a", Report: &report.Receipt{Facts: report.Facts{Commit: a}}},
			{ID: "2", Task: "j", Report: &report.Receipt{Facts: report.Facts{Commit: joined}}},
		}}
	for _, tc := range []struct{ name, field, want string }{
		{name: "old Dispatch missing the cross-issue join"},
		{name: "resolved join from Dispatch", field: `,"joined_input_attempt":"2"`, want: joined},
		{name: "answer outside the inputs", field: `,"joined_input_attempt":"3"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempt dispatch.WorkflowAttempt
			payload := `{"definition":{"role":"tester"},"inputs":[{"attempt":"1","attests":true},{"attempt":"2","attests":true}]` + tc.field + "}"
			if err := json.Unmarshal([]byte(payload), &attempt); err != nil {
				t.Fatal(err)
			}
			got := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester")
			if got.Repository != repo || got.Revision != tc.want {
				t.Fatalf("binding = %s at %q, want %s at %q", got.Repository, got.Revision, repo, tc.want)
			}
			if (got.Hold != nil) != (tc.want == "") {
				t.Fatalf("hold = %v for expected revision %q", got.Hold, tc.want)
			}
		})
	}
}

func TestAttestationLaunchIgnoresInputWithoutARepository(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const foreign = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const input = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const joined = "cccccccccccccccccccccccccccccccccccccccc"
	a := dispatch.WorkflowTask{ID: "a", Role: "implementer"}
	b := dispatch.WorkflowTask{ID: "b", Role: "implementer", Repository: repo}
	j := dispatch.WorkflowTask{ID: "j", Role: "joiner", Repository: repo, Needs: []string{"b"}}
	check := dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: repo, Attests: []string{"a", "b", "j"}}
	snapshot := dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{a, b, j, check}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "1", Task: "a", Definition: a, Report: &report.Receipt{Facts: report.Facts{Commit: foreign}}},
			{ID: "2", Task: "b", Definition: b, Report: &report.Receipt{Facts: report.Facts{Commit: input}}},
			{ID: "3", Task: "j", Definition: j, Report: &report.Receipt{Facts: report.Facts{Commit: joined}}},
		}}
	attempt := dispatch.WorkflowAttempt{Definition: check, Inputs: []dispatch.WorkflowInput{
		{Attempt: "1", Attests: true}, {Attempt: "2", Attests: true}, {Attempt: "3", Attests: true},
	}}
	if got := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester"); got.Revision != joined {
		t.Fatalf("binding = %s at %q, want %s at the join %q", got.Repository, got.Revision, repo, joined)
	}
}

func TestAttestationRelaunchKeepsTheAttemptPlacement(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const retained = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const joined = "cccccccccccccccccccccccccccccccccccccccc"
	snapshot := dispatch.WorkflowSnapshot{Repository: new(repo), Attempts: []dispatch.WorkflowAttempt{
		{ID: "join", Task: "j", Report: &report.Receipt{Facts: report.Facts{Commit: joined}}},
	}}
	attempt := dispatch.WorkflowAttempt{Inputs: []dispatch.WorkflowInput{{Attempt: "join", Attests: true}}, Launches: []dispatch.WorkflowLaunch{
		{Number: 1, Retired: true, Placement: &report.Placement{Repository: repo, Revision: retained}},
	}}
	saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: 2}}
	bind := func() string {
		return taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, saved, "tester").Revision
	}
	if got := bind(); got != retained {
		t.Errorf("replacement launch starts at %q, want retained revision %q", got, retained)
	}
	attempt.Launches[0].EndResult = report.CheckoutMismatch
	if got := bind(); got != joined {
		t.Errorf("replacement after a checkout mismatch starts at %q, want %q", got, joined)
	}
	saved.Launch = 3
	if got := bind(); got != retained {
		t.Errorf("replacement across a sealed number starts at %q, want retained revision %q", got, retained)
	}
	saved.Launch = 2
	snapshot.Issue = "LEG-1"
	attempt.Launches[0].Placement.Workspace = "worktree"
	attempt.Launches[0].Placement.PlaceKey = claim.TaskBranch(snapshot.Issue, "check")
	if got := bind(); got != retained {
		t.Errorf("replacement in an imported worktree starts at %q, want retained revision %q", got, retained)
	}
}

func TestTesterAndReviewerStartOnTheSameJoinedRevisionWithoutAPull(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(r.key)
	a := r.repo.Commit(t, branch+".a", map[string]string{"a.txt": "input A\n"}, "Implement A")
	b := r.repo.Commit(t, branch+".b", map[string]string{"b.txt": "input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch+".join", a)
	joined := mergeAttestationInput(r, branch+".join", branch+".b")
	if !r.ancestor(a, joined) || !r.ancestor(b, joined) {
		t.Fatalf("the joined revision %s does not contain A %s and B %s", joined, a, b)
	}
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" run="check joined inputs" negative_control="An incomplete tree fails."}
Both inputs work together in the joined tree.
::::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
::::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
::::

:::plan_task{#j role="joiner" merges="false" workspace="worktree" needs=%q}
Join A and B.
::::

:::plan_task{#test role="tester" workspace="worktree" needs=%[3]q attests=%[1]q}
Test the join.
::::

:::plan_task{#review role="reviewer" workspace="worktree" attests=%[2]q}
Review the join.
::::
`, block+"a "+block+"b", block+"a "+block+"b "+block+"j", block+"j"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the native attestation plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	inputs := make([]dispatch.WorkflowInput, 0, 3)
	for _, task := range []struct{ id, commit string }{{"a", a}, {"b", b}, {"j", joined}} {
		taken := takeAttestationTask(r, client, task.id, claim.RoleImplementer, base, 0)
		taken.submit(t, client, report.Facts{Summary: "Completed " + task.id, Commit: task.commit, Body: "{}"})
		taken.worker.endTurn()
		inputs = append(inputs, dispatch.WorkflowInput{Attempt: taken.start.Run, Attests: true})
	}
	for _, check := range []struct {
		id   string
		role claim.Role
	}{{"test", claim.RoleTester}, {"review", claim.RoleReviewer}} {
		taken := takeAttestationTask(r, client, check.id, check.role, joined, 0)
		if !strings.Contains(taken.message, fmt.Sprintf("Use %s at revision %s.", liveRepo, joined)) {
			t.Fatalf("%s brief does not name the confirmed joined revision %s: %s", check.id, joined, taken.message)
		}
		wantInputs := slices.Clone(inputs)
		if check.role == claim.RoleTester {
			wantInputs[2].Attests = false
		}
		requireAttestationInputs(t, readTypedPlan(t, client, r.key), taken.start.Run, wantInputs)
		if check.role == claim.RoleReviewer {
			facts := report.Facts{Summary: "Reviewed the join.", Commit: a, Verdict: "pass", Body: "{}"}
			_, err := taken.send(t, client, facts)
			requireAttestationRefusal(t, err, http.StatusBadRequest, "RUN_REPORT_INPUT", "the check report must name the commit bound to this launch")
			facts.Commit = joined
			taken.submit(t, client, facts)
		} else {
			check := taken.submit(t, client, report.Facts{Summary: "Tested the join.", Commit: joined, Verdict: "pass", Body: "{}"})
			read := func() dispatch.WorkflowAttempt {
				return attestationAttempt(t, readTypedPlan(t, client, r.key), taken.start.Run)
			}
			if got := read(); got.Decision != "waiting" || got.PassStands {
				t.Fatalf("tester settled without a check result at the join: %+v", got)
			}
			recordAttestationCheck(r, joined, "pass")
			set := awaitAttestationCheck(r, client, joined, "yes", "")
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the no-pull tester to pass at the joined commit", func() bool {
				got := read()
				return got.Decision == "pass" && got.PassStands && got.CheckSerial == set.Serial && got.Report != nil && got.Report.ID == check.ID
			})
		}
		taken.worker.endTurn()
	}
}

func TestTheTesterReturnsOnlyFailedInputsAndReattestsTheJoinedHead(t *testing.T) {
	t.Parallel()
	control := os.Getenv("C1_ATTESTATION_CONTROL")
	switch control {
	case "", "early-start", "failed-input-swapped", "old-test-pass":
	default:
		t.Fatalf("unknown C1_ATTESTATION_CONTROL %q", control)
	}

	r, client := newAttestationRig(t)
	baseBranch := claim.IssueBranch(r.key)
	branchA, branchB, joinedBranch := baseBranch+".a", baseBranch+".b", baseBranch+".join"
	base := r.repo.Head(t, "main")
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "broken input A\n"}, "Implement A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "working input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinedBranch, headA)
	oldHead := mergeAttestationInput(r, joinedBranch, branchB)
	if r.ancestor(headA, headB) || r.ancestor(headB, headA) || !r.ancestor(headA, oldHead) || !r.ancestor(headB, oldHead) {
		t.Fatalf("the first joined head %s does not contain two independent inputs %s and %s", oldHead, headA, headB)
	}
	provider, number := attestationPull(r, joinedBranch, oldHead, base)
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" run="check joined inputs" negative_control="Broken input A fails the check."}
Both inputs work together in the joined tree.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	planBlock := "dispatch://" + r.key + "/artifact/plan-md#b-"
	inputs := planBlock + "a " + planBlock + "b"
	if control == "early-start" {
		inputs = planBlock + "a"
	}
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement input A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement input B.
:::

:::plan_task{#c role="tester" needs=%q attests=%q pull_request=%q}
Check both inputs on the joined pull request. If the check fails, name only the failed input.
:::

:::plan_task{#review role="reviewer" needs=%[4]q attests=%[4]q}
Review the exact tested joined head.
:::
`, inputs, inputs, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number), planBlock+"c"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the native attestation plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	if a.worker.token == b.worker.token || a.placement.Workspace != "worktree" ||
		b.placement.Workspace != "worktree" || a.placement.PlaceKey == b.placement.PlaceKey {
		t.Fatalf("A and B did not hold separate implementation workspaces: A %+v, B %+v", a.placement, b.placement)
	}
	firstA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	if control == "early-start" {
		takeAttestationTask(r, client, "c", claim.RoleTester, oldHead, number)
	}
	assertAttestationWaitingForB(t, client, r.key, b.start.Run)
	firstB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()

	tester := takeAttestationTask(r, client, "c", claim.RoleTester, oldHead, number)
	firstInputs := []dispatch.WorkflowInput{{Attempt: a.start.Run, Attests: true}, {Attempt: b.start.Run, Attests: true}}
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), tester.start.Run, firstInputs)
	failed := report.Facts{Summary: "A fails; B passes. Repair only A.", Commit: oldHead, Verdict: "fail", Body: "{}"}
	for _, invalid := range [][]string{nil, {"c"}, {"a", "a"}} {
		failed.FailedTasks = invalid
		_, err := tester.send(t, client, failed)
		requireAttestationRefusal(t, err, http.StatusBadRequest, "RUN_REPORT_INPUT", "must name the attested tasks it failed")
		view := readTypedPlan(t, client, r.key)
		if attempt := attestationAttempt(t, view, tester.start.Run); attempt.Report != nil || len(view.FailureRounds) != 0 {
			t.Fatalf("invalid failed inputs %v recorded a report or failure round: %+v", invalid, view)
		}
		requireAttestationResult(t, view, "a", firstA)
		requireAttestationResult(t, view, "b", firstB)
	}

	// The tester's named finding takes effect only when the recorded check settles.
	failed.Verdict = "pass"
	failed.FailedTasks = []string{"a"}
	if control == "failed-input-swapped" {
		failed.FailedTasks = []string{"b"}
	}
	failure := tester.submit(t, client, failed)
	waiting := readTypedPlan(t, client, r.key)
	if checked := attestationAttempt(t, waiting, tester.start.Run); checked.Decision != "waiting" {
		t.Fatalf("C's report was decided before the old-head check ran: %+v", checked)
	}
	requireAttestationResult(t, waiting, "a", firstA)
	requireAttestationResult(t, waiting, "b", firstB)
	requireAttestationGateHeld(t, waiting)
	oldFailed := recordAttestationCheck(r, oldHead, "fail")
	oldFailure := awaitAttestationCheck(r, client, oldHead, "no", "fail")
	var returned dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the tester's old-head check failure to settle", func() bool {
		returned = readTypedPlan(t, client, r.key)
		return attestationAttempt(t, returned, tester.start.Run).Decision == "fail"
	})
	fixRun := requireAttestationReturn(t, returned, provider, firstA, firstB, failure, oldFailure.Serial)
	tester.worker.endTurn()
	fixer := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	if fixer.start.Run != fixRun || fixer.worker.token != a.worker.token ||
		fixer.worker.session != a.worker.session || !strings.Contains(fixer.message, failed.Summary) {
		t.Fatalf("A did not resume its original implementation session with the failed finding: old %+v, fix %+v, prompt %q",
			a.saved, fixer.saved, fixer.message)
	}
	r.restartAttestation()
	replayed, err := tester.send(t, client, failed)
	if err != nil || replayed.ID != failure.ID || !replayed.Facts.SameAs(failure.Facts) {
		t.Fatalf("the old tester's replay after restart = %+v (%v), want original failure %s", replayed, err, failure.ID)
	}
	if got := requireAttestationReturn(t, readTypedPlan(t, client, r.key), provider, firstA, firstB, failure, oldFailure.Serial); got != fixRun {
		t.Fatalf("replay returned A again: first repair %s, after replay %s", fixRun, got)
	}

	launches := launchesOfToken(r.rt, tester.worker.token)
	r.ended[tester.worker.token] = true
	if err := r.rt.Stop(t.Context(), *tester.saved.ProcessLocator); err != nil {
		t.Fatalf("end the first tester process: %v", err)
	}
	tester.worker.closeConn()
	r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *tester.saved.ProcessLocator})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to observe the first tester process end", func() bool {
		c, found, err := r.st.ReadClaim(t.Context(), tester.worker.token)
		if err != nil {
			t.Fatalf("read the tester after its process ended: %v", err)
		}
		return found && c.ProcessEnded.Generation == tester.saved.ProcessGeneration &&
			c.ProcessEnded.Incarnation == tester.saved.ProcessLocator.Incarnation
	})

	// A pass beside the standing fail at one head decides neither.
	recordAttestationCheck(r, oldHead, "pass")
	awaitAttestationCheck(r, client, oldHead, "unknown", "pass_and_fail")
	fixed := r.repo.Commit(t, branchA, map[string]string{"a.txt": "repaired input A\n"}, "Repair A")
	corrected := mergeAttestationInput(r, joinedBranch, branchA)
	if r.ancestor(fixed, oldHead) || !r.ancestor(fixed, corrected) || !r.ancestor(headB, corrected) || !r.ancestor(oldHead, corrected) {
		t.Fatalf("corrected join %s did not keep the old join %s and B %s while adding A's repair %s", corrected, oldHead, headB, fixed)
	}
	moveAttestationPull(r, provider, number, oldHead, corrected)
	fixReceipt := fixer.submit(t, client, report.Facts{Summary: "Repaired only A.", Commit: fixed, Body: "{}"})
	fixer.worker.endTurn()
	fresh := takeAttestationTask(r, client, "c", claim.RoleTester, corrected, number)
	if fresh.start.Run == tester.start.Run || fresh.worker.token != tester.worker.token || fresh.worker.session != tester.worker.session ||
		fresh.saved.ProcessGeneration <= tester.saved.ProcessGeneration ||
		fresh.saved.ProcessLocator.Incarnation == tester.saved.ProcessLocator.Incarnation ||
		launchesOfToken(r.rt, fresh.worker.token) != launches+1 {
		t.Fatalf("C did not make exactly one physical relaunch on the corrected join: first %+v, fresh %+v, calls %d to %d",
			tester.saved, fresh.saved, launches, launchesOfToken(r.rt, fresh.worker.token))
	}
	view := readTypedPlan(t, client, r.key)
	requireAttestationInputs(t, view, fresh.start.Run, []dispatch.WorkflowInput{
		{Attempt: fixReceipt.Run, Attests: true}, {Attempt: firstB.Run, Attests: true},
	})
	requireAttestationResult(t, view, "a", fixReceipt)
	requireAttestationResult(t, view, "b", firstB)
	requireAttestationGateHeld(t, view)
	awaitAttestationCheck(r, client, oldHead, "unknown", "pass_and_fail")
	// Keep genuine passing evidence for the old tree. It must not satisfy the corrected tree's report,
	// even when both belong to the same pull request.
	r.person(http.MethodPost, "/api/v1/results/"+oldFailed+"/retract",
		map[string]string{"reason": "The old tree passes once its check is run again."}, http.StatusCreated, nil)
	awaitAttestationCheck(r, client, oldHead, "yes", "")

	stale := report.Facts{Summary: "A pre-fix tester result.", Commit: oldHead, Verdict: "pass", Body: "{}"}
	_, err = fresh.send(t, client, stale)
	requireAttestationRefusal(t, err, http.StatusConflict, "RUN_REPORT_CONFLICT", "the run or launch is not current")
	view = readTypedPlan(t, client, r.key)
	if current := attestationAttempt(t, view, fresh.start.Run); current.Report != nil || current.PassStands {
		t.Fatalf("the refused stale result changed the fresh attempt: %+v", current)
	}
	requireAttestationGateHeld(t, view)

	result := report.Facts{Summary: "Both inputs pass on the repaired join.", Commit: corrected, Verdict: "pass", Body: "{}"}
	if control == "old-test-pass" {
		plantOldAttestationHead(r, provider, fresh, corrected, oldHead)
		result.Summary, result.Commit = "Credit the old tester pass.", oldHead
	}
	passed := fresh.submit(t, client, result)
	fresh.worker.endTurn()
	if control != "old-test-pass" {
		view = readTypedPlan(t, client, r.key)
		if current := attestationAttempt(t, view, fresh.start.Run); current.Decision != "waiting" || current.PassStands {
			t.Fatalf("the old check satisfied the corrected-head report: %+v", current)
		}
		requireAttestationGateHeld(t, view)
		recordAttestationCheck(r, corrected, "pass")
	}
	var checked dispatch.WorkflowAttempt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the submitted pass to settle against its exact check", func() bool {
		view = readTypedPlan(t, client, r.key)
		checked = attestationAttempt(t, view, fresh.start.Run)
		return checked.Decision == "pass" && checked.PassStands && checked.CheckSerial > 0
	})
	if checked.Report == nil || checked.Report.ID != passed.ID || checked.Report.Commit != corrected || !r.ancestor(fixed, checked.Report.Commit) {
		t.Fatalf("the tester credited a pass without testing A's repaired joined head %s: %+v", corrected, checked)
	}
	newCheck := awaitAttestationCheck(r, client, corrected, "yes", "")
	if checked.CheckSerial != newCheck.Serial {
		t.Fatalf("the fresh tester's decision uses check serial %d, want corrected head serial %d", checked.CheckSerial, newCheck.Serial)
	}
	reviewer := takeAttestationTask(r, client, "review", claim.RoleReviewer, corrected, 0)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), reviewer.start.Run, []dispatch.WorkflowInput{{Attempt: fresh.start.Run, Attests: true}})
	review := reviewer.submit(t, client, report.Facts{Summary: "Reviewed the tested repaired join.", Commit: corrected, Verdict: "pass", Body: "{}"})
	reviewer.worker.endTurn()
	final := readTypedPlan(t, client, r.key)
	requireAttestationResult(t, final, "b", firstB)
	if review.Commit != corrected || len(final.FailureRounds) != 0 ||
		launchesOfToken(r.rt, fresh.worker.token) != launches+1 {
		t.Fatalf("review or replay duplicated the selective failure or tester process: review %+v, rounds %+v", review, final.FailureRounds)
	}
	for id, want := range map[string]int{"a": 2, "b": 1, "c": 2, "review": 1} {
		count := 0
		for _, attempt := range final.Attempts {
			if attempt.Definition.ID == id {
				count++
			}
		}
		if count != want {
			t.Fatalf("task %s has %d native attempts, want %d", id, count, want)
		}
	}
	r.inOnePod()
	if control != "" {
		t.Fatalf("control %s did not fail its intended assertion", control)
	}
}

//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore(t *testing.T) {
	r, _ := newTypedPlanRig(t)
	architect := r.token(claim.RoleArchitect)
	// The architect's own first delivery refuses another while it is pending, and its confirmation is not
	// the one this test holds.
	r.worker(claim.RoleArchitect).awaitAlone(1)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the architect to end its first turn", func() bool {
		held := r.d.claim(architect)
		return held.Pending == nil && !held.InTurn
	})
	type heldConfirmation struct {
		ctx      context.Context
		delivery string
	}
	held := make(chan heldConfirmation, 1)
	cancelled := make(chan time.Time, 1)
	release := make(chan struct{})
	defer close(release)
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(ctx context.Context, _, eventID string, fact intake.Fact) error {
		confirmed, ok := fact.(intake.TaskConfirmed)
		if ok && confirmed.Issue == r.key && confirmed.Role == claim.RoleArchitect {
			held <- heldConfirmation{ctx: ctx, delivery: strings.TrimPrefix(eventID, "task-confirmed:"+string(architect)+":")}
			select {
			case <-ctx.Done():
				cancelled <- time.Now()
			case <-release:
			}
		}
		return nil
	}})
	defer restore()

	// Dispatch confirms the launch of a plan's task. The daemon itself confirms only a task of no launch, as
	// an operator's is.
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(architect)+"/deliver",
		api.DeliverRequest{Task: "Look at the tree."}, true); status != http.StatusOK {
		t.Fatalf("deliver the architect an operator's task = %d %s, want 200", status, body)
	}
	confirmation := testwait.Receive(t, "the architect's confirmation before its first store read", held)
	if confirmation.delivery == "" {
		t.Fatal("the held confirmation names no delivery")
	}
	stopBegan := time.Now()
	r.d.stop()
	neededNoBudget(t, r.logs.String())
	if err := confirmation.ctx.Err(); err != context.Canceled {
		t.Fatalf("the daemon stopped before cancelling its held task confirmation: %v", err)
	}
	cancelledAt := testwait.Receive(t, "the held confirmation to observe shutdown cancellation", cancelled)
	if elapsed, drain := cancelledAt.Sub(stopBegan), drainOf(stopBudget); elapsed < drain {
		t.Fatalf("the daemon cancelled its held confirmation after %s, before the %s drain deadline", elapsed, drain)
	}
	stoppedAt := lastBootStopped(t, r.cfg)
	if stoppedAt == nil || cancelledAt.Truncate(time.Microsecond).After(*stoppedAt) {
		t.Fatalf("the confirmation observed cancellation at %v, want it before the boot's store shutdown stamp %v", cancelledAt, stoppedAt)
	}
	if applied, err := r.confirmations.read(architect, confirmation.delivery); applied != 0 || err != nil {
		t.Fatalf("the stopped daemon reported %d results (%v) for the cancelled confirmation", applied, err)
	}
}

type attestationTask struct {
	worker    *stepClaimant
	start     reportTaskIdentity
	saved     store.SavedTaskLaunch
	placement report.Placement
	message   string
}

func takeAttestationTask(r *tasksRig, client *dispatch.HTTPClient, id string, role claim.Role, head string, pull int) attestationTask {
	t := r.t
	t.Helper()
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the native "+id+" prompt", func() bool {
		r.attach()
		for _, c := range r.claims {
			if c.issue != r.key || c.role != role {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					// The daemon's own delivery, such as what a relaunch ended, holds the claim's turn
					// until the agent ends it; the task's prompt comes after.
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" ||
					identity.Launch == 0 || identity.BindingID != p.DeliveryID {
					t.Fatalf("native %s delivery lacks its launch identity: %+v (%v)", id, p, err)
				}
				view := readTypedPlan(t, client, r.key)
				attempt := attestationAttempt(t, view, identity.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				slot := typedPlanSlot(t, view, id)
				if !attempt.Current || slot.Attempt != identity.Run || taskRuntimeRole(attempt.Definition.Role) != role {
					t.Fatalf("the %s prompt names a different selected attempt: %+v, slot %+v", id, attempt, slot)
				}
				for _, launch := range attempt.Launches {
					if launch.Number != identity.Launch {
						continue
					}
					if launch.Retired || launch.BindingID != "" || launch.Session != c.session ||
						launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil ||
						!strings.EqualFold(launch.Placement.Repository, liveRepo) ||
						launch.Placement.Revision != head || launch.Placement.PullRequest != pull {
						t.Fatalf("the %s prompt lacks the exact durable binding for %s#%d at %s: %+v", id, liveRepo, pull, head, launch)
					}
					task.placement = *launch.Placement
					break
				}
				if task.placement.Repository == "" {
					t.Fatalf("the %s prompt names no confirmed launch: %+v", id, attempt)
				}
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, identity.Run)
				if err != nil || !found || saved.Launch != identity.Launch || saved.BindingID != identity.BindingID ||
					saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
					t.Fatalf("the %s prompt lacks its exact saved process: %+v (%v)", id, saved, err)
				}
				task.worker, task.start, task.saved, task.message, received = c, identity, saved, p.Message, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := task.worker.begunAt(received); begun {
		task.worker.awaitTurn(received, before)
	} else {
		task.worker.startTurn(received)
	}
	return task
}

func (a attestationTask) send(t *testing.T, client *dispatch.HTTPClient, facts report.Facts) (report.Receipt, error) {
	t.Helper()
	return client.SubmitRunReport(t.Context(), a.worker.issue, a.start.Run, report.Submission{
		Launch: a.start.Launch, BindingID: a.start.BindingID, Session: a.saved.Session, Facts: facts,
	})
}

func (a attestationTask) submit(t *testing.T, client *dispatch.HTTPClient, facts report.Facts) report.Receipt {
	t.Helper()
	receipt := submitTypedPlanReport(t, client, a.worker, a.start, facts)
	kept, err := client.RunReportReceipt(t.Context(), a.worker.issue, a.start.Run, receipt.ID)
	if err != nil || !kept.ForLaunch(a.worker.issue, a.start.Run, a.start.Launch, a.saved.Session) ||
		!kept.Facts.SameAs(facts) || kept.ID != receipt.ID {
		t.Fatalf("read back the native receipt %s for %s = %+v (%v), want %+v", receipt.ID, a.start.Run, kept, err, facts)
	}
	return receipt
}

func requireAttestationRefusal(t *testing.T, err error, status int, code, message string) {
	t.Helper()
	var refused *dispatch.Error
	if !errors.As(err, &refused) || refused.Status != status || refused.Code != code || !strings.Contains(refused.Message, message) {
		t.Fatalf("tester submission = %v, want HTTP %d %s containing %q", err, status, code, message)
	}
}

func attestationAttempt(t *testing.T, view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
	t.Helper()
	attempt, found := taskAttemptOf(view, id)
	if !found {
		t.Fatalf("workflow %s lacks attempt %s: %+v", view.Issue, id, view.Attempts)
	}
	return attempt
}

func assertAttestationWaitingForB(t *testing.T, client *dispatch.HTTPClient, issue, b string) {
	t.Helper()
	view := readTypedPlan(t, client, issue)
	slot := typedPlanSlot(t, view, "c")
	if attestationAttempt(t, view, b).Report != nil || slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("C started before B recorded its own result: tester %+v, B %+v", slot, attestationAttempt(t, view, b))
	}
}

func requireAttestationInputs(t *testing.T, view dispatch.WorkflowSnapshot, id string, want []dispatch.WorkflowInput) {
	t.Helper()
	got := attestationAttempt(t, view, id).Inputs
	if len(got) != len(want) || slices.ContainsFunc(want, func(edge dispatch.WorkflowInput) bool { return !slices.Contains(got, edge) }) {
		t.Fatalf("attempt %s attests to %+v, want %+v", id, got, want)
	}
}

func requireAttestationResult(t *testing.T, view dispatch.WorkflowSnapshot, task string, receipt report.Receipt) {
	t.Helper()
	slot := typedPlanSlot(t, view, task)
	attempt := attestationAttempt(t, view, receipt.Run)
	if slot.Attempt != receipt.Run || !attempt.PassStands || attempt.Report == nil ||
		attempt.Report.ID != receipt.ID || !attempt.Report.Facts.SameAs(receipt.Facts) {
		t.Fatalf("task %s lost its standing native result %s: slot %+v, attempt %+v", task, receipt.ID, slot, attempt)
	}
}

func requireAttestationGateHeld(t *testing.T, view dispatch.WorkflowSnapshot) {
	t.Helper()
	if review := typedPlanSlot(t, view, "review"); review.Ready || review.LaunchReady || review.Attempt != "" {
		t.Fatalf("review started before the corrected tester passed: %+v", review)
	}
}

func requireAttestationReturn(t *testing.T, view dispatch.WorkflowSnapshot, provider *pgx.Conn, a, b, failure report.Receipt, serial int64) string {
	t.Helper()
	repair := typedPlanSlot(t, view, "a").Attempt
	if repair == "" || repair == a.Run || typedPlanSlot(t, view, "b").Attempt != b.Run {
		t.Fatalf("the tester's failure did not return only A: A %s (was %s), B %s (was %s)",
			repair, a.Run, typedPlanSlot(t, view, "b").Attempt, b.Run)
	}
	requireAttestationResult(t, view, "b", b)
	if successor := attestationAttempt(t, view, repair); successor.Previous != a.Run || !slices.Contains(successor.Findings, failure.ID) {
		t.Fatalf("A's repair lacks its previous attempt or tester's finding %s: %+v", failure.ID, successor)
	}
	if checked := attestationAttempt(t, view, failure.Run); checked.Report == nil ||
		checked.Report.ID != failure.ID || checked.Decision != "fail" || checked.CheckSerial != serial {
		t.Fatalf("the first tester did not retain the failed report and check serial %d: %+v", serial, checked)
	}
	var rounds int
	var named, members []string
	err := provider.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_failure_rounds where issue_key = $1),
		failed::text[], members::text[] from workflow_task_failure_rounds
		where issue_key = $1 and finished_at is not null and $2::uuid = any(reports)`,
		view.Issue, failure.ID).Scan(&rounds, &named, &members)
	if err != nil || rounds != 1 || !slices.Equal(named, []string{a.Run}) || !slices.Contains(members, failure.Run) {
		t.Fatalf("the recorded failure round does not name only A and the first tester: rounds %d, failed %v, members %v (%v)",
			rounds, named, members, err)
	}
	requireAttestationGateHeld(t, view)
	return repair
}

func mergeAttestationInput(r *tasksRig, target, input string) string {
	r.t.Helper()
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub("join", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": target, "head": input}, http.StatusCreated, &merge)
	if head := r.repo.Head(r.t, target); merge.SHA == "" || merge.SHA != head {
		r.t.Fatalf("the joined branch %s has head %s, merge returned %s", target, head, merge.SHA)
	}
	return merge.SHA
}

func newAttestationRig(t *testing.T) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
	r.repo.Identify(attestationRepositoryID)

	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	routes.HandleFunc("GET "+repository+"/contents/"+repositoryRolePath(claim.RolePlanner), func(w http.ResponseWriter, _ *http.Request) {
		app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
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
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: createsStaged})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client
}

func attestationPull(r *tasksRig, branch, head, base string) (*pgx.Conn, int) {
	t := r.t
	t.Helper()
	var pull struct {
		Number int    `json:"number"`
		ID     int64  `json:"id"`
		URL    string `json:"html_url"`
	}
	title := r.key + " joined inputs"
	r.hub("join", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"head": branch, "base": "main", "title": title}, http.StatusCreated, &pull)
	if pull.Number == 0 || pull.ID <= 0 || pull.URL == "" {
		t.Fatalf("the joined pull has no provider identity: %+v", pull)
	}
	db := attestationProvider(r)
	recordAttestationPull(r, db, pull.Number, pull.ID, title, branch, head, base)
	return db, pull.Number
}

// attestationProvider opens the scratch provider mirror. The scratch Dispatch has no installed GitHub
// delivery consumer, so tests record the fixture's provider observations there.
func attestationProvider(r *tasksRig) *pgx.Conn {
	t := r.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch provider mirror: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(testwait.Context(t)) })
	_, err = db.Exec(t.Context(), `insert into project_repository_ids (project, repo, repository_id)
		values ($1, $2, $3) on conflict (project, repo) do update set repository_id = excluded.repository_id`,
		r.cfg.Project, liveRepo, attestationRepositoryID)
	if err != nil {
		t.Fatalf("record the provider's repository identity: %v", err)
	}
	return db
}

func recordAttestationPull(r *tasksRig, db *pgx.Conn, number int, id int64, title, branch, head, base string) {
	t := r.t
	t.Helper()
	_, err := db.Exec(t.Context(), `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
		 attribution_source, attribution_complete, event_at, checked_at,
		 verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id)
		values ($1, $2, $3, $4, 'main', $5, 'open', $6, $7, $8, 'title_body', true, now(), now(), $1, $3, now(), $9, $10)`,
		liveRepo, number, head, branch, base, r.key, title, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number),
		attestationRepositoryID, id)
	if err != nil {
		t.Fatalf("record pull #%d's exact provider head %s: %v", number, head, err)
	}
}

func moveAttestationPull(r *tasksRig, db *pgx.Conn, number int, before, after string) {
	t := r.t
	t.Helper()
	_, err := db.Exec(t.Context(), `insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ($1, $2, $3, now())`, liveRepo, number, before)
	if err != nil {
		t.Fatalf("retain the provider's former joined head: %v", err)
	}
	tag, err := db.Exec(t.Context(), `update pull_request_heads
		set head_sha = $4, event_at = now(), checked_at = now(),
			verified_repository_head_sha = $4, verified_repository_event_at = now()
		where repo = $1 and number = $2 and issue_key = $3 and head_sha = $5`,
		liveRepo, number, r.key, after, before)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the provider's move of pull #%d from %s to %s: %d rows (%v)", number, before, after, tag.RowsAffected(), err)
	}
}

func recordAttestationCheck(r *tasksRig, head, verdict string) string {
	r.t.Helper()
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
		"check": attestationCheck, "verdict": verdict, "commit": head,
		"surface": "cli", "run": "check joined inputs", "observed": "The check reported " + verdict + " for the joined inputs.",
		"negative_control": "Replace input A with its broken implementation while keeping input B.",
	}, http.StatusCreated, &recorded)
	if recorded.Result.ID == "" {
		r.t.Fatalf("Dispatch named no result for the %s check at %s", verdict, head)
	}
	return recorded.Result.ID
}

func awaitAttestationCheck(r *tasksRig, client *dispatch.HTTPClient, head, state, reason string) dispatch.WorkflowCheckSet {
	r.t.Helper()
	var observed dispatch.WorkflowCheckSet
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("check %s at %s to report %s", attestationCheck, head, state), func() bool {
		view := readTypedPlan(r.t, client, r.key)
		for _, set := range view.Checks {
			if set.Repository != liveRepo || set.Head != head || !set.Current || set.Serial == 0 {
				continue
			}
			for _, check := range set.Checks {
				if check.ID == attestationCheck && check.State == state && (reason == "" || check.Reason == reason) && check.Cursor > 0 {
					observed = set
					return true
				}
			}
		}
		return false
	})
	return observed
}

func plantOldAttestationHead(r *tasksRig, db *pgx.Conn, a attestationTask, corrected, old string) {
	r.t.Helper()
	// Keep the live pull, inputs, worker and binding. Change only the tested
	// revision to one that already has a genuine passing check.
	tag, err := db.Exec(r.t.Context(), `update workflow_run_launches
		set placement = jsonb_set(placement, '{revision}', to_jsonb($6::text))
		where issue_key = $1 and run_id = $2::uuid and launch = $3 and binding_id = $4::uuid
			and placement->>'revision' = $5 and not retired`,
		r.key, a.start.Run, a.start.Launch, a.start.BindingID, corrected, old)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("plant the old tested head in the fresh tester's exact binding: %d rows (%v)", tag.RowsAffected(), err)
	}
}

func (r *tasksRig) restartAttestation() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		c.reconnect()
	}
}
