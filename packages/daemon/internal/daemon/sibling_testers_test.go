package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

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

func (r *tasksRig) siblingHolds(of, commit string) bool {
	return commit != "" && of != "" && r.ancestor(commit, of)
}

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
