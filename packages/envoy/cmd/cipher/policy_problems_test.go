package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/helper"
)

// TestPolicyProposePrintsEachProblem requires the command to print the item, the reason and the
// detail of every problem a validation refusal names: a reader told only profile-invalid cannot
// tell which row of their file to fix. The control is the second case, a refusal that carries no
// problems: it must print exactly what it printed before this, so a build that invented a line
// for every refusal fails here.
func TestPolicyProposePrintsEachProblem(t *testing.T) {
	t.Parallel()
	const file = `{"format":"cipher-policy/1","policies":[{"id":"widgets/read","text":"permit(principal,action,resource);"}]}`
	const problems = `{"code":"POLICY_INVALID","error":"the policy file names items this broker refuses",` +
		`"problems":[{"item":"profile github.legion.read","reason":"profile-invalid","detail":"proxy-kind-unknown: it is behind the kind \"nosuchkind\""},` +
		`{"item":"credential WIDGETS_APP","reason":"owner-not-person-or-group","detail":"shared is no owner"}]}`
	const bare = `{"code":"POLICY_INVALID","error":"the policy file names items this broker refuses"}`

	for name, body := range map[string]string{"with problems": problems, "with none": bare} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(b.Close)
			r := newChainRig(t, chainBinary(t), nil)
			r.env["AGENT_SECRETS_URL"] = b.URL
			sock, _ := launcherProofHelper(t, helper.Response{Code: helper.CodeNotASession, Error: "not inside a registered session"})
			r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
			path := filepath.Join(t.TempDir(), "policy.json")
			if err := os.WriteFile(path, []byte(file), 0600); err != nil {
				t.Fatal(err)
			}

			code, out, errOut := r.run("policy", "propose", path)
			if code != 1 || out != "" {
				t.Fatalf("exit %d stdout %q; want exit 1 and nothing on stdout", code, out)
			}
			if !strings.Contains(errOut, "POLICY_INVALID") {
				t.Fatalf("stderr %q; want the refusal's own code", errOut)
			}
			lines := strings.Count(errOut, "\n")
			if name == "with none" {
				if strings.Contains(errOut, "profile-invalid") || lines != 1 {
					t.Fatalf("a refusal with no problems printed %d lines: %q; want the one line it printed before", lines, errOut)
				}
				return
			}
			for _, want := range []string{
				"profile github.legion.read", "profile-invalid", `it is behind the kind "nosuchkind"`,
				"credential WIDGETS_APP", "owner-not-person-or-group", "shared is no owner",
			} {
				if !strings.Contains(errOut, want) {
					t.Errorf("stderr does not name %q: %s", want, errOut)
				}
			}
			if lines != 3 {
				t.Errorf("stderr holds %d lines: %q; want one for each problem and one for the refusal", lines, errOut)
			}
		})
	}
}
