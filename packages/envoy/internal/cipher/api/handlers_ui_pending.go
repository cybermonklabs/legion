package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
)

// pendingResponse is GET /v1/pending's answer: wire.PendingPageResponse itself, named here because
// the broker's generated HTTP reference documents a route's answer from a type this package
// declares, as introspectionResponse names oauthwire.Introspection (handlers_introspect.go).
type pendingResponse = wire.PendingPageResponse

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
	page, ok := pendingPage(w, r.URL.RawQuery, states)
	if !ok {
		return
	}
	var rows []requests.PendingSummary
	var next *requests.PendingCursor
	var err error
	if page == nil {
		rows, err = s.deps.Machine.PendingForApprover(r.Context(), approver, states)
	} else {
		rows, next, err = s.deps.Machine.PendingPageForApprover(r.Context(), approver, states, *page)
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
	states, ok := pendingStates(w, r.URL.Query()["state"])
	if !ok {
		return
	}
	if states == (requests.PendingStates{}) {
		states.Pending = true
	}
	rows, err := s.deps.Machine.PendingForApprover(r.Context(), approver, states)
	if err != nil {
		writePendingUnread(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pendingCountResponse{Pending: len(rows)})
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

// pendingPage reads the page a caller asks for with ?limit=, ?after= and ?sort=, and answers nil to a
// caller that sends none of them, which reads the whole list.
func pendingPage(w http.ResponseWriter, rawQuery string, states requests.PendingStates) (page *requests.PendingPage, ok bool) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", "the query string cannot be read")
		return nil, false
	}
	if !query.Has("limit") && !query.Has("after") && !query.Has("sort") {
		return nil, true
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", "a page needs a limit, a whole number of one or more")
		return nil, false
	}
	if states == (requests.PendingStates{}) {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", "a page needs the states it lists: send state=pending, state=expired or both")
		return nil, false
	}
	if query.Has("sort") && query.Get("sort") != "requested_at" {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", "sort is requested_at, for the oldest first; without it a page lists the newest first")
		return nil, false
	}
	page = &requests.PendingPage{Limit: min(limit, maxPendingPage), OldestFirst: query.Has("sort")}
	if query.Has("after") {
		if page.After = decodePendingCursor(query.Get("after")); page.After == nil {
			writeError(w, http.StatusBadRequest, "PAGE_INVALID", "after is not the next_after of a page this broker answered")
			return nil, false
		}
	}
	return page, true
}

func encodePendingCursor(cursor *requests.PendingCursor) string {
	if cursor == nil {
		return ""
	}
	raw, _ := json.Marshal(cursor) // a time and a string always encode
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodePendingCursor(after string) *requests.PendingCursor {
	raw, err := base64.RawURLEncoding.DecodeString(after)
	if err != nil {
		return nil
	}
	var cursor requests.PendingCursor
	if json.Unmarshal(raw, &cursor) != nil || cursor.RequestedAt.IsZero() || !record.ValidID(cursor.RecordID) {
		return nil
	}
	return &cursor
}

// pendingStates reads the repeatable ?state= values of GET /v1/pending and GET /v1/pending/count,
// refusing any value but "pending" and "expired" with 400 STATE_INPUT. No value at all is
// requests.PendingStates' zero value. For the list that is the one from before a record had a state,
// so a Dispatch build that sends none reads what it always read.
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
