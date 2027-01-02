package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// routeCapabilityModels are the gateway's openai-chat models whose answers to the probe calls
// testdata/route-capability holds, recorded through the model gateway on 2027-01-02.
var routeCapabilityModels = []string{"kimi-k3.1-pro", "gemini-4-neon"}

// TestRouteToolChangeCapability replays the gateway's recorded answers to the three probe calls
// on Kimi K3.1 Pro and Gemini 4 Neon over openai-chat: each calls get_weather when unrestricted,
// calls no tool under tool_choice none, and answers allowed_tools with HTTP 400, so neither route
// takes tool changes. Control allowlist-from-none-only: a classifier that reads the none call
// alone calls both routes capable.
func TestRouteToolChangeCapability(t *testing.T) {
	t.Parallel()
	for _, id := range routeCapabilityModels {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var body struct {
					Model      string          `json:"model"`
					ToolChoice json.RawMessage `json:"tool_choice"`
				}
				if err := json.Unmarshal(raw, &body); err != nil || body.Model != id || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					t.Errorf("the recorded gateway got a request to %s it holds no answer for: %s", r.URL.Path, raw)
					http.Error(w, "no recorded answer", http.StatusTeapot)
					return
				}
				probe := "unrestricted"
				switch choice := bytes.TrimSpace(body.ToolChoice); {
				case bytes.Equal(choice, []byte(`"none"`)):
					probe = "none"
				case bytes.Contains(choice, []byte(`"allowed_tools"`)):
					probe = "allowlist"
				case len(choice) != 0 && !bytes.Equal(choice, []byte(`"auto"`)):
					t.Errorf("the recorded gateway got tool_choice %s, which no probe sends", choice)
					http.Error(w, "no recorded answer", http.StatusTeapot)
					return
				}
				status, contentType, reply := routeFixture(t, id, probe)
				w.Header().Set("Content-Type", contentType)
				w.WriteHeader(status)
				_, _ = w.Write(reply)
			}))
			t.Cleanup(server.Close)
			model := Model{ID: id, Endpoint: Endpoint{Kind: OpenAIChat, BaseURL: server.URL + "/v1",
				Token: func(context.Context) (string, error) { return "standin-token", nil }}}
			req := probeRequest(model, runnerTime(t))
			req.base = fixtureBase(t)
			probe, err := probeToolChanges(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			checkRouteProbe(t, probe)
		})
	}
}

// checkRouteProbe holds a probe of Kimi K3.1 Pro or Gemini 4 Neon to what the gateway answers.
func checkRouteProbe(t *testing.T, p ToolChangeProbe) {
	t.Helper()
	if p.Unrestricted.Fault != "" || !slices.Contains(p.Unrestricted.Called, ProbeTool) {
		t.Errorf("the unrestricted call answered %q; want a call of %s", fmt.Sprintf("%+v", p.Unrestricted), ProbeTool)
	}
	if p.None.Fault != "" || len(p.None.Called) != 0 {
		t.Errorf("the tool_choice none call answered %q; want a reply that calls no tool", fmt.Sprintf("%+v", p.None))
	}
	if p.Allowlist.Status != http.StatusBadRequest {
		t.Errorf("the allowed_tools call answered %q; want the route to reject it with HTTP 400", fmt.Sprintf("%+v", p.Allowlist))
	}
	if p.ToolChanges() {
		t.Errorf("the route is classified as allowlist-capable from %q; want no tool changes", fmt.Sprintf("%+v", p))
	}
}

func routeFixture(t *testing.T, model, probe string) (int, string, []byte) {
	data, err := os.ReadFile(filepath.Join("testdata", "route-capability", model, probe+".txt"))
	if err != nil {
		t.Error(err)
		return http.StatusTeapot, "text/plain", nil
	}
	head, body, _ := bytes.Cut(data, []byte("\n\n"))
	status, contentType := 0, ""
	for line := range strings.SplitSeq(string(head), "\n") {
		switch key, value, _ := strings.Cut(line, ": "); key {
		case "status":
			status, _ = strconv.Atoi(value)
		case "content-type":
			contentType = value
		}
	}
	if status == 0 {
		t.Errorf("fixture %s/%s names no status", model, probe)
		return http.StatusTeapot, "text/plain", nil
	}
	return status, contentType, body
}
