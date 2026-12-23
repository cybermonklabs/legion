//go:build e2e

// The world around the pod-replacement upgrade driver (upgrade_row_kind_live_test.go): the Messages
// stand-in every pod's Claude Code calls, which counts each Send's model requests and holds the
// ones the driver names; the Dispatch the daemon and the pods are told, which answers the daemon's
// own calls from the run's board and hands every other call to the run's real Dispatch; a person's
// Send through that real Dispatch; and the per-Send table the verdict is read from.
package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// rowKTokenPattern is every Send's token: URK, the Send's label, a dash and ten hex digits. Each
// Send's body names its own token and no other, so a request or a transcript row is joined to a
// Send by the tokens it holds.
var rowKTokenPattern = regexp.MustCompile(`URK[A-Z][A-Z0-9]*-[0-9a-f]{10}`)

// rowKHoldBound is the longest the stand-in holds an answer open: the turn the round's bound steps
// over is held for under a minute before the replacement, and a hold that outlives the pod ends
// with the client's own disconnect.
const rowKHoldBound = 20 * time.Minute

// rowKBlock is one text block of a user message, kept whole where it holds a token.
type rowKBlock struct {
	Text   string   `json:"text"`
	Tokens []string `json:"tokens"`
}

// rowKRequest is one Messages request the stand-in took.
type rowKRequest struct {
	Seq    int       `json:"seq"`
	At     time.Time `json:"at"`
	Model  string    `json:"model"`
	Stream bool      `json:"stream"`
	// Main is whether the request carries tools: Claude Code's conversation, not one of its side
	// requests (a title, a quota probe).
	Main     bool `json:"main"`
	Messages int  `json:"messages"`
	// LastUser is each text block of the newest user message that holds a token: the input the
	// request answers.
	LastUser       []rowKBlock `json:"lastUser"`
	LastUserTokens []string    `json:"lastUserTokens"`
	// History is how many user messages of the request carry each token: two is one Send twice in
	// one model context.
	History map[string]int `json:"history"`
	Held    bool           `json:"held"`
	// End is "answered" once the stand-in wrote its whole answer, "aborted" where the client went
	// first, and "" while the request is open.
	End   string     `json:"end"`
	EndAt *time.Time `json:"endAt,omitempty"`
	File  string     `json:"file"`
}

// rowKModel is the stand-in.
type rowKModel struct {
	t   *testing.T
	url string
	dir string
	log *os.File

	mu       sync.Mutex
	seq      int
	requests []*rowKRequest
	held     map[string]bool
	// changed is closed and replaced at every change of held, which wakes each held request.
	changed chan struct{}
}

func serveRowKModel(t *testing.T, bind, host, dir string) *rowKModel {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m := &rowKModel{t: t, dir: dir, log: evidenceFile(t, filepath.Join(dir, "requests.jsonl")), held: map[string]bool{}, changed: make(chan struct{})}
	m.url = serveRoleProfileHTTP(t, bind, host, m)
	return m
}

