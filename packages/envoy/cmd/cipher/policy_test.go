package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

func TestPolicyCommandsUseLauncherAndPrintBrokerAnswer(t *testing.T) {
	t.Parallel()
	const id = "0f9a6c1e-2b7d-4c3a-9e5f-8a1b2c3d4e5f"
	const confirm = "https://cipher.example.com/policy/changes/" + id
	const exported = `{"format":"cipher-policy/1","revision":"42","policies":[{"id":"widgets/read","text":"permit(principal,action,resource);"}]}`
	type call struct {
		method, uri, proof, via, policyID string
	}
	calls := make(chan call, 8)
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{method: r.Method, uri: r.URL.RequestURI(), proof: r.Header.Get("Proof")}
		if r.URL.Path == "/v1/policy/changes" {
			var request struct {
				Via      string                `json:"via"`
				Policies []struct{ ID string } `json:"policies"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("read proposal: %v", err)
			}
			c.via = request.Via
			if len(request.Policies) == 1 {
				c.policyID = request.Policies[0].ID
			}
		}
		calls <- c
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/policy", "/v1/policy/revisions/42":
			_, _ = io.WriteString(w, exported)
		case "/v1/policy/changes":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"`+id+`","state":"pending","base_revision":"42","report_hash":"report-42","report":{"counts":{},"entries":[]},"confirm_url":"`+confirm+`","owners_waiting":[]}`)
		case "/v1/policy/changes/" + id + "/withdraw":
			w.WriteHeader(http.StatusNoContent)
		case "/v1/policy/changes/" + id:
			_, _ = io.WriteString(w, `{"id":"`+id+`","state":"pending","base_revision":"42","report_hash":"report-42","report":{"counts":{},"entries":[]},"confirm_url":"`+confirm+`","owners_waiting":[]}`)
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":"POLICY_NOT_ADMINISTERED","items":["widgets/read"]}`)
		}
	}))
	t.Cleanup(b.Close)
	r := newChainRig(t, chainBinary(t), nil)
	r.env["AGENT_SECRETS_URL"] = b.URL
	sock, _ := launcherProofHelper(t, helper.Response{Code: helper.CodeNotASession, Error: "not inside a registered session"})
	r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
	file := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(file, []byte(exported), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args    []string
		want    call
		stdout  string
		code    int
		refusal string
	}{
		{[]string{"propose", file}, call{"POST", "/v1/policy/changes", "eyJ.launcher.proof", "command", "widgets/read"}, confirm, 0, ""},
		{[]string{"apply", file}, call{"POST", "/v1/policy/changes", "eyJ.launcher.proof", "file", "widgets/read"}, confirm, 0, ""},
		{[]string{"export", "--revision", "42"}, call{"GET", "/v1/policy/revisions/42", "eyJ.launcher.proof", "", ""}, exported, 0, ""},
		{[]string{"export"}, call{"GET", "/v1/policy", "eyJ.launcher.proof", "", ""}, exported, 0, ""},
		{[]string{"status", id}, call{"GET", "/v1/policy/changes/" + id, "eyJ.launcher.proof", "", ""}, confirm, 0, ""},
		{[]string{"withdraw", id}, call{"POST", "/v1/policy/changes/" + id + "/withdraw", "eyJ.launcher.proof", "", ""}, "withdrawn", 0, ""},
		{[]string{"status", "11111111-1111-1111-1111-111111111111"}, call{"GET", "/v1/policy/changes/11111111-1111-1111-1111-111111111111", "eyJ.launcher.proof", "", ""}, "", 1, "POLICY_NOT_ADMINISTERED"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			code, out, errOut := r.run(append([]string{"policy"}, tc.args...)...)
			if code != tc.code || !strings.Contains(out, tc.stdout) || !strings.Contains(errOut, tc.refusal) {
				t.Errorf("exit %d stdout %q stderr %q; want exit %d stdout containing %q and stderr containing %q", code, out, errOut, tc.code, tc.stdout, tc.refusal)
			}
			select {
			case got := <-calls:
				if got != tc.want {
					t.Errorf("broker got %+v, want %+v", got, tc.want)
				}
			default:
				t.Errorf("broker saw no call, want %+v", tc.want)
			}
		})
	}
}

// A GitHub App secret's policy row is claimed by the person or group its owner tag names, so the
// create that writes the secret takes --owner and the policy store owns every other field.
func TestSecretCreateGitHubAppTakesOwnerAndRefusesTheOtherPolicyTags(t *testing.T) {
	for _, kind := range []string{"github-app", "github-app-kms"} {
		t.Run(kind, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				args []string
				want string
			}{
				{"a policy field the store owns", []string{"--requesters", "ada@example.com"}, "agent-secrets policy propose"},
				{"another policy field", []string{"--max-grant", "1h"}, "agent-secrets policy propose"},
				{"a shared owner", []string{"--owner", "shared"}, "never shared"},
				{"no owner at all", []string{"--tier", "agent"}, "--owner and --tier are required"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var errOut strings.Builder
					args := append([]string{"github.ada.widgets", "--type", kind, "--github-owners", "acme-org"}, tc.args...)
					code := cmdSecretCreate(secretstore.WriterOptions{}, args, io.Discard, &errOut)
					if code == 0 || !strings.Contains(errOut.String(), tc.want) {
						t.Fatalf("create %v: exit %d, stderr %q; want a refusal naming %q", tc.args, code, errOut.String(), tc.want)
					}
				})
			}
			// The control for those refusals: the same create with an owner and a tier and no
			// field the store owns gets past the flag rules, so they refuse what they name and
			// not every App create.
			var errOut strings.Builder
			code := cmdSecretCreate(secretstore.WriterOptions{},
				[]string{"github.ada.widgets", "--type", kind, "--github-owners", "acme-org", "--owner", "ada@example.com", "--tier", "agent"},
				io.Discard, &errOut)
			if strings.Contains(errOut.String(), "agent-secrets policy propose") || strings.Contains(errOut.String(), "are required") {
				t.Fatalf("create with an owner and a tier: exit %d, stderr %q; want no flag refusal", code, errOut.String())
			}
		})
	}
}
