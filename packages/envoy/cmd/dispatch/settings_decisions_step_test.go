package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// kept for one release: decisions-step
var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_DECISIONS_STEP_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_DECISIONS_STEP_INTERVAL"
		if boot := resolveWith(t, map[string]string{}); boot.DecisionsStepInterval != 0 {
			t.Errorf("%s unset: setting = %v, want the production default 0", name, boot.DecisionsStepInterval)
		} else if got := decisionsStepInterval(boot); got != 30*time.Second {
			t.Errorf("%s unset: startStoreLoops would tick every %v, want 30s", name, got)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "100ms"})
		if boot.DecisionsStepInterval != 100*time.Millisecond {
			t.Errorf("%s: setting = %v, want 100ms", name, boot.DecisionsStepInterval)
		}
		if got := decisionsStepInterval(boot); got != 100*time.Millisecond {
			t.Errorf("%s: startStoreLoops would tick every %v, want 100ms", name, got)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required")

		database := storetest.Open(t)
		step := docs.NewDecisionStep(database, buildCommit, nil)
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			step.Run(ctx, boot.DecisionsStepInterval)
			close(stopped)
		}()
		defer func() { cancel(); <-stopped }()
		deadline := time.Now().Add(10 * time.Second)
		for step.Owed() == nil {
			if time.Now().After(deadline) {
				t.Fatal("the decisions step did not count its first tick")
			}
			time.Sleep(10 * time.Millisecond)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee, gated_steps) values ('FAST', 'FAST', 'alice', '{decisions,spec}')`); err != nil {
			t.Fatal(err)
		}
		key := "FAST"
		if _, err := events.NewBroker().Append(ctx, tx, model.Event{
			ProjectKey: &key, Type: "project.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]string{"key": key},
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for deadline = time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if owed := step.Owed(); owed != nil && owed.GatedStepsLists == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the decisions step did not count the project within 10s with the 100ms interval")
			}
		}
	},
})
