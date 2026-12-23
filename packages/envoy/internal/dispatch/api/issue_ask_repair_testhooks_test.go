//go:build testhooks

package api

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// An open issue still holding the asks its close withdrew - reopened by a release older than the
// restoration - gets them back, credited to the actor of the event that reopened it, not to a
// later editor.
func TestRepairRestoresTheWithdrawnAsksOfAnIssueReopenedWithoutRestoring(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Reopened by an older release", closeDecision)
	awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		createSessionAsk(t, f.handler, issue.Key, "Which region?"),
	}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	for _, ask := range asks {
		requireWithdrawn(t, f.handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	}
	// The close's writes leave the spec's settlement armed, and a settlement armed before a reopen
	// outlives the reopen's close of the room and loads the room again (docs' settlement.take), so
	// it runs here, before the reopen whose close awaitIssueRoomsClosed waits for.
	// That re-warm is the product's design (settlement.take's own comment), not a defect.
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	reopener := repairActor("session-reopener")
	reopenWithoutRestoring(t, f, issue.Key, "in_progress", reopener)
	// A later edit of the reopened issue is no reopen.
	appendIssueEvent(t, f, issue.Key, "issue.updated", "in_progress", model.Actor{Kind: "user", ID: "bob"})
	opened := map[string]int{}
	for _, ask := range asks {
		opened[ask] = askEventCount(t, f.database, ask, "ask.opened")
	}

	repair := repairNow(t, f)
	if repair.Restored != len(asks) || repair.Withdrawn != 0 {
		t.Fatalf("repair = %+v, want %d restored and none withdrawn", repair, len(asks))
	}
	for _, ask := range asks {
		if got := readBlockAsk(t, f.handler, ask); got.State != "open" || got.Resolution != nil || got.Answer != nil {
			t.Fatalf("restored ask %s = %s %#v, want open with no record", ask, got.State, got.Resolution)
		}
		if count := askEventCount(t, f.database, ask, "ask.opened"); count != opened[ask]+1 {
			t.Fatalf("ask %s has %d ask.opened events, want %d", ask, count, opened[ask]+1)
		}
		if actor := latestAskEventActor(t, f.database, ask, "ask.opened"); !reflect.DeepEqual(actor, reopener) {
			t.Fatalf("restoration of %s credited to %#v, want the reopener %#v", ask, actor, reopener)
		}
	}
	if got, want := openAskIDs(readIssueDetail(t, f.handler, issue.Key)), sorted(asks); !reflect.DeepEqual(got, want) {
		t.Fatalf("open asks after the repair = %v, want %v", got, want)
	}
	requireLiveText(t, f.handler, issue.PrimaryArtifactID, `#close-decision state="open"`)

	// The restoration writes no block on a fleet of one build and marks
	// the document owing the settlement that reconciles the restored ask's block, which it arms
	// nothing to run (docs.MarkReopenOwedAskDocuments): the resumption runs it, before the second
	// repair's snapshot, which counts that repair's events alone.
	if err := f.documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	events := eventCount(t, f.database, issue.Key)
	if again := repairNow(t, f); again.Changed() {
		t.Fatalf("second repair = %+v, want nothing changed", again)
	}
	if got := eventCount(t, f.database, issue.Key); got != events {
		t.Fatalf("the second repair appended %d events", got-events)
	}
}

// awaitIssueRoomsClosed waits for this process to hold no room of issue's documents: the close or
// reopen just committed reaches this process from its commit (migration 20261101181500's trigger
// and the room-sync lane the fixture runs, runDocumentRoomSync), and that lane closes every room
// the issue's documents held, storing what each had taken first (setRoomIssueOpen, then
// closeRoomForIssue in internal/dispatch/docs/service.go). Nothing here loads one again meanwhile
// (a settlement armed before a reopen would, once the reopen has closed its room: docs'
// settlement.take; so a caller whose own writes armed one settles the issue's documents first),
// and the fixture's rooms never idle out (repairRoomsNeverIdleOut), so that close is the only way
// the rooms empty: a close or reopen that closed none of them fails here by name, with the issue's
// documents and the rooms still resident when the wait gave up, rather than passing once ygo's
// idle sweep evicted them. Its one bound is the test binary's deadline (testwait.Until): a room
// sync a loaded machine runs late still ends the wait.
func awaitIssueRoomsClosed(t *testing.T, f repairFixture, issue string) {
	t.Helper()
	rows, err := f.database.Pool.Query(poolguard.WithTransactionTracking(context.Background()),
		`select id::text from artifacts where issue_key = $1 and kind = 'doc'`, issue)
	if err != nil {
		t.Fatalf("list the documents of %s: %v", issue, err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the documents of %s: %v", issue, err)
	}
	testwait.Until(t, fmt.Sprintf("every room of %s's documents %v to leave residency (the rooms resident)", issue, documents), func() ([]string, bool) {
		resident := f.documents.ResidentRooms()
		return resident, !slices.ContainsFunc(documents, func(document string) bool { return slices.Contains(resident, document) })
	})
}

// unreadableRepairFixture leaves a closed issue with an open ask and an unreadable stored enum.
func unreadableRepairFixture(t *testing.T, address string) (repairFixture, string, string) {
	t.Helper()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, f.database)
	issue := createInteractionIssue(t, f.handler, "PRIV", "Repair an unreadable document", "Before.\n")
	askID := createSessionAsk(t, f.handler, issue.Key, "Which region?")
	corruptDocument(t, f.database, f.deps, issue.PrimaryArtifactID, func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			callout := crdt.NewYXmlElement("callout")
			fragment.InsertElement(transaction, len(fragment.Children()), callout)
			callout.SetAttributeValue(transaction, pmdoc.BlockIDAttr, "repair-private-value")
			callout.SetAttributeValue(transaction, "kind", address)
			callout.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
			return nil
		})
	})
	closer := model.Actor{Kind: "user", ID: "alice"}
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	return f, issue.Key, askID
}

