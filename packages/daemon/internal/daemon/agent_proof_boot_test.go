package daemon

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

func TestABootedDaemonReadsAProofThatIsSignedForItsAddress(t *testing.T) {
	t.Parallel()
	d := startDaemon(t, testConfig(t), fakeRuntime(fake.NewRuntime(), &built{}))
	key, err := ciphertest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	ask := func(nonce string) (api.Failure, string) {
		const path = "/legion/v1/roots/close"
		proof, err := ciphertest.SignDPoP(key, http.MethodPost, d.cfg.DaemonURL+path, nonce, "")
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, d.base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("DPoP", proof)
		answer, err := d.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer answer.Body.Close()
		var refused api.Failure
		if err := json.NewDecoder(answer.Body).Decode(&refused); err != nil {
			t.Fatal(err)
		}
		return refused, answer.Header.Get("DPoP-Nonce")
	}
	first, nonce := ask("")
	if first.Code != "USE_DPOP_NONCE" || nonce == "" {
		t.Fatalf("the first proof is answered %q with the nonce %q, want USE_DPOP_NONCE and a nonce", first.Code, nonce)
	}
	if second, _ := ask(nonce); second.Code != "AGENT_KEY_UNKNOWN" {
		t.Errorf("a proof of a key that no agent holds is answered %q (%s), want AGENT_KEY_UNKNOWN", second.Code, second.Error)
	}
}
