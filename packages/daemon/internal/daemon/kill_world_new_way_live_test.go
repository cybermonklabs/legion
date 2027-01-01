//go:build e2e && linux

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/killtest/judge"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	killWorldCommandsVariable = "KILLTEST_DISPATCH_CLI"
	killWorldPlan             = ":::plan_task{#line role=\"implementer\" merges=\"false\"}\nWrite one line of work.\n:::\n"
)

type killWorldNewWay struct {
	image    string
	shared   string
	plan     string
	tasks    int
	dispatch *pgxpool.Pool
	broker   *killWorldBroker
	journal  string
	copies   int

	connections int
	sessions    map[uint64]string
	model       *modelfake.Fake
	tries       []killWorldTry
}

func inTheNewWay(w *killWorld) {
	t := w.t
	t.Helper()
	w.way = &killWorldNewWay{plan: killWorldPlan, tasks: 1, connections: 1, image: t.TempDir(), shared: t.TempDir(), sessions: map[uint64]string{}}
	w.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	w.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
	w.cfg.Projects[w.cfg.Project] = config.Project{DefaultSteps: []planmodel.Step{{Role: string(claim.RoleImplementer)}}}
	token := filepath.Join(t.TempDir(), "daemon-token")
	if err := os.WriteFile(token, []byte("the-daemon-of-the-kill-world\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broker, brokerURL := startKillWorldBroker(t, w.cfg.Project, w.logs)
	w.way.broker = broker
	w.cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
		URL: brokerURL, TokenFile: token,
		Audience: "kill-world-enrollment", TokenExpirySeconds: 3600, ExchangeAudience: "kill-world-exchange",
	}
	pool, err := pgxpool.New(t.Context(), w.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	w.way.dispatch = pool
	w.writeImage()
}

func (w *killWorld) image() string {
	if w.way == nil {
		return ""
	}
	return w.way.image
}

func (w *killWorld) writeImage() {
	t := w.t
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	commands := os.Getenv(killWorldCommandsVariable)
	if _, err := os.Stat(commands); err != nil {
		t.Fatalf("%s names no bundle of the dispatch command: %v", killWorldCommandsVariable, err)
	}
	plays := func(role string) string {
		return "export " + killWorldRoleVariable + "=" + role + " " + killWorldSharedVariable + "=" + shellQuote(w.way.shared) +
			" " + idleRigURLVariable + "=" + shellQuote(w.agents.url) +
			"\nexec " + shellQuote(self) + " \"$@\"\n"
	}
	adapter := "opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"
	for path, body := range map[string]string{
		filepath.Join(w.way.shared, "dispatch"):                                "#!/bin/sh\nexec " + shellQuote(bun) + " " + shellQuote(commands) + " \"$@\"\n",
		filepath.Join(w.way.image, "opt/legion/bin/activate-role"):             "#!/bin/sh\nexit 0\n",
		filepath.Join(w.way.image, "opt/legion/bin/agent-secrets"):             "#!/bin/sh\nif [ \"$1\" = renew ]; then exec sleep 100000; fi\n" + plays("keygen"),
		filepath.Join(w.way.image, "opt/legion/claude-code/package.json"):      `{"dependencies":{"@anthropic-ai/claude-code":"9.9.9"}}`,
		filepath.Join(w.way.image, "opt/legion/claude-code/package-lock.json"): "{}",
		filepath.Join(w.way.image, "opt/legion/claude-envoy/.mcp.json"):        "{}",
		filepath.Join(w.way.image, adapter):                                    "",
		filepath.Join(w.way.image, "usr/local/bin/node"): "#!/bin/sh\nif [ \"$1\" = -e ]; then\n\tfor real in /run/image/usr/local/bin/node /usr/bin/node; do\n" +
			"\t\tif [ -x \"$real\" ]; then exec \"$real\" \"$@\"; fi\n\tdone\n\techo 'the kill world has no node for the version check' >&2\n\texit 0\nfi\n" + plays("agent"),
		filepath.Join(w.way.image, "usr/local/bin/npm"): "#!/bin/sh\nset -e\nfor platform in linux-x64 linux-arm64; do\n\tat=node_modules/@anthropic-ai/claude-code-$platform\n" +
			"\tmkdir -p $at\n\tprintf '#!/bin/sh\\necho 9.9.9\\n' >$at/claude\n\tchmod 0755 $at/claude\ndone\n",
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), execfile.Write(path, []byte(body), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
}

func killWorldPodToken(uid string) string {
	part := func(claims map[string]any) string {
		body, _ := json.Marshal(claims)
		return base64.RawURLEncoding.EncodeToString(body)
	}
	return part(map[string]any{"alg": "none"}) + "." + part(map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "pod": uid}) + ".unsigned"
}

func killWorldPodOf(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct{ Pod string }
	_ = json.Unmarshal(body, &claims)
	return claims.Pod
}

type killWorldPodSession struct {
	PodUID     string    `json:"pod_uid"`
	Thumbprint string    `json:"thumbprint"`
	Generation int64     `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type killWorldLoginHold struct {
	when          func() bool
	reached, gone chan struct{}
}

type killWorldBroker struct {
	scratch *scratchBroker
	project string
	log     io.Writer

	mu       sync.Mutex
	sessions map[string]killWorldPodSession
	enrolled int
	hold     *killWorldLoginHold
}

func startKillWorldBroker(t *testing.T, project string, log io.Writer) (*killWorldBroker, string) {
	t.Helper()
	b := &killWorldBroker{scratch: sharedScratchBroker(), project: project, log: log, sessions: map[string]killWorldPodSession{}}
	server := httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(server.Close)
	return b, server.URL
}

func (b *killWorldBroker) holdLogin(when func() bool) *killWorldLoginHold {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hold = &killWorldLoginHold{when: when, reached: make(chan struct{}), gone: make(chan struct{})}
	return b.hold
}

func (b *killWorldBroker) say(format string, args ...any) {
	_, _ = fmt.Fprintf(b.log, "broker: "+format+"\n", args...)
}

func (b *killWorldBroker) serve(w http.ResponseWriter, r *http.Request) {
	switch asked := r.Method + " " + r.URL.Path; {
	case asked == "POST /v1/launcher-credentials/token":
		writeIdleRigJSON(w, map[string]any{"credential_id": "kill-world", "expires_at": time.Now().Add(time.Hour).UTC()})
	case asked == "POST /v1/enrollments":
		b.mu.Lock()
		b.enrolled++
		enrollment := fmt.Sprintf("enrollment-%d", b.enrolled)
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": enrollment, "lease_expires_at": time.Now().Add(time.Hour).UTC()})
	case asked == "POST /v1/enrollments/carried":
		writeIdleRigJSON(w, map[string]any{"carried": []any{}})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/enrollments/"):
		w.WriteHeader(http.StatusNoContent)
	case asked == "POST /v1/oauth/exchange/pod-sessions":
		b.register(w, r)
	case asked == "POST /v1/oauth/exchange/pod-sessions/release":
		b.release(w, r)
	case asked == "POST /v1/oauth/token" && r.ParseForm() == nil && !strings.HasPrefix(r.PostForm.Get("session"), dispatch.DaemonSessionPrefix):
		b.trade(w, r)
	default:
		b.scratch.serve(w, r)
	}
}

func (b *killWorldBroker) register(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		PodToken   string `json:"pod_token"`
		Session    string `json:"session"`
		Thumbprint string `json:"thumbprint"`
		Generation int64  `json:"generation"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	row := killWorldPodSession{PodUID: killWorldPodOf(asked.PodToken), Thumbprint: asked.Thumbprint, Generation: asked.Generation, ExpiresAt: time.Now().Add(time.Hour).UTC()}
	b.mu.Lock()
	if held, found := b.sessions[asked.Session]; found && held.PodUID == row.PodUID && held.Generation > row.Generation {
		row = held
	}
	b.sessions[asked.Session] = row
	b.mu.Unlock()
	b.say("the pod %s may trade for the session %s with the key %s, generation %d", row.PodUID, asked.Session, row.Thumbprint, row.Generation)
	writeIdleRigJSON(w, row)
}

func (b *killWorldBroker) release(w http.ResponseWriter, r *http.Request) {
	var asked struct{ Sessions []string }
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	names := slices.Compact(slices.Sorted(slices.Values(asked.Sessions)))
	b.mu.Lock()
	for _, name := range names {
		delete(b.sessions, name)
	}
	b.mu.Unlock()
	writeIdleRigJSON(w, map[string]int{"sessions": len(names)})
}

func (b *killWorldBroker) trade(w http.ResponseWriter, r *http.Request) {
	session, pod, key := r.PostForm.Get("session"), killWorldPodOf(r.PostForm.Get("subject_token")), proofThumbprint(r.Header.Get("DPoP"))
	b.mu.Lock()
	row, found := b.sessions[session]
	hold := b.hold
	if hold != nil && hold.when() {
		b.hold = nil
	} else {
		hold = nil
	}
	b.mu.Unlock()
	if hold != nil {
		b.say("holds the login of the session %s", session)
		close(hold.reached)
		<-r.Context().Done()
		close(hold.gone)
		return
	}
	if !found || key == "" || row.PodUID != pod || row.Thumbprint != key {
		b.say("refuses the login of the session %q from the pod %q with the key %q: registered are %+v", session, pod, key, row)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "this pod and this key are not registered for the session"})
		return
	}
	b.say("gives the session %s its login", session)
	writeIdleRigJSON(w, map[string]any{
		"access_token": b.scratch.mint(session, b.project, false, key), "token_type": "DPoP", "expires_in": 3600,
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
	})
}