// A real closed-issue sweep preserves its document refusal for the caller, but neither the
// per-issue log nor the interval's joined-error log may contain the refused enum value.
//
//nolint:paralleltest // captureLogs replaces the default logger through logtest.SetDefault.
func TestAnAskRepairRefusalIsLoggedWithoutDocumentText(t *testing.T) {
	const address = "person-7@example.com"
	ctx := context.Background()
	f, issueKey, askID := unreadableRepairFixture(t, address)

	if _, err := RepairIssueAsks(ctx, f.deps, nil); !errors.Is(err, docs.ErrDocNewerContent) || !strings.Contains(err.Error(), address) {
		t.Fatalf("repair returned %v, want the full newer-content refusal quoting the stored value", err)
	}
	logs := captureLogs(t)
	since, retry := f.served.repairIssueAsksOnTick(ctx, nil, nil)
	if since == nil || !slices.Equal(retry, []string{issueKey}) {
		t.Fatalf("the failed interval returned since=%v retry=%v, want its window and the unreadable issue", since, retry)
	}
	for _, line := range []struct{ message, attribute string }{
		{"dispatch: repair the asks of an issue", "error"},
		{"dispatch: repair the asks of closed and reopened issues", "error.refusal"},
	} {
		message := line.message
		lines := logs.Lines(message)
		if strings.Count(lines, "\n") != 1 {
			t.Fatalf("repair log for %q = %q, want one record; all logs:\n%s", message, lines, logs.String())
		}
		if strings.Contains(lines, address) {
			t.Errorf("repair log for %q contains document text:\n%s", message, lines)
		}
		if want := fmt.Sprintf("%s=%q", line.attribute, pmdoc.ErrUnknownElement.Error()); !strings.Contains(lines, want) {
			t.Errorf("repair log for %q = %q, want the refusal class %s", message, lines, want)
		}
	}
	if ask := readBlockAsk(t, f.handler, askID); ask.State != "open" {
		t.Fatalf("the refused repair left the ask %s, want its original open state", ask.State)
	}
}

// expireRepairOnFailure advances only the repair's clock, synchronously after its first refusal.
// The next issue is therefore still unvisited when the pass's deadline is reached.
type expireRepairOnFailure struct {
	*logtest.Recorder
	clock *clocktest.Fake
	issue string
}

func (h *expireRepairOnFailure) Handle(ctx context.Context, record slog.Record) error {
	if err := h.Recorder.Handle(ctx, record); err != nil {
		return err
	}
	if record.Message == "dispatch: repair the asks of an issue" {
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key == "issue" && attribute.Value.String() == h.issue {
				h.clock.Advance(issueAskRepairTimeout)
			}
			return true
		})
	}
	return nil
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestAnAskRepairDeadlineKeepsItsRefusalAndDeadlineInTheLog(t *testing.T) {
	const address = "person-7@example.com"
	f, unreadable, _ := unreadableRepairFixture(t, address)
	// Both issues have open asks, so the repair visits them in key order: PRIV before ZZZZ.
	next := createInteractionIssue(t, f.handler, "ZZZZ", "Not reached before the deadline", "Before.\n")
	nextAsk := createSessionAsk(t, f.handler, next.Key, "Should this remain open?")
	closer := model.Actor{Kind: "user", ID: "alice"}
	closeWithoutWithdrawing(t, f, next.Key, &closer, time.Now().Add(-time.Hour))
	fake := clocktest.New(time.Now())
	recorded := &logtest.Recorder{}
	logtest.SetDefault(t, &expireRepairOnFailure{Recorder: recorded, clock: fake, issue: unreadable})
	deps := f.deps
	deps.Clock = fake
	served := &server{deps: deps}
	since, retry := served.repairIssueAsksOnTick(context.Background(), nil, nil)
	if since == nil || !slices.Equal(retry, []string{unreadable, next.Key}) {
		t.Fatalf("the expired pass returned since=%v retry=%v, want the refused and unvisited issues", since, retry)
	}
	var joined slog.Value
	count := 0
	for _, record := range recorded.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("repair message contains document text: %q", record.Message)
		}
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("repair field %s contains document text: %s", attribute.Key, attribute.Value)
			}
			if record.Message == "dispatch: repair the asks of closed and reopened issues" && attribute.Key == "error" {
				joined = attribute.Value
				count++
			}
			return true
		})
	}
	if count != 1 {
		t.Fatalf("logged %d joined repair errors, want one", count)
	}
	fields := map[string]string{}
	if joined.Kind() == slog.KindGroup {
		for _, attribute := range joined.Group() {
			fields[attribute.Key] = attribute.Value.String()
		}
	} else {
		fields["refusal"] = joined.String()
	}
	if got := fields["refusal"]; got != pmdoc.ErrUnknownElement.Error() {
		t.Errorf("joined repair log omits document refusal: %s", joined)
	}
	if !strings.Contains(fields["sentinel"], context.DeadlineExceeded.Error()) {
		t.Errorf("joined repair log omits pass deadline: %s", joined)
	}
	if ask := readBlockAsk(t, f.handler, nextAsk); ask.State != "open" {
		t.Fatalf("the unvisited ask is %s, want open", ask.State)
	}
}
