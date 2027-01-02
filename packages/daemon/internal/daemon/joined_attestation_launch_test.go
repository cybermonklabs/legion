package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
					inputs := map[string]string{
						"a": orderedAttempts[strings.IndexByte(order, 'a')],
						"b": orderedAttempts[strings.IndexByte(order, 'b')],
					}
					inputs[localB] = inputs["b"]
					if slices.Contains(tc.joinNeeds, "bridge") {
						inputs["bridge"] = "bridge-attempt"
						snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{
							ID: inputs["bridge"], Task: "bridge", Inputs: []dispatch.WorkflowInput{{Attempt: inputs["b"]}},
							Report: &report.Receipt{Facts: report.Facts{Commit: headOther}},
						})
					}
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
						var captured []dispatch.WorkflowInput
						for _, need := range definition.Needs {
							captured = append(captured, dispatch.WorkflowInput{Attempt: inputs[need]})
						}
						snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: id, Task: definition.ID,
							TaskKey: taskKey, Definition: definition, Inputs: captured, Report: &report.Receipt{
								Run: id, Facts: report.Facts{Commit: heads[key]},
							}})
					}
					got, err := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, tc.role)
					if got.Repository != repo || got.PullRequest != 0 || got.Revision != tc.want {
						t.Fatalf("binding = %s#%d at %q, want %s without a pull request at %q",
							got.Repository, got.PullRequest, got.Revision, repo, tc.want)
					}
					if (err != nil) != (tc.want == "") {
						t.Fatalf("hold = %v for expected revision %q", err, tc.want)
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
			{ID: "4", Task: "unrelated", Report: &report.Receipt{Facts: report.Facts{Commit: a}}},
		}}
	for _, tc := range []struct{ name, field, want string }{
		{name: "old Dispatch missing the cross-issue join"},
		{name: "resolved join from Dispatch", field: `,"joined_input_attempt":"2"`, want: joined},
		{name: "answer outside the inputs", field: `,"joined_input_attempt":"3"`},
		{name: "readable report outside the inputs", field: `,"joined_input_attempt":"4"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempt dispatch.WorkflowAttempt
			payload := `{"definition":{"role":"tester"},"inputs":[{"attempt":"1","attests":true},{"attempt":"2","attests":true}]` + tc.field + "}"
			if err := json.Unmarshal([]byte(payload), &attempt); err != nil {
				t.Fatal(err)
			}
			got, err := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester")
			if got.Repository != repo || got.Revision != tc.want {
				t.Fatalf("binding = %s at %q, want %s at %q", got.Repository, got.Revision, repo, tc.want)
			}
			if (err != nil) != (tc.want == "") {
				t.Fatalf("hold = %v for expected revision %q", err, tc.want)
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
			{ID: "3", Task: "j", Definition: j, Inputs: []dispatch.WorkflowInput{{Attempt: "2"}}, Report: &report.Receipt{Facts: report.Facts{Commit: joined}}},
		}}
	attempt := dispatch.WorkflowAttempt{Definition: check, Inputs: []dispatch.WorkflowInput{
		{Attempt: "1", Attests: true}, {Attempt: "2", Attests: true}, {Attempt: "3", Attests: true},
	}}
	if got, err := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester"); err != nil || got.Repository != repo || got.Revision != joined {
		t.Fatalf("binding = %s at %q (%v), want %s at the join %q", got.Repository, got.Revision, err, repo, joined)
	}
}

func TestAttestationLaunchCannotUseAnEditedPlanAsProofOfAJoin(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	join := dispatch.WorkflowTask{ID: "join", Role: "joiner", Needs: []string{"a"}}
	edited := join
	edited.Needs = []string{"a", "b"}
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEG-1", Repository: new(repo), Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{edited}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "first", Task: "a", Report: &report.Receipt{Facts: report.Facts{Commit: strings.Repeat("a", 40)}}},
			{ID: "second", Task: "b", Report: &report.Receipt{Facts: report.Facts{Commit: strings.Repeat("b", 40)}}},
			{ID: "third", Task: "join", Definition: join, Inputs: []dispatch.WorkflowInput{{Attempt: "first"}},
				Report: &report.Receipt{Facts: report.Facts{Commit: strings.Repeat("c", 40)}}},
		}}
	check := dispatch.WorkflowAttempt{Task: "check", Definition: dispatch.WorkflowTask{Role: "tester"},
		Inputs: []dispatch.WorkflowInput{{Attempt: "first", Attests: true}, {Attempt: "second", Attests: true}, {Attempt: "third"}}}
	if got, err := taskLaunchBinding(snapshot, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester"); err == nil || got.Revision != "" {
		t.Fatalf("binding = %+v (%v), want a hold because the join never consumed the second attempt", got, err)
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
		t.Helper()
		binding, err := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, saved, "tester")
		if err != nil || binding.Repository != repo || binding.PullRequest != 0 {
			t.Fatalf("replacement binding = %+v, %v, want %s without a pull", binding, err, repo)
		}
		return binding.Revision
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
	for _, task := range []struct {
		id, commit string
		role       claim.Role
	}{{"a", a, claim.RoleImplementer}, {"b", b, claim.RoleImplementer}, {"j", joined, "joiner"}} {
		taken := takeAttestationTask(r, client, task.id, task.role, base, 0)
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

func TestAnUnjoinedAttestationHoldsTheLaunchAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	check := dispatch.WorkflowTask{ID: "check", Role: "tester", Repository: pacedLaunchRepo, Attests: []string{"a", "b"}}
	p := newPacedLaunchRig(t, check, func(snapshot *dispatch.WorkflowSnapshot) {
		a := dispatch.WorkflowTask{ID: "a", Role: "implementer", Repository: pacedLaunchRepo}
		b := dispatch.WorkflowTask{ID: "b", Role: "implementer", Repository: pacedLaunchRepo}
		snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{a, b, check}}
		snapshot.Attempts[0].Inputs = []dispatch.WorkflowInput{{Attempt: "a", Attests: true}, {Attempt: "b", Attests: true}}
		snapshot.Attempts = append(snapshot.Attempts,
			dispatch.WorkflowAttempt{ID: "a", Task: "a", Definition: a, Report: &report.Receipt{Facts: report.Facts{Commit: pacedLaunchHead}}},
			dispatch.WorkflowAttempt{ID: "b", Task: "b", Definition: b, Report: &report.Receipt{Facts: report.Facts{Commit: pacedLaunchNextHead}}},
		)
	})
	const reason = "different revisions and none contains the others. Add a task that joins them"
	p.deliverSettled()
	p.waiting(1, reason)
	p.nextPacedRead(0)
	p.waiting(2, reason)
	if sent := p.dispatch.asked(); sent != 0 {
		t.Fatalf("a held launch sent %d confirmations", sent)
	}
	heard := noticesOfKind(t, p.st.Pool(), p.issue, "worker-died")
	if len(heard) != 1 || heard[0].Role != claim.RoleTester || heard[0].Failure == nil ||
		heard[0].Failure.Cause != string(supervise.CauseLaunchRefused) ||
		!strings.Contains(heard[0].Failure.Detail, `task "check" attests inputs a, b at `+reason) {
		t.Fatalf("architect notices = %+v, want one refusal naming check and its inputs a, b", heard)
	}
}

func TestSandboxWorktreeCheckCarriesConfirmedPlacement(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, false)
	const issue = "S1-2"
	f.builder.runtimeName = "kubernetes"
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		token, err := claim.NewToken("s1", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
			Definition: dispatch.WorkflowTask{Role: string(role)},
			Placement:  report.Placement{Workspace: "worktree", PlaceKey: "joined-check", Repository: f.working.Repo.String(), Revision: f.head},
			Snapshot:   dispatch.WorkflowSnapshot{Issue: issue},
		})
		spec, err := f.builder.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if spec.TaskWorktree == nil || spec.TaskWorktree.Name == "" || spec.TaskWorktree.Revision != f.head || spec.ReviewHead != f.head {
			t.Errorf("sandbox %s got worktree %+v and head %q, want a separate checkout of %s", role, spec.TaskWorktree, spec.ReviewHead, f.head)
		}
	}
}

func TestWorktreeSessionReuseRequiresTheRequestedRevision(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	const repo = "example-org/source"
	const head = "abcdef0123456789abcdef0123456789abcdef01"
	locator := runtime.Locator{Claim: "legion-legion-legion-72-implementer", Incarnation: "same-process"}
	worker := supervise.Claim{Issue: issue, Token: locator.Claim, Session: "same-session", Generation: 3, Locator: &locator}
	held := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: "build", Attempt: "old", Launch: 1},
		Claim: worker.Token, Session: worker.Session, TeamRun: "team", ProcessGeneration: worker.Generation, ProcessLocator: &locator}
	wanted := held
	wanted.Task, wanted.Attempt = "check", "new"
	if !taskSessionOwnsLaunch(worker, wanted, held.TeamRun) {
		t.Fatal("the revision control must keep the owner and process fixed")
	}
	target := report.Placement{Workspace: "worktree", PlaceKey: issue + "/build", Repository: repo, Revision: head}
	live := target
	check := dispatch.WorkflowAttempt{ID: wanted.Attempt, TaskKey: wanted.Task, Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &target}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{
		{ID: held.Attempt, TaskKey: held.Task, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: worker.Session, Placement: &live}}}, check,
	}}
	for _, revision := range []string{"", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", head} {
		live.Revision = revision
		if got := taskSessionPlacementMatches(snapshot, worker.Tree, worker, []store.SavedTaskLaunch{held}, wanted, check, repo, head); got != (revision == head) {
			t.Errorf("reuse at %q for %s = %t, want %t", revision, head, got, revision == head)
		}
	}
}

func TestTaskLaunchDeliversTheImmediatelyPrecedingReviewWithDefinedWork(t *testing.T) {
	t.Parallel()
	checkPrecedingReviewBrief(t, `"definition":{"id":"work","role":"implementer","repository":"acme/widgets"},`)
}