func readKillWorldLines[T any](t *testing.T, path string) (rows []T) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for line := range bytes.Lines(body) {
		var row T
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatalf("%s: %v: %s", path, err, line)
		}
		rows = append(rows, row)
	}
	return rows
}

func (w *killWorld) agentRuns() []killWorldAgentRun {
	runs := readKillWorldLines[killWorldAgentRun](w.t, filepath.Join(w.way.shared, "agents.jsonl"))
	for i := range runs {
		runs[i].Session = cmp.Or(runs[i].Session, w.way.sessions[runs[i].Generation])
	}
	return runs
}

func (w *killWorld) agentCommands() []killWorldCommand {
	return readKillWorldLines[killWorldCommand](w.t, filepath.Join(w.way.shared, "commands.jsonl"))
}

func (w *killWorld) agentMessages() []killWorldMessage {
	messages := []killWorldMessage{}
	if w.way.model != nil {
		return append(messages, w.sentMessages()...)
	}
	for _, row := range readKillWorldLines[killWorldMessage](w.t, filepath.Join(w.way.shared, "messages.jsonl")) {
		at := slices.IndexFunc(messages, func(m killWorldMessage) bool { return m.ID == row.ID })
		if at < 0 {
			messages = append(messages, row)
			continue
		}
		messages[at] = row
	}
	return messages
}

