//go:build testhooks

package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestTheFirstLeasedIssueAskRepairLogsNoDocumentText(t *testing.T) {
	const address = "person-7@example.com"
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	broker, ask := seedClosedBootRepair(t, ctx, database)
	documents := docs.New(docs.Deps{Store: database, Events: broker, Settle: time.Hour})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	deps := core.Deps{Store: database, Docs: documents, Events: broker}
	server := usecases.Of(&core.Server{Deps: deps})
	if repair, _, _, err := server.RepairIssueAsks(ctx, nil, nil); err != nil || repair.Withdrawn != 1 {
		t.Fatalf("the repair of the closed issue = %+v, %v, want its ask withdrawn", repair, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		with document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('TEST-1', 'TEST', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning id
		), saved as (
			insert into artifact_versions (artifact_id, number, markdown)
			select id, number, markdown from document, (values (1, 'Before.'), (2, $1)) as version (number, markdown)
		)
		insert into artifact_reviews (artifact_id, version, state, actor) select id, 1, 'approved', '{"kind":"user","id":"alice"}' from document
	`, ":::callout{#boot-private-value kind=\""+address+"\"}\nAfter.\n:::\n"); err != nil {
		t.Fatalf("seed an approved document whose newest version holds a value that this build does not know: %v", err)
	}
	reopenIssueUnrepaired(t, ctx, database, broker)
	_, _, _, refusal := server.RepairIssueAsks(ctx, nil, nil)
	if !errors.Is(refusal, docs.ErrDocNewerContent) || !strings.Contains(refusal.Error(), address) {
		t.Fatalf("the repair of the reopened issue returned %v, want the full refusal quoting the stored value", refusal)
	}
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("issue ask repair")
	if err != nil {
		t.Fatal(err)
	}
	loop, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		usecases.RunIssueAskRepair(loop, deps, leases, bootRepairRetry, 0)
	}()
	testwait.Eventually(t, "the first leased repair's refusal", func() bool {
		for _, record := range logs.Records() {
			if record.Message == "dispatch: repair the asks of closed and reopened issues" {
				return true
			}
		}
		return false
	})
	cancel()
	testwait.Receive(t, "the refused repair loop to stop", stopped)

	const sharedFailure = "boot repair failed"
	if logBootRepair(ctx, sharedFailure, "boot repair finished", refusal, "changed", 0) {
		t.Error("the refused repair reported success")
	}
	repairs, shared := 0, 0
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("repair message contains document text: %q", record.Message)
		}
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("repair log contains document text in %s: %s", attribute.Key, attribute.Value)
			}
			if (record.Message == "dispatch: repair the asks of closed and reopened issues" || record.Message == sharedFailure) && attribute.Key == "error" {
				if record.Message == sharedFailure {
					shared++
				} else {
					repairs++
				}
				class := ""
				if attribute.Value.Kind() == slog.KindGroup {
					for _, field := range attribute.Value.Group() {
						if field.Key == "refusal" {
							class = field.Value.String()
						}
					}
				}
				if class != pmdoc.ErrUnknownElement.Error() {
					t.Errorf("repair log omits refusal class: %s", attribute.Value)
				}
			}
			return true
		})
	}
	if repairs != 1 || shared != 1 {
		t.Errorf("logged %d leased repair errors and %d shared repair errors, want one of each", repairs, shared)
	}
	var state string
	if err := database.Pool.QueryRow(ctx, `select state from asks where id = $1::uuid`, ask).Scan(&state); err != nil || state != "resolved" {
		t.Fatalf("the refused leased repair left state=%q err=%v, want the ask left withdrawn", state, err)
	}
}

func reopenIssueUnrepaired(t *testing.T, ctx context.Context, database *store.Store, broker *events.Broker) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update issues set status = 'todo', closed_at = null where key = 'TEST-1'`); err != nil {
		t.Fatalf("reopen the issue: %v", err)
	}
	issueKey := "TEST-1"
	if _, err := broker.Append(ctx, tx, model.Event{
		IssueKey: &issueKey, Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.IssueEventPayload{Issue: model.Issue{Key: issueKey, Status: "todo"}},
	}); err != nil {
		t.Fatalf("append the reopen's event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
