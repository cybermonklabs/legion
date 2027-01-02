package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func textPlan(id, steps, text string) string {
	if steps == "" {
		return ":::plan_task{#" + id + "}\n" + text + "\n:::\n"
	}
	return ":::plan_task{#" + id + " steps=\"" + steps + "\"}\n" + text + "\n:::\n"
}

func holdsText(t *testing.T, who, task, want, was string) {
	t.Helper()
	if !strings.Contains(task, "\n"+want+"\n") || strings.Contains(task, was) {
		t.Fatalf("the %s's start task = %q,\nwant it to hold %q and not %q", who, task, want, was)
	}
}

type runningAct struct {
	Kind  string `json:"kind"`
	Place int    `json:"place"`
	Role  string `json:"role"`
}

func (r *ownerStepsRig) taskRow(task string) string {
	r.t.Helper()
	var state, kind, moves string
	var position, pass int
	if err := r.st.Pool().QueryRow(context.Background(), `select state, running_kind, position, pass,
		backward_moves::text from retained_tasks where issue = $1 and task = $2`, r.key, task).
		Scan(&state, &kind, &position, &pass, &moves); err != nil {
		r.t.Fatalf("read task %s of %s: %v", task, r.key, err)
	}
	return fmt.Sprintf("%s at %s %d, pass %d, backward moves %s", state, kind, position, pass, moves)
}

func (r *ownerStepsRig) entryTask(role claim.Role) string {
	r.t.Helper()
	run := roleEntryRun(r.t, r.st.Pool(), r.key, role)
	if run.Entry.Entry == 0 {
		r.t.Fatalf("the %s of %s holds no entry's run, want the run whose start stored its start task", role, r.key)
	}
	return run.Entry.Task
}

func (r *ownerStepsRig) launchCount(token claim.Token, method string) int {
	count := 0
	for _, call := range r.rt.CallsOf(method) {
		if call.Spec.Claim == token {
			count++
		}
	}
	return count
}

func (r *ownerStepsRig) processEnds(c *stepClaimant, method string) {
	r.t.Helper()
	held := r.d.claim(c.token)
	if held.Locator == nil {
		r.t.Fatalf("%s records no process", c.token)
	}
	before := r.launchCount(c.token, method)
	r.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now(), Detail: "the driver ended the process"})
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("a %s of %s", method, c.token), func() bool {
		return r.launchCount(c.token, method) > before
	})
}