func (w *killWorld) sentMessages() (messages []killWorldMessage) {
	w.t.Helper()
	runs := w.agentRuns()
	read, found := w.readJournal()
	log, err := os.ReadFile(w.listener.logs)
	if err != nil {
		w.t.Fatal(err)
	}
	if !found {
		return nil
	}
	for line := range bytes.Lines(log) {
		var sent struct {
			Msg, Outcome string
			Target       string `json:"target_session"`
			ID           string `json:"event_id"`
		}
		if json.Unmarshal(line, &sent) != nil || sent.Msg != "listener send" || sent.Outcome != "accepted" ||
			!slices.ContainsFunc(runs, func(run killWorldAgentRun) bool { return run.Session == sent.Target }) {
			continue
		}
		message := killWorldMessage{Session: sent.Target, ID: sent.ID, Text: sent.ID}
		if at, proof := w.shownIn(sent.Target, sent.ID); proof != "" {
			message.Proof = proof
			if read.Open != nil {
				message.Turn = read.Open.ID
			}
			for _, end := range read.Ends {
				if end.Conversation == sent.Target && !end.At.Before(at) {
					message.Turn = end.Turn
					break
				}
			}
		}
		messages = append(messages, message)
	}
	return messages
}

func (w *killWorld) shownIn(session, id string) (at time.Time, proof string) {
	w.t.Helper()
	for line := range w.conversation(session) {
		var row struct {
			Type       string
			Timestamp  time.Time
			Attachment struct{ Type string }
		}
		if !bytes.Contains(line, []byte(id)) || json.Unmarshal(line, &row) != nil {
			continue
		}
		switch {
		case row.Type == "user":
			return row.Timestamp, string(launcherwire.ProofTurn)
		case row.Type == "attachment" && row.Attachment.Type == "queued_command":
			return row.Timestamp, string(launcherwire.ProofRead)
		}
	}
	return time.Time{}, ""
}

