package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// newestCloseSeq is the sequence of the issue's newest issue.closed event.
func newestCloseSeq(t *testing.T, rig *legionStatusRig, key string) float64 {
	t.Helper()
	var seq int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select seq from events where issue_key = $1 and type = 'issue.closed'
		order by seq desc limit 1`, key).Scan(&seq); err != nil {
		t.Fatalf("read the newest issue.closed of %s: %v", key, err)
	}
	return float64(seq)
}

// A fold and a managing parent's reasoned cancellation both close a child as cancelled. The daemon
// reads GET /close to learn whether a child it settled was folded, so the read names the request
// the close carries: null for a fold, and the cancellation's own request for a reasoned one.
func TestTheCloseReadNamesNoRequestForAFoldAndTheRequestOfAReasonedCancellation(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	managing := rig.provenSession(t, childStatusArchitect)
	carrier := rig.issue(t, nil, "", "in_progress")
	readClose := func(t *testing.T, child string) map[string]any {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
		requireTaken(t, "read the close of "+child, response, http.StatusOK)
		return decodeBody[map[string]any](t, response)
	}

	folded := rig.issue(t, nil, parent, "testing")
	requireTaken(t, "the managing parent folds a child", managing.send(t, http.MethodPatch, "/api/v2/issues/"+folded, map[string]any{
		"status": "done", "folded_into": carrier, "fold_reason": "The receiving issue carries the remaining work.",
		"expected_sequence": issueLastSeq(t, rig.database, folded),
	}), http.StatusOK)
	fold := readClose(t, folded)
	foldRequest, named := fold["close_request_id"]
	if fold["disposition"] != "cancelled" || fold["folded_into"] != carrier || fold["close_sequence"] != newestCloseSeq(t, rig, folded) {
		t.Fatalf("the fold's close read is %+v, want a cancellation into %s at its close event", fold, carrier)
	}
	if !named || foldRequest != nil {
		t.Fatalf("the fold's close read is %+v, want close_request_id present and null", fold)
	}

	cancelled := rig.issue(t, nil, parent, "todo")
	path := "/api/v2/issues/" + cancelled + "/close"
	requestID := uuid.NewString()
	body := map[string]any{"request_id": requestID, "expected_revision": issueLastSeq(t, rig.database, cancelled)}
	wantCloseError(t, managing.send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	const reason = "The child will not deliver its work."
	body["reason"] = reason
	stranger := rig.provenSession(t, "ses-not-the-parents-architect")
	wantCloseError(t, stranger.send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	wantCloseError(t, rig.asPerson(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	daemon := rig.credential(t, legionDaemonToken)
	wantCloseError(t, daemon.send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	body["request_id"] = "not-a-uuid"
	wantCloseError(t, managing.send(t, http.MethodPost, path, body), apicode.CloseInput)
	body["request_id"] = requestID
	first := managing.send(t, http.MethodPost, path, body)
	if record := wantClosed(t, first, closeOutcomeClosed); record.Actor != (issueCloseActor{Kind: "session", ID: childStatusArchitect}) ||
		record.RequestID != requestID || record.Reason != reason {
		t.Fatalf("the cancellation answered %+v, want its architect, request %s and reason %q", record, requestID, reason)
	}
	cancellation := readClose(t, cancelled)
	if cancellation["disposition"] != "cancelled" || cancellation["close_sequence"] != newestCloseSeq(t, rig, cancelled) {
		t.Fatalf("the reasoned cancellation's close read is %+v, want a cancellation at its close event", cancellation)
	}
	if _, target := cancellation["folded_into"]; target || cancellation["close_request_id"] != requestID {
		t.Fatalf("the reasoned cancellation's close read is %+v, want close_request_id %s and no folded_into", cancellation, requestID)
	}

	rig.publishRoles(t, parent, architectOf("ses-replacement-architect"))
	if again := managing.send(t, http.MethodPost, path, body); again.Code != http.StatusOK || !sameCloseRecord(again, first) {
		t.Fatalf("the original architect's replay answered %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
	}
	body["request_id"] = uuid.NewString()
	wantCloseError(t, managing.send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
}

// close_request_id names the request of every close that has one: a verified close names its
// request, and a person's ordinary close names none.
func TestTheCloseReadNamesTheRequestOfAVerifiedCloseAndNoneForAnOrdinaryClose(t *testing.T) {
	t.Parallel()
	readClose := func(t *testing.T, rig verifiedCloseRig) map[string]any {
		t.Helper()
		route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
		return decodeBody[map[string]any](t, wantStatus(t, "read the close of "+rig.issue,
			rig.serve(rig.request(t, route, tourRequest{As: rig.daemon}, "")), http.StatusOK))
	}

	verified := newCloseRig(t, "CRQV")
	verified.protectedMerge(t, 70)
	request := uuid.NewString()
	wantClosed(t, verified.close(t, verified.daemon, request, verified.revision(t)), closeOutcomeClosed)
	if read := readClose(t, verified); read["disposition"] != "verified" || read["close_request_id"] != request {
		t.Fatalf("the verified close read is %+v, want disposition verified and close_request_id %s", read, request)
	}

	ordinary := newCloseRig(t, "CRQO")
	ordinary.patchDone(t, ordinary.issue)
	read := readClose(t, ordinary)
	named, present := read["close_request_id"]
	if read["disposition"] != "ordinary" || !present || named != nil {
		t.Fatalf("the ordinary close read is %+v, want disposition ordinary and close_request_id present and null", read)
	}
}
