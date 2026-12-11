package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cmd/intake-hooks/internal/hookstest"
	"github.com/sjawhar/envoy/internal/intake/hooks"
)

const (
	receiverURL = "https://receiver.example.invalid/webhook/github"
	relayURL    = "https://relay.example.invalid/webhook/github"
	// fixtureCredential is the value the tests lend the inventory as its
	// GitHub credential; it reaches only the local fake GitHub.
	fixtureCredential = "fixture-credential"
)

// credentialEnv is the environment that lends fixtureCredential.
func credentialEnv() []string {
	return []string{"GITHUB_TOKEN" + "=" + fixtureCredential}
}

func inventoryServer(t *testing.T, refuse string, observe func(*http.Request)) *httptest.Server {
	t.Helper()
	handler, err := hookstest.Handler(os.DirFS("testdata"), refuse)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if observe != nil {
			observe(r)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func inventoryArgs(api string) []string {
	return []string{"-api", api, "-repo", "octocat/Hello-World", "-repo", "octocat/Spoon-Knife", "-org", "octocat"}
}

func printedHooks(t *testing.T, stdout *bytes.Buffer) hooks.List {
	t.Helper()
	list, err := hooks.Parse(stdout.Bytes())
	if err != nil {
		t.Fatalf("the printed list does not load: %v; output: %s", err, stdout)
	}
	return list
}

func TestTheInventoryReadsEveryPageOfEachHookList(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	seen := map[string]bool{}
	server := inventoryServer(t, "", func(r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+fixtureCredential {
			t.Errorf("request credential = %q, want the lent test credential", got)
		}
		mu.Lock()
		defer mu.Unlock()
		seen[r.URL.Path+"?"+r.URL.Query().Get("page")] = true
	})
	var stdout, stderr bytes.Buffer
	args := append(inventoryArgs(server.URL), "-receiver", receiverURL, "-relay", relayURL)
	if status := run(args, credentialEnv(), &stdout, &stderr); status != 0 {
		t.Fatalf("inventory exited %d: %s", status, &stderr)
	}
	list := printedHooks(t, &stdout)
	if len(list) != 2 {
		t.Fatalf("matching hooks = %v, want the repository's second-page hook and the organization hook", list)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, target := range []string{"/repos/octocat/Hello-World/hooks?", "/repositories/1300192/hooks?2", "/repos/octocat/Spoon-Knife/hooks?", "/orgs/octocat/hooks?"} {
		if !seen[target] {
			t.Errorf("GitHub received no read of %s; reads: %v", target, seen)
		}
	}
}

func TestTheInventoryKeepsOnlyHooksThatDeliverToIntake(t *testing.T) {
	t.Parallel()
	server := inventoryServer(t, "", nil)
	for _, tc := range []struct {
		name  string
		flags []string
		want  hooks.List
	}{
		{"receiver", []string{"-receiver", receiverURL}, hooks.List{{Kind: hooks.Repository, Owner: "octocat/Hello-World", ID: "12345678"}}},
		{"relay", []string{"-relay", relayURL}, hooks.List{{Kind: hooks.Organization, Owner: "octocat", ID: "1"}}},
		{"both", []string{"-receiver", receiverURL, "-relay", relayURL}, hooks.List{{Kind: hooks.Repository, Owner: "octocat/Hello-World", ID: "12345678"}, {Kind: hooks.Organization, Owner: "octocat", ID: "1"}}},
		{"different path", []string{"-receiver", receiverURL + "/other"}, hooks.List{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if status := run(append(inventoryArgs(server.URL), tc.flags...), nil, &stdout, &stderr); status != 0 {
				t.Fatalf("inventory exited %d: %s", status, &stderr)
			}
			if got := printedHooks(t, &stdout); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("matching hooks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestARefusedHookReadFailsNamingThePermissionAndPrintsNoList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		refuse     string
		permission string
	}{
		{"repository", "octocat/Spoon-Knife", "repository_hooks=read"},
		{"organization", "octocat", "organization_hooks=read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := inventoryServer(t, tc.refuse, nil)
			var stdout, stderr bytes.Buffer
			args := append(inventoryArgs(server.URL), "-receiver", receiverURL, "-relay", relayURL)
			if status := run(args, credentialEnv(), &stdout, &stderr); status == 0 {
				t.Fatalf("the inventory reported success after GitHub refused a %s read", tc.name)
			}
			if stdout.Len() != 0 {
				t.Fatalf("a refused inventory printed a partial hook list: %s", &stdout)
			}
			if !strings.Contains(stderr.String(), tc.permission) {
				t.Fatalf("the refusal did not name GitHub's required permission %q: %s", tc.permission, &stderr)
			}
			if strings.Contains(stderr.String(), fixtureCredential) {
				t.Fatal("the refusal printed the lent credential")
			}
		})
	}
}

func TestTheHookListTheInventoryPrintsLoadsInTheProcessor(t *testing.T) {
	t.Parallel()
	server := inventoryServer(t, "", nil)
	var stdout, stderr bytes.Buffer
	args := append(inventoryArgs(server.URL), "-receiver", receiverURL, "-relay", relayURL)
	if status := run(args, nil, &stdout, &stderr); status != 0 {
		t.Fatalf("inventory exited %d: %s", status, &stderr)
	}
	list := printedHooks(t, &stdout)
	if len(list) != 2 {
		t.Fatalf("loaded %d hooks, want 2", len(list))
	}
	for _, hook := range list {
		if hook.AppID != "" || hook.Profile != "" || hook.Kind == hooks.App {
			t.Fatalf("the inventory invented App configuration: %+v", hook)
		}
		if !strings.Contains(stderr.String(), string(hook.Kind)) || !strings.Contains(stderr.String(), hook.Owner) || !strings.Contains(stderr.String(), hook.ID) {
			t.Errorf("the operator's hook summary omits kind, owner or id of %+v: %s", hook, &stderr)
		}
	}
	path := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(path, stdout.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := hooks.Load(path)
	if err != nil || !reflect.DeepEqual(loaded, list) {
		t.Fatalf("load printed hooks file = %v, %v; want %v", loaded, err, list)
	}
}
