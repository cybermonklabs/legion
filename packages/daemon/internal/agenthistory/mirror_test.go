package agenthistory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/registrywrite"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const listenerToken = "envoy-bearer"

// fakeClock hands every wait the mirror asks for to the test, which fires it.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan fakeWait
}

type fakeWait struct {
	d    time.Duration
	fire chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC), waits: make(chan fakeWait, 64)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	w := fakeWait{d: d, fire: make(chan time.Time, 1)}
	c.waits <- w
	return w.fire
}

// wait is the next wait the mirror asks for, once its pass is over.
func (c *fakeClock) wait(t *testing.T) fakeWait {
	t.Helper()
	select {
	case w := <-c.waits:
		return w
	case <-time.After(10 * time.Second):
		t.Fatal("the mirror asked for no wait")
		return fakeWait{}
	}
}

// fire moves time to the wait's end and ends it.
func (c *fakeClock) fire(w fakeWait) {
	c.mu.Lock()
	c.now = c.now.Add(w.d)
	now := c.now
	c.mu.Unlock()
	w.fire <- now
}

// fakeStore holds the history in memory.
type fakeStore struct {
	mu   sync.Mutex
	rows []store.AgentConversation
}

func (s *fakeStore) RegisterConversation(_ context.Context, c store.AgentConversation) (store.AgentConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.Source = store.ConversationRegistered
	s.rows = append(s.rows, c)
	return c, nil
}

func (s *fakeStore) ScanConversations(context.Context, []store.AgentConversation) (int, error) {
	return 0, fmt.Errorf("the mirror scans nothing")
}

func (s *fakeStore) HeldSessions(context.Context, string) ([]store.HeldSession, error) {
	return nil, fmt.Errorf("the mirror reads no held session")
}

