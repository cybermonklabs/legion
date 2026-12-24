//go:build e2e

package daemon

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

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
