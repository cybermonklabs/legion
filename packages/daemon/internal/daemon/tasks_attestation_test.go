package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	attestationCheck        = "joined-proof"
	attestationRepositoryID = 3570
)

func TestDaemonLaunchRechecksStandingPassAndTeamAuthority(t *testing.T) {
	t.Parallel()
	for _, lost := range []string{"standing-pass", "team-authority"} {
		t.Run(lost, func(t *testing.T) {
			t.Parallel()
			var armed atomic.Bool
			parked := make(chan string, 1)
			resume := make(chan struct{})
			answer := make(chan int, 1)
			r, client := newObservedAttestationRig(t, func(r *tasksRig) {
				issue := r.key
				target, err := url.Parse(r.dispatch.base)
				if err != nil {
					t.Fatal(err)
				}
				forward := httputil.NewSingleHostReverseProxy(target)
				paused := httputil.NewSingleHostReverseProxy(target)
				paused.ModifyResponse = func(response *http.Response) error {
					answer <- response.StatusCode
					return nil
				}
				proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					prefix := "/api/v2/issues/" + issue + "/runs/"
					runPath, matches := strings.CutPrefix(req.URL.Path, prefix)
					attempt, launch, confirmation := strings.Cut(runPath, "/launches/")
					if req.Method != http.MethodPut || !matches || !confirmation || attempt == "" ||
						launch == "" || strings.Contains(launch, "/") || !armed.CompareAndSwap(true, false) {
						forward.ServeHTTP(w, req)
						return
					}
					parked <- attempt
					select {
					case <-resume:
						paused.ServeHTTP(w, req)
					case <-req.Context().Done():
					case <-t.Context().Done():
					}
				}))
				t.Cleanup(proxy.Close)
				r.dispatch.acceptProofsAt(proxy.URL)
				r.cfg.DispatchURL = proxy.URL
			}, nil)
			takeRefusalPlanGrant(r, client)
			predecessor := "dispatch://" + r.key + "/artifact/plan-md#b-inspect"
			artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, fmt.Sprintf(`:::plan_task{#inspect role="reviewer" merges="false"}
Inspect the starting revision.
:::

:::plan_task{#follow role="tester" needs=%q merges="false"}
Run the dependent checks.
:::
`, predecessor))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("select the original plan: HTTP %d %s", status, body)
			}
			approveTypedPlan(r)
			head := r.repo.Head(t, "main")
			inspect := takeAttestationTask(r, client, "inspect", claim.RoleReviewer, "", 0)
			requireTaskNotStarted(r, readTypedPlan(t, client, r.key), "follow")
			armed.Store(true)
			pass := inspect.submit(t, client, report.Facts{Summary: "The prerequisite passes", Commit: head, Verdict: "pass", Body: `{}`})
			inspect.worker.endTurn()
			held := testwait.Receive(t, "the dependent's launch confirmation before it reaches Dispatch", parked)
			t.Log("parked the dependent's launch confirmation")
			before := readTypedPlan(t, client, r.key)
			follow := typedPlanSlot(t, before, "follow")
			original := attestationAttempt(t, before, held)
			if follow.Attempt != held || !follow.LaunchReady || len(original.Launches) != 0 ||
				!attestationAttempt(t, before, pass.Run).PassStands {
				t.Fatalf("the paused request did not name the eligible dependent: slot %+v, attempt %+v", follow, original)
			}
			requireAttestationInputs(t, before, held, []dispatch.WorkflowInput{{Attempt: pass.Run}})

			changePass := func(from, to string) {
				t.Helper()
				db := attestationProvider(r)
				result, err := db.Exec(t.Context(), `update workflow_run_reports set task_decision = $1
					where issue_key = $2 and run_id = $3 and id = $4 and task_decision = $5`, to, r.key, pass.Run, pass.ID, from)
				if err != nil || result.RowsAffected() != 1 {
					t.Fatalf("change the prerequisite's stored verdict from %s to %s: %v, %v", from, to, result, err)
				}
			}
			if lost == "standing-pass" {
				changePass("pass", "waiting")
			} else {
				owner := before.PlanTask
				if owner == nil || owner.Attempt == "" || owner.TeamRun != original.TeamRun || original.TeamIssue != r.key {
					t.Fatalf("the paused launch did not belong to the original plan grant: grant %+v, launch %+v", owner, original)
				}
				closed, err := client.CloseTaskRelease(t.Context(), r.key, owner.Key, dispatch.TaskReleaseClose{
					TeamRun: owner.TeamRun, Attempt: owner.Attempt,
				})
				if err != nil || closed.ClosedAt == nil {
					t.Fatalf("close the taking team's plan grant: %+v (%v)", closed, err)
				}
			}
			changed := readTypedPlan(t, client, r.key)
			current := attestationAttempt(t, changed, pass.Run)
			changedSlot := typedPlanSlot(t, changed, "follow")
			if !reflect.DeepEqual(before.Plan, changed.Plan) || changedSlot.Attempt != held ||
				changedSlot.ReadinessRevision != follow.ReadinessRevision ||
				current.Report == nil || current.Report.ID != pass.ID || current.PassStands != (lost == "team-authority") {
				t.Fatalf("changed more than %s before confirmation: plan %+v, dependent %+v, input %+v", lost, changed.Plan, changedSlot, current)
			}
			if lost == "standing-pass" && changedSlot.LaunchReady {
				t.Fatalf("the dependent still reads as launch-ready after its prerequisite stopped counting: %+v", changedSlot)
			}
			if lost == "team-authority" && (changed.PlanTask == nil || changed.PlanTask.ClosedAt == nil) {
				t.Fatalf("the taking team's plan grant is still open: %+v", changed.PlanTask)
			}
			close(resume)
			if got := testwait.Receive(t, "Dispatch's answer to the stale confirmation", answer); got != http.StatusConflict {
				t.Fatalf("Dispatch answered HTTP %d after losing %s, want 409", got, lost)
			}
			t.Logf("Dispatch refused the parked confirmation after losing %s", lost)
			testwait.Eventually(t, "the daemon to handle the refused confirmation for the exact attempt", func() bool {
				for line := range strings.Lines(r.logs.String()) {
					if strings.Contains(line, "Dispatch refused a task launch") && strings.Contains(line, held) {
						return true
					}
				}
				return false
			})
			r.d.stop()
			if launches := taskRoleRuntimeStarts(r, claim.RoleTester); launches != 0 {
				t.Fatalf("the runtime started %d dependent processes after losing %s", launches, lost)
			}
			if a := attestationAttempt(t, readTypedPlan(t, client, r.key), held); len(a.Launches) != 0 {
				t.Fatalf("Dispatch recorded a launch on refused attempt %s: %+v", held, a.Launches)
			}
			if lost == "standing-pass" {
				changePass("waiting", "pass")
				r.restartAttestation()
				worker := takeAttestationTask(r, client, "follow", claim.RoleTester, "", 0)
				restored := readTypedPlan(t, client, r.key)
				if worker.start.Run != held || !attestationAttempt(t, restored, pass.Run).PassStands ||
					len(attestationAttempt(t, restored, held).Launches) != 1 || taskRoleRuntimeStarts(r, claim.RoleTester) != 1 {
					t.Fatalf("the restored pass did not start the original dependent once: %+v", worker.saved)
				}
			}
		})
	}
}