// rowKMessages is the part of a Messages request the stand-in reads.
type rowKMessages struct {
	Model    string            `json:"model"`
	Stream   bool              `json:"stream"`
	Tools    []json.RawMessage `json:"tools"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// rowKTexts is each text block of content, a string or a list of blocks; a tool's result is no
// person's input and is left out.
func rowKTexts(content json.RawMessage) []string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return []string{text}
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	return texts
}

func rowKTokens(text string) []string {
	var tokens []string
	for _, token := range rowKTokenPattern.FindAllString(text, -1) {
		if !slices.Contains(tokens, token) {
			tokens = append(tokens, token)
		}
	}
	return tokens
}

func (m *rowKModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	var parsed rowKMessages
	_ = json.Unmarshal(body, &parsed)
	r := &rowKRequest{Model: parsed.Model, Stream: parsed.Stream, Main: len(parsed.Tools) > 0, Messages: len(parsed.Messages), History: map[string]int{}}
	lastUser := -1
	for i, message := range parsed.Messages {
		if message.Role != "user" {
			continue
		}
		lastUser = i
		seen := map[string]bool{}
		for _, text := range rowKTexts(message.Content) {
			for _, token := range rowKTokens(text) {
				seen[token] = true
			}
		}
		for token := range seen {
			r.History[token]++
		}
	}
	if lastUser >= 0 {
		for _, text := range rowKTexts(parsed.Messages[lastUser].Content) {
			if tokens := rowKTokens(text); len(tokens) > 0 {
				r.LastUser = append(r.LastUser, rowKBlock{Text: text, Tokens: tokens})
				for _, token := range tokens {
					if !slices.Contains(r.LastUserTokens, token) {
						r.LastUserTokens = append(r.LastUserTokens, token)
					}
				}
			}
		}
	}
	m.mu.Lock()
	m.seq++
	r.Seq, r.At = m.seq, time.Now().UTC()
	r.Held = r.Main && m.holdsAny(r.LastUserTokens)
	kind := "side"
	if r.Main {
		kind = "main"
	}
	r.File = filepath.Join(m.dir, fmt.Sprintf("%04d-%s.json", r.Seq, kind))
	m.requests = append(m.requests, r)
	m.mu.Unlock()
	_ = os.WriteFile(r.File, body, 0o644)
	m.record("request", r)
	model := cmp.Or(parsed.Model, stepModelsClaudeModel)
	text := "OK no-token"
	if len(r.LastUserTokens) > 0 {
		text = "OK " + strings.Join(r.LastUserTokens, " ")
	}
	if !r.Held {
		rowKAnswer(w, parsed.Stream, model, text)
		m.end(r, "answered")
		return
	}
	if !parsed.Stream {
		if m.awaitRelease(req.Context(), r.LastUserTokens, nil) {
			rowKAnswer(w, false, model, text)
			m.end(r, "answered")
			return
		}
		m.end(r, "aborted")
		return
	}
	stream := anthropicHead(w, model)
	if m.awaitRelease(req.Context(), r.LastUserTokens, stream.Ping) {
		anthropicTail(stream, "end_turn", anthropicText(text))
		m.end(r, "answered")
		return
	}
	m.end(r, "aborted")
}

var rowKResponses atomic.Uint64

// rowKAnswer answers one request with text, streamed where it asked for a stream.
func rowKAnswer(w http.ResponseWriter, stream bool, model, text string) {
	if stream {
		streamAnthropicBlocks(w, model, "end_turn", anthropicText(text))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "msg_rowk_" + strconv.FormatUint(rowKResponses.Add(1), 10), "type": "message", "role": "assistant", "model": model,
		"content": []map[string]string{{"type": "text", "text": text}}, "stop_reason": "end_turn", "stop_sequence": nil,
		"usage": map[string]int{"input_tokens": 1000, "output_tokens": 16},
	})
}

// awaitRelease waits until no token of tokens is held, pinging every fifteen seconds, and answers
// true; it answers false once the client is gone or rowKHoldBound has passed.
func (m *rowKModel) awaitRelease(ctx context.Context, tokens []string, ping func()) bool {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	bound := time.After(rowKHoldBound)
	for {
		m.mu.Lock()
		still, changed := m.holdsAny(tokens), m.changed
		m.mu.Unlock()
		if !still {
			return true
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return false
		case <-bound:
			return false
		case <-ticker.C:
			if ping != nil {
				ping()
			}
		}
	}
}

func (m *rowKModel) holdsAny(tokens []string) bool {
	return slices.ContainsFunc(tokens, func(token string) bool { return m.held[token] })
}

func (m *rowKModel) end(r *rowKRequest, how string) {
	m.mu.Lock()
	at := time.Now().UTC()
	r.End, r.EndAt = how, &at
	m.mu.Unlock()
	m.record(how, r)
}

func (m *rowKModel) record(kind string, r *rowKRequest) {
	m.mu.Lock()
	defer m.mu.Unlock()
	line, _ := json.Marshal(map[string]any{"kind": kind, "at": time.Now().UTC(), "request": r})
	_, _ = m.log.Write(append(line, '\n'))
}

// hold holds every later main request whose newest user message names a token of tokens.
func (m *rowKModel) hold(tokens ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, token := range tokens {
		m.held[token] = true
	}
	close(m.changed)
	m.changed = make(chan struct{})
}

// release lets go every request held for tokens alone, and holds no later one for them.
func (m *rowKModel) release(tokens ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, token := range tokens {
		delete(m.held, token)
	}
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *rowKModel) releaseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.held)
	close(m.changed)
	m.changed = make(chan struct{})
}

// snapshot is a copy of every request taken so far.
func (m *rowKModel) snapshot() []rowKRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]rowKRequest, 0, len(m.requests))
	for _, r := range m.requests {
		out = append(out, *r)
	}
	return out
}

// newestFor is the newest main request whose newest user message names token, and whether one is.
func (m *rowKModel) newestFor(token string) (rowKRequest, bool) {
	requests := m.snapshot()
	for i := len(requests) - 1; i >= 0; i-- {
		if requests[i].Main && slices.Contains(requests[i].LastUserTokens, token) {
			return requests[i], true
		}
	}
	return rowKRequest{}, false
}

// heldOpen is whether a held request for token is open now.
func (m *rowKModel) heldOpen(token string) bool {
	for _, r := range m.snapshot() {
		if r.Main && r.Held && r.End == "" && slices.Contains(r.LastUserTokens, token) {
			return true
		}
	}
	return false
}

// answered is whether a main request whose newest user message names token was answered whole.
func (m *rowKModel) answered(token string) bool {
	for _, r := range m.snapshot() {
		if r.Main && r.End == "answered" && slices.Contains(r.LastUserTokens, token) {
			return true
		}
	}
	return false
}

// lastMainAt is when the newest main request came, the zero time for none.
func (m *rowKModel) lastMainAt() time.Time {
	requests := m.snapshot()
	for i := len(requests) - 1; i >= 0; i-- {
		if requests[i].Main {
			return requests[i].At
		}
	}
	return time.Time{}
}

// ---- the Dispatch the daemon and the pods are told ---------------------------------------------------

// rowKDispatchFront is the dispatch_url of both boots, and so every pod's DISPATCH_URL: the
// daemon's own calls, which its client marks with its user agent (`legion-daemon/…`), reach the
// run's board as the role-profile proofs' Dispatch answers them (roleProfileDispatch), and every
// other call, each a pod's (claude-envoy's accept of a person's Send, its receipts, its replies),
// reaches the run's real Dispatch unchanged, logged by method, path and status.
type rowKDispatchFront struct {
	url           string
	board         *liveDispatch
	project, repo string
	proxy         *httputil.ReverseProxy
	log           *os.File
	mu            sync.Mutex
}

func serveRowKDispatchFront(t *testing.T, bind, host, real, logPath string, board *liveDispatch, project, repo string) *rowKDispatchFront {
	t.Helper()
	target, err := url.Parse(real)
	if err != nil {
		t.Fatal(err)
	}
	f := &rowKDispatchFront{board: board, project: project, repo: repo, proxy: httputil.NewSingleHostReverseProxy(target), log: evidenceFile(t, logPath)}
	f.url = serveRoleProfileHTTP(t, bind, host, f)
	return f
}

type rowKStatus struct {
	http.ResponseWriter
	status int
}

func (s *rowKStatus) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

func (s *rowKStatus) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (f *rowKDispatchFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.UserAgent(), "legion-daemon/") {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/projects" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{"key": f.project, "name": f.project, "default_repo": f.repo, "proven_sessions": false}})
			return
		}
		f.board.ServeHTTP(w, req)
		return
	}
	recorded := &rowKStatus{ResponseWriter: w, status: http.StatusOK}
	f.proxy.ServeHTTP(recorded, req)
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = fmt.Fprintf(f.log, "%s %s %s %d (%s)\n", time.Now().UTC().Format(time.RFC3339Nano), req.Method, req.URL.Path, recorded.status, req.UserAgent())
}

// ---- a person's Send ---------------------------------------------------------------------------------

// rowKPerson is the person every Send is from, by the trusted identity header the run's Dispatch
// takes.
const rowKPerson = "upgrade-row-k"

// rowKSend is one person's Send and what Dispatch answered its post.
type rowKSend struct {
	Label   string `json:"label"`
	Purpose string `json:"purpose"`
	Token   string `json:"token"`
	Body    string `json:"body"`
	Session string `json:"session"`
	// Outcome is "stored" (Dispatch answered 200 or 201 with an id), "refused" (an answer that is
	// no reason to try again) or "failed" (the deadline passed on answers that said to try again).
	Outcome    string    `json:"outcome"`
	ID         string    `json:"id,omitempty"`
	Status     int       `json:"status,omitempty"`
	Attempts   int       `json:"attempts"`
	FirstTryAt time.Time `json:"firstTryAt"`
	AnsweredAt time.Time `json:"answeredAt"`
	Last       string    `json:"last,omitempty"`
}

// postRowKSend posts s to Dispatch as the person's message to the session, as a person's Send in
// the dashboard is posted, under an Idempotency-Key of its own: Dispatch answers a repeat under the
// key from the message the first post stored and writes no second one, so a post is tried again on
// a timeout, a refused connection, or an answer that says Dispatch could not take it yet (no such
// session, no listener, the key's first post still running), until deadline.
func postRowKSend(base string, s *rowKSend, deadline time.Duration) {
	client := &http.Client{Timeout: 30 * time.Second}
	body, _ := json.Marshal(map[string]string{"body": s.Body, "delivery": "steer"})
	s.FirstTryAt = time.Now().UTC()
	for {
		s.Attempts++
		request, err := http.NewRequest(http.MethodPost, base+"/api/v1/agents/"+url.PathEscape(s.Session)+"/messages", bytes.NewReader(body))
		if err != nil {
			s.Outcome, s.Last = "refused", err.Error()
			return
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", rowKPerson)
		request.Header.Set("Idempotency-Key", "upgrade-row-k-"+s.Token)
		response, err := client.Do(request)
		s.AnsweredAt = time.Now().UTC()
		if err != nil {
			s.Last = err.Error()
		} else {
			answer, _ := io.ReadAll(response.Body)
			response.Body.Close()
			s.Status, s.Last = response.StatusCode, string(answer)
			if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusCreated {
				var stored struct {
					ID      string `json:"id"`
					Message struct {
						ID string `json:"id"`
					} `json:"message"`
				}
				_ = json.Unmarshal(answer, &stored)
				s.ID, s.Outcome, s.Last = cmp.Or(stored.ID, stored.Message.ID), "stored", ""
				return
			}
			if !slices.Contains([]int{http.StatusNotFound, http.StatusRequestTimeout, http.StatusConflict, http.StatusTooEarly, http.StatusTooManyRequests}, response.StatusCode) &&
				response.StatusCode < http.StatusInternalServerError {
				s.Outcome = "refused"
				return
			}
		}
		if time.Since(s.FirstTryAt) > deadline {
			s.Outcome = "failed"
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// rowKGet is one GET of the run's real Dispatch as the person, its status and body.
func rowKGet(base, path string) (int, []byte) {
	status, body, err := dispatchExchange(&http.Client{Timeout: 20 * time.Second}, base, http.MethodGet, path, nil, dispatchUser(rowKPerson))
	if err != nil {
		return 0, []byte(err.Error())
	}
	return status, body
}

// rowKAgentListed is whether Dispatch lists session among the agents a person can send to.
func rowKAgentListed(base, session string) bool {
	status, body := rowKGet(base, "/api/v1/agents")
	if status != http.StatusOK {
		return false
	}
	var agents []struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(body, &agents) != nil {
		var wrapped struct {
			Agents []struct {
				SessionID string `json:"session_id"`
			} `json:"agents"`
		}
		if json.Unmarshal(body, &wrapped) != nil {
			return false
		}
		agents = wrapped.Agents
	}
	return slices.ContainsFunc(agents, func(agent struct {
		SessionID string `json:"session_id"`
	}) bool {
		return agent.SessionID == session
	})
}

// rowKDeliveries is the stored message id's attempts as Dispatch shows them, and each reply.
type rowKDeliveries struct {
	Status     int               `json:"status"`
	Message    json.RawMessage   `json:"message"`
	Deliveries []json.RawMessage `json:"deliveries"`
	Replies    []rowKReply       `json:"replies"`
}

// rowKReply is a reply an attempt names, with its own body. InThread is false where the
// conversation Dispatch answers for the Send holds no reply of that id.
type rowKReply struct {
	ID       string `json:"id"`
	Body     string `json:"body"`
	InThread bool   `json:"inThread"`
}

// rowKReadDeliveries reads the conversation the Send roots. The route answers that whole
// conversation by the id of any message in it, so a reply's own words are among its replies: a
// read by the reply's id answers the Send as its message.
func rowKReadDeliveries(base, id string) rowKDeliveries {
	status, body := rowKGet(base, "/api/v1/messages/"+url.PathEscape(id))
	read := rowKDeliveries{Status: status, Message: json.RawMessage(rowKJSON(body))}
	var stored struct {
		Message struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		} `json:"message"`
		Replies []struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"replies"`
	}
	if json.Unmarshal(body, &stored) != nil {
		return read
	}
	read.Deliveries = stored.Message.Deliveries
	for _, delivery := range read.Deliveries {
		var fields struct {
			ReplyID string `json:"reply_id"`
		}
		if json.Unmarshal(delivery, &fields) != nil || fields.ReplyID == "" {
			continue
		}
		reply := rowKReply{ID: fields.ReplyID}
		for _, candidate := range stored.Replies {
			if candidate.ID == fields.ReplyID {
				reply.Body, reply.InThread = candidate.Body, true
				break
			}
		}
		read.Replies = append(read.Replies, reply)
	}
	return read
}

