package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testport"
)

// The WorkIDs of the canonical-work requests and answers below: ACME-1's task build and the
// workflow it composes into.
const (
	workTaskID        = "6b0f3c1e-2d4a-5e6f-8a9b-0c1d2e3f4a5b"
	workCompositionID = "1f2e3d4c-5b6a-5978-8a9b-cad0e1f2a3b4"
)

// workRequest is one request a canonical-work stand-in took: its method, its escaped path, its
// Idempotency-Key and its body.
type workRequest struct {
	method, path, key, body string
}

// workStandIn is a Dispatch stand-in that records every request it takes, in the order it takes
// them and before answer answers it, beside the reader of those records. A client of it sends on
// the server's own transport (server.Client().Transport), which no other test's server closes
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
func workStandIn(t *testing.T, answer http.HandlerFunc) (*httptest.Server, func() []workRequest) {
	t.Helper()
	var mu sync.Mutex
	var made []workRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the body of %s %s: %v", r.Method, r.URL.EscapedPath(), err)
		}
		mu.Lock()
		made = append(made, workRequest{method: r.Method, path: r.URL.EscapedPath(), key: r.Header.Get(IdempotencyKeyHeader), body: string(body)})
		mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	return server, func() []workRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(made)
	}
}

// answerWork answers r with body, Dispatch's JSON, at status, naming back the request's
// Idempotency-Key where it carried one, as Dispatch's keyed layer names it on every answer.
func answerWork(w http.ResponseWriter, r *http.Request, status int, body string) {
	if key := r.Header.Get(IdempotencyKeyHeader); key != "" {
		w.Header().Set(IdempotencyKeyHeader, key)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// workReceiptBody is Dispatch's receipt of the operation at status, answered with httpStatus, as
// its workgraph.WorkOperationReceipt spells one.
func workReceiptBody(operation string, status WorkStatus, httpStatus int) string {
	id, _ := json.Marshal(operation)
	return fmt.Sprintf(`{"operation_id":%s,"actor_login":"legion-daemon","actor_session":"legion-daemon:ACME",`+
		`"operation_kind":"selection","payload_sha256":"%s","expected_revisions":{"composition_revision":0},`+
		`"prepared_state":{"reference":"source-prepare-1"},"intent":{"kind":"selection"},"work_ids":["%s"],"scope_issues":["ACME-1"],`+
		`"required":[{"work_id":"%s","kind":"source","session":"legion-daemon:ACME","claim":"","claim_issue":"","revision":0}],`+
		`"acknowledgements":[],"status":"%s","http_status":%d,"error_code":"","receipt":null,`+
		`"created_at":"2026-12-09T10:00:00Z","updated_at":"2026-12-09T10:00:00Z"}`,
		id, strings.Repeat("ab", 32), workCompositionID, workCompositionID, status, httpStatus)
}

// issueWorkBody is ACME-1's canonical control state as Dispatch's workgraph.IssueWorkView spells
// it: the task build, bound to the view ACME-2 at management revision 1, and no selection.
const issueWorkBody = `{"works":[{"work_id":"` + workTaskID + `","kind":"task","origin_project":"ACME","origin_issue":"ACME-1",` +
	`"origin_block":"build","origin_generation":1,"definition_document":"","definition_version":0,"created_at":"2026-12-09T10:00:00Z"}],` +
	`"bindings":[{"binding_id":"2a3b4c5d-6e7f-4a8b-9c0d-1e2f3a4b5c6d","work_id":"` + workTaskID + `","view_issue":"ACME-2",` +
	`"containing_workflow_id":null,"definition_document":"","definition_version":0,"source_writer":"legion-daemon:ACME",` +
	`"manager_session":"","manager_claim":"","manager_claim_issue":"","management_revision":1,"assigned_allocation":"","active":true,` +
	`"created_at":"2026-12-09T10:00:00Z","updated_at":"2026-12-09T10:00:00Z"}],` +
	`"reservations":[],"selection":null,"dispositions":[],"merge_inclusions":[]}`

// workSelection selects ACME-1's composition workflow and binds its task build to the view
// ACME-2, with no manager.
func workSelection() WorkSelection {
	return WorkSelection{OperationID: "select-ACME-1", PreparedState: json.RawMessage(`{"reference":"source-prepare-1"}`),
		Composition: WorkSource{Kind: WorkKindWorkflow, Issue: "ACME-1", Generation: 1}, CompositionIssue: "ACME-1",
		Bindings: []WorkBindingInput{{Source: WorkSource{Kind: WorkKindTask, Issue: "ACME-1", Block: "build", Generation: 1},
			ViewIssue: "ACME-2", SourceWriter: "legion-daemon:ACME"}}}
}

// workReservation acquires the execution reservation of the task build for a worker's claim.
func workReservation() WorkReservation {
	return WorkReservation{OperationID: "reserve-build", PreparedState: json.RawMessage(`{"reference":"source-prepare-2"}`),
		Kind: "execution", Action: "acquire", HolderSession: "ses-worker", HolderClaim: "worker-claim", HolderClaimIssue: "ACME-1"}
}

// workTransition moves the task build from no containing workflow into its composition workflow,
// at management revision 1, naming no manager and no allocation change.
func workTransition() WorkTransition {
	parent := workCompositionID
	return WorkTransition{OperationID: "transition-build", PreparedState: json.RawMessage(`{"reference":"source-prepare-3"}`),
		ExpectedManagementRevision: 1, ExpectedManagementRevisions: map[string]int64{workCompositionID: 0},
		ParentChange: &WorkParentChange{Kind: WorkParentReparent, ContainingWorkflowID: &parent}}
}

// TestUnavailableCapabilityStartsNothing: the capability read (HTTPClient.WorkCapabilities) grants
// canonical entry only where Dispatch answers 200 {"protocol_version":1,"enabled":true}, and the
// guard (WorkGuard) sends no canonical write without that grant. Against a Dispatch stand-in that
// records every request, the real client and the guard meet a Dispatch that is down, a read that
// times out, a 500, the router's 404 of a Dispatch older than the route, a body that is not JSON,
// JSON that is not one object, JSON null, an object with neither member, an object with no
// enabled, protocol version 2, and entry off. Each read names its reason, and the reason names no
// credential: neither the bearer nor a password dispatch_url carries. Each of the guard's three
// writes answers that reason and no receipt, and the stand-in records no POST, only the
// capability reads. The control, a compatible enabled answer, lets the guard send exactly one
// selection, after its capability read, and that write's 202 reads as pending, not as committed.
func TestUnavailableCapabilityStartsNothing(t *testing.T) {
	t.Parallel()
	// credentialInURL is the password of the dispatch_url of the row of a Dispatch that is down.
	const credentialInURL = "dispatch-url-secret"
	for _, tc := range []struct {
		name string
		// down points the client at an address that refuses every dial, as a Dispatch that is down
		// does (testport.Refused: a closed server's freed port is any process's to take); hang
		// holds the read past the client's timeout; every other row's stand-in answers the read
		// with status and body.
		down, hang bool
		status     int
		body       string
		want       WorkUnavailableReason
	}{
		{name: "a Dispatch that is down", down: true, want: WorkEntryNoAnswer},
		{name: "a read that times out", hang: true, want: WorkEntryNoAnswer},
		{name: "a 500", status: http.StatusInternalServerError, body: `{"code":"INTERNAL","error":"internal server error"}`, want: WorkEntryNotOK},
		{name: "the router's 404 of a Dispatch older than the route", status: http.StatusNotFound,
			body: `{"code":"NO_ROUTE","error":"no route for GET /api/v2/work-capabilities","hint":"GET /api/v2 lists every route"}`, want: WorkEntryNotOK},
		{name: "a body that is not JSON", status: http.StatusOK, body: "<!doctype html><title>Maintenance</title>", want: WorkEntryMalformed},
		{name: "JSON that is not one object", status: http.StatusOK, body: `[{"protocol_version":1,"enabled":true}]`, want: WorkEntryMalformed},
		{name: "JSON null", status: http.StatusOK, body: `null`, want: WorkEntryMalformed},
		{name: "an object with neither member", status: http.StatusOK, body: `{}`, want: WorkEntryMissingMember},
		{name: "an object with no enabled", status: http.StatusOK, body: `{"protocol_version":1}`, want: WorkEntryMissingMember},
		{name: "protocol version 2", status: http.StatusOK, body: `{"protocol_version":2,"enabled":true}`, want: WorkEntryIncompatible},
		{name: "entry off", status: http.StatusOK, body: `{"protocol_version":1,"enabled":false}`, want: WorkEntryDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, made := workStandIn(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.EscapedPath() == workCapabilitiesPath && tc.hang:
					<-r.Context().Done()
				case r.Method == http.MethodGet && r.URL.EscapedPath() == workCapabilitiesPath:
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					// A canonical write the guard sent would land here and be committed.
					answerWork(w, r, http.StatusOK, workReceiptBody("select-ACME-1", WorkCommitted, http.StatusOK))
				}
			})
			client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
			if tc.down {
				down := (&url.URL{Scheme: "http", User: url.UserPassword("rig", credentialInURL), Host: testport.Refused(t)}).String()
				client = New(down, BearerTransport(dispatchToken, &http.Transport{}))
			}
			if tc.hang {
				client.timeout = 50 * time.Millisecond
			}
			ctx := context.Background()

			entry := client.WorkCapabilities(ctx)
			unavailable := entry.Unavailable()
			if entry.Granted() || unavailable == nil || unavailable.Reason != tc.want {
				t.Fatalf("the capability read = granted %v, %v; want no entry, %s", entry.Granted(), unavailable, tc.want)
			}
			if line := unavailable.Error(); strings.Contains(line, dispatchToken) || strings.Contains(line, credentialInURL) {
				t.Errorf("the reason %q names a credential", line)
			}
			guard := NewWorkGuard(client)
			for _, write := range []struct {
				name string
				call func() (WorkReceipt, error)
			}{
				{"Select", func() (WorkReceipt, error) { return guard.Select(ctx, "legion:select:ACME-1:0", workSelection()) }},
				{"Reserve", func() (WorkReceipt, error) {
					return guard.Reserve(ctx, "legion:reserve:ACME-1:0", workTaskID, workReservation())
				}},
				{"Transition", func() (WorkReceipt, error) {
					return guard.Transition(ctx, "legion:transition:ACME-1:0", workTaskID, workTransition())
				}},
			} {
				receipt, err := write.call()
				var refused *WorkUnavailable
				if !errors.As(err, &refused) || refused.Reason != tc.want || receipt.Status != "" || receipt.OperationID != "" {
					t.Errorf("the guard's %s = %+v, %v; want no receipt and the reason %s", write.name, receipt, err, tc.want)
				}
			}
			for _, request := range made() {
				if request.method != http.MethodGet || request.path != workCapabilitiesPath {
					t.Errorf("the stand-in took %s %s with no entry granted, want the capability reads alone", request.method, request.path)
				}
			}
		})
	}

	t.Run("a compatible enabled answer", func(t *testing.T) {
		t.Parallel()
		server, made := workStandIn(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == workCapabilitiesPath:
				answerWork(w, r, http.StatusOK, `{"protocol_version":1,"enabled":true}`)
			case r.Method == http.MethodPost && r.URL.EscapedPath() == "/api/v2/work-selections":
				answerWork(w, r, http.StatusAccepted, workReceiptBody("select-ACME-1", WorkPending, http.StatusAccepted))
			default:
				answerWork(w, r, http.StatusNotFound, `{"code":"NO_ROUTE","error":"no route for `+r.Method+` `+r.URL.EscapedPath()+`"}`)
			}
		})
		client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
		ctx := context.Background()

		if entry := client.WorkCapabilities(ctx); !entry.Granted() || entry.Unavailable() != nil {
			t.Fatalf("the capability read of a compatible enabled answer = granted %v, %v; want entry", entry.Granted(), entry.Unavailable())
		}
		receipt, err := NewWorkGuard(client).Select(ctx, "legion:select:ACME-1:0", workSelection())
		if err != nil || receipt.Status != WorkPending || receipt.OperationID != "select-ACME-1" {
			t.Fatalf("the guarded selection = %+v, %v; want select-ACME-1 pending, not committed", receipt, err)
		}
		var sent []string
		for _, request := range made() {
			sent = append(sent, request.method+" "+request.path)
		}
		want := []string{"GET " + workCapabilitiesPath, "GET " + workCapabilitiesPath, "POST /api/v2/work-selections"}
		if !slices.Equal(sent, want) {
			t.Errorf("the stand-in took %q, want %q: the guard reads the capability, then sends exactly one selection", sent, want)
		}
	})
}

