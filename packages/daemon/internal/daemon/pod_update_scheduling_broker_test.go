//go:build e2e

package daemon

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// The daemon of this tree refuses dispatch_url on the shared dispatch_token_file bearer
// (sharedBearerRefusal), so its proof daemon is on dispatch_token_broker as every kind proof's
// is: runtime.kubernetes.agent_secrets is the run's kind broker (lib/kind-broker.sh), whose
// exchange every pod carries; the daemon trades its own Dispatch token at the package's broker
// (bootEnviron); and the Dispatch stand-in answers the calls only such a daemon makes. Under
// kubernetes no launch carries a Dispatch token, so the file drops the bearer's file, which the
// loader refuses beside the broker.
func init() {
	schedulingBroker = func(t *testing.T, path string) func(http.Handler) http.Handler {
		t.Helper()
		written, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		const bearer, kubernetesEnd = "\ndispatch_token_file: ./dispatch-token\n", "\n    session_dsn_secret: SESSION_DSN\n"
		file := string(written)
		for _, line := range []string{bearer, kubernetesEnd} {
			if n := strings.Count(file, line); n != 1 {
				t.Fatalf("%s holds the line %q %d times, want exactly once", path, strings.TrimSpace(line), n)
			}
		}
		file = strings.Replace(file, bearer, "\n", 1)
		file = strings.Replace(file, kubernetesEnd, kubernetesEnd+firstMessagePodBroker(t, kindBrokerFromEnv(t)), 1)
		file += "dispatch_token_broker: true\n"
		if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		return sharedScratchBroker().answersWhoami
	}
}