// rowKJSON is body where it is JSON, and a JSON string of it otherwise.
func rowKJSON(body []byte) []byte {
	if json.Valid(body) {
		return body
	}
	quoted, _ := json.Marshal(string(body))
	return quoted
}

// rowKSettled is whether Dispatch holds an outcome for the latest attempt of id: an accepted user
// turn, a written receipt, a reply or a failure.
func rowKSettled(base, id string) bool {
	read := rowKReadDeliveries(base, id)
	if len(read.Deliveries) == 0 {
		return false
	}
	var latest struct {
		AcceptedAs   any    `json:"accepted_as"`
		WriteReceipt string `json:"write_receipt"`
		ReplyID      string `json:"reply_id"`
		State        string `json:"state"`
	}
	_ = json.Unmarshal(read.Deliveries[len(read.Deliveries)-1], &latest)
	return latest.AcceptedAs != nil || latest.WriteReceipt == "written" || latest.ReplyID != "" || latest.State == "failed"
}

// ---- the resumed session's transcript ----------------------------------------------------------------

// rowKTranscriptRow is one line of a Claude Code transcript that names a token.
type rowKTranscriptRow struct {
	Line      int      `json:"line"`
	Type      string   `json:"type"`
	UUID      string   `json:"uuid,omitempty"`
	Timestamp string   `json:"timestamp,omitempty"`
	IsMeta    bool     `json:"isMeta,omitempty"`
	Texts     []string `json:"texts"`
	Tokens    []string `json:"tokens"`
}