func takeRefusalPlanGrant(r *tasksRig, client *dispatch.HTTPClient) {
	t := r.t
	t.Helper()
	view := readTypedPlan(t, client, r.key)
	if view.PlanTask == nil {
		t.Fatal("Dispatch did not return the issue's plan task")
	}
	if view.PlanTask.Attempt != "" {
		return
	}
	pending, err := r.st.ReserveTaskTake(t.Context(), r.key, view.PlanTask.Key, view.PlanTask.ReadinessRevision)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := client.TakeTask(t.Context(), r.key, view.PlanTask.Key, dispatch.TaskTake{
		TeamRun: pending.TeamRun, RequestID: pending.RequestID, ReadinessRevision: pending.ReadinessRevision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(t.Context(), pending, grant.Attempt); err != nil {
		t.Fatal(err)
	}
}

func refusalPlanWriter(r *tasksRig) func(string, string, any) (int, []byte) {
	t := r.t
	t.Helper()
	architect := r.worker(claim.RoleArchitect)
	testwait.Eventually(t, "Dispatch to recognize the current plan architect", func() bool {
		return slices.ContainsFunc(scratchRoleHolders(t, r.dispatch.base, r.dispatch.token, r.key), func(h dispatch.RoleHolder) bool {
			return h.Role == "architect" && h.Session == architect.session
		})
	})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(architect.session, r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return func(method, path string, body any) (int, []byte) {
		t.Helper()
		return dispatchAnswerWithClient(t, client, r.dispatch.base, method, path, body, func(req *http.Request) {
			req.Header.Set("Authorization", "DPoP "+token)
		})
	}
}

func publishRefusalPlan(r *tasksRig, write func(string, string, any) (int, []byte), artifact string, version int, markdown string) string {
	t := r.t
	t.Helper()
	body := map[string]any{"name": "plan.md", "content": markdown}
	if artifact != "" {
		body["precondition"] = map[string]string{"document": r.live(artifact).Token}
	}
	status, raw := write(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", body)
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(raw, &answer); status != http.StatusCreated || err != nil || answer.Artifact.ID == "" ||
		answer.Version.Number != version || artifact != "" && artifact != answer.Artifact.ID {
		t.Fatalf("publish plan version %d as the current architect: HTTP %d %s (%v)", version, status, raw, err)
	}
	return answer.Artifact.ID
}

func taskRoleRuntimeStarts(r *tasksRig, role claim.Role) int {
	return len(slices.DeleteFunc(r.rt.Calls(), func(call fake.Call) bool {
		return call.Spec.Issue != r.key || call.Spec.Role != role || (call.Method != "Spawn" && call.Method != "Resume")
	}))
}

// A check of a join starts at the joined input, not at the last input that Dispatch lists. Dispatch lists
// a check's inputs by attempt id, so each case fixes the ids of A, C and D and puts the joined input D
// before a part. The rule that took the last listed input starts such a check at a part's head.
func TestIndependentReviewsAndJoinedChecksAttestTheirNamedInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order []string
	}{
		{name: "joined input first", order: []string{"d", "a", "c"}},
		{name: "joined input between its parts", order: []string{"c", "d", "a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			joinedChecksAttestTheirNamedInputs(t, tc.order)
		})
	}
}

// joinedChecksAttestTheirNamedInputs runs the case. The attempts of the tasks in order get ascending ids.
func joinedChecksAttestTheirNamedInputs(t *testing.T, order []string) {
	r, client := newAttestationRig(t)
	orderAttemptIDs(r, order...)
	base := r.repo.Head(t, "main")
	headA := r.repo.Commit(t, "input-a", map[string]string{"shared.txt": "A\n"}, "Implement A")
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" run="check joined inputs" negative_control="One missing input fails the check."}
Both inputs work together in the joined tree.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

:::plan_task{#c role="implementer" needs=%[2]q merges="false" workspace="worktree"}
Build C from B's report.
:::

:::plan_task{#d role="joiner" needs=%[4]q merges="false" workspace="worktree"}
Join A and C and resolve the conflict.
:::

:::plan_task{#review-a role="reviewer" needs=%[1]q attests=%[1]q}
Review A.
:::

:::plan_task{#review-b role="reviewer" needs=%[2]q attests=%[2]q}
Review B.
:::

:::plan_task{#review-c role="reviewer" needs=%[3]q attests=%[3]q}
Review C.
:::

:::plan_task{#review-d role="reviewer" needs=%[5]q attests=%[5]q}
Review the joined A and C at D's head.
:::

:::plan_task{#test-d role="tester" needs=%[5]q attests=%[5]q}
Test the joined A and C at D's head.
:::
`, block+"a", block+"b", block+"c", block+"a "+block+"c", block+"a "+block+"c "+block+"d"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the parallel plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	if a.worker.token == b.worker.token || a.placement.Workspace != "worktree" ||
		b.placement.Workspace != "worktree" || a.placement.PlaceKey == b.placement.PlaceKey {
		t.Fatalf("A and B did not overlap in separate worktrees: A %+v, B %+v", a.placement, b.placement)
	}
	view := readTypedPlan(t, client, r.key)
	for _, held := range []string{"c", "d", "review-a", "review-b", "review-c", "review-d", "test-d"} {
		requireTaskNotStarted(r, view, held)
	}

	reviewInput := func(id string, input report.Receipt) {
		t.Helper()
		review := takeAttestationTask(r, client, id, claim.RoleReviewer, input.Commit, 0)
		inputs := []dispatch.WorkflowInput{{Attempt: input.Run, Attests: true}}
		requireAttestationInputs(t, readTypedPlan(t, client, r.key), review.start.Run, inputs)
		passed := review.submit(t, client, report.Facts{Summary: "The input passes review.", Commit: input.Commit, Verdict: "pass", Body: "{}"})
		review.worker.endTurn()
		settled := readTypedPlan(t, client, r.key)
		requireAttestationResult(t, settled, id, passed)
		requireAttestationInputs(t, settled, passed.Run, inputs)
		want := []string{attestationAttempt(t, settled, input.Run).TaskKey}
		if got := attestationAttempt(t, settled, passed.Run).Independent; !slices.Equal(got, want) {
			t.Fatalf("%s certifies %v, want %v", id, got, want)
		}
	}
	headB := r.repo.Commit(t, "input-b", map[string]string{"b.txt": "B\n"}, "Implement B")
	resultA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	reviewInput("review-a", resultA)
	view = readTypedPlan(t, client, r.key)
	requireTaskNotStarted(r, view, "c")
	requireTaskNotStarted(r, view, "d")

	resultB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	c := takeAttestationTask(r, client, "c", claim.RoleImplementer, base, 0)
	view = readTypedPlan(t, client, r.key)
	requireAttestationInputs(t, view, c.start.Run, []dispatch.WorkflowInput{{Attempt: resultB.Run}})
	requireTaskNotStarted(r, view, "d")
	reviewInput("review-b", resultB)

	headC := r.repo.Commit(t, "input-b", map[string]string{"shared.txt": "C\n"}, "Implement C from B")
	resultC := c.submit(t, client, report.Facts{Summary: "Implemented C from B.", Commit: headC, Body: "{}"})
	c.worker.endTurn()
	d := takeAttestationTask(r, client, "d", "joiner", base, 0)
	const joinedBranch = "joined-d"
	view = readTypedPlan(t, client, r.key)
	requireAttestationInputs(t, view, d.start.Run, []dispatch.WorkflowInput{{Attempt: resultA.Run}, {Attempt: resultC.Run}})
	if !strings.Contains(d.message, resultA.Commit) || !strings.Contains(d.message, resultC.Commit) {
		t.Fatalf("D's task prompt lacks the reported revisions of A and C: %q", d.message)
	}
	requireTaskNotStarted(r, view, "review-d")
	requireTaskNotStarted(r, view, "test-d")
	reviewInput("review-c", resultC)

	dir := t.TempDir()
	r.git.Run(dir, "git", "clone", "--quiet", r.repo.Dir(), ".")
	r.git.Run(dir, "git", "checkout", "--quiet", "--detach", headA)
	if out, err := r.git.Try(dir, "git", "merge", "--no-commit", headC); err == nil ||
		r.git.Run(dir, "git", "diff", "--name-only", "--diff-filter=U") != "shared.txt" {
		t.Fatalf("joining A and C did not conflict in shared.txt: %s (%v)", out, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("A and C\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git.Run(dir, "git", "add", "shared.txt")
	r.git.Run(dir, "git", "commit", "--quiet", "-m", "Resolve the joined inputs")
	r.git.Run(dir, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+joinedBranch)
	joined := r.repo.Head(t, joinedBranch)
	for _, input := range []string{headA, headB, headC} {
		if !r.ancestor(input, joined) {
			t.Fatalf("joined revision %s does not contain %s", joined, input)
		}
	}
	_, pull := attestationPull(r, joinedBranch, joined, base)
	recordAttestationCheck(r, joined, "pass")
	checkSet := awaitAttestationCheck(r, client, joined, "yes", "")
	resultD := d.submit(t, client, report.Facts{Summary: "Joined A and C.", Commit: joined, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	d.worker.endTurn()
	ids := map[string]string{"a": resultA.Run, "c": resultC.Run, "d": resultD.Run}
	for i := 1; i < len(order); i++ {
		if earlier, later := ids[order[i-1]], ids[order[i]]; earlier >= later {
			t.Fatalf("the attempt of %s is %s and the attempt of %s is %s, want them in the order %v", order[i-1], earlier, order[i], later, order)
		}
	}

	reviewD := takeAttestationTask(r, client, "review-d", claim.RoleReviewer, joined, pull)
	testD := takeAttestationTask(r, client, "test-d", claim.RoleTester, joined, 0)
	if inputs := attestationAttempt(t, readTypedPlan(t, client, r.key), testD.start.Run).Inputs; len(inputs) == 0 || inputs[len(inputs)-1].Attempt == resultD.Run {
		t.Fatalf("Dispatch lists the inputs of test-d as %+v, want the joined input %s before the last", inputs, resultD.Run)
	}
	want := []dispatch.WorkflowInput{{Attempt: resultA.Run, Attests: true}, {Attempt: resultC.Run, Attests: true}, {Attempt: resultD.Run, Attests: true}}
	wantIndependent := []string{
		attestationAttempt(t, view, resultA.Run).TaskKey,
		attestationAttempt(t, view, resultC.Run).TaskKey,
		attestationAttempt(t, view, resultD.Run).TaskKey,
	}
	review := reviewD.submit(t, client, report.Facts{Summary: "The join passes review.", Commit: joined, Verdict: "pass", Body: "{}"})
	reviewD.worker.endTurn()
	test := testD.submit(t, client, report.Facts{Summary: "Tested the join.", Commit: joined, Body: "{}"})
	testD.worker.endTurn()
	view = readTypedPlan(t, client, r.key)
	requireAttestationResult(t, view, "review-d", review)
	requireAttestationResult(t, view, "test-d", test)
	for _, id := range []string{review.Run, test.Run} {
		requireAttestationInputs(t, view, id, want)
		checked := attestationAttempt(t, view, id)
		if len(checked.Independent) != len(wantIndependent) ||
			slices.ContainsFunc(wantIndependent, func(key string) bool { return !slices.Contains(checked.Independent, key) }) {
			t.Fatalf("attempt %s independently attests %v, want %v", id, checked.Independent, wantIndependent)
		}
	}
	if tested := attestationAttempt(t, view, test.Run); tested.TestedCommit != joined || tested.CheckSerial != checkSet.Serial {
		t.Fatalf("the tester read %s at check serial %d, want %s at %d", tested.TestedCommit, tested.CheckSerial, joined, checkSet.Serial)
	}
	r.inOnePod()
}

func TestAnUnjoinedCheckStartsAfterItsPlanRepairsThePlacement(t *testing.T) {
	t.Parallel()
	for _, explicitPull := range []bool{true, false} {
		name := "attest the join"
		if explicitPull {
			name = "bind the pull after a daemon restart"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, client := newAttestationRig(t)
			base := r.repo.Head(t, "main")
			headA := r.repo.Commit(t, "input-a", map[string]string{"a.txt": "A\n"}, "Implement A")
			headB := r.repo.Commit(t, "input-b", map[string]string{"b.txt": "B\n"}, "Implement B")
			block := "dispatch://" + r.key + "/artifact/plan-md#b-"
			inputs := block + "a " + block + "b"
			producers := `:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

`
			review := func(targets, attributes string) string {
				return fmt.Sprintf(":::plan_task{#review role=\"reviewer\" attests=%q%s}\nReview the combined changes.\n:::\n", targets, attributes)
			}
			artifact := r.document("plan.md", producers+review(inputs, ""))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register the plan with unjoined inputs = %d %s, want 200", status, body)
			}
			approveTypedPlan(r)
			a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
			b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
			a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
			a.worker.endTurn()
			b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
			b.worker.endTurn()

			notices := func() int {
				count := 0
				topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
				for _, message := range r.notices.acceptedOn(topic) {
					if message.Message != "worker-died on "+r.key {
						continue
					}
					var notice record.Notice
					if err := json.Unmarshal([]byte(message.Payload), &notice); err != nil {
						t.Fatal(err)
					}
					if notice.Role == claim.RoleReviewer && notice.Failure != nil &&
						notice.Failure.Cause == string(supervise.CauseLaunchRefused) &&
						strings.Contains(notice.Failure.Detail, `task "review" attests inputs a, b`) {
						count++
					}
				}
				return count
			}
			testwait.Eventually(t, "the architect to receive the unjoined check refusal", func() bool { return notices() > 0 })
			before := readTypedPlan(t, client, r.key)
			held := typedPlanSlot(t, before, "review")
			if attempt := attestationAttempt(t, before, held.Attempt); len(attempt.Launches) != 0 {
				t.Fatalf("the refused review acquired a confirmed launch: %+v", attempt.Launches)
			}
			if explicitPull {
				r.restartAttestation()
				testwait.Eventually(t, "the restarted daemon to finish its first task pass", func() bool {
					var boots int
					if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events
						where source = 'daemon' and event_id like $1`, "boot-pass:"+r.cfg.Project+":%").Scan(&boots); err != nil {
						t.Fatal(err)
					}
					return boots == 2
				})
			}

			const branch = "joined"
			r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, headA)
			head := mergeAttestationInput(r, branch, "input-b")
			var plan string
			var pull int
			if explicitPull {
				_, pull = attestationPull(r, branch, head, base)
				plan = producers + review(inputs, fmt.Sprintf(" pull_request=%q", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull)))
			} else {
				plan = producers + fmt.Sprintf(":::plan_task{#joined role=\"joiner\" needs=%q merges=\"false\" workspace=\"worktree\"}\nJoin A and B.\n:::\n\n", inputs)
				plan += review(inputs+" "+block+"joined", "")
			}
			if edited := r.upload("plan.md", plan, r.live(artifact).Token).id; edited != artifact {
				t.Fatalf("plan edit wrote artifact %s, want %s", edited, artifact)
			}
			if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
				t.Fatalf("register the repaired plan = %d %s, want 200", status, body)
			}
			expectedInputs := []dispatch.WorkflowInput{{Attempt: a.start.Run, Attests: true}, {Attempt: b.start.Run, Attests: true}}
			if explicitPull {
				edited := readTypedPlan(t, client, r.key)
				slot := typedPlanSlot(t, edited, "review")
				if slot.Attempt != held.Attempt || slot.ReadinessRevision <= held.ReadinessRevision {
					t.Fatalf("the pull edit changed the attempt or failed to raise readiness: before %+v, after %+v", held, slot)
				}
				if got := attestationAttempt(t, edited, slot.Attempt).Definition.PullRequest; got != pull {
					t.Fatalf("the edited review attempt binds pull %d, want %d", got, pull)
				}
			} else {
				join := takeAttestationTask(r, client, "joined", "joiner", base, 0)
				join.submit(t, client, report.Facts{Summary: "Joined A and B.", Commit: head, Body: "{}"})
				join.worker.endTurn()
				expectedInputs = append(expectedInputs, dispatch.WorkflowInput{Attempt: join.start.Run, Attests: true})
			}

			testwait.WithinPolling(t, 12*time.Second, testwait.Poll, "the repaired review to be confirmed", func() bool {
				r.attach()
				view := readTypedPlan(t, client, r.key)
				slot := typedPlanSlot(t, view, "review")
				attempt, ok := taskAttemptOf(view, slot.Attempt)
				return ok && slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
					return launch.Session != "" && !launch.Retired
				})
			})
			check := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, pull)
			requireAttestationInputs(t, readTypedPlan(t, client, r.key), check.start.Run, expectedInputs)
			if explicitPull && (check.start.Run != held.Attempt || check.start.Launch != 1) {
				t.Fatalf("the edited pull started review %s/%d, want the refused attempt %s at launch 1",
					check.start.Run, check.start.Launch, held.Attempt)
			}
			c, found, err := r.st.ReadClaim(t.Context(), check.saved.Claim)
			if err != nil || !found || c.Budgets.LaunchFailures != 0 || notices() != 1 {
				t.Fatalf("the repaired review has %d launch failures, %d refusal notices, claim found %t (%v)",
					c.Budgets.LaunchFailures, notices(), found, err)
			}
		})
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

	r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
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
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read the recorded pull from GitHub", func() bool {
		var read bool
		if err := provider.QueryRow(t.Context(), `select facts_at is not null or verified_repository_event_at is distinct from event_at
			from pull_request_heads where repo = $1 and number = $2`, liveRepo, number).Scan(&read); err != nil {
			t.Fatalf("read the provider mirror after reconciliation: %v", err)
		}
		return read
	})
	if !slices.ContainsFunc(readTypedPlan(t, client, r.key).PullRequests, func(pull dispatch.WorkflowPull) bool {
		return pull.Repository == liveRepo && pull.Number == number && pull.Head == oldHead
	}) {
		t.Fatalf("Dispatch lost the unchanged joined head %s after reading pull #%d", oldHead, number)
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
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the failed check to settle and the daemon to return its input", func() bool {
		returned = readTypedPlan(t, client, r.key)
		return attestationAttempt(t, returned, tester.start.Run).Decision == "fail" &&
			(typedPlanSlot(t, returned, "a").Attempt != firstA.Run || typedPlanSlot(t, returned, "b").Attempt != firstB.Run)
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

func takeAttestationTask(r *tasksRig, client *dispatch.HTTPClient, id string, role claim.Role, head string, pulls ...int) attestationTask {
	t := r.t
	t.Helper()
	processRole := taskRuntimeRole(string(role))
	if role == "acceptance" {
		processRole = claim.RoleArchitect
	}
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the native "+id+" prompt", func() bool {
		r.attach(processRole)
		for _, c := range r.claims {
			if c.issue != r.key || c.role != processRole {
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
				body, _, _ = strings.Cut(body, "\n")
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
				if !attempt.Current || slot.Attempt != identity.Run || attempt.Definition.Role != string(role) {
					t.Fatalf("the %s prompt names a different selected attempt: %+v, slot %+v", id, attempt, slot)
				}
				for _, launch := range attempt.Launches {
					if launch.Number != identity.Launch {
						continue
					}
					if launch.Retired || launch.BindingID != "" || launch.Session != c.session ||
						launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil ||
						!strings.EqualFold(launch.Placement.Repository, liveRepo) ||
						head != "" && launch.Placement.Revision != head || !slices.Contains(pulls, launch.Placement.PullRequest) {
						t.Fatalf("the %s prompt lacks the exact durable binding for %s at %s, pulls %v: launch %+v, placement %+v", id, liveRepo, head, pulls, launch, launch.Placement)
					}
					task.placement = *launch.Placement
					requireAttestationDispatchBinding(r, identity, c.session)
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

func requireAttestationDispatchBinding(r *tasksRig, identity reportTaskIdentity, session string) {
	t := r.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("read the isolated Dispatch launch: %v", err)
	}
	defer db.Close(t.Context())
	var held string
	err = db.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
		where issue_key = $1 and run_id = $2::uuid and launch = $3 and session = $4
			and durable_reports and not retired`,
		r.key, identity.Run, identity.Launch, session).Scan(&held)
	if err != nil || held != identity.BindingID {
		t.Fatalf("Dispatch launch %s/%d for %s holds binding %s, want %s: %v",
			identity.Run, identity.Launch, session, held, identity.BindingID, err)
	}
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

func TestADependentImplementerReportsAfterItsProtectedInputBranchIsDeleted(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	base := r.repo.Head(t, "main")
	inputLink := "dispatch://" + r.key + "/artifact/plan-md#b-input"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#input role="implementer" merges="true" workspace="worktree"}
Implement the prerequisite.
:::

:::plan_task{#follow role="implementer" merges="true" workspace="worktree" needs=%q}
Implement the dependent change.
:::
`, inputLink))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	input := takeAttestationTask(r, client, "input", claim.RoleImplementer, base, 0)
	inputName := briefBranch.FindStringSubmatch(input.message)
	if len(inputName) != 2 {
		t.Fatalf("the input launch names no branch: %q", input.message)
	}
	inputBranch := inputName[1]
	inputHead := r.repo.Commit(t, inputBranch, map[string]string{"prerequisite.txt": "first\n"}, "Implement the prerequisite")
	provider, inputPull := attestationPull(r, inputBranch, inputHead, base)
	input.submit(t, client, report.Facts{Summary: "Implemented the prerequisite.", Commit: inputHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: inputPull}})
	before := typedPlanSlot(t, readTypedPlan(t, client, r.key), "follow")
	if before.Ready || before.LaunchReady || before.Attempt != "" {
		t.Fatalf("the dependent became ready before its input merged: %+v", before)
	}
	landed := mergeAttestationInput(r, "main", inputBranch)
	if landed == inputHead || landed == base || !r.ancestor(inputHead, landed) {
		t.Fatalf("main at %s does not have a distinct merge of %s over %s", landed, inputHead, base)
	}
	inputRef := "refs/heads/" + inputBranch
	r.git.Run(r.repo.Dir(), "git", "show-ref", "--verify", inputRef)
	r.git.Run(r.repo.Dir(), "git", "update-ref", "-d", inputRef, inputHead)
	r.hub("join", http.MethodGet, "/repos/"+liveRepo+"/git/ref/heads/"+inputBranch, nil, http.StatusNotFound, nil)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())
		on conflict (repo) do update set default_branch = excluded.default_branch, base_sha = excluded.base_sha, read_at = excluded.read_at`,
		liveRepo, landed); err != nil {
		t.Fatalf("record the provider's default branch and tip: %v", err)
	}
	var mergedAt time.Time
	if err := provider.QueryRow(t.Context(), `update pull_request_heads
		set state = 'merged', merge_commit_sha = $4, merged_at = now(), event_at = now(), checked_at = now(),
		    verified_repository_event_at = now()
		where repo = $1 and number = $2 and head_sha = $3 and base_ref = 'main'
		returning merged_at`, liveRepo, inputPull, inputHead, landed).Scan(&mergedAt); err != nil {
		t.Fatalf("record the provider's protected merge after the branch was deleted: %v", err)
	}
	view := readTypedPlan(t, client, r.key)
	if !attestationAttempt(t, view, input.start.Run).Delivered || !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Number == inputPull && p.Protected && p.Merge == landed && p.State == "merged"
	}) {
		t.Fatalf("Dispatch did not confirm the protected input %s#%d at %s: %+v", liveRepo, inputPull, landed, view.PullRequests)
	}

	follow := takeAttestationTask(r, client, "follow", claim.RoleImplementer, landed, 0)
	followName := briefBranch.FindStringSubmatch(follow.message)
	if len(followName) != 2 || followName[1] == inputBranch ||
		!strings.Contains(follow.message, "Use "+liveRepo+" at revision "+landed+".") {
		t.Fatalf("the dependent did not get its own branch at the protected revision %s: %q", landed, follow.message)
	}
	branch := followName[1]
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, follow.placement.Revision)
	if err := r.pod.runWorkingCopy(follow.worker.token, branch, false); err != nil {
		t.Fatal(err)
	}
	dir := r.taskDir(branch)
	if head := r.inPod(dir, "rev-parse", "HEAD"); head != landed {
		t.Fatalf("the dependent checked out %s, want protected revision %s", head, landed)
	}
	if err := os.WriteFile(filepath.Join(r.local(r.key, dir), "dependent.txt"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(dir, "add", "dependent.txt")
	r.inPod(dir, "commit", "--quiet", "-m", "Implement the dependent change")
	head := r.inPod(dir, "rev-parse", "HEAD")
	r.inPod(dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	_, pull := attestationPull(r, branch, head, landed)
	if pull == inputPull || !slices.ContainsFunc(r.repo.PullRequests(), func(p githubtest.PullRequest) bool {
		return p.Number == pull && p.Head == branch && p.Base == "main"
	}) {
		t.Fatalf("the dependent's pull #%d is not its own request against main", pull)
	}
	receipt := follow.submit(t, client, report.Facts{Summary: "Implemented the dependent change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	got := attestationAttempt(t, readTypedPlan(t, client, r.key), follow.start.Run)
	if got.Report == nil || got.Report.ID != receipt.ID || got.Report.PullRequest == nil || got.Report.PullRequest.Number != pull ||
		got.Report.Commit != head || len(got.Inputs) != 1 || got.Inputs[0].Attempt != input.start.Run {
		t.Fatalf("Dispatch did not keep the dependent's report for its own pull #%d at %s: %+v", pull, head, got)
	}
}

func TestImplementationDependencySwapKeepsIndependentAttestationTargets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, onA, onM string }{
		{name: "x needs the report", onA: "x", onM: "y"},
		{name: "y needs the report", onA: "y", onM: "x"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			diagAt := func(phase string) { t.Logf("DIAG %s %s", time.Now().UTC().Format("15:04:05.000"), phase) }
			diagAt("begin")
			r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
			diagAt("rig ready project " + r.cfg.Project)
			base := r.repo.Head(t, "main")
			link := "dispatch://" + r.key + "/artifact/plan-md#b-"
			needs := map[string]string{row.onA: "a", row.onM: "m"}
			var plan strings.Builder
			addWork := func(id, need string, merges bool) {
				t.Helper()
				dependency := ""
				if need != "" {
					dependency = fmt.Sprintf(" needs=%q", link+need)
				}
				fmt.Fprintf(&plan, ":::plan_task{#%s role=\"implementer\" workspace=\"worktree\" merges=\"%t\"%s}\nImplement the change.\n:::\n\n",
					id, merges, dependency)
				fmt.Fprintf(&plan, ":::plan_task{#review-%s role=\"reviewer\" attests=%q}\nCheck the change independently.\n:::\n\n", id, link+id)
			}
			addWork("a", "", false)
			addWork("m", "", true)
			addWork("x", needs["x"], false)
			addWork("y", needs["y"], false)
			artifact := r.document("plan.md", plan.String())
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("select the dependency plan = %d %s, want 200", status, body)
			}
			view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
			selected := view().Plan
			if selected == nil || selected.ArtifactID == nil || *selected.ArtifactID != artifact {
				t.Fatalf("the dependency plan did not take effect: %+v", selected)
			}
			for _, id := range []string{"a", "m", "x", "y"} {
				index := slices.IndexFunc(selected.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "review-"+id })
				if index < 0 || !slices.Equal(selected.Tasks[index].Attests, []string{id}) {
					t.Fatalf("review-%s does not attest %s in the selected plan: %+v", id, id, selected.Tasks)
				}
			}
			approveTypedPlan(r)
			diagAt("plan approved")
			a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
			m := takeAttestationTask(r, client, "m", claim.RoleImplementer, base, 0)
			for _, id := range []string{"x", "y", "review-a", "review-x", "review-y"} {
				requireTaskNotStarted(r, view(), id)
			}

			reportWork := func(work attestationTask, head string, pull int) report.Receipt {
				t.Helper()
				facts := report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}"}
				if pull != 0 {
					facts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: pull}
				}
				result := work.submit(t, client, facts)
				work.worker.endTurn()
				return result
			}
			review := func(id string, result report.Receipt, pull int) {
				t.Helper()
				check := takeAttestationTask(r, client, "review-"+id, claim.RoleReviewer, result.Commit, pull)
				passed := check.submit(t, client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: result.Commit, Body: "{}"})
				check.worker.endTurn()
				checked := view()
				requireAttestationResult(t, checked, "review-"+id, passed)
				requireAttestationInputs(t, checked, passed.Run, []dispatch.WorkflowInput{{Attempt: result.Run, Attests: true}})
				want := []string{attestationAttempt(t, checked, result.Run).TaskKey}
				if got := attestationAttempt(t, checked, passed.Run).Independent; !slices.Equal(got, want) {
					t.Fatalf("review-%s independently passed %v, want %v", id, got, want)
				}
			}
			firstAssignment := func(id, revision string, input report.Receipt) attestationTask {
				t.Helper()
				task := takeAttestationTask(r, client, id, claim.RoleImplementer, revision, 0)
				requireAttestationInputs(t, view(), task.start.Run, []dispatch.WorkflowInput{{Attempt: input.Run}})
				if task.start.Launch != 1 || !strings.Contains(task.message, input.Commit) {
					t.Fatalf("%s did not get a first assignment with the report at %s: %q", id, input.Commit, task.message)
				}
				t.Logf("%s first assignment %s at %s used report %s at %s", id, task.start.Run, task.placement.Revision, input.ID, input.Commit)
				return task
			}
			finishTwin := func(id, parent string, work attestationTask) {
				t.Helper()
				branch := "work-" + id
				r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, parent)
				head := r.repo.Commit(t, branch, map[string]string{id + ".txt": "dependent change\n"}, "Implement the dependent change")
				review(id, reportWork(work, head, 0), 0)
			}

			aHead := r.repo.Commit(t, "work-a", map[string]string{"a.txt": "reported change\n"}, "Implement A")
			reported := reportWork(a, aHead, 0)
			review("a", reported, 0)
			mHead := r.repo.Commit(t, "work-m", map[string]string{"m.txt": "change to deliver\n"}, "Implement M")
			provider, pull := attestationPull(r, "work-m", mHead, base)
			merging := reportWork(m, mHead, pull)
			review("m", merging, pull)
			diagAt("m reviewed")
			finishTwin(row.onA, aHead, firstAssignment(row.onA, "", reported))
			diagAt("onA finished")
			requireTaskNotStarted(r, view(), row.onM)

			r.repo.Commit(t, "intermediate", map[string]string{"intermediate.txt": "unprotected branch\n"}, "Advance the intermediate branch")
			intermediate := mergeAttestationInput(r, "intermediate", "work-m")
			recordMerge := func(branch, revision string) {
				t.Helper()
				if _, err := provider.Exec(t.Context(), `update pull_request_heads
					set state = 'merged', base_ref = $4, merge_commit_sha = $5,
					    merged_at = now(), event_at = now(), checked_at = now(), verified_repository_event_at = now()
					where repo = $1 and number = $2 and head_sha = $3`, liveRepo, pull, mHead, branch, revision); err != nil {
					t.Fatalf("record the merge into %s: %v", branch, err)
				}
			}
			recordMerge("intermediate", intermediate)
			requireTaskNotStarted(r, view(), row.onM)
			stale := typedPlanSlot(t, view(), row.onM).ReadinessRevision
			protected := mergeAttestationInput(r, "main", "work-m")
			if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now()) on conflict (repo) do update set base_sha = excluded.base_sha`, liveRepo, protected); err != nil {
				t.Fatalf("record the protected tip: %v", err)
			}
			recordMerge("main", protected)
			diagAt("protected merge recorded")
			// The fixture writes GitHub observations directly, so it supplies the matching Dispatch event.
			var eventID int64
			const finalized = "pull_request.finalized"
			if err := provider.QueryRow(t.Context(), `with next as (
					update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
				)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select $1, last_seq, $2, '{"kind":"system","id":"pull-request-finalized"}',
					jsonb_build_object('repository', $3::text, 'number', $4::int, 'head', $5::text, 'merge', $6::text,
						'base', 'main', 'state', 'merged', 'protected', true), false from next
				returning id`, r.key, finalized, liveRepo, pull, mHead, protected).Scan(&eventID); err != nil {
				t.Fatalf("record protected delivery: %v", err)
			}
			raw, found, err := client.IssueEvent(t.Context(), r.key, eventID)
			if err != nil || !found {
				t.Fatalf("read the protected finalization %d: found %t, error %v", eventID, found, err)
			}
			subject := "notifications.dispatch.issue." + r.cfg.Project + "." + r.key + "." + finalized
			event, err := json.Marshal(dispatchEnvelope(subject, eventID, raw))
			if err != nil {
				t.Fatal(err)
			}
			deliver := func() uint64 {
				t.Helper()
				published, err := r.js.Publish(t.Context(), subject, event)
				if err != nil {
					t.Fatal(err)
				}
				return published.Sequence
			}
			watchFloor := func() func() {
				ctx, cancel := context.WithCancel(context.Background())
				result := make(chan []string, 1)
				go func() {
					var lines []string
					defer func() { result <- lines }()
					stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
					if err != nil {
						lines = append(lines, "open stream: "+err.Error())
						return
					}
					name := "legion-go-" + r.cfg.Project + "-dispatch"
					var shown uint64
					for {
						if consumer, err := stream.Consumer(ctx, name); err == nil {
							info := consumer.CachedInfo()
							line := fmt.Sprintf("%s floor %d delivered %d ackPending %d redelivered %d pending %d",
								time.Now().UTC().Format("15:04:05.000"), info.AckFloor.Stream, info.Delivered.Stream,
								info.NumAckPending, info.NumRedelivered, info.NumPending)
							if info.AckFloor.Stream != shown {
								shown = info.AckFloor.Stream
								for seq := shown + 1; seq <= info.Delivered.Stream; seq++ {
									if msg, err := stream.GetMsg(ctx, seq); err == nil {
										line += fmt.Sprintf("\n    seq %d %s at %s", seq, msg.Subject, msg.Time.UTC().Format("15:04:05.000"))
									}
								}
							}
							lines = append(lines, line)
						}
						select {
						case <-ctx.Done():
							return
						case <-time.After(500 * time.Millisecond):
						}
					}
				}()
				stopped := false
				return func() {
					if stopped {
						return
					}
					stopped = true
					cancel()
					for _, line := range <-result {
						t.Logf("DIAG floor %s", line)
					}
				}
			}
			stopFloor := watchFloor()
			defer stopFloor()
			// A busy issue returns the event to the stream with a growing delay, so only the replay waits for both.
			diagAt(fmt.Sprintf("first delivery at stream message %d", deliver()))
			late := firstAssignment(row.onM, protected, merging)
			diagAt("late assignment taken")
			if !attestationAttempt(t, view(), merging.Run).Delivered {
				t.Fatal("the dependent started before Dispatch confirmed protected delivery")
			}
			current := typedPlanSlot(t, view(), row.onM).ReadinessRevision
			if stale <= 0 || stale == current {
				t.Fatalf("the protected merge must change readiness for %s: before %d, after %d", row.onM, stale, current)
			}
			lateAttempt := attestationAttempt(t, view(), late.start.Run)
			binding := report.Binding{
				TeamRun: late.saved.TeamRun, BindingID: late.start.BindingID, Session: late.saved.Session,
				AgentKey: lateAttempt.Launches[0].Agent, RoleType: lateAttempt.Launches[0].RoleType,
				Repository: liveRepo, Revision: protected, ReadinessRevision: stale,
			}
			_, err = client.ConfirmTaskLaunch(t.Context(), r.key, late.start.Run, 1, binding)
			var refused *dispatch.Error
			if !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Code != "RUN_REPORT_CONFLICT" {
				t.Fatalf("confirm %s using readiness before protected delivery = %v, want stale confirmation refused", row.onM, err)
			}
			binding.ReadinessRevision = current
			if confirmed, err := client.ConfirmTaskLaunch(t.Context(), r.key, late.start.Run, 1, binding); err != nil ||
				confirmed.Placement == nil || confirmed.Placement.Revision != protected {
				t.Fatalf("confirm %s with current readiness: %+v, %v", row.onM, confirmed, err)
			}
			replay := deliver()
			diagAt(fmt.Sprintf("confirmed; replay at stream message %d", replay))
			dispatchHandled(t, r.js, r.cfg.Project, replay)
			diagAt("replay handled")
			stopFloor()
			finishTwin(row.onM, protected, late)
			diagAt("onM finished")
			attempts := taskAttempts(view(), row.onM)
			if len(attempts) != 1 || attempts[0].ID != late.start.Run || len(attempts[0].Launches) != 1 {
				t.Fatalf("replayed delivery replaced or relaunched %s: %+v", row.onM, attempts)
			}
			var starts int
			for _, call := range r.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == late.worker.token {
					starts++
				}
			}
			if starts != 1 {
				t.Fatalf("the replay left %d process starts for %s, want one", starts, row.onM)
			}
			t.Error("DIAG: a diagnostic run fails on purpose so the daemon's log prints")
		})
	}
}

