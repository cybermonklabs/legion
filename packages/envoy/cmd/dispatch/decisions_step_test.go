package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestHealthzAnswersWhatTheDecisionsStepOwes(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	var logged logtest.Buffer
	step := docs.NewDecisionStep(database, "c0ffee", slog.New(slog.NewTextHandler(&logged, nil)))
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, step, issuers{}, nil)
	probe := func() map[string]any {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health map[string]any
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			t.Fatalf("decode /healthz: %v", err)
		}
		return health
	}
	owed := func(stage string) float64 {
		t.Helper()
		health := probe()
		member, ok := health["decisions_step_owed"].(float64)
		if !ok {
			t.Fatalf("%s: /healthz answers decisions_step_owed %#v, want one number, the total the step's last pass counted", stage, health["decisions_step_owed"])
		}
		t.Logf("%s: decisions_step_owed %v", stage, member)
		return member
	}
	countLine := func(stage, want string) {
		t.Helper()
		for _, line := range strings.Split(logged.String(), "\n") {
			if strings.Contains(line, `msg="dispatch: decisions step counted what it owes"`) && strings.Contains(line, want) {
				return
			}
		}
		t.Errorf("%s: the step logged no count holding %q:\n%s", stage, want, logged.String())
	}

	if member, present := probe()["decisions_step_owed"]; present {
		t.Fatalf("/healthz answers decisions_step_owed %v before the step has run a pass, want the member absent", member)
	}

	if err := step.Boot(ctx); err != nil {
		t.Fatalf("run the step's boot pass: %v", err)
	}
	if member, present := probe()["decisions_step_owed"]; present {
		t.Fatalf("/healthz answers decisions_step_owed %v after the step's boot pass, which counts nothing, want the member absent until its first tick", member)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("run the step's first tick: %v", err)
	}
	if empty := owed("after a tick over a database with nothing owed"); empty != 0 {
		t.Errorf("after a tick over a database with nothing owed, decisions_step_owed = %v, want 0", empty)
	}
	countLine("after the first tick", "owed=0 decisions_documents=0 answers_left_spec=0 gated_steps_lists=0 commit=c0ffee")

	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DEC', 'Decided', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values ('DEC-1', 'DEC', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('DEC-1', 'DEC', 'decisions-md', 'decisions.md', 'doc', '{"kind":"user","id":"alice"}')
	`); err != nil {
		t.Fatalf("store a decisions document: %v", err)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("run a tick of the step: %v", err)
	}
	if standing := owed("after a pass over one decisions document"); standing != 1 {
		t.Errorf("decisions_step_owed = %v, want 1, the one decisions document", standing)
	}
	countLine("after the decisions document", "owed=1 decisions_documents=1 answers_left_spec=0 gated_steps_lists=0 commit=c0ffee")
}
