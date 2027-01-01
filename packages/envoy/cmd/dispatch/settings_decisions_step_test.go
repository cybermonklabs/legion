//go:build testhooks

package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
		boot := resolveWith(t, map[string]string{name: "100ms"})
		if boot.DecisionsStepInterval != 100*time.Millisecond {
			t.Errorf("%s: setting = %v, want 100ms", name, boot.DecisionsStepInterval)
		}
		if got := decisionsStepInterval(boot); got != 100*time.Millisecond {
			t.Errorf("%s: startStoreLoops would tick every %v, want 100ms", name, got)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}

		database := storetest.Open(t)
		step := docs.NewDecisionStep(database, buildCommit, nil)
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			step.Run(ctx, boot.DecisionsStepInterval)
			close(stopped)
		}()
		defer func() { cancel(); <-stopped }()
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the decisions step to count its first tick", func() bool {
			return step.Owed() != nil
		})
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('FAST', 'FAST', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank) values ('FAST-1', 'FAST', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
				values ('FAST-1', 'FAST', 'decisions-md', 'decisions.md', 'doc', '{"kind":"user","id":"alice"}')
		`); err != nil {
			t.Fatal(err)
		}
		key := "FAST"
		if _, err := events.NewBroker().Append(ctx, tx, model.Event{
			ProjectKey: &key, Type: "project.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.ProjectCreatedPayload{Project: model.Project{Key: key}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the decisions step to count the document within 10s with the 100ms interval", func() bool {
			owed := step.Owed()
			return owed != nil && owed.DecisionsDocuments == 1
		})
	},
})
