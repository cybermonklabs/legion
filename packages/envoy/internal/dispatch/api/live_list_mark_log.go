package api

import (
	"net/http"
	"strconv"
	"sync"
)

// listMarkLog is the test hooks' record of actual mark handoffs, before a kind matches its row
// sets. The key aggregates the reader's logical views of a kind, not their tabs. IDs are kept in
// delivery order, including repeats, so the burst check can detect a duplicate handoff. Register
// allocates this log only under TestHooksEnabled; production keeps none.
type listMarkLog struct {
	mu     sync.Mutex
	events map[listMarkLogKey][]int64
}

type listMarkLogKey struct {
	reader, kind string
}

// recordMarkLocked records the intake's handoff to view, with the hub's lock already held. It is
// called only in applyMarks' initial per-view callback, never when a queued mark is evaluated
// again after a read. A kind that matches no row still received the mark and is recorded.
func (h *listHub) recordMarkLocked(view *listView, id int64) {
	log := h.server.listMarkLog
	if log == nil {
		return
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	key := listMarkLogKey{reader: view.reader, kind: view.kind}
	log.events[key] = append(log.events[key], id)
}

// read answers the reader's handoffs as decimal IDs, copied into the response's own strings.
func (log *listMarkLog) read(reader, kind string) listMarkLogResponse {
	if log == nil {
		return listMarkLogResponse{Events: []string{}}
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	ids := log.events[listMarkLogKey{reader: reader, kind: kind}]
	events := make([]string, len(ids))
	for index, id := range ids {
		events[index] = strconv.FormatInt(id, 10)
	}
	return listMarkLogResponse{Events: events}
}

// reset drops the whole log, on each process that the list settings reset reaches.
func (log *listMarkLog) reset() {
	if log == nil {
		return
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	clear(log.events)
}

type listMarkLogResponse struct {
	Events []string `json:"events"`
}

type listMarkLogQuery struct {
	Reader string `query:"reader"`
	Kind   string `query:"kind"`
}

// getListMarkLog is GET /api/v1/live/_test/list-marks: this process's actual per-view mark
// handoffs for reader and kind since the last reset (DELETE /api/v1/live/_test/list-settings). It
// is mounted only under TestHooksEnabled.
func (s *server) getListMarkLog(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	WriteJSON(w, http.StatusOK, s.listMarkLog.read(query.Get("reader"), query.Get("kind")))
}
