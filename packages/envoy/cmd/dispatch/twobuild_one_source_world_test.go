//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oneSourceOlder = "one-source-older"
	oneSourceNewer = "one-source-newer"
)

const oneSourceAnswer = "The handover is on the board today. "

const oneSourceRunWords = "Sort the board."

const oneSourceQuote = "The quoted sentence stands here."

const oneSourceSpec = "The spec opens with prose.\n\n" + oneSourceQuote + "\n\n" +
	":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n"

var oneSourcePeople = []string{"asker", "answerer", "reader", "replier"}

type oneSourceServers struct {
	builds       *twoBuilds
	ctx          context.Context
	env          map[string]string
	model        *oneSourceModel
	decisions    *plannerDecisions
	older, newer *dispatchProcess
}

func newOneSourceServers(t *testing.T) *oneSourceServers {
	t.Helper()
	builds := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	answers := &oneSourceModel{held: map[string]chan struct{}{}}
	service := httptest.NewServer(answers)
	t.Cleanup(service.Close)
	t.Cleanup(answers.hold(oneSourceRunWords))
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("card-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &oneSourceServers{builds: builds, ctx: testwait.Context(t), model: answers, decisions: newPlannerDecisions(t), env: map[string]string{
		commandBarModel + "KIND":              "anthropic",
		commandBarModel + "ENDPOINT":          service.URL,
		commandBarModel + "DEPLOYMENT":        cardTestModel,
		commandBarModel + "KEY_FILE":          key,
		commandBarModel + "TOKENS_PER_MINUTE": "300000",
		"DISPATCH_TEST_SETTLE_DELAY":          "100ms",
	}}
}

func (s *oneSourceServers) named(application string) map[string]string {
	env := maps.Clone(s.env)
	env["PGAPPNAME"] = application
	return env
}

func (s *oneSourceServers) startOlder(t *testing.T) {
	t.Helper()
	s.older = s.builds.startPrevious(t, s.named(oneSourceOlder))
}

func (s *oneSourceServers) startNewer(t *testing.T) {
	t.Helper()
	env := s.named(oneSourceNewer)
	env["DISPATCH_DECISION_MODEL"] = "jev-latest"
	env["DISPATCH_DECISION_MODEL_ENDPOINT"] = s.decisions.url
	env["DISPATCH_DECISION_MODEL_TOKEN_FILE"] = writeFile(t, "decision-token", "one-source-bearer")
	env["SSL_CERT_FILE"] = s.decisions.roots
	s.newer = s.builds.startCurrent(t, env)
}

func (s *oneSourceServers) stopNewer(t *testing.T) {
	t.Helper()
	stop(t, s.newer)
	s.newer = nil
}

func (s *oneSourceServers) running() []*dispatchProcess {
	if s.newer == nil {
		return []*dispatchProcess{s.older}
	}
	return []*dispatchProcess{s.older, s.newer}
}

func (s *oneSourceServers) other(p *dispatchProcess) *dispatchProcess {
	running := s.running()
	if running[0] != p {
		return running[0]
	}
	return running[len(running)-1]
}

type oneSourceModel struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

func (m *oneSourceModel) hold(words string) (release func()) {
	gate := make(chan struct{})
	m.mu.Lock()
	m.held[words] = gate
	m.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (m *oneSourceModel) gateOf(request string) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	for words, gate := range m.held {
		if strings.Contains(request, words) {
			return gate
		}
	}
	return nil
}