func TestUnplannedIssueRunsTheDefaultTasksInOrder(t *testing.T) {
	t.Parallel()
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		if view := readTypedPlan(t, typedPlanDispatchClient(t, r.cfg), r.key); view.Plan != nil {
			t.Fatalf("the issue already has a selected plan: %+v", view.Plan)
		}
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
	})
	base := r.repo.Head(t, "main")
	approveTypedPlan(r)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	requireHeld := func(snapshot dispatch.WorkflowSnapshot, roles ...claim.Role) {
		t.Helper()
		for _, slot := range snapshot.Tasks {
			if slices.Contains(roles, claim.Role(slot.Role)) && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
				t.Fatalf("%s started before its prerequisite passed: %+v", slot.Role, slot)
			}
		}
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && slices.Contains(roles, call.Spec.Role) {
				t.Fatalf("%s started its process before its prerequisite passed: %+v", call.Spec.Role, call.Spec)
			}
		}
	}
	planned := takeAttestationTask(r, client, "planner", claim.RolePlanner, "", 0)
	selected := view()
	if selected.Plan == nil || selected.Plan.Source != "default" {
		t.Fatalf("the planner did not start on the default plan: %+v", selected.Plan)
	}
	for _, role := range []string{"planner", "implementer", "tester", "reviewer", "acceptance"} {
		var ids []string
		for _, task := range selected.Plan.Tasks {
			if task.Role == role {
				ids = append(ids, task.ID)
			}
		}
		if !slices.Equal(ids, []string{role}) {
			t.Fatalf("the selected default gives %s tasks %v, want one task with ID %s", role, ids, role)
		}
	}
	requireHeld(selected, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, "acceptance", claim.RoleMerger, claim.RoleRetro)
	planned.submit(t, client, report.Facts{Summary: "Planned the change.", Body: "{}"})
	planned.worker.endTurn()

	work := takeAttestationTask(r, client, "implementer", claim.RoleImplementer, "", 0)
	requireHeld(view(), claim.RoleTester, claim.RoleReviewer, "acceptance", claim.RoleMerger, claim.RoleRetro)
	head := r.repo.Commit(t, "default-work", map[string]string{"work.txt": "change for acceptance\n"}, "Implement the change")
	_, pull := attestationPull(r, "default-work", head, base)
	approveAttestationCheck(r)
	recordAttestationCheck(r, head, "pass")
	awaitAttestationCheck(r, client, head, "yes", "")
	implemented := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()

	tested := takeAttestationTask(r, client, "tester", claim.RoleTester, head, 0)
	reviewed := takeAttestationTask(r, client, "reviewer", claim.RoleReviewer, head, pull)
	together := view()
	for _, run := range []string{tested.start.Run, reviewed.start.Run} {
		requireAttestationInputs(t, together, run, []dispatch.WorkflowInput{{Attempt: implemented.Run, Attests: true}})
		if attempt := attestationAttempt(t, together, run); attempt.Report != nil {
			t.Fatalf("checking tasks must both get their assignments before either reports: %+v", attempt)
		}
	}
	requireHeld(together, "acceptance", claim.RoleMerger, claim.RoleRetro)
	pass := func(task attestationTask, summary, body string) report.Receipt {
		t.Helper()
		passed := task.submit(t, client, report.Facts{Summary: summary, Commit: head, Verdict: "pass", Body: body})
		task.worker.endTurn()
		return passed
	}
	testPass := pass(tested, "The change passed testing.", "{}")
	requireAttestationResult(t, view(), "tester", testPass)
	requireHeld(view(), "acceptance", claim.RoleMerger, claim.RoleRetro)
	reviewPass := pass(reviewed, "The change passed review.", "{}")
	requireAttestationResult(t, view(), "reviewer", reviewPass)

	accept := takeAttestationTask(r, client, "acceptance", "acceptance", "", 0)
	if accept.worker.token != r.token(claim.RoleArchitect) {
		t.Fatalf("acceptance went to %s, want the architect", accept.worker.token)
	}
	for _, prerequisite := range []report.Receipt{testPass, reviewPass} {
		if !strings.Contains(accept.message, prerequisite.Facts.Summary) {
			t.Fatalf("the architect's assignment omits input %s: %q", prerequisite.Run, accept.message)
		}
	}
	requireAttestationInputs(t, view(), accept.start.Run, []dispatch.WorkflowInput{{Attempt: testPass.Run}, {Attempt: reviewPass.Run}})
	requireHeld(view(), claim.RoleMerger, claim.RoleRetro)
	receipt := pass(accept, "The architect accepted the change.", "")
	requireAttestationResult(t, view(), "acceptance", receipt)

	for _, role := range []claim.Role{claim.RoleMerger, claim.RoleRetro} {
		var ids []string
		for _, slot := range view().Tasks {
			if slot.Role == string(role) && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
				ids = append(ids, slot.ID)
			}
		}
		if len(ids) != 1 {
			t.Fatalf("acceptance released %d %s tasks, want one: %v", len(ids), role, ids)
		}
		duty := takeAttestationTask(r, client, ids[0], role, head, pull)
		after := view()
		started := taskAttempts(after, ids[0])
		accepted := attestationAttempt(t, after, receipt.Run).Report
		if len(started) != 1 || len(started[0].Launches) != 1 || duty.start.Launch != 1 ||
			accepted == nil || accepted.ReceivedAt == nil || started[0].StartedAt == nil || started[0].StartedAt.Before(*accepted.ReceivedAt) {
			t.Fatalf("%s must start once after acceptance: attempts %+v, acceptance %+v", role, started, accepted)
		}
	}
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

