//go:build testhooks

package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestRepairIssueAsksAtBootLogsNoDocumentText(t *testing.T) {
	// Not parallel: it replaces the default logger with logtest.SetDefault.
	const address = "person-7@example.com"
	ctx := store.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	broker, ask := seedClosedBootRepair(t, ctx, database)
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('TEST-1', 'TEST', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&document); err != nil {
		t.Fatalf("seed the stored document: %v", err)
	}
	// The artifact row needs a stored Yjs document before the crafted update can read it.
	tree, err := pmdoc.Parse("Before.\n")
	if err != nil {
		t.Fatalf("parse the initial document: %v", err)
	}
	stored := crdt.New()
	fragment := stored.GetXmlFragment("prosemirror")
	if err := stored.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatalf("write the initial document: %v", err)
	}
	if _, err := docs.NewPgVersioned(database).AppendUpdate(ctx, document, crdt.EncodeStateAsUpdateV1(stored, nil)); err != nil {
		t.Fatalf("store the initial document: %v", err)
	}
	if err := docs.AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		callout := crdt.NewYXmlElement("callout")
		fragment.InsertElement(transaction, 0, callout)
		callout.SetAttributeValue(transaction, pmdoc.BlockIDAttr, "boot-private-value")
		callout.SetAttributeValue(transaction, "kind", address)
		callout.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
		return nil
	}); err != nil {
		t.Fatalf("store the private enum value: %v", err)
	}
	documents := docs.New(docs.Deps{Store: database, Events: broker, Settle: time.Hour})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	deps := api.Deps{Store: database, Docs: documents, Events: broker}
	if _, err := api.RepairIssueAsks(ctx, deps, nil); !errors.Is(err, docs.ErrDocNewerContent) || !strings.Contains(err.Error(), address) {
		t.Fatalf("repair returned %v, want the full refusal quoting the stored value", err)
	}
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	repairIssueAsks(ctx, deps, time.Hour)
	boot := 0
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("boot message contains document text: %q", record.Message)
		}
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("boot log contains document text in %s: %s", attribute.Key, attribute.Value)
			}
			if record.Message == "dispatch: repair the asks of closed and reopened issues" && attribute.Key == "error" {
				boot++
				class := ""
				if attribute.Value.Kind() == slog.KindGroup {
					for _, field := range attribute.Value.Group() {
						if field.Key == "refusal" {
							class = field.Value.String()
						}
					}
				}
				if class != pmdoc.ErrUnknownElement.Error() {
					t.Errorf("boot repair log omits refusal class: %s", attribute.Value)
				}
			}
			return true
		})
	}
	if boot != 1 {
		t.Errorf("logged %d boot repair errors, want one", boot)
	}
	var state string
	if err := database.Pool.QueryRow(ctx, `select state from asks where id = $1::uuid`, ask).Scan(&state); err != nil || state != "open" {
		t.Fatalf("the refused boot repair left state=%q err=%v, want the ask left open", state, err)
	}
}