// TestTheCanonicalWorkClientKeepsPendingApartFromCommitted: the client's six canonical-work
// methods call Dispatch's /api/v2 routes, each write under the caller's key with a body that is
// Dispatch's request shape member for member and names no actor, the same bytes from a client
// made WritesAs, since the credential alone proves the session. A write's 202 reads as its pending
// receipt and its 200 as its committed one, and a 2xx that is neither, or a receipt naming another
// state than its answer, is an error, never a receipt. The same key returns the answer Dispatch
// stored under it, a 202 after another key committed the operation, and a fresh key reaches
// Dispatch with the same body. An opaque operation id reaches the operation read escaped as one
// segment, and a blank one sends nothing. A disabled Dispatch's 409 CANONICAL_WORKFLOWS_DISABLED
// is the client's *Error with that code. A write that names no key sends nothing.
func TestTheCanonicalWorkClientKeepsPendingApartFromCommitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type write struct {
		name string
		call func(client *HTTPClient, key string) (WorkReceipt, error)
	}
	writes := []write{
		{"PostWorkSelection", func(client *HTTPClient, key string) (WorkReceipt, error) {
			return client.PostWorkSelection(ctx, key, workSelection())
		}},
		{"PostWorkReservation", func(client *HTTPClient, key string) (WorkReceipt, error) {
			return client.PostWorkReservation(ctx, key, workTaskID, workReservation())
		}},
		{"PostWorkTransition", func(client *HTTPClient, key string) (WorkReceipt, error) {
			return client.PostWorkTransition(ctx, key, workTaskID, workTransition())
		}},
	}

	t.Run("each route's request", func(t *testing.T) {
		t.Parallel()
		server, made := workStandIn(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case workCapabilitiesPath:
				answerWork(w, r, http.StatusOK, `{"protocol_version":1,"enabled":true}`)
			case "/api/v2/issues/ACME-1/work":
				answerWork(w, r, http.StatusOK, issueWorkBody)
			default:
				answerWork(w, r, http.StatusOK, workReceiptBody("select-ACME-1", WorkCommitted, http.StatusOK))
			}
		})
		// Each write's body holds the members of Dispatch's request type (work_types.go), and no
		// other: no actor among them.
		want := []struct {
			method, path, key string
			members           []string
		}{
			{method: http.MethodGet, path: workCapabilitiesPath},
			{method: http.MethodPost, path: "/api/v2/work-selections", key: "legion:select:ACME-1:0", members: []string{
				"operation_id", "prepared_state", "composition", "composition_issue", "expected_composition_revision",
				"selected_versions", "expected_management_revisions", "bindings", "reservations", "dispositions"}},
			{method: http.MethodPost, path: "/api/v2/work/" + workTaskID + "/reservations", key: "legion:reserve:ACME-1:0", members: []string{
				"operation_id", "prepared_state", "kind", "action", "expected_revision", "holder_session", "holder_claim",
				"holder_claim_issue", "allocation", "step_ref", "digest"}},
			{method: http.MethodPost, path: "/api/v2/work/" + workTaskID + "/transitions", key: "legion:transition:ACME-1:0", members: []string{
				"operation_id", "prepared_state", "expected_management_revision", "expected_management_revisions", "composition_issue",
				"expected_composition_revision", "manager_session", "manager_claim", "manager_claim_issue", "parent_change",
				"allocation_change", "disposition"}},
			{method: http.MethodGet, path: "/api/v2/issues/ACME-1/work"},
			{method: http.MethodGet, path: "/api/v2/work-operations/select-ACME-1"},
		}
		var bodies [][]string
		for _, client := range []*HTTPClient{
			New(server.URL, BearerTransport(dispatchToken, server.Client().Transport)),
			New(server.URL, BearerTransport(dispatchToken, server.Client().Transport), WritesAs("legion-daemon:EXAMPLE")),
		} {
			mark := len(made())
			if entry := client.WorkCapabilities(ctx); !entry.Granted() {
				t.Fatalf("the capability read = %v, want entry", entry.Unavailable())
			}
			// want's rows 1 to 3 are the three writes', in writes' order.
			for i, write := range writes {
				if receipt, err := write.call(client, want[i+1].key); err != nil || receipt.Status != WorkCommitted {
					t.Fatalf("%s = %+v, %v; want select-ACME-1 committed", write.name, receipt, err)
				}
			}
			view, err := client.IssueWork(ctx, "ACME-1")
			if err != nil || len(view.Works) != 1 || view.Works[0].WorkID != workTaskID || view.Works[0].Kind != WorkKindTask ||
				view.Works[0].OriginBlock != "build" || len(view.Bindings) != 1 || view.Bindings[0].ViewIssue != "ACME-2" ||
				view.Bindings[0].ManagementRevision != 1 || view.Reservations == nil || len(view.Reservations) != 0 || view.Selection != nil {
				t.Fatalf("IssueWork = %+v, %v; want the task build bound to ACME-2 at management revision 1, and no selection", view, err)
			}
			if receipt, err := client.WorkOperation(ctx, "select-ACME-1"); err != nil || receipt.Status != WorkCommitted ||
				receipt.HTTPStatus != http.StatusOK || len(receipt.Required) != 1 || receipt.Required[0].Kind != "source" {
				t.Fatalf("WorkOperation = %+v, %v; want the committed receipt with its one source participant", receipt, err)
			}
			sent := made()[mark:]
			if len(sent) != len(want) {
				t.Fatalf("the client sent %d requests, want %d: %+v", len(sent), len(want), sent)
			}
			var written []string
			for i, request := range sent {
				if request.method != want[i].method || request.path != want[i].path || request.key != want[i].key {
					t.Errorf("request %d = %s %s under %q, want %s %s under %q", i, request.method, request.path, request.key, want[i].method, want[i].path, want[i].key)
				}
				if want[i].members == nil {
					if request.body != "" {
						t.Errorf("%s %s sent the body %s, want none", request.method, request.path, request.body)
					}
					continue
				}
				var body map[string]json.RawMessage
				if err := json.Unmarshal([]byte(request.body), &body); err != nil {
					t.Fatalf("%s %s sent %q, not one JSON object: %v", request.method, request.path, request.body, err)
				}
				members := slices.Sorted(maps.Keys(body))
				if wanted := slices.Sorted(slices.Values(want[i].members)); !slices.Equal(members, wanted) {
					t.Errorf("%s %s sent the members %q, want %q", request.method, request.path, members, wanted)
				}
				if request.path == "/api/v2/work-selections" && string(body["selected_versions"]) != "[]" {
					t.Errorf("the selection sent selected_versions %s, want [], the empty selection a nil list means", body["selected_versions"])
				}
				// A parent change is a member of its own, which names its kind and the containing
				// workflow it moves the work from and into; the transition sends allocation_change as
				// null, which changes nothing.
				if request.path == "/api/v2/work/"+workTaskID+"/transitions" {
					reparent := `{"kind":"reparent","expected_containing_workflow_id":null,"containing_workflow_id":"` + workCompositionID + `"}`
					if string(body["parent_change"]) != reparent || string(body["allocation_change"]) != "null" {
						t.Errorf("the transition sent parent_change %s and allocation_change %s, want %s and null", body["parent_change"], body["allocation_change"], reparent)
					}
				}
				written = append(written, request.body)
			}
			bodies = append(bodies, written)
		}
		if !slices.Equal(bodies[0], bodies[1]) {
			t.Errorf("a client made WritesAs sent the bodies\n%q\nwant those of a client made with no option\n%q", bodies[1], bodies[0])
		}
	})

	for _, tc := range []struct {
		name   string
		status int
		body   string
		// want is the receipt's status the write answers, "" for an error.
		want WorkStatus
	}{
		{name: "a 202 pending receipt", status: http.StatusAccepted, body: workReceiptBody("select-ACME-1", WorkPending, http.StatusAccepted), want: WorkPending},
		{name: "a 200 committed receipt", status: http.StatusOK, body: workReceiptBody("select-ACME-1", WorkCommitted, http.StatusOK), want: WorkCommitted},
		{name: "a 201", status: http.StatusCreated, body: workReceiptBody("select-ACME-1", WorkCommitted, http.StatusCreated)},
		{name: "a 202 whose receipt names it committed", status: http.StatusAccepted, body: workReceiptBody("select-ACME-1", WorkCommitted, http.StatusAccepted)},
		{name: "a 200 whose receipt names it pending", status: http.StatusOK, body: workReceiptBody("select-ACME-1", WorkPending, http.StatusOK)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, _ := workStandIn(t, func(w http.ResponseWriter, r *http.Request) { answerWork(w, r, tc.status, tc.body) })
			client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
			for _, write := range writes {
				receipt, err := write.call(client, "legion:"+write.name+":ACME-1:0")
				if receipt.Status != tc.want || (err != nil) != (tc.want == "") {
					t.Errorf("%s answered %s = %+v, %v; want the status %q, an error for none", write.name, tc.name, receipt, err, tc.want)
				}
			}
		})
	}

	t.Run("an exact-key replay and a fresh key", func(t *testing.T) {
		t.Parallel()
		// The stand-in's keyed layer stores each key's first answer and replays it under that key.
		// The operation's first evaluation finds it waiting on consent, and every later one finds
		// it committed.
		var mu sync.Mutex
		type stored struct {
			status int
			body   string
		}
		answers := map[string]stored{}
		evaluations := 0
		server, made := workStandIn(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			key := r.Header.Get(IdempotencyKeyHeader)
			if answer, ok := answers[key]; ok {
				w.Header().Set(IdempotencyReplayedHeader, "?1")
				answerWork(w, r, answer.status, answer.body)
				return
			}
			answer := stored{http.StatusOK, workReceiptBody("reserve-build", WorkCommitted, http.StatusOK)}
			if evaluations == 0 {
				answer = stored{http.StatusAccepted, workReceiptBody("reserve-build", WorkPending, http.StatusAccepted)}
			}
			evaluations++
			answers[key] = answer
			answerWork(w, r, answer.status, answer.body)
		})
		client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
		const first, fresh = "legion:reserve:ACME-1:0", "legion:reserve:ACME-1:1"

		pending, err := client.PostWorkReservation(ctx, first, workTaskID, workReservation())
		if err != nil || pending.Status != WorkPending {
			t.Fatalf("the first write = %+v, %v; want it pending", pending, err)
		}
		committed, err := client.PostWorkReservation(ctx, fresh, workTaskID, workReservation())
		if err != nil || committed.Status != WorkCommitted {
			t.Fatalf("the same operation under a fresh key = %+v, %v; want Dispatch to evaluate it again and commit it", committed, err)
		}
		replayed, err := client.PostWorkReservation(ctx, first, workTaskID, workReservation())
		if err != nil || !reflect.DeepEqual(replayed, pending) {
			t.Fatalf("the first key again = %+v, %v; want the pending answer stored under it, %+v", replayed, err, pending)
		}
		sent := made()
		if len(sent) != 3 || sent[0].key != first || sent[1].key != fresh || sent[2].key != first ||
			sent[1].body != sent[0].body || sent[2].body != sent[0].body {
			t.Errorf("the stand-in took %+v; want the keys %s, %s, %s, each with the same body", sent, first, fresh, first)
		}
	})

	t.Run("an opaque operation id", func(t *testing.T) {
		t.Parallel()
		server, made := workStandIn(t, func(w http.ResponseWriter, r *http.Request) {
			answerWork(w, r, http.StatusOK, workReceiptBody("select-ACME-1", WorkPending, http.StatusAccepted))
		})
		client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
		for _, tc := range []struct{ operation, path string }{
			{operation: "legion:select/ACME-1 round#2?", path: "/api/v2/work-operations/legion:select%2FACME-1%20round%232%3F"},
			{operation: "100%", path: "/api/v2/work-operations/100%25"},
		} {
			mark := len(made())
			if receipt, err := client.WorkOperation(ctx, tc.operation); err != nil || receipt.Status != WorkPending {
				t.Fatalf("WorkOperation(%q) = %+v, %v; want the pending receipt", tc.operation, receipt, err)
			}
			if sent := made()[mark:]; len(sent) != 1 || sent[0].method != http.MethodGet || sent[0].path != tc.path {
				t.Errorf("WorkOperation(%q) sent %+v, want GET %s", tc.operation, sent, tc.path)
			}
		}
		mark := len(made())
		if _, err := client.WorkOperation(ctx, " "); err == nil {
			t.Error("WorkOperation of a blank id succeeded, want it refused before a request")
		}
		if sent := made()[mark:]; len(sent) != 0 {
			t.Errorf("WorkOperation of a blank id sent %+v, want nothing", sent)
		}
	})

	t.Run("a disabled Dispatch", func(t *testing.T) {
		t.Parallel()
		server, _ := workStandIn(t, func(w http.ResponseWriter, r *http.Request) {
			answerWork(w, r, http.StatusConflict, `{"code":"CANONICAL_WORKFLOWS_DISABLED","error":"canonical workflow entry is disabled"}`)
		})
		client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
		for _, write := range writes {
			receipt, err := write.call(client, "legion:"+write.name+":ACME-1:0")
			var refusal *Error
			if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "CANONICAL_WORKFLOWS_DISABLED" ||
				refusal.Message != "canonical workflow entry is disabled" || !refusal.Echoed || receipt.Status != "" {
				t.Errorf("%s against a disabled Dispatch = %+v, %#v; want no receipt and 409 CANONICAL_WORKFLOWS_DISABLED, echoed", write.name, receipt, err)
			}
		}
	})

	t.Run("a write that names no key", func(t *testing.T) {
		t.Parallel()
		server, made := workStandIn(t, func(w http.ResponseWriter, r *http.Request) {
			answerWork(w, r, http.StatusOK, workReceiptBody("select-ACME-1", WorkCommitted, http.StatusOK))
		})
		client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
		for _, write := range writes {
			if receipt, err := write.call(client, ""); err == nil || receipt.Status != "" {
				t.Errorf("%s under no key = %+v, %v; want it refused before a request", write.name, receipt, err)
			}
		}
		if sent := made(); len(sent) != 0 {
			t.Errorf("the writes under no key sent %+v, want nothing", sent)
		}
	})
}
