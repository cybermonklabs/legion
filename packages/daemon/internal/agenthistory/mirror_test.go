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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const listenerToken = "envoy-bearer"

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

func (c *fakeClock) fire(w fakeWait) {
	c.mu.Lock()
	c.now = c.now.Add(w.d)
	now := c.now
	c.mu.Unlock()
	w.fire <- now
}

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

type beat struct {
	Answering bool   `json:"answering"`
	UpdatedAt string `json:"updated_at"`
}

type standIn struct {
	t          *testing.T
	mu         sync.Mutex
	status     map[string]int
	conflict   string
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
		if !ok || !claim.IsRole(role) || err != nil || string(token) != entry.RoleToken {
			return Entry{}, fmt.Errorf("role_token %s is no agent token of %s and %s, or %s is no role", entry.RoleToken, entry.LegionProject, entry.Issue, entry.Role)
		}
	}
	if at, err := time.Parse(time.RFC3339, entry.StartedAt); err != nil || at.Location() != time.UTC || !strings.HasSuffix(entry.StartedAt, "Z") {
		return Entry{}, fmt.Errorf("started_at %q is not RFC 3339 UTC", entry.StartedAt)
	}
	switch entry.Harness {
	case "omp", "claude", "codex", "goose_acp":
	default:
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
		{"another role's name", "legion-sjawharlegion-legion-7-reviewer-2", true},
		{"a place of the pod", "legion-sjawharlegion-legion-7-place-1", true},
		{"a task's slot", "legion-sjawharlegion-legion-7-task-7f569b224f5a3668621f69bf", true},
		{"a plan agent", "legion-sjawharlegion-legion-7-alice", true},
		{"other issue", "legion-sjawharlegion-legion-8-implementer-2", false},
		{"a place of another issue", "legion-sjawharlegion-legion-8-place-1", false},
		{"other project", "legion-otherproject-legion-7-implementer-2", false},
		{"the controller's token", "legion-sjawharlegion-controller", false},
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

func TestTheMirrorKeepsEachProgramNameAndRefusesWhatIsNone(t *testing.T) {
	t.Parallel()
	listener, server := newStandIn(t)
	st := &fakeStore{}
	for i, harness := range []runtime.Backend{"unknown-backend", "omp", "claude", "codex", "goose_acp"} {
		row := testerRow(t, "ses-"+string(harness), i)
		row.Harness = harness
		st.rows = append(st.rows, row)
	}
	log := &logs{}
	mirror := NewMirror(MirrorConfig{BaseURL: server.URL, Token: listenerToken, Project: legionProject, Store: st, Log: log.logger()})
	if result := mirror.writeAll(t.Context()); result != registrywrite.Sent {
		t.Fatalf("the history write came to %v, want sent", result)
	}
	batches, _, _ := listener.snapshot()
	var got []string
	for _, batch := range batches {
		for _, entry := range batch {
			got = append(got, entry.SessionID+":"+entry.Harness)
		}
	}
	if want := []string{"ses-omp:omp", "ses-claude:claude", "ses-codex:codex", "ses-goose_acp:goose_acp"}; !slices.Equal(got, want) {
		t.Errorf("mirrored conversations = %v, want %v", got, want)
	}
	if lines := log.lines("does not write the conversation", "session=ses-unknown-backend"); len(lines) != 1 {
		t.Errorf("the unknown session rejection logged %v, want one refusal", lines)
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

func TestTheMirrorWritesAnAgentInAPlaceOrUnderAPlanNameUnderItsRole(t *testing.T) {
	t.Parallel()
	listener, server := newStandIn(t)
	conversation := func(session string, role claim.Role, token claim.Token, minute int) store.AgentConversation {
		r := testerRow(t, session, minute)
		r.Role, r.Token = role, token
		return r
	}
	taken := []store.AgentConversation{
		conversation("ses-retro", "retro", "legion-sjawharlegion-legion-7-place-1", 0),
		conversation("ses-planner", claim.RolePlanner, "legion-sjawharlegion-legion-7-task-7f569b224f5a3668621f69bf", 1),
		conversation("ses-alice", claim.RoleImplementer, "legion-sjawharlegion-legion-7-alice", 2),
	}
	refused := []store.AgentConversation{
		conversation("ses-other-issue", "retro", "legion-sjawharlegion-legion-8-place-1", 3),
		conversation("ses-other-project", "retro", "legion-otherproject-legion-7-place-1", 4),
	}
	st := &fakeStore{rows: append(slices.Clone(taken), refused...)}
	log := &logs{}
	m, clock := runMirror(t, server, st, log)
	clock.wait(t)
	batches, _, _ := listener.snapshot()
	if len(batches) != 1 || len(batches[0]) != len(taken) {
		t.Fatalf("boot batches = %+v; want the entries of the %d agents in a place or under a plan's name, and none of another issue or project", batches, len(taken))
	}
	for i, row := range taken {
		if got := batches[0][i]; got.SessionID != row.Session || got.RoleToken != string(row.Token) || got.Role != string(row.Role) || got.Issue != row.Issue {
			t.Errorf("boot entry = %+v; want session %s of role %s under its claim's token %s", got, row.Session, row.Role, row.Token)
		}
	}
	for _, row := range refused {
		if lines := log.lines("does not write the conversation", "session="+row.Session); len(lines) != 1 {
			t.Errorf("the refusal of %s, whose token %s is of another issue or project, logged %q; want one line", row.Session, row.Token, lines)
		}
	}
	recorder := Recorder{Store: st, Harness: ompHarness, Now: clock.Now, Mirror: m, Log: log.logger()}
	recorder.Registered(context.Background(), supervise.Claim{
		Token: "legion-sjawharlegion-legion-7-place-2", Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-7", Role: claim.RoleMerger,
		Session: "ses-merger", SessionFile: "/sessions/ses-merger.jsonl",
	})
	clock.wait(t)
	_, puts, _ := listener.snapshot()
	if len(puts) != 1 || puts[0].SessionID != "ses-merger" || puts[0].RoleToken != "legion-sjawharlegion-legion-7-place-2" || puts[0].Role != "merger" {
		t.Fatalf("registration puts = %+v; want the merger's session in place-2 under its role", puts)
	}
}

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

func runMirror(t *testing.T, server *httptest.Server, st Store, log *logs) (*Mirror, *fakeClock) {
	t.Helper()
	return runMirrorOf(t, server, MirrorConfig{Answering: true, Store: st, Log: log.logger()})
}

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
		testwait.Receive(t, "the mirror's Run to end", done)
	})
	return m, clock
}

