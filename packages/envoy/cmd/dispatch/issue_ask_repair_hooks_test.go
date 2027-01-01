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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestTheFirstLeasedIssueAskRepairLogsNoDocumentText(t *testing.T) {
	const address = "person-7@example.com"
	ctx := poolguard.WithTransactionTracking(context.Background())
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
	deps := core.Deps{Store: database, Docs: documents, Events: broker}
	_, refusal := documents.Text(ctx, document)
	if !errors.Is(refusal, docs.ErrDocNewerContent) || !strings.Contains(refusal.Error(), address) {
		t.Fatalf("document read returned %v, want the full refusal quoting the stored value", refusal)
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
	if err := database.Pool.QueryRow(ctx, `select state from asks where id = $1::uuid`, ask).Scan(&state); err != nil || state != "open" {
		t.Fatalf("the refused leased repair left state=%q err=%v, want the ask left open", state, err)
	}
}