func (m *oneSourceModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	request, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	opening, _ := json.Marshal(oneSourceAnswer)
	delta := func(text string) string {
		event, _ := json.Marshal(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "text_delta", "text": text}})
		return string(event)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	write := func(events ...string) {
		for _, event := range events {
			var kind struct{ Type string }
			_ = json.Unmarshal([]byte(event), &kind)
			_, _ = io.WriteString(w, "event: "+kind.Type+"\ndata: "+event+"\n\n")
		}
		_ = http.NewResponseController(w).Flush()
	}
	write(`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"`+cardTestModel+`","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		delta(`{"answer":`+strings.TrimSuffix(string(opening), `"`)))
	if gate := m.gateOf(string(request)); gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
	}
	write(delta(`","block":{"kind":"none","title":"","spec":""}}`),
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`)
}

type oneSourceItem struct{ kind, label, id string }

type oneSourceWorld struct {
	name                               string
	servers                            *oneSourceServers
	project, issue, spec, notes, token string
	labels                             []string
	ids                                map[string]string
	items                              []oneSourceItem
	seen, trace                        []string
}

func (s *oneSourceServers) newWorld(t *testing.T, through *dispatchProcess, name string) *oneSourceWorld {
	t.Helper()
	w := &oneSourceWorld{name: name, servers: s, project: uniqueProjectKey(t, "ONE"), ids: map[string]string{}}
	through.createProject(t, w.project, "One source")
	w.issue, w.spec = through.createIssueIn(t, w.project, "The issue of the list", oneSourceSpec)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	notes := through.call(t, http.MethodPost, "/api/v1/projects/"+w.project+"/artifacts",
		jsonBody(t, map[string]string{"name": "notes.md", "content": "A document of the project's own.\n"}), http.StatusCreated)
	if err := json.Unmarshal(notes, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("read the upload of the notes back: %v: %s", err, notes)
	}
	w.notes = uploaded.Artifact.ID
	w.labels = []string{w.project, "PROJECT", w.spec, "SPEC", w.notes, "NOTES", strings.ToLower(w.project), "project"}
	for _, role := range oneSourcePeople {
		if known := through.send(t, http.MethodGet, "/api/v1/whoami", "", w.person(role)); known.status != http.StatusOK {
			t.Fatalf("the %s's first request: %s, want 200", role, known)
		}
	}
	w.token = through.personalToken(t, w.login("answerer"), model.ScopePerson)
	w.findBlockQuestion(t)
	return w
}

func (w *oneSourceWorld) login(role string) string {
	return role + "-" + strings.ToLower(w.project) + "@example.com"
}

func (w *oneSourceWorld) person(role string) http.Header { return asUser(w.login(role)) }

func (w *oneSourceWorld) session(role string) map[string]string {
	return seedSession("twobuild-" + role + "-" + strings.ToLower(w.project))
}

func (w *oneSourceWorld) agent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func (w *oneSourceWorld) agentForPerson() http.Header {
	return http.Header{"Authorization": {"Bearer " + w.token}}
}

func (w *oneSourceWorld) add(kind, label, id string) {
	w.ids[label] = id
	w.labels = append(w.labels, id, strings.ToUpper(label))
	w.items = append(w.items, oneSourceItem{kind: kind, label: label, id: id})
}

var (
	oneSourceTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}[^" ]*`)
	oneSourceUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

func (w *oneSourceWorld) plain(line string) string {
	line = strings.NewReplacer(w.labels...).Replace(line)
	return oneSourceUUID.ReplaceAllString(oneSourceTime.ReplaceAllString(line, "TIME"), "ID")
}

func (w *oneSourceWorld) note(lines ...string) {
	for _, line := range lines {
		w.trace = append(w.trace, w.plain(line))
	}
}

func (w *oneSourceWorld) send(p *dispatchProcess, header http.Header, method, path string, body any, status int) ([]byte, error) {
	sent := ""
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		sent = string(encoded)
	}
	answer, err := p.trySend(method, path, sent, header)
	if err != nil {
		return nil, fmt.Errorf("the %s: %s %s: %w", w.servers.builds.buildName(p), method, path, err)
	}
	w.note(fmt.Sprintf("%s %s: %d %s", method, path, answer.status, answer.code()))
	if answer.status != status {
		err := fmt.Errorf("the %s answered %s %s %s, want %d", w.servers.builds.buildName(p), method, path, answer, status)
		if answer.status >= http.StatusInternalServerError {
			err = fmt.Errorf("%w\nits log has the errors\n%s", err, rawLines(p.linesMatching(logLineStarting("").at("ERROR"))))
		}
		return nil, err
	}
	return answer.body, nil
}

func (w *oneSourceWorld) create(p *dispatchProcess, kind, label string, header http.Header, path string, body map[string]any) error {
	answer, err := w.send(p, header, http.MethodPost, path, body, http.StatusCreated)
	if err != nil {
		return err
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &created); err != nil || created.ID == "" {
		return fmt.Errorf("read the %s back: %v: %s", label, err, answer)
	}
	w.add(kind, label, created.ID)
	return nil
}

