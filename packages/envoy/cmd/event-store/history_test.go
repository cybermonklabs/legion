package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHistoryStore answers the history copy's requests as ClickHouse would behind the door: the
// oldest stored message of each family it holds, published an hour after its source wrote it at
// the time families holds, and inserts, which it keeps line by line in the order they arrived. An
// insert of more lines than limit is refused with code.
type fakeHistoryStore struct {
	mu       sync.Mutex
	families map[string]int64
	lines    []string
	bodies   []int
	limit    int
	code     string
	status   int
}

func (s *fakeHistoryStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.HasPrefix(query, "SELECT family"):
		for family, written := range s.families {
			at := time.Unix(0, written).UTC().Format(time.RFC3339Nano)
			payload, _ := json.Marshal(map[string]string{"created_at": at, "at": at})
			row, _ := json.Marshal(map[string]string{"family": family, "published": fmt.Sprint(written + int64(time.Hour)), "payload": string(payload)})
			fmt.Fprintf(w, "%s\n", row)
		}
	case query == historyInsert:
		lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
		if s.limit > 0 && len(lines) > s.limit || slices.Contains(lines, "unsendable") {
			if s.code != "" {
				w.Header().Set("X-ClickHouse-Exception-Code", s.code)
			}
			http.Error(w, "refused", s.status)
			return
		}
		s.bodies = append(s.bodies, len(body))
		s.lines = append(s.lines, lines...)
	default:
		http.Error(w, "unexpected query "+query, http.StatusBadRequest)
	}
}

func (s *fakeHistoryStore) stored() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

// historyBehindDoor serves store behind the stand-in door, with the door's clock moving step at each
// admitted request, and a copy that reads its token from the kubelet's file.
func historyBehindDoor(t *testing.T, store http.Handler, step time.Duration, refresh bool) (*history, *standInDoor) {
	t.Helper()
	door := newStandInDoor(t, store, "events_history", "secret")
	door.step = step
	tokens := newKubelet(t, door)
	if refresh {
		door.afterRequest = tokens.refresh
	}
	server := httptest.NewServer(door)
	t.Cleanup(server.Close)
	return newHistory(server.URL+"/history/", tokens.path), door
}

func numbered(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf(`{"source_id":"%d"}`, i)
	}
	return lines
}

// The door's clock moves 200 s at each request, so ten requests span more than three token
// lifetimes. The copy reads the token file before every request and so sends each one with the
// token the kubelet holds then.
func TestHistoryReadsTheTokenFileBeforeEveryRequest(t *testing.T) {
	store := &fakeHistoryStore{}
	h, door := historyBehindDoor(t, store, 200*time.Second, true)
	h.maxBytes = 1
	lines := numbered(10)
	if err := h.store(context.Background(), lines); err != nil {
		t.Fatalf("store: %v; door refusals %q", err, door.refused())
	}
	if got := store.stored(); !slices.Equal(got, lines) {
		t.Fatalf("stored %q, want %q", got, lines)
	}
	if got := len(store.bodies); got != 10 {
		t.Fatalf("%d inserts, want one per line", got)
	}
}

// The control: with no refresh, the token the copy holds expires during the copy and the door
// refuses the request after it, so the case above can fail.
func TestHistoryStopsAtTheDoorsRefusalOfAnExpiredToken(t *testing.T) {
	store := &fakeHistoryStore{}
	h, door := historyBehindDoor(t, store, 200*time.Second, false)
	h.maxBytes = 1
	err := h.store(context.Background(), numbered(10))
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("store = %v, want the door's 403", err)
	}
	if refusals := door.refused(); len(refusals) != 1 || refusals[0] != "the token's time does not cover now" {
		t.Fatalf("door refusals %q, want one for the expired token", refusals)
	}
	if got := len(store.stored()); got != 4 {
		t.Fatalf("stored %d lines, want the 4 sent while the first token lived (0, 200, 400 and 600 s, inside its 600 s and the door's 60 s of leeway)", got)
	}
}

func TestHistorySendsAnInsertOverTheProfilesBoundAgainAsHalves(t *testing.T) {
	for _, refusal := range []struct {
		name   string
		status int
		code   string
	}{
		{"memory limit", http.StatusInternalServerError, "241"},
		{"run time", http.StatusInternalServerError, "159"},
		{"estimated run time", http.StatusInternalServerError, "160"},
		{"door's body limit", http.StatusRequestEntityTooLarge, ""},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			store := &fakeHistoryStore{limit: 3, status: refusal.status, code: refusal.code}
			h, _ := historyBehindDoor(t, store, 0, false)
			lines := numbered(10)
			if err := h.store(context.Background(), lines); err != nil {
				t.Fatal(err)
			}
			if got := store.stored(); !slices.Equal(got, lines) {
				t.Fatalf("stored %q, want every line once, in order: %q", got, lines)
			}
			// A line that is refused alone cannot be split, and the copy stops naming it.
			err := h.store(context.Background(), []string{"unsendable"})
			if err == nil || !strings.Contains(err.Error(), "insert 1 rows") {
				t.Fatalf("store of a line refused alone = %v, want an error", err)
			}
		})
	}
}

