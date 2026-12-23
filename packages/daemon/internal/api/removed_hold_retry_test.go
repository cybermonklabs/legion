package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestRemovedHoldRetryDoesNotReadOrMutate(t *testing.T) {
	h, facts, statuses := newArchitectHarness(t, nil, nil)
	const root, issue = "LEGION-208", "LEGION-209"
	seedTree(t, h, root, issue)
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	encoded, err := json.Marshal(map[string]string{
		"grantId":  architect.grant(t),
		"issue":    issue,
		"decision": "retry",
	})
	if err != nil {
		t.Fatal(err)
	}
	before, outbox := readIssue(t, h, issue), outboxRows(t, h, issue)
	if before == nil {
		t.Fatalf("no record for the architect's child %s", issue)
	}
	apiEvents := func() int {
		t.Helper()
		var n int
		if err := h.store.Pool().QueryRow(h.ctx, "select count(*) from processed_events where source = 'api'").Scan(&n); err != nil {
			t.Fatalf("count processed API events: %v", err)
		}
		return n
	}
	events := apiEvents()

	body := bytes.NewReader(encoded)
	req := httptest.NewRequest(http.MethodPost, "/legion/v1/phase/retry", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(pluginContractHeader, strconv.Itoa(ownerActsTaskContract))
	response := httptest.NewRecorder()
	h.handler.ServeHTTP(response, req)

	if read := len(encoded) - body.Len(); read != 0 {
		t.Errorf("phase retry read %d request bytes, want none", read)
	}
	if applied := facts.recorded(); len(applied) != 0 {
		t.Errorf("phase retry applied %#v, want no facts", applied)
	}
	if after := apiEvents(); after != events {
		t.Errorf("processed API events after phase retry = %d, want %d", after, events)
	}
	if after := readIssue(t, h, issue); !reflect.DeepEqual(after, before) {
		t.Errorf("phase retry changed the child from %#v to %#v", before, after)
	}
	if after := outboxRows(t, h, issue); !reflect.DeepEqual(after, outbox) {
		t.Errorf("phase retry changed the child's outbox from %v to %v", outbox, after)
	}
	if len(statuses.writes) != 0 || len(statuses.taken) != 0 {
		t.Errorf("phase retry wrote to Dispatch: status writes %#v, other writes %v", statuses.writes, statuses.taken)
	}
	message := refused(t, response, http.StatusGone, "ROUTE_REMOVED")
	if !strings.Contains(message, "/legion/v1/phase/retry") {
		t.Errorf("removal refusal %q does not name the removed route", message)
	}
	if !strings.Contains(message, "call escalate") || !strings.Contains(message, "the controller then retries the worker") {
		t.Errorf("removal refusal %q does not point at escalate and the controller's retry, which replace the route", message)
	}
}