func newAttestationRig(t *testing.T, dispatchEnv ...string) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	return newConfiguredAttestationRig(t, nil, dispatchEnv...)
}

func newConfiguredAttestationRig(t *testing.T, configure func(*tasksRig), dispatchEnv ...string) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	return newAttestationRigOn(t, workflowNATS(t), configure, nil, dispatchEnv...)
}

func newObservedAttestationRig(t *testing.T, configure func(*tasksRig), observe func(*http.Request), dispatchEnv ...string) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	nats := testnats.InProcessURL(t)
	testnats.CreateStream(t, workflowJetStream(t, nats), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return newAttestationRigOn(t, nats, configure, observe, dispatchEnv...)
}

func newAttestationRigOn(t *testing.T, nats string, configure func(*tasksRig), observe func(*http.Request), dispatchEnv ...string) (*tasksRig, *dispatch.HTTPClient) {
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
		ref := req.URL.Query().Get("ref")
		out, err := r.git.Try(r.repo.Dir(), "git", "ls-tree", "--name-only", ref+":"+repositoryRolesDir)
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
		ref := req.URL.Query().Get("ref")
		out, err := r.git.Try(r.repo.Dir(), "git", "show", "--no-ext-diff", ref+":"+repositoryRolesDir+"/"+req.PathValue("name"))
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		_, _ = fmt.Fprint(w, out)
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if observe != nil {
			observe(req)
		}
		if req.Method == http.MethodGet {
			if suffix, found := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); found && !strings.Contains(suffix, "/") {
				r.pullAnswers(w, req)
				return
			}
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
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: append(slices.Clone(createsStaged), dispatchEnv...)})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	if configure != nil {
		configure(r)
	}
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	if r.holdArchitectPrompt != nil {
		r.awaitLaunch(r.token(claim.RoleArchitect))
		r.attach()
	} else {
		r.registerArchitects()
	}
	return r, client
}