// rowKTranscript is every line of a Claude Code transcript that names a token: a user row by its
// text blocks, any other row by the tokens its raw line holds.
func rowKTranscript(content []byte) []rowKTranscriptRow {
	var rows []rowKTranscriptRow
	for i, line := range bytes.Split(content, []byte("\n")) {
		tokens := rowKTokens(string(line))
		if len(tokens) == 0 {
			continue
		}
		var parsed struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			Timestamp string `json:"timestamp"`
			IsMeta    bool   `json:"isMeta"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		_ = json.Unmarshal(line, &parsed)
		row := rowKTranscriptRow{Line: i + 1, Type: parsed.Type, UUID: parsed.UUID, Timestamp: parsed.Timestamp, IsMeta: parsed.IsMeta, Tokens: tokens}
		if parsed.Type == "user" {
			for _, text := range rowKTexts(parsed.Message.Content) {
				if len(rowKTokens(text)) > 0 {
					row.Texts = append(row.Texts, text)
				}
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// ---- the per-Send table ------------------------------------------------------------------------------

// rowKClass is how a text block carries a Send: "own" where the block is the Send's body, the
// person's own turn, and "card" where it holds the Send's token in anything else, the rendered
// envelope claude-envoy hands a session for a frame it does not take as the person's turn.
func rowKClass(text, body string) string {
	if strings.TrimSpace(text) == strings.TrimSpace(body) {
		return "own"
	}
	return "card"
}

type rowKRequestRef struct {
	Seq   int       `json:"seq"`
	At    time.Time `json:"at"`
	End   string    `json:"end"`
	Pod   string    `json:"pod"`
	Class string    `json:"class"`
}

type rowKRowRef struct {
	Line      int    `json:"line"`
	Type      string `json:"type"`
	UUID      string `json:"uuid,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
	Class     string `json:"class,omitempty"`
	Excerpt   string `json:"excerpt,omitempty"`
}

// rowKRow is one Send's row of the table.
type rowKRow struct {
	Label        string `json:"label"`
	Purpose      string `json:"purpose"`
	Token        string `json:"token"`
	DispatchID   string `json:"dispatchId"`
	PostOutcome  string `json:"postOutcome"`
	PostAttempts int    `json:"postAttempts"`
	// ReachedModel is how many main requests' newest user message carries the Send: each is the
	// Send handed to the model as new input.
	ReachedModel int              `json:"reachedModel"`
	Answered     int              `json:"answered"`
	Aborted      int              `json:"aborted"`
	Requests     []rowKRequestRef `json:"requests"`
	SideRequests int              `json:"sideRequests"`
	// MostTimesInOneContext is the most user messages of one main request that carry the Send.
	MostTimesInOneContext int `json:"mostTimesInOneContext"`
	// InResumedContext is whether a main request made after the old pod was gone carries the Send
	// in any user message: the resumed session's model has it.
	InResumedContext bool `json:"inResumedContext"`
	// RestoredRows are the transcript rows that carry the Send in what the session store held once
	// the old pod was gone, which is what the new pod's launcher restores; NewPodRows the same rows
	// in the new pod's file once the resumed session registered; FinalRows in the store at the end.
	RestoredRows []rowKRowRef   `json:"restoredRows"`
	NewPodRows   []rowKRowRef   `json:"newPodRows"`
	FinalRows    []rowKRowRef   `json:"finalRows"`
	JournalLines int            `json:"journalLines"`
	Dispatch     rowKDeliveries `json:"dispatch"`
	Latest       map[string]any `json:"latestDelivery"`
	Lost         bool           `json:"lost"`
	Twice        bool           `json:"twiceToModel"`
	Card         bool           `json:"cardReturn"`
	Verdict      string         `json:"verdict"`
	Send         *rowKSend      `json:"send"`
}

// rowKRows joins each Send to the requests, the transcripts, the journal and Dispatch's record.
// goneAt is when the old pod was gone, which tells a request of the old pod from the new pod's.
func rowKRows(sends []*rowKSend, requests []rowKRequest, restored, newPod, final []rowKTranscriptRow, journal []byte, goneAt time.Time, dispatch string) []rowKRow {
	rows := make([]rowKRow, 0, len(sends))
	for _, s := range sends {
		row := rowKRow{Label: s.Label, Purpose: s.Purpose, Token: s.Token, DispatchID: s.ID, PostOutcome: s.Outcome, PostAttempts: s.Attempts, Send: s}
		for _, r := range requests {
			newest := slices.Contains(r.LastUserTokens, s.Token)
			if !newest && r.History[s.Token] == 0 {
				continue
			}
			if !r.Main {
				if newest {
					row.SideRequests++
				}
				continue
			}
			row.MostTimesInOneContext = max(row.MostTimesInOneContext, r.History[s.Token])
			after := !goneAt.IsZero() && !r.At.Before(goneAt)
			row.InResumedContext = row.InResumedContext || after
			if !newest {
				continue
			}
			ref := rowKRequestRef{Seq: r.Seq, At: r.At, End: r.End, Pod: "old"}
			if after {
				ref.Pod = "new"
			}
			var classes []string
			for _, block := range r.LastUser {
				if slices.Contains(block.Tokens, s.Token) {
					classes = append(classes, rowKClass(block.Text, s.Body))
				}
			}
			slices.Sort(classes)
			ref.Class = strings.Join(slices.Compact(classes), "+")
			row.Card = row.Card || slices.Contains(classes, "card")
			row.Requests = append(row.Requests, ref)
			row.ReachedModel++
			switch r.End {
			case "answered":
				row.Answered++
			case "aborted":
				row.Aborted++
			}
		}
		refs := func(transcript []rowKTranscriptRow) []rowKRowRef {
			var out []rowKRowRef
			for _, t := range transcript {
				if !slices.Contains(t.Tokens, s.Token) {
					continue
				}
				ref := rowKRowRef{Line: t.Line, Type: t.Type, UUID: t.UUID, Timestamp: t.Timestamp}
				for _, text := range t.Texts {
					if strings.Contains(text, s.Token) {
						ref.Class = rowKClass(text, s.Body)
						ref.Excerpt = text[:min(len(text), 300)]
						row.Card = row.Card || ref.Class == "card"
					}
				}
				out = append(out, ref)
			}
			return out
		}
		row.RestoredRows, row.NewPodRows, row.FinalRows = refs(restored), refs(newPod), refs(final)
		row.JournalLines = bytes.Count(journal, []byte(s.Token))
		if s.ID != "" {
			row.Dispatch = rowKReadDeliveries(dispatch, s.ID)
			if n := len(row.Dispatch.Deliveries); n > 0 {
				_ = json.Unmarshal(row.Dispatch.Deliveries[n-1], &row.Latest)
			}
		}
		userRows := func(refs []rowKRowRef) int {
			n := 0
			for _, ref := range refs {
				if ref.Type == "user" {
					n++
				}
			}
			return n
		}
		row.Lost = row.Answered == 0 && !row.InResumedContext
		row.Twice = row.ReachedModel > 1 || row.MostTimesInOneContext > 1 || userRows(row.FinalRows) > 1
		switch {
		case s.Outcome != "stored":
			row.Verdict = "NOT STORED (" + s.Outcome + ")"
		case row.Lost:
			row.Verdict = "LOST"
		case row.Twice && row.Card:
			row.Verdict = "TWICE, AS A CARD"
		case row.Twice:
			row.Verdict = "TWICE"
		case row.Card:
			row.Verdict = "AS A CARD"
		default:
			row.Verdict = "PASS"
		}
		rows = append(rows, row)
	}
	return rows
}

// rowKTable is the table as markdown, one line per Send.
func rowKTable(rows []rowKRow) string {
	lines := []string{
		"| Send | purpose | reached-model count (answered/aborted), each request | most times in one context | in resumed context | restored transcript rows | new pod's rows | final transcript rows | Dispatch: latest attempt; attempts; replies | verdict |",
		"|---|---|---|---|---|---|---|---|---|---|",
	}
	said := func(value any) string {
		if value == nil {
			return ""
		}
		return fmt.Sprint(value)
	}
	rowRefs := func(refs []rowKRowRef) string {
		parts := make([]string, 0, len(refs))
		for _, ref := range refs {
			parts = append(parts, fmt.Sprintf("%s#%d %s %s", ref.Type, ref.Line, ref.Class, ref.UUID))
		}
		return fmt.Sprintf("%d (%s)", len(refs), strings.Join(parts, ", "))
	}
	for _, row := range rows {
		requests := make([]string, 0, len(row.Requests))
		for _, r := range row.Requests {
			requests = append(requests, fmt.Sprintf("#%d %s %s %s", r.Seq, r.Pod, r.Class, cmp.Or(r.End, "open")))
		}
		attempts := make([]string, 0, len(row.Dispatch.Deliveries))
		for _, raw := range row.Dispatch.Deliveries {
			var d map[string]any
			_ = json.Unmarshal(raw, &d)
			attempt := fmt.Sprintf("#%s %s", said(d["attempt"]), said(d["state"]))
			for _, key := range []string{"accepted_as", "write_receipt", "held_reason", "reply_reason", "error"} {
				if value := said(d[key]); value != "" {
					attempt += " " + key + "=" + value
				}
			}
			attempts = append(attempts, attempt)
		}
		replies := make([]string, 0, len(row.Dispatch.Replies))
		for _, reply := range row.Dispatch.Replies {
			if !reply.InThread {
				replies = append(replies, "reply "+reply.ID+" is not in the thread")
				continue
			}
			replies = append(replies, fmt.Sprintf("%q", reply.Body[:min(len(reply.Body), 160)]))
		}
		latest := "none"
		if row.Latest != nil {
			latest = said(row.Latest["state"])
		}
		lines = append(lines, fmt.Sprintf("| %s `%s` | %s | %d (%d/%d) %s | %d | %t | %s | %s | %s | %s; %s; %s | %s |",
			row.Label, row.Token, row.Purpose, row.ReachedModel, row.Answered, row.Aborted, strings.Join(requests, ", "),
			row.MostTimesInOneContext, row.InResumedContext, rowRefs(row.RestoredRows), rowRefs(row.NewPodRows), rowRefs(row.FinalRows),
			latest, cmp.Or(strings.Join(attempts, "; "), "no attempt"), cmp.Or(strings.Join(replies, "; "), "no reply"), row.Verdict))
	}
	return strings.Join(lines, "\n") + "\n"
}
