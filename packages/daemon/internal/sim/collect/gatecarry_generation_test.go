package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestCarriedGateStepsBelongToTheRootGenerationAtTheReach(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	event := func(seq int, clock, status string) string {
		return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T%sZ","payload":{"key":"ACME-1","project":"ACME","status":%q,"rank":"a0","priority":1,"labels":["legion"],"repo":"acme/repo-1","blocked_by":[],"parent":null,"changed":["status"]}}`, 100+seq, seq, clock, status)
	}
	events := "[" + strings.Join([]string{event(1, "07:00:00", "todo"), event(2, "07:45:00", "backlog"), event(3, "08:00:00", "todo")}, ",") + "]"
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.dispatch.record(r)
		if r.URL.Path == "/api/v1/issues/ACME-1/events" {
			fmt.Fprint(w, events)
			return
		}
		fixture.serveDispatch(t, w, r)
	}))
	t.Cleanup(dispatch.Close)
	register := func(clock, artifact, step string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"workflow: design gate registered","issue":"ACME-1","artifact":%q,"version":1,"open":true,"changes_requested":false,"step":%q,"gated_steps":["spec","criteria"]}`, clock, artifact, step)
	}
	lines := []string{register("07:10:00", "old-spec", "spec"), register("07:20:00", "old-criteria", "criteria"), register("08:10:00", "new-spec", "spec")}
	cfg := fixture.cfg
	cfg.DispatchURL = dispatch.URL
	cfg.GateSteps = []string{"spec", "criteria"}
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "gates.jsonl", strings.Join(lines, "\n")+"\n"))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	content := mustRead(t, filepath.Join(out, carriedGates))
	var kept struct {
		Line json.RawMessage `json:"line"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(content))), &kept); err != nil {
		t.Fatalf("want only current spec registration: %s: %v", content, err)
	}
	if string(kept.Line) != lines[2] {
		t.Errorf("carried an older generation: %s; want %s", kept.Line, lines[2])
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(w.Unreadable, func(in window.UnreadableInput) bool {
		return in.Kind == "gate-history" && in.Subject == "ACME-1" && strings.Contains(in.Detail, "criteria")
	}) {
		t.Errorf("missing current-generation criteria history was not listed: %+v", w.Unreadable)
	}
}
