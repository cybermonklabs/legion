package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Two testers of one input whose heads differ, neither reading the other, each attest the input at
// a head the other's branch does not hold. The workflow core holds only a task that implements or
// merges to the heads at which its inputs were attested, so each tester finishes; the read of each
// tester's head still compares its sibling's attestation head, as the record gives it. These walk an
// older plan through the whole daemon (tasksRig): the handoff route, the outbox's ancestry read
// against a real git repository behind the fake GitHub, the read's intake, the core's settle, and
// the merge. An external agent prepares each tester's branch and pull request.

// siblingTestAtOwnCommit is a tester that commits a note of its own on its task's branch, pushes it
// and passes at that commit, so its read head is a commit no sibling's branch holds.
func (r *tasksRig) siblingTestAtOwnCommit(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	at := r.local(r.key, step.dir)
	if err := os.WriteFile(filepath.Join(at, step.task+"-tested.txt"), []byte("tested by "+step.task+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": the test notes of task "+step.task)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	req := api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: head}
	req.Report = r.report(c.session, "test")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the tester's completion of task %s at its own commit %s = %d %s, want 200", step.task, head, status, body)
	}
	c.endTurn()
}

// siblingImplementMerging is the implementer of step's task on a run after its first: before its
// work it merges the head of each task branch in merge (by task id) into its branch, as an
// implementer told to bring in a lacking input does.
func (r *tasksRig) siblingImplementMerging(c *stepClaimant, step taskStep, merge []string) {
	t := r.t
	t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	for _, id := range merge {
		branch := r.told[id].branch
		if branch == "" {
			t.Fatalf("task %s's working copy was never told, so %s cannot merge it", id, step.task)
		}
		r.inPod(step.dir, "merge", "--quiet", "--no-edit", "origin/"+branch)
	}
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	r.implement(c, step)
}