func (w *killWorld) conversation(session string) iter.Seq[[]byte] {
	w.t.Helper()
	var rows []byte
	runs := w.agentRuns()
	files, err := filepath.Glob(filepath.Join(w.outside(runs[len(runs)-1].State), "claude/projects/*", session+".jsonl"))
	for _, file := range files {
		body, failed := os.ReadFile(file)
		rows, err = append(rows, body...), errors.Join(err, failed)
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return bytes.Lines(rows)
}

func (w *killWorld) outside(path string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running.outside(path)
}

func (p *killWorldPod) outside(path string) string {
	if p == nil {
		return ""
	}
	best := killWorldMount{}
	for _, mount := range p.mounts {
		if (path == mount.path || strings.HasPrefix(path, mount.path+"/")) && len(mount.path) > len(best.path) {
			best = mount
		}
	}
	if best.path == "" {
		return ""
	}
	return best.dir + strings.TrimPrefix(path, best.path)
}

type killWorldJournal struct {
	Run          string
	Conversation struct{ ID string }
	Open         *struct{ ID string }
	Ends         []struct {
		Turn, Reason, Conversation string
		At                         time.Time
		Confirmed                  bool
	}
}

func (w *killWorld) readJournal() (killWorldJournal, bool) {
	w.t.Helper()
	var read killWorldJournal
	runs := w.agentRuns()
	if len(runs) == 0 {
		return read, false
	}
	body, err := os.ReadFile(filepath.Join(w.outside(runs[len(runs)-1].State), "agent/journal/state.json"))
	if err != nil || json.Unmarshal(body, &read) != nil {
		return read, false
	}
	if generation, err := strconv.ParseUint(strings.TrimPrefix(read.Run, "g"), 10, 64); err == nil && read.Conversation.ID != "" {
		w.way.sessions[generation] = read.Conversation.ID
	}
	if string(body) != w.way.journal {
		w.way.journal = string(body)
		w.way.copies++
		at := filepath.Join(w.way.shared, "records/journals")
		if err := errors.Join(os.MkdirAll(at, 0o700), os.WriteFile(filepath.Join(at, fmt.Sprintf("%04d.json", w.way.copies)), body, 0o600)); err != nil {
			w.t.Fatal(err)
		}
	}
	return read, true
}

type killWorldLaunch struct {
	Issue   string `json:"issue"`
	Attempt string `json:"attempt"`
	Launch  int64  `json:"launch"`
	Session string `json:"session"`
	Retired bool   `json:"retired"`
	Read    bool   `json:"read"`
}

type killWorldReport struct {
	Attempt string `json:"attempt"`
	Launch  int64  `json:"launch"`
	Receipt string `json:"receipt"`
	State   string `json:"state"`
}

type killWorldEnd struct {
	Session    string `json:"session"`
	Generation int64  `json:"generation"`
	Turn       string `json:"turn"`
	Number     int64  `json:"number"`
	Reason     string `json:"reason"`
}

type killWorldQueries interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func killWorldRows[T any](w *killWorld, from killWorldQueries, query string) []T {
	w.t.Helper()
	rows, err := from.Query(w.t.Context(), query)
	if err != nil {
		w.t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if err != nil {
		w.t.Fatal(err)
	}
	if read == nil {
		read = []T{}
	}
	return read
}

func (w *killWorld) taskLaunches() []killWorldLaunch {
	return killWorldRows[killWorldLaunch](w, w.way.dispatch, `select l.issue_key, l.run_id::text, l.launch, coalesce(l.session, ''), l.retired, t.read_at is not null
		from workflow_run_launches l left join workflow_launch_task_texts t using (issue_key, run_id, launch) order by l.launch`)
}

func (w *killWorld) countedReports() []killWorldReport {
	return killWorldRows[killWorldReport](w, w.way.dispatch, `select run_id::text, launch, id::text, state from workflow_run_reports
		where state in ('accepted', 'applied') order by seq`)
}

func (w *killWorld) turnEnds() []killWorldEnd {
	return killWorldRows[killWorldEnd](w, w.pool, `select session, generation, turn, number, record->>'reason' from taskway_turn_ends order by recorded_at, number`)
}

func (w *killWorld) taskClaim() (api.OperatorClaim, bool) {
	w.t.Helper()
	var found api.OperatorClaim
	for _, held := range w.d.claims() {
		if held.Role == claim.RoleImplementer && (found.Token == "" || held.Session != "") {
			found = held
		}
	}
	return found, found.Token != ""
}

func (w *killWorld) unsettled() string {
	w.t.Helper()
	held, found := w.taskClaim()
	runs := w.agentRuns()
	switch {
	case !found:
		return "the daemon has no claim of an implementer"
	case held.State == string(api.ClaimFailedToStart):
		w.t.Fatalf("the daemon gave the implementer up: %s", held.LastDeathCause)
	case len(runs) == 0:
		return "no agent program has started, and the claim is " + held.State
	}
	read, found := w.readJournal()
	switch {
	case !found:
		return "the launcher has no journal"
	case w.agentRuns()[len(runs)-1].Session == "":
		return "the agent program has no conversation"
	}
	messages := w.agentMessages()
	switch {
	case len(w.countedReports()) < w.way.tasks:
		return fmt.Sprintf("Dispatch counts %d reports; the claim is %s with the session %q, and the agent has %d messages", len(w.countedReports()), held.State, held.Session, len(messages))
	case read.Open != nil:
		return "the turn " + read.Open.ID + " is open"
	}
	for _, end := range read.Ends {
		if !end.Confirmed {
			return "the daemon has not confirmed the end of the turn " + end.Turn
		}
	}
	for _, message := range messages {
		if message.Turn == "" && message.Refused == "" {
			return "the message " + message.ID + " waits"
		}
	}
	return ""
}

func (w *killWorld) settle(within time.Duration) {
	w.t.Helper()
	last, quiet, until := "nothing yet", time.Time{}, time.Now().Add(within)
	for time.Now().Before(until) {
		waits := w.unsettled()
		if waits != last {
			w.t.Logf("%s the world: %s", time.Now().UTC().Format(time.TimeOnly), waits)
			last = waits
		}
		switch {
		case waits != "":
			quiet = time.Time{}
		case quiet.IsZero():
			quiet = time.Now()
		case time.Since(quiet) > 5*time.Second:
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	w.t.Errorf("the world did not settle within %s: %s", within, last)
}

func (w *killWorld) judgeRecords() {
	t := w.t
	t.Helper()
	dir := filepath.Join(w.way.shared, "records")
	var workflow struct {
		Attempts []struct {
			Attempt string `json:"id"`
		} `json:"attempts"`
	}
	dispatchCallAs(t, w.baseURL, http.MethodGet, "/api/v2/issues/"+w.key+"/workflow", nil, &workflow, asPerson)
	attempts := []map[string]string{}
	for _, started := range workflow.Attempts {
		attempts = append(attempts, map[string]string{"attempt": started.Attempt})
	}
	launches, notices := w.taskLaunches(), []killWorldLaunch{}
	for _, launch := range launches {
		if !launch.Read && !launch.Retired && launch.Session != "" {
			notices = append(notices, launch)
		}
	}
	state := ""
	if runs := w.agentRuns(); len(runs) > 0 {
		state = w.outside(runs[len(runs)-1].State)
	}
	copied := func(from, to string) error {
		body, err := os.ReadFile(from)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return errors.Join(err, os.MkdirAll(filepath.Dir(to), 0o700), os.WriteFile(to, body, 0o600))
	}
	failed := []error{
		os.MkdirAll(filepath.Join(dir, "conversations"), 0o700),
		copied(filepath.Join(w.way.shared, "work.jsonl"), filepath.Join(dir, "work.jsonl")),
		copied(filepath.Join(state, "agent/journal/state.json"), filepath.Join(dir, "journal.json")),
	}
	for pattern, below := range map[string]string{"agent/saved/*": "saved", "claude/projects/*/*.jsonl": "conversations"} {
		files, err := filepath.Glob(filepath.Join(state, pattern))
		failed = append(failed, err)
		for _, file := range files {
			if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
				failed = append(failed, copied(file, filepath.Join(dir, below, filepath.Base(file))))
			}
		}
	}
	for name, record := range map[string]any{
		"attempts.json": attempts, "launches.json": launches, "reports.json": w.countedReports(), "ends.json": w.turnEnds(), "messages.json": w.agentMessages(), "notices.json": notices,
	} {
		body, err := json.MarshalIndent(record, "", " ")
		failed = append(failed, err, os.WriteFile(filepath.Join(dir, name), body, 0o600))
	}
	if err := errors.Join(failed...); err != nil {
		t.Fatal(err)
	}
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && filepath.Base(filepath.Dir(path)) != "journals" {
			body, _ := os.ReadFile(path)
			t.Logf("the record %s:\n%s", strings.TrimPrefix(path, dir+"/"), body)
		}
		return nil
	})
	verdict, err := judge.Judge(dir)
	if err != nil {
		t.Fatalf("the judge cannot read the records: %v", err)
	}
	for _, finding := range verdict.Findings {
		t.Errorf("the judge: rule %s: %s", finding.Rule, finding.Text)
	}
	t.Logf("the judge: %d findings; held %q; not judged %q", len(verdict.Findings), verdict.Held, verdict.NotJudged)
}

func (w *killWorld) started(want int) {
	t := w.t
	t.Helper()
	starts := 0
	for _, ran := range w.agentCommands() {
		t.Logf("the agent ran dispatch %s: exit %d, stdout %q, stderr %q", ran.Command, ran.Exit, ran.Output, ran.Failure)
		if ran.Command == "start-task" && ran.Exit == 0 {
			starts++
		}
	}
	if starts != want && w.way.model == nil {
		t.Errorf("the agent got its task %d times, want %d", starts, want)
	}
	if held, found := w.taskClaim(); found && held.Pending != nil {
		t.Errorf("the daemon holds the delivery %+v for the agent of the new way", held.Pending)
	}
	for _, queued := range killWorldRows[struct{ Claim, Delivery string }](w, w.pool, `select claim_token, delivery_id from pending_task_deliveries`) {
		if token := claim.Token(queued.Claim); token != w.architectToken(w.key) {
			t.Errorf("the daemon queued the delivery %s for %s in the old way", queued.Delivery, token)
		}
	}
}

func (w *killWorld) sayWhoRuns() {
	w.t.Helper()
	held, found := w.taskClaim()
	slot, named := held.Token.Slot()
	if !found || !named {
		w.t.Error("the daemon has no claim of an implementer in a slot")
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running == nil || w.running.launcher == nil {
		w.t.Error("no launcher runs")
		return
	}
	first, agent := podProcesses(w.running.launcher.Process.Pid, claim.Role(slot))
	w.t.Logf("the claim %s has generation %d and session %s; pod %s, launcher %s, start %d of it; the agent's processes %v; the agent's runs %+v",
		held.Token, held.Generation, held.Session, w.running.uid, first, w.running.starts, agent, w.agentRuns())
}

func (w *killWorld) registeredAt(held api.OperatorClaim) time.Time {
	for line := range strings.Lines(w.logs.String()) {
		var said struct {
			Time       time.Time
			Msg        string
			Claim      claim.Token
			Generation uint64
			Session    string
		}
		if json.Unmarshal([]byte(line), &said) == nil && said.Msg == "api: claim registered" && said.Claim == held.Token &&
			said.Generation == held.Generation && said.Session == held.Session {
			return said.Time
		}
	}
	return time.Time{}
}

func (w *killWorld) firstMessageAt(session string) time.Time {
	w.t.Helper()
	runs, messages := w.agentRuns(), w.agentMessages()
	if len(runs) == 0 {
		return time.Time{}
	}
	for line := range w.conversation(session) {
		var row struct {
			Type      string
			Timestamp time.Time
		}
		if json.Unmarshal(line, &row) == nil && row.Type == "user" &&
			slices.ContainsFunc(messages, func(m killWorldMessage) bool { return bytes.Contains(line, []byte(m.ID)) }) {
			return row.Timestamp
		}
	}
	return time.Time{}
}

func (w *killWorld) arrivals() {
	w.t.Helper()
	held, _ := w.taskClaim()
	steps := []struct {
		name string
		at   time.Time
	}{{"the registration", w.registeredAt(held)}, {"claims/ready", time.Time{}}, {"the first real message in the conversation", w.firstMessageAt(held.Session)}, {"the read text", time.Time{}}}
	if held.LastReady != nil {
		steps[1].at = *held.LastReady
	}
	for _, read := range killWorldRows[struct{ At time.Time }](w, w.way.dispatch, `select read_at from workflow_launch_task_texts where read_at is not null order by launch desc limit 1`) {
		steps[3].at = read.At
	}
	for _, step := range steps {
		w.t.Logf("%s: %s", step.name, step.at.UTC().Format("15:04:05.000"))
		if step.at.IsZero() {
			w.t.Errorf("%s did not happen for the session %q at generation %d", step.name, held.Session, held.Generation)
		}
	}
}

func (w *killWorld) tellTheTask() {
	w.t.Helper()
	if !w.t.Failed() {
		return
	}
	ctx, done := context.WithTimeout(context.WithoutCancel(w.t.Context()), 20*time.Second)
	defer done()
	for _, table := range []string{"outbox", "claims", "design_gates", "issues"} {
		rows, err := w.pool.Query(ctx, "select to_jsonb(r)::text from "+table+" r")
		if err != nil {
			w.t.Logf("read %s: %v", table, err)
			continue
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		w.t.Logf("the daemon's table %s (%v):\n%s", table, err, strings.Join(read, "\n"))
	}
	for name, path := range map[string]string{"workflow": "/api/v2/issues/" + w.key + "/workflow"} {
		var read json.RawMessage
		dispatchCallAs(w.t, w.baseURL, http.MethodGet, path, nil, &read, asPerson)
		w.t.Logf("Dispatch's %s of %s: %s", name, w.key, read)
	}
}

func (w *killWorld) loginLines() {
	w.t.Helper()
	held, _ := w.taskClaim()
	w.way.broker.mu.Lock()
	enrolled := w.way.broker.enrolled
	row, registered := w.way.broker.sessions[held.Session]
	w.way.broker.mu.Unlock()
	log := w.dirs.log()
	written := strings.Count(log, "launcher: agent-secrets: enrolled as ")
	refused := strings.Count(log, "launcher: agent-secrets: enrollment ") + strings.Count(log, "launcher: agent-secrets: token request refused")
	w.t.Logf("the broker made %d enrollments and the launcher took %d; the agent's session may trade: %t, %+v", enrolled, written, registered, row)
	if enrolled == 0 || written == 0 || refused != 0 || !registered {
		w.t.Errorf("the launcher did not answer both login lines of the daemon: %d enrollments made, %d taken, %d lines refused, the session registered %t", enrolled, written, refused, registered)
	}
	slot, named := held.Token.Slot()
	if again := strings.Count(log, string(slot)+": launcher: connected to the daemon"); !named || again != w.way.connections {
		w.t.Errorf("the launcher of the slot %q connected to the daemon %d times, want %d: a login line must not end the connection", slot, again, w.way.connections)
	}
}

func (w *killWorld) openTheTask() {
	t := w.t
	t.Helper()
	w.startDaemon()
	setDispatchStatus(t, w.baseURL, w.key, "todo")
	architect := w.awaitIdleAgent(claim.RoleArchitect)
	grant := sessionGrants(t, w.d, architect.Session, w.agents.role(w.key, string(claim.RoleArchitect)).Secret, w.key)
	document := w.uploadDocument(w.key, "plan.md", w.way.plan)
	if answer := w.givePlan(w.key, document, grant); answer.status != http.StatusOK {
		t.Fatalf("the daemon refused the plan: %+v", answer)
	}
	w.registerGate(w.key, w.spec, grant)
	w.approve(w.spec)
	t.Logf("%s the plan is approved", time.Now().UTC().Format(time.TimeOnly))
	if !testwait.Holds(90*time.Second, 200*time.Millisecond, func() bool {
		_, found := w.taskClaim()
		return found
	}) {
		_, body := w.d.request(http.MethodGet, "/legion/v1/state", nil, true)
		t.Fatalf("the daemon claims no implementer; its state is %s", body)
	}
}

func (w *killWorld) finish(programs, starts int) {
	w.t.Helper()
	w.ends(programs, starts)
	w.loginLines()
}

func (w *killWorld) ends(programs, starts int) {
	w.t.Helper()
	w.settle(7 * time.Minute)
	w.sayWhoRuns()
	w.arrivals()
	w.started(starts)
	if runs := w.agentRuns(); len(runs) != programs {
		w.t.Errorf("the agent program started %d times, want %d", len(runs), programs)
	}
	w.judgeRecords()
}

func TestATaskInTheNewWayWithoutAFailure(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.openTheTask()
	w.finish(1, 1)
}
