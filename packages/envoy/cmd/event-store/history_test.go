package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHistoryStore answers the history copy's requests as ClickHouse would behind the door: the
// scan of the oldest stored message on each cut source's subjects, published at the time sources
// holds under the source's name, and inserts, which it keeps line by line in the order they
// arrived. An insert of more lines than limit is refused with code.
type fakeHistoryStore struct {
	mu      sync.Mutex
	sources map[string]int64
	lines   []string
	bodies  []int
	limit   int
	code    string
	status  int
}

func (s *fakeHistoryStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.HasPrefix(query, "SELECT toString(toUnixTimestamp64Nano(minIf("):
		row := map[string]string{}
		for _, source := range cutSources {
			published, held := s.sources[source.name]
			row[source.name], row[source.name+"_count"] = fmt.Sprint(published), "0"
			if held {
				row[source.name+"_count"] = "1"
			}
		}
		answer, _ := json.Marshal(row)
		fmt.Fprintf(w, "%s\n", answer)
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

func TestHistoryRefusesToStartWhileACutSourceHasNoStoredMessage(t *testing.T) {
	// The database URL names a port nothing listens on: reaching it is a connection error, which a
	// refusal comes before.
	const unreachable = "postgres://history@127.0.0.1:1/dispatch?connect_timeout=1"
	oldest := time.Date(2026, 12, 14, 12, 0, 0, 123456789, time.UTC).UnixNano()
	every := map[string]int64{}
	for at, source := range cutSources {
		every[source.name] = oldest + int64(at)*int64(time.Hour)
	}
	without := func(names ...string) map[string]int64 {
		held := maps.Clone(every)
		for _, name := range names {
			delete(held, name)
		}
		return held
	}
	lacking := func(name string) string {
		for _, source := range cutSources {
			if source.name == name {
				return "no " + source.lacking
			}
		}
		t.Fatalf("no cut source %s", name)
		return ""
	}
	store := &fakeHistoryStore{}
	h, _ := historyBehindDoor(t, store, 0, false)
	for _, missing := range [][]string{
		{"github_family"},
		{"state_lane"},
		{dispatchLanesCut},
		{dispatchLanesCut, "step_recorded"},
	} {
		store.sources = without(missing...)
		err := h.run(context.Background(), unreachable)
		if err == nil {
			t.Fatalf("run with no message of %q = nil, want a refusal", missing)
		}
		for _, source := range cutSources {
			want := slices.Contains(missing, source.name) && !source.nodes
			if named := strings.Contains(err.Error(), lacking(source.name)); named != want {
				t.Errorf("run with no message of %q = %v: names %s %t, want %t", missing, err, source.name, named, want)
			}
		}
	}
	store.sources = map[string]int64{}
	err := h.run(context.Background(), unreachable)
	for _, source := range cutSources {
		if named := err != nil && strings.Contains(err.Error(), lacking(source.name)); named == source.nodes {
			t.Errorf("run on an empty bus = %v: names %s %t, want %t", err, source.name, named, !source.nodes)
		}
	}
	// A source that gates only the step, run and plan tables refuses nothing: with every other
	// source stored, the copy goes on to Postgres, and cuts names what those tables wait for.
	for _, missing := range [][]string{{"step_recorded", "plan_recorded"}, {"plan_recorded"}, {"server_started"}} {
		store.sources = without(missing...)
		if err := h.run(context.Background(), unreachable); err == nil || !strings.Contains(err.Error(), "connect to Dispatch's database") {
			t.Errorf("run with no message of %q = %v, want it to reach the database", missing, err)
		}
		_, waiting, err := h.cuts(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, name := range missing {
			want = append(want, strings.TrimPrefix(lacking(name), "no "))
		}
		if !slices.Equal(waiting, want) {
			t.Errorf("with no message of %q the step, run and plan tables wait for %q, want %q", missing, waiting, want)
		}
	}
	// The control: with a message of every source stored, the copy goes on to Postgres. Each source
	// that cuts gives the oldest message's publish time plus the margin, rounded up to the
	// microsecond; the sources that only gate the start give no cut.
	store.sources = every
	cuts, waiting, err := h.cuts(context.Background())
	if err != nil || len(waiting) != 0 {
		t.Fatalf("cuts with every source stored: %v, the step, run and plan tables waiting for %q", err, waiting)
	}
	for _, source := range cutSources {
		got, bound := cuts[source.name].(time.Time)
		if !source.cuts {
			if bound {
				t.Errorf("%s only gates the start, and gives the cut %s", source.name, got)
			}
			continue
		}
		if want := microsecondAfter(time.Unix(0, every[source.name]).Add(10 * time.Minute)); !got.Equal(want) {
			t.Errorf("cut of %s %s, want the oldest stored message's publish time plus 10 minutes, %s", source.name, got, want)
		}
	}
	if want := []string{dispatchLanesCut}; !slices.Equal(slices.Sorted(maps.Keys(cuts)), want) {
		t.Errorf("the cuts given are %v, want those of %v alone", slices.Sorted(maps.Keys(cuts)), want)
	}
	err = h.run(context.Background(), unreachable)
	if err == nil || !strings.Contains(err.Error(), "connect to Dispatch's database") {
		t.Fatalf("run with every source stored = %v, want it to reach the database", err)
	}
}

// TestHistoryCutSourcesReadTheLanesThatCarryWrites holds each cut's subjects to the lanes that
// carry its table's writes, matching each condition's patterns with Go's RE2, as ClickHouse's
// match() does.
func TestHistoryCutSourcesReadTheLanesThatCarryWrites(t *testing.T) {
	literal := regexp.MustCompile(`match\(subject, '((?:[^'\\]|\\.)*)'\)`)
	matches := func(condition, subject string) bool {
		// The conditions are an OR of patterns, or one pattern and an endsWith.
		any := false
		for _, found := range literal.FindAllStringSubmatch(condition, -1) {
			pattern := strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(found[1])
			if regexp.MustCompile(pattern).MatchString(subject) {
				any = true
			}
		}
		if suffix := regexp.MustCompile(`endsWith\(subject, '([^']*)'\)`).FindStringSubmatch(condition); suffix != nil {
			return any && strings.HasSuffix(subject, suffix[1])
		}
		return any
	}
	source := map[string]string{}
	for _, s := range cutSources {
		source[s.name] = s.subjects
	}
	for _, c := range []struct {
		source, subject string
		carries         bool
	}{
		{"state_lane", "notifications.legion.legion-hist.state", true},
		{"state_lane", "notifications.legion.wake", false},
		{"state_lane", "notifications.legion.legion-hist.wake", false},
		{"state_lane", "notifications.legion.HIST.agents.session-1", false},
		{"state_lane", "notifications.legion.HIST.controller", false},
		{"state_lane", "notifications.legion.a.b.state", false},
		{dispatchLanesCut, "notifications.dispatch.issue.HIST-1.comment.created", true},
		{dispatchLanesCut, "notifications.dispatch.issue.HIST.HIST-1.comment.created", true},
		{dispatchLanesCut, "notifications.dispatch.document.HIST.spec.artifact.version", true},
		{dispatchLanesCut, "notifications.dispatch.project.HIST.project.updated", true},
		{dispatchLanesCut, "notifications.dispatch.server.started", false},
		{"step_recorded", "notifications.dispatch.issue.HIST-4.step.recorded", true},
		{"step_recorded", "notifications.dispatch.issue.HIST.HIST-4.step.recorded", true},
		{"step_recorded", "notifications.dispatch.issue.HIST-4.plan.recorded", false},
		{"plan_recorded", "notifications.dispatch.issue.HIST.HIST-5.plan.recorded", true},
		{"plan_recorded", "notifications.dispatch.server.plan.recorded", false},
		{"server_started", "notifications.dispatch.server.started", true},
		{"server_started", "notifications.dispatch.issue.HIST-4.step.recorded", false},
		{"legion_family", "notifications.legion.wake", true},
		{"dispatch_family", "notifications.dispatch.server.started", true},
		{"github_family", "notifications.github.acme.widgets.pull_request", true},
	} {
		if got := matches(source[c.source], c.subject); got != c.carries {
			t.Errorf("%s on %s = %t, want %t (condition %s)", c.source, c.subject, got, c.carries, source[c.source])
		}
	}
}