// siblingPlan reads the issue's current plan and the evidence, as the record holds them.
func (r *tasksRig) siblingPlan() (*record.StoredPlan, []record.Attestation) {
	r.t.Helper()
	type read struct {
		plan     *record.StoredPlan
		evidence []record.Attestation
	}
	got, err := store.ReadOnly(context.Background(), r.st.Pool(), "read the sibling testers' plan", func(ctx context.Context, tx pgx.Tx) (read, error) {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, r.key)
		if err != nil || issue == nil {
			return read{}, fmt.Errorf("issue %s: %v", r.key, err)
		}
		plan, err := records.Plan(ctx, tx, r.key, issue.Generation)
		if err != nil {
			return read{}, err
		}
		evidence, err := records.Attestations(ctx, tx, r.key, issue.Generation)
		return read{plan, evidence}, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return got.plan, got.evidence
}

// siblingDescribe is each task's state, wait, heads and joined inputs, and the evidence, for a
// failure.
func (r *tasksRig) siblingDescribe() string {
	plan, evidence := r.siblingPlan()
	var out string
	for _, task := range plan.Tasks {
		inputs, _ := json.Marshal(task.JoinedInputs)
		out += fmt.Sprintf("\n  %s: state %s wait %q passed %s joined %s inputs %s", task.Task, task.State, task.StepWait,
			task.PassedHead, task.JoinedHead, inputs)
	}
	for _, a := range evidence {
		out += fmt.Sprintf("\n  evidence %s by %s@%d: %s source %s read %s", a.Task, a.Attester, a.Position, a.Verdict, a.SourceHead, a.ReadHead)
	}
	return out
}

// siblingWalk walks p to done. Each tester in testers works at its own commit where ownCommit is
// set, else as the rig's tester does. Once every tester has completed, the testers must all stand
// done within two minutes; then the walk goes on to the merge.
func siblingWalk(t *testing.T, p tasksPlan, testers []string, ownCommit bool) *tasksRig {
	r := newTasksRig(t, false)
	r.seedLegacyTasksPlan(p)
	r.openGate(phase.Implementing)
	completed := map[string]bool{}
	checked := false
	for steps := 0; !r.done; steps++ {
		if steps > 40 {
			t.Fatalf("the walk took 40 steps without reaching done; the record:%s", r.siblingDescribe())
		}
		c, step := r.nextStep("the next step of " + r.key)
		tester := false
		for _, id := range testers {
			tester = tester || id == step.task
		}
		if tester && step.phase == string(phase.Testing) {
			inputs := make([]string, 0, len(p.needs[step.task]))
			for _, id := range p.needs[step.task] {
				inputs = append(inputs, r.lasts[id])
			}
			r.prepareLegacyTask(c, step, inputs...)
			if ownCommit {
				r.siblingTestAtOwnCommit(c, step)
			} else {
				r.workStep(c, step)
			}
			completed[step.task] = true
		} else {
			r.workStep(c, step)
		}
		if !checked && len(completed) == len(testers) {
			checked = true
			if !testwait.Holds(2*time.Minute, 100*time.Millisecond, func() bool {
				states := r.taskStates()
				for _, id := range testers {
					if states[id] != record.TaskDone {
						return false
					}
				}
				return true
			}) {
				t.Fatalf("within 2m after every tester passed, %v did not all stand done; the record:%s", testers, r.siblingDescribe())
			}
		}
	}
	if !checked {
		t.Fatalf("the walk reached done before every tester %v completed", testers)
	}
	return r
}

// siblingHolds says whether commit is of, or an ancestor of it.
func (r *tasksRig) siblingHolds(of, commit string) bool {
	return commit != "" && of != "" && r.ancestor(commit, of)
}

// siblingReadScoped holds, for tester id whose sibling sib attested input at position 1: the read of
// id's head compared the record's ReadInputs, the sibling's attestation head among them, and stands;
// neither id's joined inputs nor its head hold that head; and id is done all the same.
func (r *tasksRig) siblingReadScoped(id, input, sib string) {
	r.t.Helper()
	plan, evidence := r.siblingPlan()
	task, _ := plan.TaskOf(id)
	key := fmt.Sprintf("attestation:%s:%s:1", input, sib)
	compared, ready := plan.ReadInputs(id, evidence)
	sibRead, ok := compared[key]
	if !ready || !ok {
		r.t.Fatalf("the record's ReadInputs of %s = %v (ready %v), want it to name %s; the record:%s", id, compared, ready, key, r.siblingDescribe())
	}
	if got, want := task.JoinedInputs[record.ReadInputsKey(id)], record.ReadInputsDigest(compared); got != want {
		r.t.Fatalf("%s's read digest = %q, want %q, the digest of %v; the record:%s", id, got, want, compared, r.siblingDescribe())
	}
	if !plan.ReadStands(task, evidence) {
		r.t.Fatalf("%s's read does not stand for the record's inputs; the record:%s", id, r.siblingDescribe())
	}
	if held, has := task.JoinedInputs[key]; has || r.siblingHolds(task.JoinedHead, sibRead) {
		r.t.Fatalf("%s holds its sibling's attestation head %s (joined %q, head %s), so the walk does not reach the fence; the record:%s",
			id, sibRead, held, task.JoinedHead, r.siblingDescribe())
	}
	if task.State != record.TaskDone {
		r.t.Fatalf("%s stands %s, want done; the record:%s", id, task.State, r.siblingDescribe())
	}
}

// w implements; t and v test w, each at a commit of its own; m needs t and v, implements, is
// reviewed and merges.
func TestSiblingTestersAtTheirOwnCommitsFinish(t *testing.T) {
	t.Parallel()
	r := siblingWalk(t, tasksPlan{order: []string{"w", "t", "v", "m"},
		needs: map[string][]string{"t": {"w"}, "v": {"w"}, "m": {"t", "v"}},
		steps: map[string]string{"w": "implementer", "t": "tester", "v": "tester", "m": "implementer reviewer"}},
		[]string{"t", "v"}, true)
	r.siblingReadScoped("t", "w", "v")
	r.siblingReadScoped("v", "w", "t")
}

// The rig's testers commit nothing: t tests w and x, v tests w alone, so v's head (w's) never holds
// t's read head, the join of w and x.
func TestSiblingTestersOfDifferentNeedsFinish(t *testing.T) {
	t.Parallel()
	r := siblingWalk(t, tasksPlan{order: []string{"w", "x", "t", "v", "m"},
		needs: map[string][]string{"t": {"w", "x"}, "v": {"w"}, "m": {"t", "v"}},
		steps: map[string]string{"w": "implementer", "x": "implementer", "t": "tester", "v": "tester", "m": "implementer reviewer"}},
		[]string{"t", "v"}, false)
	r.siblingReadScoped("v", "w", "t")
}

// The control: a task that implements keeps the fence. d implements and needs w; v tests w and x and
// does not read d, so d's head must hold v's read head. d is returned to its implementer, which
// merges v's branch; m, which needs d and v, merges only once d holds it.
func TestAnImplementerKeepsTheAttestationHeadFence(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.seedLegacyTasksPlan(tasksPlan{order: []string{"w", "x", "v", "d", "m"},
		needs: map[string][]string{"v": {"w", "x"}, "d": {"w"}, "m": {"d", "v"}},
		steps: map[string]string{"w": "implementer", "x": "implementer", "v": "tester", "d": "implementer reviewer", "m": "implementer reviewer"}})
	r.openGate(phase.Implementing)
	var dFirst string
	for steps := 0; !r.done; steps++ {
		if steps > 40 {
			t.Fatalf("the walk took 40 steps without reaching done; the record:%s", r.siblingDescribe())
		}
		c, step := r.nextStep("the next step of " + r.key)
		switch {
		case step.phase == string(phase.Testing) && step.task == "v":
			r.prepareLegacyTask(c, step, r.lasts["w"], r.lasts["x"])
			r.workStep(c, step)
		case step.phase == string(phase.Implementing) && step.task == "d" && r.took("d", phase.Implementing) > 1:
			r.siblingImplementMerging(c, step, []string{"v"})
		case step.phase == string(phase.Implementing) && step.task == "m" && r.took("m", phase.Implementing) > 1:
			r.siblingImplementMerging(c, step, []string{"d", "v"})
		case step.phase == string(phase.Merging):
			if r.taskStates()["d"] != record.TaskDone {
				t.Fatalf("m's merge began while d stands %s; the record:%s", r.taskStates()["d"], r.siblingDescribe())
			}
			r.workStep(c, step)
		default:
			r.workStep(c, step)
			if step.task == "d" && step.phase == string(phase.Implementing) && dFirst == "" {
				dFirst = r.lasts["d"]
			}
		}
	}
	plan, evidence := r.siblingPlan()
	var vRead string
	for _, a := range evidence {
		if a.Task == "w" && a.Attester == "v" && a.Verdict == "pass" {
			vRead = a.ReadHead
		}
	}
	d, _ := plan.TaskOf("d")
	if r.siblingHolds(dFirst, vRead) {
		t.Fatalf("d's first head %s already holds v's read head %s, so the walk does not reach the fence", dFirst, vRead)
	}
	if got := r.took("d", phase.Implementing); got < 2 {
		t.Fatalf("d implemented %d time(s); want it returned once its head %s lacked v's read head %s; the record:%s", got, dFirst, vRead, r.siblingDescribe())
	}
	if !r.siblingHolds(d.JoinedHead, vRead) {
		t.Fatalf("d is %s at %s, which lacks v's read head %s; the record:%s", d.State, d.JoinedHead, vRead, r.siblingDescribe())
	}
}