// The control: a refusal that is no bound, here ClickHouse's syntax error, is not sent again.
func TestHistoryStopsAtARefusalThatIsNoBound(t *testing.T) {
	store := &fakeHistoryStore{limit: 3, status: http.StatusBadRequest, code: "62"}
	h, door := historyBehindDoor(t, store, 0, false)
	err := h.store(context.Background(), numbered(10))
	if err == nil || !strings.Contains(err.Error(), "code 62") {
		t.Fatalf("store = %v, want ClickHouse's refusal", err)
	}
	if door.admittedRequests() != 1 || len(store.stored()) != 0 {
		t.Fatalf("%d requests and %d lines stored, want the one refused request", door.admittedRequests(), len(store.stored()))
	}
}

func TestHistoryKeepsEachInsertWithinItsByteBound(t *testing.T) {
	store := &fakeHistoryStore{}
	h, _ := historyBehindDoor(t, store, 0, false)
	h.maxBytes = 64
	lines := numbered(40)
	long := strings.Repeat("x", 100)
	lines = append(lines, long)
	if err := h.store(context.Background(), lines); err != nil {
		t.Fatal(err)
	}
	if got := store.stored(); !slices.Equal(got, lines) {
		t.Fatalf("stored %q, want %q", got, lines)
	}
	for i, size := range store.bodies[:len(store.bodies)-1] {
		if size > h.maxBytes {
			t.Errorf("insert %d carried %d bytes, over the bound of %d", i, size, h.maxBytes)
		}
	}
	if last := store.bodies[len(store.bodies)-1]; last != len(long)+1 {
		t.Errorf("the line longer than the bound went in an insert of %d bytes, want it alone", last)
	}
}

func TestHistoryRefusesToStartWhileAFamilyHasNoStoredMessage(t *testing.T) {
	// The database URL names a port nothing listens on: reaching it is a connection error, which a
	// refusal comes before.
	const unreachable = "postgres://history@127.0.0.1:1/dispatch?connect_timeout=1"
	oldest := time.Date(2026, 12, 14, 12, 0, 0, 123456789, time.UTC).UnixNano()
	store := &fakeHistoryStore{families: map[string]int64{legionFamily: oldest, dispatchFamily: oldest}}
	h, _ := historyBehindDoor(t, store, 0, false)
	err := h.run(context.Background(), unreachable)
	if err == nil || !strings.Contains(err.Error(), "events.bus holds no message of "+githubFamily) || strings.Contains(err.Error(), legionFamily) {
		t.Fatalf("run = %v, want a refusal naming %s alone", err, githubFamily)
	}
	store.families = map[string]int64{}
	err = h.run(context.Background(), unreachable)
	if want := "events.bus holds no message of " + strings.Join(captureFilters, ", "); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("run on an empty bus = %v, want %q", err, want)
	}
	// Every family stored, and no node event: neither steps nor plans have a cut yet.
	store.families = map[string]int64{legionFamily: oldest, dispatchFamily: oldest, githubFamily: oldest}
	err = h.run(context.Background(), unreachable)
	if want := "events.bus holds no " + stepRecorded + ", " + planRecorded; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("run with no node event = %v, want %q", err, want)
	}
	// A step.recorded stored, and no plan.recorded: plans have no cut yet.
	stepCut, planCut := oldest+int64(time.Hour), oldest+int64(2*time.Hour)
	store.families[stepRecorded] = stepCut
	err = h.run(context.Background(), unreachable)
	if err == nil || !strings.Contains(err.Error(), "events.bus holds no "+planRecorded+",") {
		t.Fatalf("run with no %s = %v, want the refusal naming it alone", planRecorded, err)
	}
	// The control: with every family and each node event stored, the copy goes on to Postgres.
	store.families[planRecorded] = planCut
	cuts, err := h.cuts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Each message was published an hour after its source wrote it; the cut is the write time.
	for name, want := range map[string]int64{dispatchFamily: oldest, legionFamily: oldest, stepRecorded: stepCut, planRecorded: planCut} {
		if got := cuts[name]; !got.Equal(time.Unix(0, want)) {
			t.Errorf("cut of %s %s, want the time the oldest stored message's source wrote it, %s", name, got, time.Unix(0, want).UTC())
		}
	}
	err = h.run(context.Background(), unreachable)
	if err == nil || !strings.Contains(err.Error(), "connect to Dispatch's database") {
		t.Fatalf("run with every family stored = %v, want it to reach the database", err)
	}
}