func (w *oneSourceWorld) get(p *dispatchProcess, header http.Header, path string, into any) error {
	answer, err := p.trySend(http.MethodGet, path, "", header)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("GET %s: %s, want 200", path, answer)
	}
	if err := json.Unmarshal(answer.body, into); err != nil {
		return fmt.Errorf("decode GET %s: %w: %s", path, err, answer.body)
	}
	return nil
}

type oneSourceAct struct {
	Session       string   `json:"session"`
	SessionProven bool     `json:"session_proven"`
	TokenID       string   `json:"token_id"`
	TokenName     string   `json:"token_name"`
	Scopes        []string `json:"scopes"`
	Agent         string   `json:"agent"`
	Run           string   `json:"run"`
}

type oneSourceActor struct {
	Kind   string        `json:"kind"`
	ID     string        `json:"id"`
	Owner  *string       `json:"owner"`
	Proven bool          `json:"proven"`
	Act    *oneSourceAct `json:"act"`
}

type oneSourceAnchor struct {
	ArtifactID string `json:"artifact_id"`
	Quote      string `json:"quote"`
}

type oneSourceComment struct {
	ID         string           `json:"id"`
	IssueKey   *string          `json:"issue_key"`
	ArtifactID *string          `json:"artifact_id"`
	Author     oneSourceActor   `json:"author"`
	Body       string           `json:"body"`
	Anchor     *oneSourceAnchor `json:"anchor"`
	ReplyTo    *string          `json:"reply_to"`
	CreatedAt  string           `json:"created_at"`
}

type oneSourceGivenAnswer struct {
	User     string        `json:"user"`
	Selected []string      `json:"selected"`
	Text     *string       `json:"text"`
	At       string        `json:"at"`
	Act      *oneSourceAct `json:"act"`
}

type oneSourceFollower struct {
	SessionID string `json:"session_id"`
	Since     string `json:"since"`
}

type oneSourceQuestion struct {
	ID            string  `json:"id"`
	IssueKey      *string `json:"issue_key"`
	ArtifactID    *string `json:"artifact_id"`
	BlockArtifact *struct {
		ID string `json:"id"`
	} `json:"block_artifact"`
	Author     oneSourceActor        `json:"author"`
	Question   string                `json:"question"`
	Anchor     *oneSourceAnchor      `json:"anchor"`
	State      string                `json:"state"`
	Answer     *oneSourceGivenAnswer `json:"answer"`
	Resolution *struct {
		Kind   string         `json:"kind"`
		Reason string         `json:"reason"`
		Actor  oneSourceActor `json:"actor"`
		At     string         `json:"at"`
	} `json:"resolution"`
	CreatedAt string                 `json:"created_at"`
	EditedAt  *string                `json:"edited_at"`
	Answers   []oneSourceGivenAnswer `json:"answers"`
	Followers []oneSourceFollower    `json:"followers"`
}

type oneSourceQueuedRun struct {
	ID           string  `json:"id"`
	Conversation string  `json:"conversation"`
	Continues    *string `json:"continues"`
	Words        string  `json:"words"`
	State        string  `json:"state"`
	StopReason   *string `json:"stop_reason"`
	CreatedAt    string  `json:"created_at"`
	FinishedAt   *string `json:"finished_at"`
}

