package main

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
)

// conversationFrameOriginsReachTheRouter hands DISPATCH_CONVERSATION_FRAME_ORIGINS, through the
// settings read alone, to the router: an issue's conversation page names the two sites, in the
// order given, and no X-Frame-Options, while another issue page still refuses every frame; unset,
// the conversation page carries no frame protection; an http entry is refused by its position.
func conversationFrameOriginsReachTheRouter(t *testing.T) {
	t.Helper()
	webDist := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDist, "index.html"), []byte("<!doctype html><script>window.dispatchBoot = 1;</script>"), 0o600); err != nil {
		t.Fatalf("write the dashboard page: %v", err)
	}
	type frame struct{ policy, options []string }
	framing := func(boot bootConfig, path string) frame {
		t.Helper()
		response := httptest.NewRecorder()
		routerFor(t, boot, routes.AppContextOptions{WebDistDir: webDist}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s, want the dashboard page", path, response.Code, response.Body.String())
		}
		return frame{response.Header().Values("Content-Security-Policy"), response.Header().Values("X-Frame-Options")}
	}
	sites := resolveWith(t, map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": " https://evals.example , https://dashboards.example "})
	if want := []string{"https://evals.example", "https://dashboards.example"}; !slices.Equal(sites.ConversationFrameOrigins, want) {
		t.Fatalf("ConversationFrameOrigins = %q, want %q", sites.ConversationFrameOrigins, want)
	}
	unset := resolveWith(t, map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": " "})
	if unset.ConversationFrameOrigins != nil {
		t.Fatalf("a blank DISPATCH_CONVERSATION_FRAME_ORIGINS: ConversationFrameOrigins = %q, want none", unset.ConversationFrameOrigins)
	}
	for _, row := range []struct {
		what string
		boot bootConfig
		path string
		want frame
	}{
		{"the conversation page with two sites", sites, "/issues/ACME-1/conversation",
			frame{[]string{"frame-ancestors https://evals.example https://dashboards.example"}, nil}},
		{"another issue page with two sites", sites, "/issues/ACME-1",
			frame{[]string{"frame-ancestors 'none'"}, []string{"DENY"}}},
		{"the conversation page with none", unset, "/issues/ACME-1/conversation", frame{}},
		{"another issue page with none", unset, "/issues/ACME-1",
			frame{[]string{"frame-ancestors 'none'"}, []string{"DENY"}}},
	} {
		if got := framing(row.boot, row.path); !slices.Equal(got.policy, row.want.policy) || !slices.Equal(got.options, row.want.options) {
			t.Errorf("%s (GET %s): Content-Security-Policy %q, X-Frame-Options %q; want %q and %q", row.what, row.path, got.policy, got.options, row.want.policy, row.want.options)
		}
	}
	refusedWith(t, map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://evals.example,http://dashboards.example"},
		"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 2 of 2: http://dashboards.example is not an https origin")
}

// TestConversationFrameOriginsAreRefusedAtBoot: the server refuses to start, naming the setting and
// the entry, on a DISPATCH_CONVERSATION_FRAME_ORIGINS entry that is not an https origin (an http
// one, one with a path, a wildcard, an empty entry, one carrying a user and a query, which it does
// not echo) and on one on the host name, at any port, of one of Dispatch's own addresses: the
// canonical origin, a served address, a former address and a proof origin. The control: two https
// sites on host names of their own beside each kind of Dispatch's own address start the server,
// and so does the setting unset.
func TestConversationFrameOriginsAreRefusedAtBoot(t *testing.T) {
	t.Parallel()
	const canonical = "https://a.example.test"
	for _, row := range []struct {
		name   string
		values map[string]string
		naming string
	}{
		{"an http site", map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://evals.example,http://dashboards.example"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 2 of 2: http://dashboards.example is not an https origin"},
		{"a site with a path", map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://evals.example/panel"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 1 of 1: must be an absolute http or https URL with no path"},
		{"a wildcard site", map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://*.example"},
			`DISPATCH_CONVERSATION_FRAME_ORIGINS entry 1 of 1: host label "*" is not a lowercase DNS label`},
		{"an empty entry", map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://evals.example, ,https://dashboards.example"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 2 of 3 is empty"},
		{"a site carrying a user and a query", map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://reader-name@evals.example/?topic=querytext"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 1 of 1: must be an absolute http or https URL with no path, user, query or fragment"},
		{"the canonical origin's host name at another port", map[string]string{"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://evals.example,https://a.example.test:8443"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 2 of 2: its host name a.example.test is DISPATCH_SERVER_URL's"},
		{"a served address's host name", map[string]string{"DISPATCH_SERVED_ORIGINS": "https://b.example.test", "DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://b.example.test"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 1 of 1: its host name b.example.test is DISPATCH_SERVED_ORIGINS entry 1's"},
		{"a former address's host name at another port", map[string]string{"DISPATCH_FORMER_ORIGINS": "https://old.example.test", "DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://old.example.test:9443"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 1 of 1: its host name old.example.test is DISPATCH_FORMER_ORIGINS entry 1's"},
		{"a proof origin's host name", map[string]string{"DISPATCH_PROOF_ORIGINS": "https://proof.example.test", "DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://proof.example.test"},
			"DISPATCH_CONVERSATION_FRAME_ORIGINS entry 1 of 1: its host name proof.example.test is that of the proof origin https://proof.example.test"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			values := maps.Clone(row.values)
			values["DISPATCH_SERVER_URL"] = canonical
			err := bootRefusal(t, bootEnvironment(values))
			if err == nil || !strings.Contains(err.Error(), row.naming) || strings.Contains(err.Error(), "reader-name") || strings.Contains(err.Error(), "querytext") {
				t.Errorf("the server's start: %v, want a refusal saying %q that echoes no user or query", err, row.naming)
			}
		})
	}
	for name, values := range map[string]map[string]string{
		"two sites beside each kind of Dispatch's own address": {
			"DISPATCH_SERVER_URL":                 canonical,
			"DISPATCH_PROOF_ORIGINS":              "https://proof.example.test",
			"DISPATCH_SERVED_ORIGINS":             "https://b.example.test",
			"DISPATCH_FORMER_ORIGINS":             "https://old.example.test",
			"DISPATCH_CONVERSATION_FRAME_ORIGINS": "https://evals.example,https://dashboards.example",
		},
		"the setting unset": {"DISPATCH_SERVER_URL": canonical},
	} {
		if err := bootRefusal(t, bootEnvironment(values)); err != nil {
			t.Errorf("%s: %v, want the server started", name, err)
		}
	}
}
