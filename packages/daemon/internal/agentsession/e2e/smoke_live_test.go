//go:build harnesslive

package e2e

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// Run by hand with packages/envoy/agentloop/prove-live-gateway.sh.
func TestLiveHarnessSmokeTurn(t *testing.T) {
	base := os.Getenv("LEGION_HARNESS_E2E_GATEWAY_URL")
	key := os.Getenv("LEGION_HARNESS_E2E_GATEWAY_KEY_FILE")
	model := os.Getenv("LEGION_HARNESS_E2E_GATEWAY_MODEL")
	if base == "" || key == "" || model == "" || os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("set LEGION_HARNESS_E2E_GATEWAY_URL, LEGION_HARNESS_E2E_GATEWAY_KEY_FILE, LEGION_HARNESS_E2E_GATEWAY_MODEL and LEGION_TEST_PG_DSN")
	}
	r := newRig(t, together)
	r.file("models.yaml", fmt.Sprintf(`providers:
  gateway:
    api: anthropic-messages
    base_url: %q
    token_file: %q
    account: e2e
    api_version: "2023-06-01"
roles:
  default: [%q]
`, base, key, "gateway/"+model))
	r.file("agents/worker.md", fmt.Sprintf("---\nname: worker\ndescription: The smoke turn's agent.\nmodel: %q\n---\nYou are a careful assistant. Use the tools you are given.\n", "gateway/"+model))
	smokeTurn(t, r, 5*time.Minute)
}

func legionPlanted5() {
	x := 5
	x = x // planted 5
	_ = x
}
