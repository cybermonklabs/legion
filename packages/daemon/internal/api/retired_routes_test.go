package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestTheRetiredTaskParkGateAndPodReleaseRoutesRecordNothing calls each retired route the way a
// released plugin did, with the body that plugin sent, with no body and with a body that does not
// decode. Each call is refused, and none of them applies a fact, queues an outbox row, writes a
// design gate, or reads or writes Dispatch. The design-gate call names an approved document of the
// root, so the former route would have registered it.
func TestTheRetiredTaskParkGateAndPodReleaseRoutesRecordNothing(t *testing.T) {
	t.Parallel()
	const root, child, document = "LEGION-208", "LEGION-209", "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093"
	h, facts, statuses := newArchitectHarness(t, nil, nil)
	seedTree(t, h, root, child)
	statuses.documents = map[string]string{document: root}
	statuses.approved = map[string]int{document: 7}
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)

	count := func(table string) int {
		t.Helper()
		var rows int
		if err := h.store.Pool().QueryRow(context.Background(), "select count(*) from "+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		return rows
	}
	tables := []string{"processed_events", "outbox", "design_gates"}
	before := make(map[string]int, len(tables))
	for _, table := range tables {
		before[table] = count(table)
	}
	readsBefore := len(statuses.reads)

	const removed = http.StatusGone
	for _, retired := range []struct {
		name, method, path string
		status             int
		message            string
		olderBody          func() any
	}{
		{name: "task park", method: http.MethodPost, path: "/legion/v1/children/park", status: removed,
			message:   "This route is removed. " + record.EndChildRule,
			olderBody: func() any { return map[string]any{"grantId": architect.grant(t), "issue": child} }},
		{name: "design gate", method: http.MethodPost, path: "/legion/v1/gates/register", status: removed,
			message: gateRouteRemoved,
			olderBody: func() any {
				return map[string]any{"grantId": architect.grant(t), "issue": root, "artifactId": document, "version": 7}
			}},
		{name: "pod release records", method: http.MethodPost, path: "/legion/v1/claims/release-records", status: removed,
			message: "This route is removed: the daemon releases no issue pod that a claim holds, so it keeps no release records, and nothing replaces this read.",
			olderBody: func() any {
				return map[string]any{"claimToken": string(architect.token), "secret": "old-secret", "since": "2026-11-01T12:00:00Z"}
			}},
		{name: "pod release confirmation", method: http.MethodPost, path: "/legion/v1/issues/pod-release-confirmation", status: http.StatusNotFound,
			message:   "no route",
			olderBody: func() any { return map[string]any{"grantId": architect.grant(t), "issue": root} }},
	} {
		for _, body := range []struct {
			name string
			body func() any
		}{
			{"the body a released plugin sent", retired.olderBody},
			{"no body", func() any { return nil }},
			{"a body that does not decode", func() any { return "{" }},
		} {
			t.Run(retired.name+"/"+body.name, func(t *testing.T) {
				response := h.request(retired.method, retired.path, body.body(), nil)
				if response.Code != retired.status {
					t.Fatalf("%s %s = %d, want %d: %s", retired.method, retired.path, response.Code, retired.status, response.Body)
				}
				var failure Failure
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
					t.Fatalf("decode the refusal %s: %v", response.Body, err)
				}
				wantCode := "ROUTE_REMOVED"
				if retired.status == http.StatusNotFound {
					wantCode = ""
				}
				if failure.Code != wantCode || failure.Error != retired.message {
					t.Fatalf("%s %s answered %+v, want code %q saying %q", retired.method, retired.path, failure, wantCode, retired.message)
				}
			})
		}
	}

	for _, table := range tables {
		if after := count(table); after != before[table] {
			t.Errorf("%s rows after the refusals = %d, want the %d before them", table, after, before[table])
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Errorf("the refusals applied facts %#v, want none", got)
	}
	if len(statuses.writes) != 0 {
		t.Errorf("the refusals wrote %+v to Dispatch, want nothing", statuses.writes)
	}
	if reads := statuses.reads[readsBefore:]; len(reads) != 0 {
		t.Errorf("the refusals read %v of Dispatch, want nothing", reads)
	}
	if _, retired := RemovedRoutes()["POST /legion/v1/gates/register"]; !retired {
		t.Error("RemovedRoutes holds no POST /legion/v1/gates/register")
	}
	if _, served := pluginRequests()["POST /legion/v1/gates/register"]; served {
		t.Error("the serving contract still takes a request of POST /legion/v1/gates/register")
	}
}
