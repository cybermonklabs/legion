package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func startProductionServer(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{
		Binary: cmdtest.Build(t, "envoy-dispatch"), Env: env, ListedSettingsOnly: true,
	})
	process.waitHealthy(t)
	return process
}

func TestTheProductionServerAnswersARepeatUnderAKeyWithTheFirstAnswer(t *testing.T) {
	t.Parallel()
	process := startProductionServer(t, nil)
	process.createProject(t, "KEYED", "Keyed writes")
	const body = `{"project":"KEYED","title":"Written once","force":true}`
	first := process.send(t, http.MethodPost, "/api/v1/issues", body, asKeyed(dispatchTestLogin, "press-1"))
	if first.status != http.StatusCreated || first.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the first write answered %s, replayed %q, want 201 and no replay", first, first.header.Get(contracts.IdempotencyReplayedHeader))
	}
	for _, key := range []string{"press-1", `"press-1"`} {
		repeat := process.send(t, http.MethodPost, "/api/v1/issues", body, asKeyed(dispatchTestLogin, key))
		if repeat.status != first.status || string(repeat.body) != string(first.body) || repeat.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
			t.Errorf("the repeat under %s answered %s, replayed %q, want the first answer replayed: %s", key, repeat, repeat.header.Get(contracts.IdempotencyReplayedHeader), first)
		}
	}
	var issues []struct {
		Key string `json:"key"`
	}
	listed := process.send(t, http.MethodGet, "/api/v1/issues?project=KEYED", "", asUser(dispatchTestLogin))
	if err := json.Unmarshal(listed.body, &issues); err != nil || len(issues) != 1 {
		t.Errorf("the project holds %d issues (%v), want the one that the first write made: %s", len(issues), err, listed)
	}
}

func TestTheProductionServerAnswersTheNewIssueSettingsOfItsDeployment(t *testing.T) {
	t.Parallel()
	for _, want := range []struct{ Label, Session string }{{}, {"from-the-bar", "sess-1"}} {
		t.Run(fmt.Sprintf("label %q", want.Label), func(t *testing.T) {
			t.Parallel()
			env := map[string]string{}
			if want.Label != "" {
				env["DISPATCH_NEW_ISSUE_LABEL"], env["DISPATCH_NEW_ISSUE_SESSION"] = want.Label, want.Session
			}
			answer := startProductionServer(t, env).send(t, http.MethodGet, "/api/v1/settings/new-issue", "", asUser(dispatchTestLogin))
			got := want
			got.Label, got.Session = "unread", "unread"
			if err := json.Unmarshal(answer.body, &got); err != nil || answer.status != http.StatusOK || got != want {
				t.Errorf("the new-issue settings answered %s (%v), want label %q and session %q", answer, err, want.Label, want.Session)
			}
		})
	}
}
