// handlers_ui_pending.go: GET /v1/pending — lists the credential-request records naming an
// approver that nobody has decided, each with its state, pending or expired, and its deadline.
// With no ?state=, the list is every record still pending by what is stored, newest first, as it
// was before a record had a state; each ?state=pending or ?state=expired asks for the records of
// that state, the expired ones nobody has dismissed, the pending ones first. A request that sends
// limit reads one keyset page of at most 100 records and its next_after. A request that sends no
// limit reads the complete list when at most 100 records match, and is refused 409
// PENDING_PAGING_REQUIRED when more do, so no answer of that request is a first page read as the
// whole list. Part of the routes a listed service calls with its own ServiceAccount token
// (accountAuth), relaying a person's own page: each secret request names the broker's own page
// where that person decides it.
package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// pendingResponse is GET /v1/pending's answer: wire.PendingResponse itself, named here because
// the broker's generated HTTP reference documents a route's answer from a type this package
// declares, as introspectionResponse names oauthwire.Introspection (handlers_introspect.go).
type pendingResponse = wire.PendingResponse

// listPending answers GET /v1/pending. A request that sends limit is one explicit page
// (requests.Machine.PendingPageForApprover): a limit of zero, an empty one or one past 100 reads
// 100, and the answer always carries next_after, "" once the list ends. A request that sends no
// limit uses PendingProbeForApprover to detect overflow at 101 visible records:
// an empty continuation means the probe's first page is the complete list, answered 200
// with no next_after; any other means more than 100 records match, answered 409
// PENDING_PAGING_REQUIRED with none of them, so the caller pages rather than take 100 for the whole list.
// The probe keeps PendingForApprover's member-kind and per-row visibility rules,
// starting its visibility clocks after the first SQL batch closes and keeping them
// running through later SQL batches. An unanswered row is left out, while a failed
// visibility read fails an explicit page.
// A read of the records that failed because its caller went away first (context.Canceled) is 503
// REQUEST_ENDED, writes no line and is counted cancelled, as a reread and a held read are: it
// says nothing of the store. Any other failed read, one that passed the request bound
// (context.DeadlineExceeded) on a store too slow to answer among them, is 500 INTERNAL and
// "broker: list pending requests failed".
func (s *server) listPending(w http.ResponseWriter, r *http.Request, _ string) {
	approver := r.URL.Query().Get("approver")
	if !requireApprover(w, approver) {
		return
	}
	states, ok := pendingStates(w, r.URL.Query()["state"])
	if !ok {
		return
	}
	query := r.URL.Query()
	_, explicit := query["limit"]
	if _, after := query["after"]; after && !explicit {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", "after requires limit")
		return
	}
	var rows []requests.PendingSummary
	var next *string
	var beyond string
	var err error
	if explicit {
		limit, ok := grantLogNumber(w, query.Get("limit"), "limit", requests.MaxPendingPage)
		if !ok {
			return
		}
		if limit == 0 || limit > requests.MaxPendingPage {
			limit = requests.MaxPendingPage
		}
		var after string
		rows, after, err = s.deps.Machine.PendingPageForApprover(r.Context(), approver, states, int(limit), query.Get("after"))
		if errors.Is(err, requests.ErrPendingCursor) {
			writeError(w, http.StatusBadRequest, "PAGE_INVALID", "after is not a pending cursor for this approver and these states")
			return
		}
		next = &after
	} else {
		rows, beyond, err = s.deps.Machine.PendingProbeForApprover(r.Context(), approver, states)
	}
	if err != nil && errors.Is(r.Context().Err(), context.Canceled) {
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the list was read; send it again")
		return
	}
	if err != nil {
		writeInternal(w, "list pending requests", err)
		return
	}
	if beyond != "" {
		writeError(w, http.StatusConflict, "PENDING_PAGING_REQUIRED", "more than 100 requests match; send limit, then send each next_after as after until next_after is empty")
		return
	}
	entries := make([]wire.PendingEntry, len(rows))
	for i, row := range rows {
		entries[i] = wire.PendingEntry{
			RecordID: row.RecordID, Kind: row.Kind, Identifiers: row.Identifiers, RequestedAt: row.RequestedAt,
			Session: sessionResp(row.Session), State: row.State, ExpiresAt: row.ExpiresAt,
			DispatchScopes: row.DispatchScopes, Reason: row.Reason,
		}
		if row.Kind == record.KindAgentSecret {
			entries[i].ApproveURL = s.approveURL(row.RecordID)
		}
	}
	writeJSON(w, http.StatusOK, pendingResponse{Pending: entries, NextAfter: next})
}

// pendingStates reads GET /v1/pending's repeatable ?state= values into the states the list holds,
// refusing any value but "pending" and "expired" with 400 STATE_INPUT. No value at all is
// requests.PendingStates' zero value, the list from before a record had a state, so a Dispatch
// build that sends none reads what it always read.
func pendingStates(w http.ResponseWriter, values []string) (requests.PendingStates, bool) {
	var states requests.PendingStates
	for _, value := range values {
		switch value {
		case "pending":
			states.Pending = true
		case "expired":
			states.Expired = true
		default:
			writeError(w, http.StatusBadRequest, "STATE_INPUT", `state is "pending" or "expired", and is repeated to list both`)
			return requests.PendingStates{}, false
		}
	}
	return states, true
}
