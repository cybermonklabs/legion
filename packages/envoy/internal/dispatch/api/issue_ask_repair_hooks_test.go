//go:build testhooks

package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	handled := handledIssueWakes(t, f, issue.Key)
	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	awaitIssueWake(t, f, issue.Key, handled)
	for _, ask := range asks {
		requireWithdrawn(t, f.handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	}
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	reopener := repairActor("session-reopener")
	reopenWithoutRestoring(t, f, issue.Key, "in_progress", reopener)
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

// An issue that an older build reopened without its asks can get a newer request for a document
// before the repair runs. The repair opens the older request again as it was. The newer one is the
// document's request, so the older one follows no version of it and tells nobody of one.
func TestRepairRestoresAnOlderRequestBesideANewerOneAsItWas(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Two requests", "A spec")
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	older := requestApproval(t, f.handler, issue.PrimaryArtifactID).ID
	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	reopenWithoutRestoring(t, f, issue.Key, "in_progress", repairActor("session-reopener"))
	uploadDocument(t, f.handler, "/api/v1/issues/"+issue.Key, "spec.md", "# Revised\n\nTwo.\n")
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	newer := requestApproval(t, f.handler, issue.PrimaryArtifactID).ID
	if newer == older {
		t.Fatalf("the second request handed %s back, want a request of its own beside the closed one", older)
	}

	if repair := repairNow(t, f); repair.Restored != 1 || repair.LeftResolved != 0 {
		t.Fatalf("repair = %+v, want one request restored", repair)
	}

	for ask, version := range map[string]int{older: 1, newer: 2} {
		if state := readBlockAsk(t, f.handler, ask).State; state != "open" {
			t.Errorf("the request for version %d is %s after the repair, want open", version, state)
		}
		if got := readCarriedAsk(t, f.handler, ask).Approval; got.Version != version || got.RequestedVersion != version {
			t.Errorf("the request for version %d is at version %d and asks about %d after the repair", version, got.Version, got.RequestedVersion)
		}
		if edits := askEventCount(t, f.database, ask, "ask.edited"); edits != 0 {
			t.Errorf("the request for version %d has %d ask.edited events after the repair, want none", version, edits)
		}
	}
}
