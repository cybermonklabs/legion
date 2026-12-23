//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("engine-replay", testEngineReplay) }

func testEngineReplay(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_HOLD_PUBLISH_TYPES=issue.status_changed")
	tap := r.startTap(true)
	issue := createScratchDispatchIssue(t, d.base)
	for _, target := range []string{"todo", "backlog"} {
		status, answer := dispatchAnswerAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]string{"status": target}, asPerson)
		if status != http.StatusOK {
			t.Fatalf("move %s to %s: HTTP %d: %s", issue, target, status, answer)
		}
	}
	read := func(after int64) engineevent.EngineEventsPage {
		t.Helper()
		path := fmt.Sprintf("/api/v2/engine/events?project=LEGION&after=%d", after)
		code, answer := dispatchAnswerWith(t, d.base, http.MethodGet, path, nil, r.token("daemon", "LEGION"))
		if code != http.StatusOK {
			t.Fatalf("replay after %d: HTTP %d: %s", after, code, answer)
		}
		var page engineevent.EngineEventsPage
		if err := json.Unmarshal(answer, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	page := read(0)
	if len(page.Events) != 2 || page.NextAfter != 2 {
		t.Fatalf("replay = %+v, want two status facts through cursor 2", page)
	}
	if later := read(1); len(later.Events) != 1 || later.NextAfter != 2 || string(later.Events[0]) != string(page.Events[1]) {
		t.Fatalf("replay after cursor 1 did not return only the same second fact: %+v", later)
	}
	r.restartDispatch()
	subject := "notifications.dispatch.engine.LEGION." + issue + ".issue.status_changed"
	for i, raw := range page.Events {
		var event engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.IssueKey != issue || event.Mode != "a1" || event.RunEpoch != 1 || event.EventSeq != int64(i)+1 {
			t.Fatalf("unexpected status fact: %s", raw)
		}
		observed := tap.await(subject, event.EventID)
		if observed.EventSeq != event.EventSeq || tap.count(subject, event.EventID) != 1 {
			t.Fatalf("restarted outbox did not deliver %s once at sequence %d: %+v", event.EventID, event.EventSeq, observed)
		}
	}
}
