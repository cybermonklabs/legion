package e2e

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// One turn of `legion harness run` against a real model through the model gateway, which a person
// runs by hand and records in the pull request: the model runs a bash command and reports what it
// printed. It skips unless the environment names the gateway's Anthropic Messages URL, the file of
// its key, and the model:
//
//	LEGION_HARNESS_E2E_GATEWAY_URL=http://api.model-gateway.internal:4000
//	LEGION_HARNESS_E2E_GATEWAY_KEY_FILE=/var/run/model-gateway-key/key
//	LEGION_HARNESS_E2E_GATEWAY_MODEL=claude-sonnet-5-5
func TestASmokeTurnAgainstTheModelGateway(t *testing.T) {
	url, key, model := os.Getenv("LEGION_HARNESS_E2E_GATEWAY_URL"), os.Getenv("LEGION_HARNESS_E2E_GATEWAY_KEY_FILE"), os.Getenv("LEGION_HARNESS_E2E_GATEWAY_MODEL")
	if url == "" || key == "" || model == "" {
		t.Skip("LEGION_HARNESS_E2E_GATEWAY_URL, _KEY_FILE and _MODEL name no model gateway: this smoke turn is run by hand")
	}
	r := newRig(t, together)
	r.file("models.yaml", fmt.Sprintf(`providers:
  gateway:
    api: anthropic-messages
    base_url: %s
    token_file: %s
    account: e2e
    api_version: "2023-06-01"
roles:
  default: [gateway/%s]
`, url, key, model))
	r.file("agents/worker.md", fmt.Sprintf("---\nname: worker\ndescription: The smoke turn's agent.\nmodel: gateway/%s\n---\nYou are a careful assistant. Use the tools you are given.\n", model))
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	end := c.prompt(sid, "Run the bash command `echo legion-smoke-$((6*7))`, then tell me exactly what it printed.", "").wait(t, 5*time.Minute)
	evs := r.events(sid)
	var replies []string
	for _, ev := range ofKind(evs, event.KindModelReply) {
		reply := decode[event.ModelReply](t, ev)
		replies = append(replies, text(reply.Items))
		t.Logf("model_reply seq %d: model %s, api %s, finish %s, usage %+v", ev.Seq, reply.Model, reply.API, reply.Finish, reply.Usage)
	}
	ran := false
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		plan := decode[event.ToolPlanned](t, ev)
		_, res, ok := resultOf(t, evs, plan.CallID)
		t.Logf("%s %s: %s %q", plan.Name, plan.Args, res.Status, resultText(res))
		ran = ran || (ok && plan.Name == "bash" && strings.Contains(resultText(res), "legion-smoke-42"))
	}
	t.Logf("the turn ended %+v; the model said: %q", end, replies)
	if end.Code != string(event.CodeDone) || !ran || !strings.Contains(strings.Join(replies, "\n"), "legion-smoke-42") {
		t.Fatalf("the smoke turn ended %s, ran bash with the expected output: %v; want done, the command run, and its output reported", end.Code, ran)
	}
}

// text is the text of items' message parts.
func text(items []event.Item) string {
	var parts []string
	for _, item := range items {
		for _, p := range item.Content {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
	}
	return strings.Join(parts, "")
}
