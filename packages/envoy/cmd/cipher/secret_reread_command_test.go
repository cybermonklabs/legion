package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
)

// TestTheRereadAnOpenOutcomeNamesReachesTheBroker: a retag whose tag write's answer is lost, and
// whose reread the broker then refuses, prints the reread to ask for once the tags hold what the
// person wants (rereadCommand), and says nothing of the write standing. Run in bash, with an
// environment holding PATH and HOME alone, so no curlrc and no BASH_ENV of the runner's can send it
// elsewhere, that command:
//   - makes one reread, with no proof, where the shell's AGENT_SECRETS_URL holds the broker's
//     address, and prints nothing of the broker's answer, whose reason says the write stands;
//   - makes one where that address ends in slashes, as an address typed by hand may: the command
//     strips them itself (`${u%"${u##*[!/]}"}`), since a doubled slash would be answered with a
//     redirect curl does not follow, and the command would exit 0 having asked nothing;
//   - stops naming the config file, asking nothing, where the shell has no AGENT_SECRETS_URL, as
//     where the CLI read the address from that file;
//   - exits non-zero naming the status where the broker refuses the reread, so a person does not
//     read a refusal as the reread done.
func TestTheRereadAnOpenOutcomeNamesReachesTheBroker(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	t.Run("the retag prints the command", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
			putSecret(t, store, policytest.Secret("API_KEY", "ada@example.com", policy.TierHuman, "v1"))
			broker.failRereads(http.StatusServiceUnavailable)
			store.loseTagWriteAnswer(1)
			_, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--tier", policy.TierAgent)
			printed := regexp.MustCompile("ask for the reread with `([^`]*)`").FindStringSubmatch(stderr)
			if code != 1 || printed == nil || printed[1] != rereadCommand("API_KEY") {
				t.Fatalf("retag: exit %d stderr %q; want 1 and the reread command %q", code, stderr, rereadCommand("API_KEY"))
			}
			for _, claim := range []string{"stands", "after the write"} {
				if strings.Contains(stderr, claim) {
					t.Fatalf("retag: stderr %q says %q of a write whose outcome is unknown", stderr, claim)
				}
			}
		})
	})
	for _, c := range []struct {
		name       string
		noVar      bool
		suffix     string
		refuse     int
		wantReread bool
		wantSaid   string
	}{
		{name: "the address in AGENT_SECRETS_URL", wantReread: true},
		{name: "an address ending in slashes", suffix: "//", wantReread: true},
		{name: "no AGENT_SECRETS_URL in the shell", noVar: true, wantSaid: "~/.config/agent-secrets/config"},
		{name: "a broker refusing the reread", refuse: http.StatusTooManyRequests, wantSaid: "returned error: 429"},
	} {
		t.Run(c.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
				putSecret(t, store, policytest.Secret("API_KEY", "ada@example.com", policy.TierHuman, "v1"))
				broker.failRereads(c.refuse)
				home := t.TempDir()
				env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
				if c.noVar {
					// The CLI read the address from the config file, so the shell holds none.
					dir := filepath.Join(home, ".config", "agent-secrets")
					if err := os.MkdirAll(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "config"), []byte(brokerURLVar+"="+os.Getenv(brokerURLVar)+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					env = append(env, brokerURLVar+"="+os.Getenv(brokerURLVar)+c.suffix)
				}
				cmd := exec.Command("bash", "--noprofile", "--norc", "-c", rereadCommand("API_KEY"))
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				rereads := broker.rereadUnsigned()
				if c.wantReread {
					if err != nil || len(rereads) != 1 || rereads[0] != "API_KEY" || strings.Contains(string(out), "stands") {
						t.Fatalf("the printed command: err %v, output %q, rereads %v; want one reread of API_KEY, and no word of the write standing", err, out, rereads)
					}
					return
				}
				if err == nil || !strings.Contains(string(out), c.wantSaid) || len(rereads) != 0 {
					t.Fatalf("the printed command: err %v, output %q, rereads %v; want it to fail saying %q and record no reread", err, out, rereads, c.wantSaid)
				}
			})
		})
	}
}