func (s *fakeStore) AgentConversations(_ context.Context, project string) ([]store.AgentConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []store.AgentConversation
	for _, row := range s.rows {
		if row.Project == project {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// unreadStore is a history whose read ends with its context, as the store's does, and otherwise
// fails with failure.
type unreadStore struct {
	fakeStore
	failure error
}

func (s *unreadStore) AgentConversations(ctx context.Context, _ string) ([]store.AgentConversation, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read the conversations: %w", err)
	}
	return nil, s.failure
}

// A read of the history that the daemon's stop ended, by cancelling the context the mirror runs on,
// is no failure: the mirror logs nothing of it, and stops. The control is a read that fails under a
// live context, logged at WARN to be tried again.
func TestAHistoryReadTheStopEndedLogsNothing(t *testing.T) {
	_, server := newStandIn(t)
	log := &logs{}
	st := &unreadStore{failure: errors.New("the database did not answer")}
	m := NewMirror(MirrorConfig{BaseURL: server.URL + "/", Token: listenerToken, Project: legionProject, Store: st, Clock: newFakeClock(), Log: log.logger()})
	stopped, stop := context.WithCancel(context.Background())
	stop()
	if result := m.writeAll(stopped); result != registrywrite.Failed {
		t.Fatalf("a read the stop ended came to %v, want it tried again (Failed)", result)
	}
	if lines := log.lines("could not read its conversation history"); len(lines) != 0 {
		t.Fatalf("a read the stop ended was logged: %q", lines)
	}
	if result := m.writeAll(context.Background()); result != registrywrite.Failed {
		t.Fatalf("a failed read came to %v, want it tried again (Failed)", result)
	}
	if lines := log.lines("level=WARN", "could not read its conversation history"); len(lines) != 1 {
		t.Fatalf("a failed read under a live context logged %q, want one WARN line", lines)
	}
}

// beat is one heartbeat the stand-in took.
type beat struct {
	Answering bool   `json:"answering"`
	UpdatedAt string `json:"updated_at"`
}

// standIn is the Envoy listener's Legion agent registry: PUT /v1/legion/agents/sessions/{id} with
// one full entry whose session_id is the path's, PUT /v1/legion/agents with at most 256 entries,
// each validated before any is written (400 naming the index), a re-put changing a session's
// binding refused 409, a session whose stored entry does not decode answered 500, and PUT
// /v1/legion/projects/{project} {answering, updated_at}; every route behind the listener's bearer.
// It holds a batch to the mirror's own 1 MiB (batchBytes), what an older listener takes, rather
// than today's 4 MiB. status answers a route in place of all that (0 for none).
type standIn struct {
	t      *testing.T
	mu     sync.Mutex
	status map[string]int
	// conflict is a session whose stored binding every put of it changes.
	conflict string
	// unreadable is a session whose stored entry the listener cannot decode: every put of it, alone
	// or in a batch, is answered 500 with the code listenerwire.CodeMalformedRecord, or with no
	// code when uncoded is set.
	unreadable string
	uncoded    bool

	batches [][]Entry
	puts    []Entry
	beats   []beat
}

func newStandIn(t *testing.T) (*standIn, *httptest.Server) {
	s := &standIn{t: t, status: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	return s, server
}

func (s *standIn) setStatus(route string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[route] = status
}

func (s *standIn) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+listenerToken {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, `{"error":"read"}`, http.StatusBadRequest)
		return
	}
	route := ""
	switch {
	case r.URL.Path == "/v1/legion/agents":
		route = "batch"
	case strings.HasPrefix(r.URL.Path, "/v1/legion/agents/sessions/"):
		route = "session"
	case strings.HasPrefix(r.URL.Path, "/v1/legion/projects/"):
		route = "project"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if status := s.status[route]; status != 0 || route == "" || r.Method != http.MethodPut {
		if status == 0 {
			status = http.StatusNotFound
		}
		http.Error(w, `{"error":"not found"}`, status)
		return
	}
	switch route {
	case "batch":
		if len(body) > batchBytes {
			s.t.Errorf("a batch of %d bytes, over the mirror's 1 MiB bound", len(body))
			http.Error(w, `{"error":"too large"}`, http.StatusRequestEntityTooLarge)
			return
		}
		var batch struct {
			Entries []json.RawMessage `json:"entries"`
		}
		if err := strictly(body, &batch); err != nil || len(batch.Entries) == 0 || len(batch.Entries) > batchEntries {
			s.t.Errorf("a batch the route refuses (%d entries): %v", len(batch.Entries), err)
			http.Error(w, `{"error":"bad batch"}`, http.StatusBadRequest)
			return
		}
		var entries []Entry
		for i, raw := range batch.Entries {
			entry, err := s.entry(raw)
			if err != nil {
				http.Error(w, fmt.Sprintf(`{"error":"entry %d: %v"}`, i, err), http.StatusBadRequest)
				return
			}
			if entry.SessionID == s.conflict {
				http.Error(w, `{"error":"legion agent `+entry.SessionID+` is recorded for another issue"}`, http.StatusConflict)
				return
			}
			if entry.SessionID == s.unreadable {
				s.answerUnreadable(w)
				return
			}
			entries = append(entries, entry)
		}
		s.batches = append(s.batches, entries)
	case "session":
		entry, err := s.entry(body)
		if err != nil || "/v1/legion/agents/sessions/"+entry.SessionID != r.URL.Path {
			s.t.Errorf("a session put the route refuses (%s): %v", r.URL.Path, err)
			http.Error(w, `{"error":"bad entry"}`, http.StatusBadRequest)
			return
		}
		if entry.SessionID == s.conflict {
			http.Error(w, `{"error":"legion agent `+entry.SessionID+` is recorded for another issue"}`, http.StatusConflict)
			return
		}
		if entry.SessionID == s.unreadable {
			s.answerUnreadable(w)
			return
		}
		s.puts = append(s.puts, entry)
	case "project":
		var b beat
		if err := strictly(body, &b); err != nil || r.URL.Path != "/v1/legion/projects/"+legionProject {
			s.t.Errorf("a heartbeat the route refuses (%s): %v", r.URL.Path, err)
			http.Error(w, `{"error":"bad heartbeat"}`, http.StatusBadRequest)
			return
		}
		s.beats = append(s.beats, b)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{}`))
}

// answerUnreadable is the listener's answer to a put of the session whose stored entry it cannot
// decode (writeLegionAgentError of legionagents.ErrMalformedRecord): 500 with no Retry-After,
// naming the record, and the code listenerwire.CodeMalformedRecord unless uncoded leaves it out.
func (s *standIn) answerUnreadable(w http.ResponseWriter) {
	answer := listenerwire.APIError{Error: "envoy: the legion agent registry holds a record it cannot decode: malformed legion agent registry record: legion agent " +
		s.unreadable + ": invalid character 'o' in literal null (expecting 'u')"}
	if !s.uncoded {
		answer.Code = listenerwire.CodeMalformedRecord
	}
	body, err := json.Marshal(answer)
	if err != nil {
		s.t.Errorf("encode the unreadable answer: %v", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(listenerwire.FaultStatus)
	_, _ = w.Write(body)
}

// entry is raw as the contract's entry: exactly its eight fields, an agent token of its role on
// legion_project and issue, and the time RFC 3339 UTC.
func (s *standIn) entry(raw []byte) (Entry, error) {
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Entry{}, err
	}
	want := []string{"harness", "issue", "legion_project", "role", "role_token", "session_id", "started_at", "title"}
	got := make([]string, 0, len(fields))
	for key := range fields {
		got = append(got, key)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return Entry{}, fmt.Errorf("fields %v, want %v", got, want)
	}
	var entry Entry
	if err := strictly(raw, &entry); err != nil {
		return Entry{}, err
	}
	role := claim.Role(entry.Role)
	if role == claim.RoleController {
		if entry.Issue != "" || entry.RoleToken != string(claim.ControllerToken(entry.LegionProject)) {
			return Entry{}, fmt.Errorf("the controller's entry names issue %q and role_token %s, want none and %s",
				entry.Issue, entry.RoleToken, claim.ControllerToken(entry.LegionProject))
		}
	} else {
		_, agent, ok := claim.Token(entry.RoleToken).Cut()
		token, err := claim.AgentToken(entry.LegionProject, entry.Issue, agent)
		numbered, isNumbered := claim.NumberedAgentRole(string(agent), []claim.Role{role})
		ofRole := agent == claim.RoleAgentName(role) || isNumbered && numbered == role
		if !ok || !ofRole || err != nil || string(token) != entry.RoleToken {
			return Entry{}, fmt.Errorf("role_token %s is not the one %s, %s and %s build", entry.RoleToken, entry.LegionProject, entry.Issue, entry.Role)
		}
	}
	if at, err := time.Parse(time.RFC3339, entry.StartedAt); err != nil || at.Location() != time.UTC || !strings.HasSuffix(entry.StartedAt, "Z") {
		return Entry{}, fmt.Errorf("started_at %q is not RFC 3339 UTC", entry.StartedAt)
	}
	if entry.Harness != "omp" && entry.Harness != "claude" {
		return Entry{}, fmt.Errorf("harness %q", entry.Harness)
	}
	return entry, nil
}

func strictly(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

func (s *standIn) snapshot() (batches [][]Entry, puts []Entry, beats []beat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.batches), slices.Clone(s.puts), slices.Clone(s.beats)
}

// testerRow is a registered conversation of LEGION-7's tester (in the Dispatch project LEGION,
// under the Legion project token sjawharlegion).
func testerRow(t *testing.T, session string, minute int) store.AgentConversation {
	t.Helper()
	return store.AgentConversation{
		Session: session, Project: legionProject, Issue: "LEGION-7", Role: claim.RoleTester, Token: token(t, "LEGION-7", claim.RoleTester),
		Harness: runtime.BackendOmp, Location: "/sessions/" + session + ".jsonl",
		StartedAt: time.Date(2026, 10, 20, 9, minute, 0, 0, time.UTC), Source: store.ConversationRegistered,
	}
}

func TestEntryOfPreservesNumberedAgentTokenAndRejectsMismatchedClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token claim.Token
		valid bool
	}{
		{"first agent", "legion-sjawharlegion-legion-7-implementer", true},
		{"numbered agent", "legion-sjawharlegion-legion-7-implementer-2", true},
		{"other role", "legion-sjawharlegion-legion-7-reviewer-2", false},
		{"other issue", "legion-sjawharlegion-legion-8-implementer-2", false},
		{"other project", "legion-otherproject-legion-7-implementer-2", false},
		{"malformed token", "implementer-2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := testerRow(t, "ses-implementer-2", 0)
			row.Role, row.Token = claim.RoleImplementer, tc.token
			got, why := entryOf(row)
			if !tc.valid {
				if why == "" || got != (Entry{}) {
					t.Fatalf("entry = %+v, refusal %q; want the mismatched claim rejected", got, why)
				}
				return
			}
			want := Entry{SessionID: row.Session, LegionProject: legionProject, Issue: row.Issue, Role: "implementer",
				RoleToken: string(tc.token), Title: "Legion implementer · LEGION-7", Harness: "omp",
				StartedAt: row.StartedAt.UTC().Format(registryTime)}
			if why != "" || got != want {
				t.Fatalf("entry = %+v, refusal %q; want %+v with the actual claim token", got, why, want)
			}
		})
	}
}

func TestMirrorPublishesNumberedAgentsActualTokenAtBootAndRegistration(t *testing.T) {
	t.Parallel()
	listener, server := newStandIn(t)
	first := testerRow(t, "ses-implementer", 0)
	first.Role, first.Token = claim.RoleImplementer, "legion-sjawharlegion-legion-7-implementer"
	numbered := first
	numbered.Session, numbered.Token = "ses-implementer-2", "legion-sjawharlegion-legion-7-implementer-2"
	st := &fakeStore{rows: []store.AgentConversation{first, numbered}}
	log := &logs{}
	m, clock := runMirror(t, server, st, log)
	clock.wait(t)
	batches, _, _ := listener.snapshot()
	if len(batches) != 1 || len(batches[0]) != 2 {
		t.Fatalf("boot batches = %+v; want both agents' conversations", batches)
	}
	for i, row := range []store.AgentConversation{first, numbered} {
		if got := batches[0][i]; got.SessionID != row.Session || got.RoleToken != string(row.Token) || got.Role != "implementer" {
			t.Errorf("boot entry = %+v; want session %s under its actual token %s", got, row.Session, row.Token)
		}
	}
	recorder := Recorder{Store: st, Harness: ompHarness,
		Now: clock.Now, Mirror: m, Log: log.logger()}
	recorder.Registered(context.Background(), supervise.Claim{
		Token: numbered.Token, Project: legionProject, Tree: "LEGION-1", Issue: numbered.Issue, Role: numbered.Role,
		Session: "ses-implementer-2-next", SessionFile: "/sessions/ses-implementer-2-next.jsonl",
	})
	clock.wait(t)
	_, puts, _ := listener.snapshot()
	if len(puts) != 1 || puts[0].SessionID != "ses-implementer-2-next" || puts[0].RoleToken != string(numbered.Token) || puts[0].Role != "implementer" {
		t.Fatalf("registration puts = %+v; want the numbered agent's session and actual token", puts)
	}
}

// The project's controller is a Legion agent of its project and of no issue: its registration is
// recorded as an agent's is, and the mirror puts its entry, naming no issue, the role controller
// and the token legion-<project>-controller, titled `Legion controller`. A registration with no
// session, the control, records nothing.
func TestTheRecorderRecordsTheControllersRegistrationAndTheMirrorPutsIt(t *testing.T) {
	t.Parallel()
	listener, server := newStandIn(t)
	st := &fakeStore{}
	log := &logs{}
	m, clock := runMirror(t, server, st, log)
	clock.wait(t)
	recorder := Recorder{Store: st, Harness: ompHarness,
		Now: clock.Now, Mirror: m, Log: log.logger()}
	controller := supervise.Claim{Token: claim.ControllerToken(legionProject), Project: legionProject, Role: claim.RoleController}
	recorder.Registered(context.Background(), controller)
	controller.Session, controller.SessionFile = "ses-controller", "/sessions/ses-controller.jsonl"
	recorder.Registered(context.Background(), controller)
	clock.wait(t)
	_, puts, _ := listener.snapshot()
	want := Entry{SessionID: "ses-controller", LegionProject: legionProject, Role: "controller",
		RoleToken: string(claim.ControllerToken(legionProject)), Title: "Legion controller", Harness: "omp"}
	if len(puts) != 1 {
		t.Fatalf("registration puts = %+v; want the controller's entry alone", puts)
	}
	got := puts[0]
	got.StartedAt = ""
	if got != want {
		t.Fatalf("the controller's entry = %+v; want %+v", got, want)
	}
	if rows, _ := st.AgentConversations(context.Background(), legionProject); len(rows) != 1 || rows[0].Session != "ses-controller" {
		t.Fatalf("recorded conversations = %+v; want the controller's alone", rows)
	}
}

// runMirror runs the mirror of a daemon whose answer loop runs over st against the stand-in until
// the test ends.
func runMirror(t *testing.T, server *httptest.Server, st Store, log *logs) (*Mirror, *fakeClock) {
	t.Helper()
	return runMirrorOf(t, server, MirrorConfig{Answering: true, Store: st, Log: log.logger()})
}

// runMirrorOf runs a mirror of cfg, with the stand-in's address and bearer, the Legion project and
// a fake clock, against the stand-in until the test ends.
func runMirrorOf(t *testing.T, server *httptest.Server, cfg MirrorConfig) (*Mirror, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	cfg.BaseURL, cfg.Token, cfg.Project, cfg.Clock = server.URL+"/", listenerToken, legionProject, clock
	m := NewMirror(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return m, clock
}

// The boot writes the whole history in batches of at most 256 entries and 1 MiB, oldest first,
// each entry exactly the contract's fields with the Legion project token as legion_project, never
// the Dispatch project its issue keys carry. A scanned conversation that would read as its role's
// newest over a registered one is left out; an older one is written.
func TestTheBootWritesTheHistoryInBatchesWithinTheMirrorsBounds(t *testing.T) {
	listener, server := newStandIn(t)
	st := &fakeStore{}
	for i := range 600 {
		st.rows = append(st.rows, testerRow(t, fmt.Sprintf("ses-%04d", i), 0))
	}
	// Session ids long enough that 256 entries would pass 1 MiB.
	long := strings.Repeat("x", 8000)
	for i := range 300 {
		st.rows = append(st.rows, testerRow(t, fmt.Sprintf("long-%04d-%s", i, long), 1))
	}
	older := testerRow(t, "scanned-older", 2)
	older.StartedAt, older.Source = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), store.ConversationScanned
	newer := testerRow(t, "scanned-newer", 59)
	newer.Source = store.ConversationScanned
	st.rows = append(st.rows, older, newer)

	_, clock := runMirror(t, server, st, &logs{})
	clock.wait(t)

	batches, _, _ := listener.snapshot()
	var written []string
	for i, batch := range batches {
		if len(batch) > batchEntries {
			t.Errorf("batch %d holds %d entries, over 256", i, len(batch))
		}
		for _, entry := range batch {
			written = append(written, entry.SessionID)
		}
	}
	if len(batches) < 4 || len(batches[0]) != batchEntries || len(batches[1]) != batchEntries {
		sizes := []int{}
		for _, batch := range batches {
			sizes = append(sizes, len(batch))
		}
		t.Errorf("batch sizes %v, want 256, 256, then batches the 1 MiB bound cuts", sizes)
	}
	var want []string
	for _, row := range st.rows {
		if row.Session != "scanned-newer" {
			want = append(want, row.Session)
		}
	}
	if !slices.Equal(written, want) {
		t.Errorf("wrote %d sessions, want every row but the scanned one newer than the role's registration (%d), in order", len(written), len(want))
	}
	first := batches[0][0]
	wantFirst := Entry{SessionID: "ses-0000", LegionProject: legionProject, Issue: "LEGION-7", Role: "tester",
		RoleToken: "legion-sjawharlegion-legion-7-tester", Title: "Legion tester · LEGION-7", Harness: "omp", StartedAt: "2026-10-20T09:00:00.000Z"}
	if first != wantFirst {
		t.Errorf("the first entry = %+v, want %+v", first, wantFirst)
	}
	if first.LegionProject == "legion" || first.LegionProject == "LEGION" {
		t.Errorf("legion_project %q is the Dispatch project, want the Legion project token", first.LegionProject)
	}
}

// A batch the listener refuses for one entry (a session it holds bound to another issue) is sent
// again an entry at a time: every other entry is written, and the refused one is logged and
// dropped, not sent again.
func TestARefusedBatchIsSentAgainAnEntryAtATime(t *testing.T) {
	listener, server := newStandIn(t)
	listener.conflict = "ses-1"
	st := &fakeStore{rows: []store.AgentConversation{testerRow(t, "ses-0", 0), testerRow(t, "ses-1", 1), testerRow(t, "ses-2", 2)}}
	log := &logs{}
	_, clock := runMirror(t, server, st, log)
	clock.wait(t)

	batches, _, _ := listener.snapshot()
	var written []string
	for _, batch := range batches {
		if len(batch) != 1 {
			t.Errorf("a written batch of %d entries, want each alone after the refusal", len(batch))
		}
		written = append(written, batch[0].SessionID)
	}
	if !slices.Equal(written, []string{"ses-0", "ses-2"}) {
		t.Errorf("wrote %v, want ses-0 and ses-2", written)
	}
	if lines := log.lines("refused an agent registry write", "status=409"); len(lines) != 2 {
		t.Errorf("refusal lines = %d, want the batch's and ses-1's own:\n%s", len(lines), strings.Join(log.lines(), "\n"))
	}
}

// A stored entry the listener cannot decode costs only itself. The listener answers every put of
// that session, alone or in a batch, 500 with the code listenerwire.CodeMalformedRecord: the boot's
// batch holding it is sent again an entry at a time, every other entry of it is written, and the
// bad one is logged once at ERROR naming its key, the listener's cause and the count, and is not
// sent again, with nothing left to try on a backoff. A later registration of that session is
// refused the same way, not logged a second time, and leaves nothing waiting behind it: the next
// registration is written at once. The control is the same listener answering that 500 with no
// code, as a fault it does not name: the batch is Failed and tried again whole on the backoff, no
// entry of it is written or sent alone, and nothing is logged at ERROR.
func TestAStoredEntryTheListenerCannotDecodeCostsOnlyItself(t *testing.T) {
	history := func(t *testing.T) *fakeStore {
		return &fakeStore{rows: []store.AgentConversation{testerRow(t, "ses-0", 0), testerRow(t, "ses-1", 1), testerRow(t, "ses-2", 2)}}
	}
	t.Run("the code names the record", func(t *testing.T) {
		listener, server := newStandIn(t)
		listener.unreadable = "ses-1"
		log := &logs{}
		m, clock := runMirror(t, server, history(t), log)
		if w := clock.wait(t); w.d != time.Minute {
			t.Fatalf("after the boot the mirror waits %s, want the heartbeat's minute: nothing is left to try again", w.d)
		}
		batches, _, _ := listener.snapshot()
		var written []string
		for _, batch := range batches {
			if len(batch) != 1 {
				t.Errorf("a written batch of %d entries, want each alone after the refusal", len(batch))
			}
			written = append(written, batch[0].SessionID)
		}
		if !slices.Equal(written, []string{"ses-0", "ses-2"}) {
			t.Errorf("wrote %v, want ses-0 and ses-2", written)
		}
		malformed := log.lines("level=ERROR", "the Envoy listener holds an agent registry entry it cannot decode",
			"session=ses-1 ", "key=session.ses-1 ", "count=1 ", "legion agent ses-1: invalid character")
		if len(malformed) != 1 {
			t.Errorf("ses-1 was logged at ERROR as %q, want one line naming its key, the count and the listener's cause:\n%s", malformed, strings.Join(log.lines(), "\n"))
		}
		if lines := log.lines("level=WARN", "refused an agent registry write", "path=/v1/legion/agents ", "status=500"); len(lines) != 1 {
			t.Errorf("the batch's refusal was logged %d times, want once:\n%s", len(lines), strings.Join(log.lines(), "\n"))
		}

		m.Put(testerRow(t, "ses-1", 3))
		if w := clock.wait(t); w.d != time.Minute {
			t.Fatalf("after ses-1's registration the mirror waits %s, want the heartbeat's minute: its refusal is not tried again", w.d)
		}
		m.Put(testerRow(t, "ses-3", 4))
		if w := clock.wait(t); w.d != time.Minute {
			t.Fatalf("after ses-3's registration the mirror waits %s, want the heartbeat's minute", w.d)
		}
		if _, puts, _ := listener.snapshot(); len(puts) != 1 || puts[0].SessionID != "ses-3" {
			t.Errorf("puts = %+v, want ses-3's alone: ses-1's is refused and ses-3's waits on nothing", puts)
		}
		if lines := log.lines("level=ERROR"); len(lines) != 1 {
			t.Errorf("ERROR lines = %d, want ses-1's one from the boot:\n%s", len(lines), strings.Join(lines, "\n"))
		}
	})
	t.Run("control: a 500 with no code", func(t *testing.T) {
		listener, server := newStandIn(t)
		listener.unreadable, listener.uncoded = "ses-1", true
		log := &logs{}
		_, clock := runMirror(t, server, history(t), log)
		w := clock.wait(t)
		if w.d < time.Second || w.d > 2*time.Second {
			t.Fatalf("after a 500 with no code the mirror waits %s, want the backoff's first step: the batch is tried again", w.d)
		}
		clock.fire(w)
		if w := clock.wait(t); w.d < 2*time.Second || w.d > 4*time.Second {
			t.Fatalf("after a second 500 with no code the mirror waits %s, want the backoff's second step", w.d)
		}
		if batches, _, _ := listener.snapshot(); len(batches) != 0 {
			t.Errorf("wrote %+v, want nothing: the batch is tried again whole, never an entry at a time", batches)
		}
		if lines := log.lines("level=WARN", "failed an agent registry write; trying again", "path=/v1/legion/agents ", "status=500"); len(lines) != 2 {
			t.Errorf("the batch's failure was logged %d times, want once for each try:\n%s", len(lines), strings.Join(log.lines(), "\n"))
		}
		if lines := log.lines("level=ERROR"); len(lines) != 0 {
			t.Errorf("a 500 with no code was logged at ERROR: %q", lines)
		}
	})
}

// Each registration is one PUT of its session with exactly the contract's fields: the role's
// harness, the registration's time, the title the agent gives itself. A registration that names no
// session records and writes nothing. The controller's is TestTheRecorderRecordsTheControllersRegistrationAndTheMirrorPutsIt.
func TestEachRegistrationIsOnePutOfItsSession(t *testing.T) {
	listener, server := newStandIn(t)
	st := &fakeStore{}
	log := &logs{}
	m, clock := runMirror(t, server, st, log)
	clock.fire(clock.wait(t))
	clock.wait(t)

	registeredAt := clock.Now()
	claudeHarness := func(context.Context, string, claim.Role) runtime.Backend { return runtime.BackendClaude }
	recorder := Recorder{Store: st, Harness: claudeHarness, Now: clock.Now, Mirror: m, Log: log.logger()}
	implementer := supervise.Claim{Token: token(t, "LEGION-7", claim.RoleImplementer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-7",
		Role: claim.RoleImplementer, Session: "4b1c7a52-0d55-4f0e-9b8e-2f1d6c3a9e10", SessionFile: "/state/claude/x/projects/-work/4b1c7a52-0d55-4f0e-9b8e-2f1d6c3a9e10.jsonl"}
	recorder.Registered(context.Background(), implementer)
	clock.wait(t)
	recorder.Registered(context.Background(), supervise.Claim{Token: token(t, "LEGION-8", claim.RoleTester), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-8", Role: claim.RoleTester})

	_, puts, _ := listener.snapshot()
	want := Entry{SessionID: implementer.Session, LegionProject: legionProject, Issue: "LEGION-7", Role: "implementer",
		RoleToken: "legion-sjawharlegion-legion-7-implementer", Title: "Legion implementer · LEGION-7", Harness: "claude",
		StartedAt: registeredAt.UTC().Format("2006-01-02T15:04:05.000Z")}
	if len(puts) != 1 || puts[0] != want {
		t.Errorf("puts = %+v, want one: %+v", puts, want)
	}
	if len(st.rows) != 1 || st.rows[0].Location != implementer.SessionFile || st.rows[0].Harness != runtime.BackendClaude {
		t.Errorf("recorded %+v, want the implementer's registration alone", st.rows)
	}
}

// A daemon whose answer loop runs writes its project's answering key saying so at boot and then
// every minute, each with the clock's time.
func TestTheHeartbeatIsWrittenEveryMinute(t *testing.T) {
	listener, server := newStandIn(t)
	_, clock := runMirror(t, server, &fakeStore{}, &logs{})
	var times []string
	for range 3 {
		times = append(times, clock.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
		w := clock.wait(t)
		if w.d != time.Minute {
			t.Fatalf("the mirror waits %s after a heartbeat, want a minute", w.d)
		}
		clock.fire(w)
	}
	times = append(times, clock.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	clock.wait(t)
	_, _, beats := listener.snapshot()
	if len(beats) != 4 {
		t.Fatalf("heartbeats = %+v, want four: at boot and after each of three minutes", beats)
	}
	for i, at := range times {
		if beats[i] != (beat{Answering: true, UpdatedAt: at}) {
			t.Errorf("heartbeat %d = %+v, want answering at %s", i, beats[i], at)
		}
	}
}

// A daemon whose answer loop does not run says so at boot and every minute, so the listener stops
// handing its project's messages off. With `answers` set it still writes the history; without, it
// writes no entry at all.
func TestTheHeartbeatSaysNotAnsweringWhileTheLoopDoesNotRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store Store
		want  int
	}{
		{name: "answers without the workflow", store: &fakeStore{rows: []store.AgentConversation{testerRow(t, "ses-0", 0)}}, want: 1},
		{name: "no answers", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, server := newStandIn(t)
			_, clock := runMirrorOf(t, server, MirrorConfig{Store: tc.store, Log: (&logs{}).logger()})
			var times []string
			for range 2 {
				times = append(times, clock.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
				w := clock.wait(t)
				if w.d != time.Minute {
					t.Fatalf("the mirror waits %s after a heartbeat, want a minute", w.d)
				}
				clock.fire(w)
			}
			times = append(times, clock.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
			clock.wait(t)
			batches, puts, beats := listener.snapshot()
			if len(beats) != 3 {
				t.Fatalf("heartbeats = %+v, want three: at boot and after each of two minutes", beats)
			}
			for i, at := range times {
				if beats[i] != (beat{Answering: false, UpdatedAt: at}) {
					t.Errorf("heartbeat %d = %+v, want not answering at %s", i, beats[i], at)
				}
			}
			if len(batches) != tc.want || len(puts) != 0 {
				t.Errorf("batches %+v and puts %+v, want %d batches of the history", batches, puts, tc.want)
			}
		})
	}
}

// A listener that predates the registry answers 404 on its routes: each route's first 404 is logged
// once, every write is tried again each minute, and once the listener takes them everything held
// is written.
func TestAnOlderListenersNotFoundIsLoggedOnceAndRetriedEachMinute(t *testing.T) {
	listener, server := newStandIn(t)
	for _, route := range []string{"batch", "project"} {
		listener.setStatus(route, http.StatusNotFound)
	}
	st := &fakeStore{rows: []store.AgentConversation{testerRow(t, "ses-0", 0)}}
	log := &logs{}
	_, clock := runMirror(t, server, st, log)
	for range 3 {
		w := clock.wait(t)
		if w.d != time.Minute {
			t.Fatalf("the mirror waits %s after a 404, want a minute", w.d)
		}
		clock.fire(w)
	}
	w := clock.wait(t)
	for _, route := range []string{"PUT /v1/legion/agents:", "PUT /v1/legion/projects/{project}:"} {
		if lines := log.lines("answers 404 on " + route); len(lines) != 1 {
			t.Errorf("404 lines for %s after four tries = %d, want one:\n%s", route, len(lines), strings.Join(log.lines(), "\n"))
		}
	}
	if batches, _, beats := listener.snapshot(); len(batches) != 0 || len(beats) != 0 {
		t.Fatalf("the stand-in took %+v and %+v while it answered 404", batches, beats)
	}

	for _, route := range []string{"batch", "project"} {
		listener.setStatus(route, 0)
	}
	clock.fire(w)
	clock.wait(t)
	batches, _, beats := listener.snapshot()
	if len(batches) != 1 || batches[0][0].SessionID != "ses-0" || len(beats) != 1 {
		t.Errorf("after the listener took the routes: batches %+v, beats %+v; want the history and a heartbeat", batches, beats)
	}
}

// A listener that refuses the daemon's credential, a 401 or a 403, refuses every write until an
// operator changes the credential or the listener's rule: each route's first refusal is logged once
// at ERROR, naming the status, and every write is tried again each minute, as a 404 is, never on
// the backoff of a failure that can pass. The control is TestAnyOtherFailureIsRetriedOnABackoff.
func TestARefusedCredentialIsLoggedOnceAtErrorAndRetriedEachMinute(t *testing.T) {
	listener, server := newStandIn(t)
	listener.setStatus("batch", http.StatusForbidden)
	listener.setStatus("project", http.StatusUnauthorized)
	st := &fakeStore{rows: []store.AgentConversation{testerRow(t, "ses-0", 0)}}
	log := &logs{}
	_, clock := runMirror(t, server, st, log)
	for range 3 {
		w := clock.wait(t)
		if w.d != time.Minute {
			t.Fatalf("the mirror waits %s after a refused credential, want a minute", w.d)
		}
		clock.fire(w)
	}
	w := clock.wait(t)
	for route, status := range map[string]string{"PUT /v1/legion/agents": "status=403", "PUT /v1/legion/projects/{project}": "status=401"} {
		if lines := log.lines("level=ERROR", "refuses the daemon's credential", route, status); len(lines) != 1 {
			t.Errorf("ERROR lines for %s after four tries = %d, want one:\n%s", route, len(lines), strings.Join(log.lines(), "\n"))
		}
	}
	listener.setStatus("batch", 0)
	listener.setStatus("project", 0)
	clock.fire(w)
	clock.wait(t)
	batches, _, beats := listener.snapshot()
	if len(batches) != 1 || batches[0][0].SessionID != "ses-0" || len(beats) != 1 {
		t.Errorf("after the listener took the credential: batches %+v, beats %+v; want the history and a heartbeat", batches, beats)
	}
}

// Any other failure is tried again on a backoff shorter than the minute a 404 waits, and the
// heartbeat keeps its own minute meanwhile.
func TestAnyOtherFailureIsRetriedOnABackoff(t *testing.T) {
	listener, server := newStandIn(t)
	listener.setStatus("batch", http.StatusServiceUnavailable)
	st := &fakeStore{rows: []store.AgentConversation{testerRow(t, "ses-0", 0)}}
	_, clock := runMirror(t, server, st, &logs{})
	w := clock.wait(t)
	if w.d < time.Second || w.d > 2*time.Second {
		t.Fatalf("the mirror waits %s after a 503, want the backoff's first step", w.d)
	}
	clock.fire(w)
	w = clock.wait(t)
	if w.d < 2*time.Second || w.d > 4*time.Second {
		t.Fatalf("the mirror waits %s after a second 503, want the backoff's second step", w.d)
	}
	listener.setStatus("batch", 0)
	clock.fire(w)
	w = clock.wait(t)
	batches, _, beats := listener.snapshot()
	if len(batches) != 1 || len(beats) != 1 {
		t.Errorf("batches %+v and heartbeats %+v, want the history written once the listener recovered, and one heartbeat within the minute", batches, beats)
	}
	if w.d <= 50*time.Second {
		t.Errorf("the mirror waits %s with everything written, want the rest of the heartbeat's minute", w.d)
	}
}