type attestationPullObservation struct {
	Number    int       `json:"number"`
	ID        int64     `json:"id"`
	URL       string    `json:"html_url"`
	UpdatedAt time.Time `json:"updated_at"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func attestationPull(r *tasksRig, branch, head, base string) (*pgx.Conn, int) {
	t := r.t
	t.Helper()
	var pull attestationPullObservation
	title := r.key + " joined inputs"
	r.hub("join", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"head": branch, "base": "main", "title": title}, http.StatusCreated, &pull)
	if pull.Number == 0 || pull.ID <= 0 || pull.URL == "" || pull.UpdatedAt.IsZero() || pull.Head.SHA != head {
		t.Fatalf("the joined pull does not identify its provider head %s: %+v", head, pull)
	}
	db := attestationProvider(r)
	recordAttestationPull(r, db, pull.Number, pull.ID, title, branch, head, base, pull.UpdatedAt)
	return db, pull.Number
}

// orderAttemptIDs makes the scratch Dispatch give the attempts of the named tasks ids that ascend in
// the given order. Dispatch lists a check's inputs by attempt id, so their order is then fixed. The
// attempts of other tasks keep random ids.
func orderAttemptIDs(r *tasksRig, order ...string) {
	t := r.t
	t.Helper()
	args := make([]string, len(order))
	for i, task := range order {
		if i >= 15 || task == "" || strings.Trim(task, "abcdefghijklmnopqrstuvwxyz-") != "" {
			t.Fatalf("cannot order the attempts of task %q", task)
		}
		args[i] = "'" + task + "'"
	}
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	if _, err := db.Exec(t.Context(), `create function ordered_attempt_id() returns trigger language plpgsql as $$
		begin
			for i in 0 .. tg_nargs - 1 loop
				if tg_argv[i] = new.task_id then
					new.id := overlay(gen_random_uuid()::text placing to_hex(i + 1) || '0000000' from 1 for 8)::uuid;
				end if;
			end loop;
			return new;
		end $$`); err != nil {
		t.Fatalf("define the ordered attempt ids: %v", err)
	}
	if _, err := db.Exec(t.Context(), `create trigger ordered_attempt_ids before insert on workflow_task_attempts
		for each row execute function ordered_attempt_id(`+strings.Join(args, ", ")+`)`); err != nil {
		t.Fatalf("order the attempt ids of %v: %v", order, err)
	}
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

func recordAttestationPull(r *tasksRig, db *pgx.Conn, number int, id int64, title, branch, head, base string, updatedAt time.Time) {
	t := r.t
	t.Helper()
	_, err := db.Exec(t.Context(), `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
		 attribution_source, attribution_complete, event_at, checked_at,
		 verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id,
		 verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ($1, $2, $3, $4, 'main', $5, 'open', $6, $7, $8, 'title_body', true, $11, now(), $1, $3, $11, $9, $10, $9, $10)`,
		liveRepo, number, head, branch, base, r.key, title, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number),
		attestationRepositoryID, id, updatedAt)
	if err != nil {
		t.Fatalf("record pull #%d's exact provider head %s: %v", number, head, err)
	}
}

func moveAttestationPull(r *tasksRig, db *pgx.Conn, number int, before, after string) {
	t := r.t
	t.Helper()
	var pull attestationPullObservation
	r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &pull)
	if pull.Head.SHA != after || pull.UpdatedAt.IsZero() {
		t.Fatalf("the moved pull does not identify its provider head %s: %+v", after, pull)
	}
	_, err := db.Exec(t.Context(), `insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ($1, $2, $3, $4) on conflict (repo, number, head_sha) do nothing`, liveRepo, number, before, pull.UpdatedAt)
	if err != nil {
		t.Fatalf("retain the provider's former joined head: %v", err)
	}
	tag, err := db.Exec(t.Context(), `update pull_request_heads
		set head_sha = $4, event_at = $6, checked_at = now(),
			verified_repository_head_sha = $4, verified_repository_event_at = $6
		where repo = $1 and number = $2 and issue_key = $3 and head_sha = $5`,
		liveRepo, number, r.key, after, before, pull.UpdatedAt)
	if err != nil {
		t.Fatalf("record the provider's move of pull #%d from %s to %s: %v", number, before, after, err)
	}
	if tag.RowsAffected() == 1 {
		return
	}
	var current bool
	err = db.QueryRow(t.Context(), `select exists (select from pull_request_heads
		where repo = $1 and number = $2 and issue_key = $3 and head_sha = $4 and event_at = $5
		and verified_head_repository = repo and verified_repository_head_sha = head_sha and verified_repository_event_at = event_at)`,
		liveRepo, number, r.key, after, pull.UpdatedAt).Scan(&current)
	if err != nil || !current {
		t.Fatalf("Dispatch did not record the provider's move of pull #%d from %s to %s: %v", number, before, after, err)
	}
}

func approveAttestationCheck(r *tasksRig) {
	r.t.Helper()
	id := r.document("verification.md", fmt.Sprintf(`:::check{#%s when="before_merge" surface="cli" run="check the implementation" negative_control="Break the implementation and require a failure."}
The implementation passes on its reported revision.
:::
`, attestationCheck))
	r.person(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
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

func TestUncheckedDefaultUpgradeKeepsRunningWorkAndRecoversAfterConfigChange(t *testing.T) {
	t.Parallel()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: createsStaged})
	dispatchDB, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dispatchDB.Close(context.Background()) })
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 2, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	client := typedPlanDispatchClient(t, r.cfg)
	pool := r.st.Pool()
	recordOutboxWrites(t, pool)

	implementer := dispatch.WorkflowTask{ID: "implementer", Role: "implementer", Type: "implementation", Needs: []string{}}
	reviewer := dispatch.WorkflowTask{ID: "reviewer", Role: "reviewer", Type: "review",
		Needs: []string{"implementer"}, Attests: []string{"implementer"}}
	acceptance := dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Type: "review", Agent: "owner",
		Needs: []string{"implementer"}}
	checkedAcceptance := acceptance
	checkedAcceptance.Needs = []string{"reviewer"}
	legacy, unrelated := r.issues[0].key, r.issues[1].key
	for _, seed := range []struct {
		issue string
		tasks []dispatch.WorkflowTask
	}{
		{legacy, []dispatch.WorkflowTask{implementer, acceptance}},
		{unrelated, []dispatch.WorkflowTask{implementer, reviewer, checkedAcceptance}},
	} {
		plan, err := client.PutTaskPlan(t.Context(), seed.issue, workflow.PlanID(seed.issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: seed.tasks,
		})
		if err != nil || plan.Source != "default" || len(plan.Tasks) != len(seed.tasks) {
			t.Fatalf("seed the selected default of %s: %+v, %v", seed.issue, plan, err)
		}
	}

	startsOf := func(issue string) int {
		var starts int
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer {
				starts++
			}
		}
		return starts
	}
	type runningWork struct {
		agent   *stepClaimant
		start   reportTaskIdentity
		launch  savedTaskLaunch
		plan    *dispatch.WorkflowPlan
		process api.OperatorClaim
		stops   int
	}
	requireBinding := func(agent *stepClaimant, start reportTaskIdentity) dispatch.WorkflowSnapshot {
		t.Helper()
		view := readTypedPlan(t, client, agent.issue)
		slot := typedPlanSlot(t, view, "implementer")
		attempts := slices.DeleteFunc(view.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.TaskKey != slot.Key })
		if slot.Attempt != start.Run || len(attempts) != 1 || attempts[0].ID != start.Run || !attempts[0].Current ||
			len(attempts[0].Launches) != 1 {
			t.Fatalf("Dispatch holds %+v for %s, want one current attempt %s with one launch", attempts, agent.issue, start.Run)
		}
		binding := attempts[0].Launches[0]
		if binding.Number != start.Launch || binding.Session != agent.session || binding.Retired ||
			binding.EndedAt != nil || binding.ScopeEndedAt != nil {
			t.Fatalf("Dispatch holds %+v for %s, want the live launch %d to session %s", binding, agent.issue, start.Launch, agent.session)
		}
		var id string
		err := dispatchDB.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
			where issue_key = $1 and run_id = $2 and launch = $3`, agent.issue, start.Run, start.Launch).Scan(&id)
		if err != nil || id != start.BindingID {
			t.Fatalf("Dispatch's binding ID for %s is %q, %v, want %q", agent.issue, id, err, start.BindingID)
		}
		return view
	}
	r.boot()
	r.registerArchitects()
	var running []runningWork
	for _, issue := range []string{legacy, unrelated} {
		r.on(issue)
		approveTypedPlan(r)
		agent, start := takeTypedPlanTask(r, "implementer")
		view := requireBinding(agent, start)
		if view.Plan == nil || view.Plan.Source != "default" {
			t.Fatalf("setup of %s selected %+v, want the seeded default plan", issue, view.Plan)
		}
		process := r.d.claim(agent.token)
		launch := launchOfAttempt(t, pool, issue, start.Run)
		if process.Locator == nil || process.Session != agent.session || process.Generation != launch.generation ||
			launch.ended || launch.binding != start.BindingID || startsOf(issue) != 1 {
			t.Fatalf("setup of %s did not leave one live bound implementer: process %+v, launch %+v", issue, process, launch)
		}
		running = append(running, runningWork{agent, start, launch, view.Plan, process, processEndsOf(r.rt, agent.token)})
	}
	requireRetained := func() {
		t.Helper()
		for _, old := range running {
			agent := old.agent
			view := requireBinding(agent, old.start)
			if view.Plan == nil || view.Plan.ID != old.plan.ID || view.Plan.Source != old.plan.Source ||
				!slices.EqualFunc(view.Plan.Tasks, old.plan.Tasks, func(a, b dispatch.WorkflowTask) bool {
					return a.ID == b.ID && a.Role == b.Role && a.Agent == b.Agent && slices.Equal(a.Needs, b.Needs) && slices.Equal(a.Attests, b.Attests)
				}) {
				t.Fatalf("%s's selected plan changed across restart from %+v to %+v", agent.issue, old.plan, view.Plan)
			}
			if launch := launchOfAttempt(t, pool, agent.issue, old.start.Run); launch != old.launch {
				t.Fatalf("%s's stored launch changed across restart from %+v to %+v", agent.issue, old.launch, launch)
			}
			process := r.d.claim(agent.token)
			if process.ProcessGone || process.Session != old.process.Session || process.Generation != old.process.Generation ||
				process.Locator == nil || process.Locator.Incarnation != old.process.Locator.Incarnation ||
				startsOf(agent.issue) != 1 || processEndsOf(r.rt, agent.token) != old.stops {
				t.Fatalf("%s's original process did not survive: before %+v, after %+v, %d starts and %d stops",
					agent.issue, old.process, process, startsOf(agent.issue), processEndsOf(r.rt, agent.token))
			}
		}
	}

	path := filepath.Join(t.TempDir(), "legion.yaml")
	restartWithDefaults := func(steps string) {
		t.Helper()
		template := strings.ReplaceAll(stateGoldenSettingsFile, "LEGION", r.cfg.Project)
		body := strings.Replace(template, "  "+r.cfg.Project+": {}", "  "+r.cfg.Project+": {default_steps: "+steps+"}", 1)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		loaded, err := config.Load(path, func(string) string { return "" })
		if err != nil {
			t.Fatalf("load defaults %s for the restart: %v", steps, err)
		}
		r.d.stop()
		r.cfg.Projects = loaded.Projects
		rebindHeldPorts(t, &r.cfg)
		r.boot()
		testwait.Eventually(t, "the daemon to finish boot with defaults "+steps, func() bool {
			return logLine(r.d.logs.String(), "legion daemon started") != ""
		})
	}
	restartWithDefaults("[implementer, acceptance:owner]")
	requireRetained()

	fresh, _ := r.approvedIssue("New work needs a checked default")
	r.issues = append(r.issues, walkIssue{key: fresh.Key})
	r.person(http.MethodPatch, "/api/v1/issues/"+fresh.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	awaitDispatchStatus(t, board.base, fresh.Key, "in_progress")
	r.workerOf(fresh.Key, claim.RoleArchitect)
	wantReason := "projects." + r.cfg.Project + ".default_steps: no task checks implementer. Add a task whose attests names implementer."
	notices := func() []record.Notice { return writtenNotices(t, pool, fresh.Key, "plan-not-taken") }
	testwait.Eventually(t, "the refusal of the new issue's unchecked default", func() bool { return len(notices()) != 0 })
	requireOneNotice := func() {
		t.Helper()
		if got := notices(); len(got) != 1 || got[0].Role != claim.RoleArchitect || got[0].Reason != wantReason {
			t.Fatalf("refusal notices for %s = %+v, want one to the architect with reason %q", fresh.Key, got, wantReason)
		}
	}
	requireOneNotice()
	if view := readTypedPlan(t, client, fresh.Key); view.Plan != nil || startsOf(fresh.Key) != 0 {
		t.Fatalf("new issue %s with unchecked defaults has plan %+v and %d implementer starts",
			fresh.Key, view.Plan, startsOf(fresh.Key))
	}
	consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", consumernames.DaemonConsumerName(r.cfg.Project, consumernames.DaemonDispatch))
	if err != nil {
		t.Fatalf("read the daemon's Dispatch consumer: %v", err)
	}
	testwait.Eventually(t, "Dispatch deliveries to be acknowledged before restarting", func() bool {
		info, err := consumer.Info(t.Context())
		return err == nil && info.AckFloor.Consumer > 0 && info.NumPending == 0 && info.NumAckPending == 0
	})

	restartWithDefaults("[implementer, reviewer, acceptance:owner]")
	testwait.Eventually(t, "the restarted daemon to start the new implementer from its boot read", func() bool {
		return startsOf(fresh.Key) != 0
	})
	r.on(fresh.Key)
	agent, start := takeTypedPlanTask(r, "implementer")
	view := requireBinding(agent, start)
	if view.Plan == nil || view.Plan.Source != "default" || !slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.ID == "reviewer" && slices.Equal(task.Attests, []string{"implementer"})
	}) {
		t.Fatalf("selected plan after the config change = %+v, want a default whose reviewer attests the implementer", view.Plan)
	}
	if starts := startsOf(fresh.Key); starts != 1 {
		t.Fatalf("%s started %d implementers, want exactly one after restart", fresh.Key, starts)
	}
	requireOneNotice()
	requireRetained()
}
