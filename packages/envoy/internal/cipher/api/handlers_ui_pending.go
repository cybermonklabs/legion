package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// pendingResponse is GET /v1/pending's answer: wire.PendingResponse itself, named here because
// the broker's generated HTTP reference documents a route's answer from a type this package
// declares, as introspectionResponse names oauthwire.Introspection (handlers_introspect.go).
type pendingResponse = wire.PendingResponse

// pendingCountResponse is GET /v1/pending/count's answer, named here as pendingResponse is.
type pendingCountResponse = wire.PendingCountResponse

// maxPendingPage is the largest page GET /v1/pending answers. A larger limit is held at it, as the
// grant log holds one (grantLogLimit).
const maxPendingPage = 200

// listPending answers GET /v1/pending: the whole list or, with ?limit=, a page of it.
func (s *server) listPending(w http.ResponseWriter, r *http.Request, _ string) {
	approver := r.URL.Query().Get("approver")
	if !requireApprover(w, approver) {
		return
	}
	states, ok := pendingStates(w, r.URL.Query()["state"])
	if !ok {
		return
	}
	limit, after, ok := pendingPage(w, r.URL.Query(), states)
	if !ok {
		return
	}
	var rows []requests.PendingSummary
	var next *requests.PendingCursor
	var err error
	if limit == 0 {
		rows, err = s.deps.Machine.PendingForApprover(r.Context(), approver, states)
	} else {
		rows, next, err = s.deps.Machine.PendingPageForApprover(r.Context(), approver, states, limit, after)
	}
	if err != nil {
		writePendingUnread(w, r, err)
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
	writeJSON(w, http.StatusOK, pendingResponse{Pending: entries, NextAfter: encodePendingCursor(next)})
}

// countPending answers GET /v1/pending/count. It reads the whole list, since who may see a record is
// read record by record.
func (s *server) countPending(w http.ResponseWriter, r *http.Request, _ string) {
	approver := r.URL.Query().Get("approver")
	if !requireApprover(w, approver) {
		return
	}
	rows, err := s.deps.Machine.PendingForApprover(r.Context(), approver, requests.PendingStates{Pending: true})
	if err != nil {
		writePendingUnread(w, r, err)
		return
	}
	counted := pendingCountResponse{Pending: len(rows)}
	if len(rows) != 0 {
		counted.OldestRequestedAt = &rows[len(rows)-1].RequestedAt
	}
	writeJSON(w, http.StatusOK, counted)
}

// writePendingUnread answers a failed read of the pending records. One that failed because its caller
// went away first (context.Canceled) is 503 REQUEST_ENDED, writes no line and is counted cancelled,
// as a reread and a held read are: it says nothing of the store. Any other, one that passed the
// request bound (context.DeadlineExceeded) on a store too slow to answer among them, is 500 INTERNAL
// and "broker: list pending requests failed".
func writePendingUnread(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(r.Context().Err(), context.Canceled) {
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the list was read; send it again")
		return
	}
	writeInternal(w, "list pending requests", err)
}

// pendingPage reads the page a caller asks for with ?limit= and, for each page after the first,
// ?after=. A limit of 0 is the whole list, which a caller that sends neither reads.
func pendingPage(w http.ResponseWriter, query url.Values, states requests.PendingStates) (limit int, after *requests.PendingCursor, ok bool) {
	if !query.Has("limit") && !query.Has("after") {
		return 0, nil, true
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", "limit is not a whole number of one or more")
		return 0, nil, false
	}
	if states == (requests.PendingStates{}) {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", "a page needs the states it lists: send state=pending, state=expired or both")
		return 0, nil, false
	}
	if query.Has("after") {
		if after = decodePendingCursor(query.Get("after")); after == nil {
			writeError(w, http.StatusBadRequest, "PAGE_INVALID", "after is not the next_after of a page this broker answered")
			return 0, nil, false
		}
	}
	return min(limit, maxPendingPage), after, true
}

func encodePendingCursor(cursor *requests.PendingCursor) string {
	if cursor == nil {
		return ""
	}
	raw, _ := json.Marshal(cursor) // two times, a string and a bool always encode
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodePendingCursor(after string) *requests.PendingCursor {
	raw, err := base64.RawURLEncoding.DecodeString(after)
	if err != nil {
		return nil
	}
	var cursor requests.PendingCursor
	if json.Unmarshal(raw, &cursor) != nil || cursor.AsOf.IsZero() || cursor.RecordID == "" {
		return nil
	}
	return &cursor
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