type oneSourceInboxEntry struct {
	Kind string `json:"kind"`
	Type string `json:"type"`
	At   string `json:"at"`
	Ask  *struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"ask"`
	Thread *struct {
		ThreadID   string          `json:"thread_id"`
		Kind       string          `json:"kind"`
		Subject    string          `json:"subject"`
		RootAuthor *oneSourceActor `json:"root_author"`
		Reply      struct {
			ID        string         `json:"id"`
			Kind      string         `json:"kind"`
			Author    oneSourceActor `json:"author"`
			FirstLine string         `json:"first_line"`
			CreatedAt string         `json:"created_at"`
		} `json:"reply"`
		Unread      bool `json:"unread"`
		UnreadCount int  `json:"unread_count"`
	} `json:"thread"`
}

func (w *oneSourceWorld) question(p *dispatchProcess, id string) (oneSourceQuestion, error) {
	var shown struct {
		Ask       oneSourceQuestion      `json:"ask"`
		Answers   []oneSourceGivenAnswer `json:"answers"`
		Followers []oneSourceFollower    `json:"followers"`
	}
	err := w.get(p, w.person("asker"), "/api/v1/asks/"+id, &shown)
	shown.Ask.Answers, shown.Ask.Followers = shown.Answers, shown.Followers
	return shown.Ask, err
}

func (w *oneSourceWorld) inbox(p *dispatchProcess, role string) ([]any, error) {
	var mine struct {
		Items []oneSourceInboxEntry `json:"items"`
	}
	if err := w.get(p, w.person(role), "/api/v2/me/inbox", &mine); err != nil {
		return nil, err
	}
	var shown []any
	for _, entry := range mine.Items {
		if entry.Ask == nil || slices.ContainsFunc(w.items, func(item oneSourceItem) bool { return item.id == entry.Ask.ID }) {
			shown = append(shown, entry)
		}
	}
	var waiting []struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := w.get(p, w.person(role), "/api/v1/inbox?project="+w.project, &waiting); err != nil {
		return nil, err
	}
	for _, ask := range waiting {
		shown = append(shown, ask)
	}
	return shown, nil
}

func (w *oneSourceWorld) readItem(p *dispatchProcess, item oneSourceItem) (any, error) {
	var value any
	var err error
	id := item.id
	switch item.kind {
	case "comment":
		var shown struct {
			Comment oneSourceComment `json:"comment"`
		}
		err = w.get(p, w.person("asker"), "/api/v1/comments/"+item.id, &shown)
		value, id = shown.Comment, shown.Comment.ID
	case "question":
		var question oneSourceQuestion
		question, err = w.question(p, item.id)
		value, id = question, question.ID
	case "short answer":
		var frames []string
		frames, err = w.servers.follow(p, w.person("asker"), item.id).whole(w.servers.ctx)
		value = asTheOlderBuildEnds(frames)
	case "queued run":
		var run oneSourceQueuedRun
		err = w.get(p, w.person("asker"), "/api/v2/going-runs/"+item.id, &run)
		if run.State == "working" {
			run.State = "queued"
		}
		value, id = run, run.ID
	}
	if err == nil && id != item.id {
		err = fmt.Errorf("the read of the %s %s shows the id %q", item.label, item.id, id)
	}
	return value, err
}

type oneSourceRead struct {
	what string
	do   func() (any, error)
}

func (w *oneSourceWorld) read(p *dispatchProcess) ([]string, error) {
	var reads []oneSourceRead
	for _, item := range w.items {
		reads = append(reads, oneSourceRead{item.label, func() (any, error) { return w.readItem(p, item) }})
	}
	for _, role := range oneSourcePeople {
		reads = append(reads, oneSourceRead{"the Inbox of the " + role, func() (any, error) { return w.inbox(p, role) }})
	}
	lines, failed := make([]string, len(reads)), make([]error, len(reads))
	var all sync.WaitGroup
	for i, read := range reads {
		all.Go(func() {
			value, err := read.do()
			if err != nil {
				failed[i] = err
				return
			}
			line, err := json.Marshal(value)
			lines[i], failed[i] = read.what+": "+string(line), err
		})
	}
	all.Wait()
	return lines, errors.Join(failed...)
}

func (w *oneSourceWorld) agree() error {
	servers := w.servers.running()
	shown, failed := make([][]string, len(servers)), make([]error, len(servers))
	var all sync.WaitGroup
	for i, p := range servers {
		all.Go(func() { shown[i], failed[i] = w.read(p) })
	}
	all.Wait()
	for i, p := range servers {
		name := w.servers.builds.buildName(p)
		if failed[i] != nil {
			return fmt.Errorf("read through the %s: %w", name, failed[i])
		}
		if w.seen == nil {
			w.seen = shown[i]
			continue
		}
		if at, differs := firstDifference(shown[i], w.seen); differs {
			return fmt.Errorf("the %s shows\n%s\nand the other build showed\n%s", name, lineAt(shown[i], at), lineAt(w.seen, at))
		}
	}
	return nil
}

func firstDifference(got, want []string) (int, bool) {
	for at := range max(len(got), len(want)) {
		if lineAt(got, at) != lineAt(want, at) {
			return at, true
		}
	}
	return 0, false
}

func lineAt(lines []string, at int) string {
	if at < len(lines) {
		return lines[at]
	}
	return "(nothing)"
}