func TestTheBootWritesTheHistoryInBatchesWithinTheMirrorsBounds(t *testing.T) {
	listener, server := newStandIn(t)
	st := &fakeStore{}
	for i := range 600 {
		st.rows = append(st.rows, testerRow(t, fmt.Sprintf("ses-%04d", i), 0))
	}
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
			t.Errorf("batch %d holds %d entries, over %d", i, len(batch), batchEntries)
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
		t.Errorf("batch sizes %v, want %d twice, then batches the 1 MiB bound cuts", sizes, batchEntries)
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

func TestEachRegistrationIsOnePutOfItsSession(t *testing.T) {
	listener, server := newStandIn(t)
	st := &fakeStore{}
	log := &logs{}
	m, clock := runMirror(t, server, st, log)
	clock.fire(clock.wait(t))
	clock.wait(t)

	registeredAt := clock.Now()
	claudeHarness := func(claim.Role) runtime.Backend { return runtime.BackendClaude }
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

func TestReregistrationKeepsTheHarnessOfTheProcessThatLaunched(t *testing.T) {
	t.Parallel()
	listener, server := newStandIn(t)
	st := &fakeStore{}
	log := (&logs{}).logger()
	mirror := NewMirror(MirrorConfig{BaseURL: server.URL, Token: listenerToken, Project: legionProject, Store: st, Log: log})
	if result := mirror.writeAll(t.Context()); result != registrywrite.Sent {
		t.Fatalf("initial mirror write = %v, want sent", result)
	}
	recorder := Recorder{
		Store: st, Harness: func(claim.Role) runtime.Backend { return runtime.BackendCodex },
		Now: func() time.Time { return backfillNow }, Mirror: mirror, Log: log,
	}
	for _, backend := range []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude} {
		c := supervise.Claim{
			Token: token(t, "LEGION-7", claim.RoleImplementer), Project: legionProject, Issue: "LEGION-7",
			Role: claim.RoleImplementer, Session: "ses-" + string(backend), SessionRun: supervise.SessionRun{Backend: backend},
		}
		recorder.Registered(t.Context(), c)
	}
	if len(st.rows) != 2 || st.rows[0].Harness != "omp" || st.rows[1].Harness != "claude" {
		t.Errorf("registered conversations = %+v, want the original omp and claude harnesses under the Codex opt-in", st.rows)
	}
	if result := mirror.writeAll(t.Context()); result != registrywrite.Sent {
		t.Fatalf("mirror write = %v, want sent", result)
	}
	_, puts, _ := listener.snapshot()
	if len(puts) != 2 || puts[0].Harness != "omp" || puts[1].Harness != "claude" {
		t.Errorf("mirrored registrations = %+v, want the original omp and claude harnesses", puts)
	}
}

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
