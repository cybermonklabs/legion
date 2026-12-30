package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheAskOfAWorkerWithNoTaskIsAnsweredWhileAnotherWorkerOfItsIssueWaits(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	artifact := r.document("plan.md", besideWaitPlan)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan of two implementations = %d %s, want 200", r.key, status, body)
	}
	approveTypedPlan(r)
	starts := takeImplementationStarts(r, "a", "b")
	waiter, asker := starts["a"].agent, starts["b"].agent
	for _, task := range []string{"a", "b"} {
		start := starts[task]
		if before, begun := start.agent.begunAt(start.prompt); begun {
			start.agent.awaitTurn(start.prompt, before)
		} else {
			start.agent.answer()
			start.agent.startTurn(start.prompt)
		}
	}

	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: waiter.token, SessionID: waiter.session, Secret: waiter.secret, WaitingOn: "a check that runs for two hours",
		WakeAt: time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)}, false)
	if status != http.StatusOK {
		t.Fatalf("a's agent declaring a wait of two hours = %d %s, want 200", status, body)
	}
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); err != nil || declared.Wait == nil {
		t.Fatalf("the answer to a's agent's declaration, %s, names no wait: %v", body, err)
	}
	t.Logf("EXPLORE declared %s", body)
	waiter.endTurn()
	asker.endTurn()
	waiter.waitState(supervise.StateIdle)
	asker.waitState(supervise.StateIdle)

	judged := func() bool {
		return slices.ContainsFunc(loggedLines(t, r.logs.String(), "admission: pass"), func(line map[string]any) bool {
			began, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["began"]))
			return err == nil && began.After(declared.Wait.DeclaredAt)
		})
	}
	t.Logf("EXPLORE judged after the wait: %t", testwait.Holds(stepRecordsWait, 50*time.Millisecond, judged))
	var kept bool
	err := r.st.Pool().QueryRow(context.Background(),
		`select released_for_wait_at is null and exists (select 1 from slots where issue = $1) from issues where key = $1`,
		r.key).Scan(&kept)
	t.Logf("EXPLORE kept=%t err=%v", kept, err)
	for name, c := range map[string]*stepClaimant{"a": waiter, "b": asker} {
		rows, err := r.st.Pool().Query(context.Background(), `select delivery_id, confirmed_at is not null, task_launch::text, left(task, 200)
			from pending_task_deliveries where claim_token = $1`, string(c.token))
		if err != nil {
			t.Logf("EXPLORE pending of %s: %v", name, err)
			continue
		}
		for rows.Next() {
			var id, launch, text string
			var confirmed bool
			var launchPtr *string
			if err := rows.Scan(&id, &confirmed, &launchPtr, &text); err != nil {
				t.Logf("EXPLORE scan %v", err)
			}
			if launchPtr != nil {
				launch = *launchPtr
			}
			t.Logf("EXPLORE pending of %s (%s): delivery %s confirmed %t launch %s text %q", name, c.token, id, confirmed, launch, text)
		}
		rows.Close()
	}
	view := readTypedPlan(t, client, r.key)
	for _, slot := range view.Tasks {
		t.Logf("EXPLORE slot %s key %s role %s attempt %s ready %t", slot.ID, slot.Key, slot.Role, slot.Attempt, slot.Ready)
	}
	for _, w := range view.TaskWaits() {
		t.Logf("EXPLORE wait %+v", w)
	}

	ask := func(c *stepClaimant) api.ClaimTaskResponse {
		t.Helper()
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/task",
			api.ClaimTaskRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret}, false)
		if status != http.StatusOK {
			t.Fatalf("the ask of %s for its task = %d %s, want 200", c.token, status, body)
		}
		var answer api.ClaimTaskResponse
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("the answer to the ask of %s, %s: %v", c.token, body, err)
		}
		return answer
	}
	answer := ask(asker)
	t.Logf("EXPLORE b's ask answered %+v", answer)
	waited := ask(waiter)
	t.Logf("EXPLORE a's ask answered %+v", waited)
	for _, line := range loggedLines(t, r.logs.String(), "api: answered a claim's ask for its task") {
		t.Logf("EXPLORE ask line %v", line)
	}
	for name, c := range map[string]*stepClaimant{"a": waiter, "b": asker} {
		select {
		case p := <-c.prompts:
			t.Logf("EXPLORE %s got a later prompt %q delivery %s launch %+v", name, p.Message, p.DeliveryID, p.TaskLaunch)
		default:
			t.Logf("EXPLORE %s got no later prompt", name)
		}
	}
	t.Fatalf("EXPLORE done")
}

const besideWaitPlan = `:::plan_task{#a role="implementer" merges="false"}
Write a.txt, the work of task a.
:::

:::plan_task{#b role="implementer" merges="false"}
Write b.txt, the work of task b.
:::
`

var implementationStartLine = regexp.MustCompile(`^Work on task ([a-z0-9-]+) of (\S+) as implementer\.`)

func takeImplementationStarts(r *tasksRig, tasks ...string) map[string]takenPrompt {
	r.t.Helper()
	taken := map[string]takenPrompt{}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		r.attach()
		for _, worker := range r.claims {
			if worker.issue != r.key || worker.role != claim.RoleImplementer {
				continue
			}
			select {
			case prompt := <-worker.prompts:
				first, _, _ := strings.Cut(prompt.Message, "\n")
				match := implementationStartLine.FindStringSubmatch(first)
				if match == nil || match[2] != r.key || !slices.Contains(tasks, match[1]) {
					r.t.Fatalf("%s was given %q, want the start of one of the tasks %v of %s", worker.token, first, tasks, r.key)
				}
				if _, twice := taken[match[1]]; twice {
					r.t.Fatalf("task %s of %s was started twice, the second time on %s", match[1], r.key, worker.token)
				}
				taken[match[1]] = takenPrompt{agent: worker, prompt: prompt}
			default:
			}
		}
		return len(taken) == len(tasks)
	}) {
		r.t.Fatalf("within %s the implementers of %s were given the starts of %v, want each of %v", stepRecordsWait, r.key, slices.Collect(maps.Keys(taken)), tasks)
	}
	if taken[tasks[0]].agent == taken[tasks[1]].agent {
		r.t.Fatalf("tasks %v of %s started on one agent %s, want an agent each", tasks, r.key, taken[tasks[0]].agent.token)
	}
	return taken
}
