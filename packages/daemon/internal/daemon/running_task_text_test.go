package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func textPlan(id, steps, text string) string {
	if steps == "" {
		return ":::plan_task{#" + id + "}\n" + text + "\n:::\n"
	}
	return ":::plan_task{#" + id + " steps=\"" + steps + "\"}\n" + text + "\n:::\n"
}

func (r *ownerStepsRig) editPlan(artifact string, op map[string]any, want int) {
	r.t.Helper()
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{"ops": []map[string]any{op}}, http.StatusOK, &edited)
	if edited.Version == nil || edited.Version.Number != want {
		r.t.Fatalf("the edit of %s stored version %+v, want version %d", artifact, edited.Version, want)
	}
}

func takeText(c *stepClaimant) string {
	c.r.t.Helper()
	prompt := c.receive()
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	c.waitState(supervise.StateWorking)
	return prompt.Message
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

func (r *ownerStepsRig) registeredRunning(artifact string, version int) map[string][]runningAct {
	r.t.Helper()
	status, body := r.registerPlan(artifact, version)
	if status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's version %d = %d %s, want 200", r.key, version, status, body)
	}
	var taken struct {
		Plan struct {
			Tasks []struct {
				ID      string       `json:"id"`
				Running []runningAct `json:"running"`
			} `json:"tasks"`
		} `json:"plan"`
	}
	if err := json.Unmarshal([]byte(body), &taken); err != nil {
		r.t.Fatalf("decode register_plan's answer %s: %v", body, err)
	}
	running := map[string][]runningAct{}
	for _, task := range taken.Plan.Tasks {
		running[task.ID] = task.Running
	}
	return running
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
	c.mu.Lock()
	_ = c.sh.conn.Close()
	c.mu.Unlock()
	r.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now(), Detail: "the driver ended the process"})
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("a %s of %s", method, c.token), func() bool {
		return r.launchCount(c.token, method) > before
	})
}
