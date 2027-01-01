package shim_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

// TestATaskPromptTheDaemonRefusesReachesNoAgent holds a worker's connection at its first task
// prompt. The daemon's delivery check refuses that prompt, as it does after the task's issue was
// stopped and resumed while the worker kept its connection: the agent reads nothing of it, no turn
// starts, and the daemon hears the refusal. The control is the same prompt with the daemon's
// authorization, which reaches the agent and starts its turn.
func TestATaskPromptTheDaemonRefusesReachesNoAgent(t *testing.T) {
	t.Parallel()
	for _, authorized := range []bool{false, true} {
		t.Run(map[bool]string{false: "the daemon refuses the delivery", true: "control: the daemon authorizes the delivery"}[authorized], func(t *testing.T) {
			t.Parallel()
			launch := claim.TaskLaunch{Issue: "LEGION-7", Task: "work", Attempt: "3703f815-aa3a-47dd-81f3-ea4b08b35f38", Launch: 1}
			want := claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: bootToken}, Generation: 1, DeliveryID: "d1", TaskLaunch: launch}
			checks := make(chan claim.TaskDeliveryRequest, 4)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got claim.TaskDeliveryRequest
				if r.Method != http.MethodPost || r.URL.Path != "/legion/v1/claims/task" || json.NewDecoder(r.Body).Decode(&got) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				checks <- got
				if !authorized {
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"code":"TASK_DELIVERY_STALE","message":"Dispatch could not confirm this task delivery for the claim's session"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"deliveryId": got.DeliveryID})
			}))
			t.Cleanup(api.Close)
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t, "LEGION_GENERATION=1", "LEGION_DAEMON_URL="+api.URL)
			run(t, config(t, path, child), newClock())
			p := daemon.accept(t)
			p.open(t)

			p.send(t, shimwire.Prompt{ID: "p1", DeliveryID: "d1", Message: "go", TaskLaunch: &launch})
			if authorized {
				p.expect(t, shimwire.Response{ID: "p1", Command: shimwire.TypePrompt, Success: true})
				p.expect(t, shimwire.AgentStart{})
			} else {
				p.expect(t, shimwire.Response{ID: "p1", Command: shimwire.TypePrompt, Error: "the daemon refused task delivery: 409 Conflict"})
			}
			select {
			case got := <-checks:
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("the shim checked %+v, want %+v", got, want)
				}
			default:
				t.Fatal("the shim answered the task prompt without the daemon's delivery check")
			}
			if len(checks) != 0 {
				t.Fatalf("the shim checked the one task prompt %d more times", len(checks))
			}

			p.send(t, shimwire.GetState{ID: "probe"})
			for {
				if answer, ok := p.next(t).(shimwire.Response); ok && answer.ID == "probe" {
					break
				}
			}
			var prompts []string
			for _, frame := range child.received(t) {
				if prompt, ok := frame.(shimwire.Prompt); ok {
					prompts = append(prompts, prompt.ID)
				}
			}
			if wantPrompts := map[bool][]string{false: nil, true: {"p1"}}[authorized]; !reflect.DeepEqual(prompts, wantPrompts) {
				t.Fatalf("the agent read the prompts %v, want %v", prompts, wantPrompts)
			}
		})
	}
}
