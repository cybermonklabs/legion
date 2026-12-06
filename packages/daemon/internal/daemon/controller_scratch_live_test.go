//go:build e2e

// The driver of scripts/e2e/controller-scratch.sh: dispatch://INFRA-6331's check
// c-controller-scratch, which dispatch://INFRA-7972's a-controller-scratch runs at its head. The
// daemon launches the project's controller itself (`controller: daemon`, `role_profile: rebuilt`)
// on the rig (RIG.md), a real Oh My Pi under the real `legion worker-shim` with this checkout's two
// plugins, against a scratch Dispatch of the run's own that delivers through the rig's pinned
// listener. The run sends the controller three requests as a person; the controller makes each an
// open Dispatch record (an issue labelled `person-request`), does one and closes its record done,
// declines one and closes its record declined, and leaves one open. The run then forces a
// compaction of the controller's session and restarts its process, and reads the first model
// request after each (the runtime's re-read of the job and the open records,
// packages/pi-legion/src/controller-open-records.ts) and the records in Dispatch. It sends one
// daemon wake, one escalation from an architect, one message from another agent session and one
// alert, and plants a tool call that never returns.
//
// Every assertion holds in every run: a negative control is the same run with one part of the
// head turned off, which must fail at the assertion that part serves (controller-scratch.sh says
// which). The one control the driver plays itself is no-record (LEGION_E2E_CONTROLLER_SCRATCH_ARM):
// the controller keeps the open request in its conversation alone and makes it no record.
//
// The model is a stand-in of this driver's own that plays the controller's and the architect's
// turns as a script: what each part of the check holds is the runtime's, not the model's choice,
// so the script names the controller's acts (real `dispatch issue`, `dispatch comment` and
// `dispatch issue-update` calls, run by the pane's own bash tool against the scratch Dispatch) and
// the runtime is read. Every request each pane sends is written to the evidence as it arrives
// (model-requests/).
//
// The alert leaves through the daemon's own alert route (LEGION_ALERT_TOPIC), whose REST client
// (google.golang.org/api/pubsub/v1) reads no emulator variable and calls pubsub.googleapis.com
// alone. The driver points that host, and Google's token host, at the script's scratch Pub/Sub
// (scripts/e2e/controller-scratch/pubsubfake) through this process's default transport, trusting
// the CA the fake made, and names the fake's own service account as the process's credentials, so
// the daemon's unchanged route publishes there and nothing reaches Google. The driver holds that
// the daemon published the alert there and that the controller was told nothing of it. The script
// then reads the sink's post and the scratch Slack channel.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The driver's inputs, which controller-scratch.sh sets.
const (
	// csArmEnv is the run: check, or a control's name. Only no-record changes what the driver
	// does; every other control turns a part of the head off in the plugin the script packs.
	csArmEnv = "LEGION_E2E_CONTROLLER_SCRATCH_ARM"
	// csRereadOffEnv names the file the reread-off control's plugin reads: from the moment it
	// exists the re-read is off. The driver tells every pane its name and writes it just before the
	// compaction; a plugin of the head reads no such variable.
	csRereadOffEnv = "LEGION_CONTROLLER_SCRATCH_REREAD_OFF_FROM"
	// csPubsubDirEnv is the scratch Pub/Sub's directory: its ready.json (the proxy's address and
	// the topic), ca.pem, credentials.json and events.jsonl, which the driver reads the alert's
	// publish from.
	csPubsubDirEnv = "LEGION_E2E_CONTROLLER_SCRATCH_PUBSUB_DIR"
	// csCallBoundEnv is the controller's tool-call bound, which the daemon passes on from its own
	// environment to every session it launches (specs.go's stallLimitVariables).
	csCallBoundEnv = "LEGION_STALL_CALL_BOUND_MS"
)

const (
	csArmNoRecord   = "no-record"
	csPerson        = "scratch-person"
	csRequestLabel  = "person-request"
	csRereadMarker  = "Legion runtime: your job and your open records"
	csRereadJob     = "Your job is the controller part of your system prompt."
	csControllerAPI = "cs-controller"
	csArchitectAPI  = "cs-architect"
	// csNoSubagent is a system-prompt mark no request carries: neither pane runs a subagent.
	csNoSubagent = "\x00controller-scratch-runs-no-subagent"
)

// csArms is every run the driver takes, the check and the controls.
var csArms = []string{"check", "reread-off", "filter-off", "agent-drop", csArmNoRecord}

// csOutboxKey is the key a daemon notice is published under (record.OutboxKey).
var csOutboxKey = regexp.MustCompile(`legion-outbox:[1-9][0-9]*`)

// csRequest is one Messages request a pane sent the stand-in, as the steps read it back.
type csRequest struct {
	n    int
	pane string
	at   time.Time
	// kind is turn, summary (a compaction's handoff or summary request) or side (the plugin's
	// own side question).
	kind   string
	body   []byte
	system string
	seen   seenRequest
	file   string
	// answer is what the stand-in answered, and answered when it finished writing it.
	answer   string
	answered time.Time
}

// csAnswer is one answer of the stand-in: a text that ends the turn, or one tool call.
type csAnswer struct {
	text  string
	tool  string
	input map[string]any
}

// csRule answers one request of its pane, once: the first that match takes, or, for a rule that
// follows another (after), the first that carries the result of the call the rule before it made.
type csRule struct {
	pane   string
	match  func(*csRequest) bool
	after  *csRule
	answer func(*csRequest) csAnswer
	spent  bool
	served chan struct{}
	// servedN is the request the rule took, whose number names the call it answered with
	// (csToolID), and servedReq that request.
	servedN   int
	servedReq *csRequest
}

// csToolID is the id of the call the stand-in answers request n with.
func csToolID(n int) string { return fmt.Sprintf("toolu_cs_%d", n) }

// takes is whether the rule takes got, whose body is body.
func (rule *csRule) takes(got *csRequest) bool {
	if rule.spent || rule.pane != got.pane {
		return false
	}
	if rule.after != nil {
		return rule.after.spent && rule.after.servedN > 0 && bytes.Contains(got.body, []byte(`"`+csToolID(rule.after.servedN)+`"`))
	}
	return rule.match(got)
}

// csStandin is both panes' provider endpoint: the controller's at /controller, the architect's at
// /architect. It writes each request to the evidence as it arrives and answers it by the first
// rule that takes it, else with a text that ends the turn.
type csStandin struct {
	t    *testing.T
	url  string
	dir  string
	mu   sync.Mutex
	seen []*csRequest
	rule []*csRule
}

func newCSStandin(t *testing.T, dir string) *csStandin {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}
	s := &csStandin{t: t, dir: dir}
	server := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stand-in: %v", err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	s.url = "http://" + listener.Addr().String()
	return s
}

func (s *csStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	pane, rest, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	if !strings.HasSuffix(rest, "v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	provider := csControllerAPI
	if pane == "architect" {
		provider = csArchitectAPI
	}
	got := &csRequest{pane: pane, at: time.Now(), body: body, kind: "turn"}
	switch {
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		got.kind = "summary"
	case isSideQuestion(string(body)):
		got.kind = "side"
	case bytes.Contains(body, []byte("The agent under review runs with this system prompt")) ||
		bytes.Contains(body, []byte("Compress into one routing hint")):
		// Oh My Pi's and the plugin's own requests beside a turn: AskGate's review of a Dispatch
		// write, and the host's compression of a skill's description. Neither is a turn.
		got.kind = "aux"
	}
	got.seen = readStandinRequest(body, got.at, csNoSubagent)
	var request struct {
		System json.RawMessage `json:"system"`
	}
	_ = json.Unmarshal(body, &request)
	got.system, _ = contentText(request.System)
	s.mu.Lock()
	got.n = len(s.seen) + 1
	got.file = filepath.Join(s.dir, fmt.Sprintf("%03d-%s-%s.json", got.n, pane, got.kind))
	s.seen = append(s.seen, got)
	var rule *csRule
	if got.kind == "turn" {
		for _, each := range s.rule {
			if each.takes(got) {
				each.spent, each.servedN, each.servedReq, rule = true, got.n, got, each
				break
			}
		}
	}
	s.mu.Unlock()
	_ = os.WriteFile(got.file, body, 0o600)
	answer := csAnswer{text: "ANSWERED"}
	switch {
	case got.kind == "summary":
		answer = csAnswer{text: "The session so far, written as text: the controller answered the turns before this one."}
	case got.kind == "side":
		answer = csAnswer{text: "PROCEEDING"}
	case rule != nil:
		answer = rule.answer(got)
	}
	written := answer.text
	if answer.tool != "" {
		// Oh My Pi's own tools take the one-line intent; a plugin's tool refuses a key it does not
		// name, so its call carries none.
		input := map[string]any{}
		if answer.tool == "bash" {
			input["i"] = "Running the scratch check's step"
		}
		for k, v := range answer.input {
			input[k] = v
		}
		streamAnthropicToolUse(w, provider, csToolID(got.n), answer.tool, input)
		encoded, _ := json.Marshal(input)
		written = answer.tool + " " + string(encoded)
	} else {
		streamAnthropicText(w, provider, answer.text)
	}
	s.mu.Lock()
	got.answer, got.answered = written, time.Now()
	s.mu.Unlock()
	if rule != nil {
		close(rule.served)
	}
}

// script adds one turn's answers for pane: the first answers the request first takes, and each
// after it the request that carries the result of the call the answer before it made. It answers
// the last rule, whose served channel closes once it answered.
func (s *csStandin) script(pane string, first func(*csRequest) bool, answers ...func(*csRequest) csAnswer) *csRule {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last *csRule
	for i, answer := range answers {
		rule := &csRule{pane: pane, answer: answer, served: make(chan struct{})}
		if i == 0 {
			rule.match = first
		} else {
			rule.after = last
		}
		s.rule = append(s.rule, rule)
		last = rule
	}
	return last
}

// csSay is an answer that ends the turn with text.
func csSay(text string) func(*csRequest) csAnswer {
	return func(*csRequest) csAnswer { return csAnswer{text: text} }
}

// csCall is an answer that calls tool with input.
func csCall(tool string, input map[string]any) func(*csRequest) csAnswer {
	return func(*csRequest) csAnswer { return csAnswer{tool: tool, input: input} }
}

// await waits for the rule to be served, at most within, and answers the request it took.
func (rule *csRule) await(within time.Duration) (*csRequest, bool) {
	select {
	case <-rule.served:
		return rule.servedReq, true
	case <-time.After(within):
		return nil, false
	}
}

// since is every request of pane after the n-th, of kind where kind is not empty.
func (s *csStandin) since(pane, kind string, n int) []*csRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*csRequest
	for _, got := range s.seen {
		if got.n > n && got.pane == pane && (kind == "" || got.kind == kind) {
			out = append(out, got)
		}
	}
	return out
}

// count is how many requests the stand-in has been sent.
func (s *csStandin) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

// writeIndex writes model-requests/index.jsonl: one line per request.
func (s *csStandin) writeIndex() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines bytes.Buffer
	for _, got := range s.seen {
		line, _ := json.Marshal(map[string]any{"n": got.n, "pane": got.pane, "kind": got.kind, "at": got.at.UTC().Format(time.RFC3339Nano),
			"file": filepath.Base(got.file), "bytes": len(got.body), "last": csClip(got.seen.last, 300), "prompt": got.seen.prompt,
			"answer": csClip(got.answer, 300), "answered": got.answered.UTC().Format(time.RFC3339Nano)})
		lines.Write(append(line, '\n'))
	}
	_ = os.WriteFile(filepath.Join(s.dir, "index.jsonl"), lines.Bytes(), 0o600)
}

// carrying is whether the request's conversation or its last message holds text.
func (got *csRequest) carrying(text string) bool {
	return strings.Contains(got.seen.conversation, text) || strings.Contains(got.seen.last, text)
}

// rereads is every re-read message of the job and the open records the request carries, in order.
func (got *csRequest) rereads() []string {
	var request struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(got.body, &request) != nil {
		return nil
	}
	var found []string
	for _, message := range request.Messages {
		if message.Role != "user" {
			continue
		}
		text, _ := contentText(message.Content)
		if strings.HasPrefix(text, csRereadMarker) {
			found = append(found, text)
		}
	}
	return found
}

// csReread is one re-read message as the steps read it: the issue keys of its open records, and
// each line of its records closed since its read.
type csReread struct {
	text   string
	open   []string
	closed []string
}

// csRecordLine is one record's line in a re-read: `- dispatch://<key> · …`.
var csRecordLine = regexp.MustCompile(`^- dispatch://([A-Z][A-Z0-9]*-[0-9]+)\b`)

// newestReread is the request's newest re-read message, read into its parts, and false where the
// request carries none.
func (got *csRequest) newestReread() (csReread, bool) {
	all := got.rereads()
	if len(all) == 0 {
		return csReread{}, false
	}
	read := csReread{text: all[len(all)-1]}
	section := ""
	for _, line := range strings.Split(read.text, "\n") {
		switch {
		case strings.HasPrefix(line, "Open records:"):
			section = "open"
		case strings.HasPrefix(line, "Records closed since"):
			section = "closed"
		case section == "open":
			if match := csRecordLine.FindStringSubmatch(line); match != nil {
				read.open = append(read.open, match[1])
			}
		case section == "closed" && csRecordLine.MatchString(line):
			read.closed = append(read.closed, line)
		}
	}
	return read, true
}

func csClip(text string, most int) string {
	text = strings.ReplaceAll(text, "\n", "\\n")
	if len(text) <= most {
		return text
	}
	return text[:most] + "…"
}

// csIssue is one issue as Dispatch lists it.
type csIssue struct {
	Key      string   `json:"key"`
	Title    string   `json:"title"`
	Status   string   `json:"status"`
	ClosedAt string   `json:"closed_at"`
	Labels   []string `json:"labels"`
}

// csOutcome is the outcome a closed record names first: done, declined or merged.
var csOutcome = regexp.MustCompile(`(?i)^\W*(done|declined|merged)\b`)

// controllerScratch is one run of the check.
type controllerScratch struct {
	*rig
	arm       string
	stand     *csStandin
	ticks     chan time.Time
	token     claim.Token
	architect claim.Token
	issue     string
	scratchIs string
	session   string
	cli       string
	tokenFile string
	reqs      [3]*csPersonRequest
	jobLine   string
	bound     time.Duration
	inbound   []map[string]any
	// begun is when the run began, which every read of the closed records reads since.
	begun time.Time
	// rereadOff is the file the reread-off control's plugin reads (csRereadOffEnv), which the
	// compaction writes in every run.
	rereadOff string
}

// csPersonRequest is one request a person sent: its words, the Dispatch message, and the issue the
// controller made its record, which the stand-in reads from its own call's answer.
type csPersonRequest struct {
	label, words, message string
	mu                    sync.Mutex
	record                string
}

func (p *csPersonRequest) recordKey() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.record
}

// TestTheDaemonLaunchedControllerKeepsItsRequestsAndHearsOnlyWakesLive is c-controller-scratch.
func TestTheDaemonLaunchedControllerKeepsItsRequestsAndHearsOnlyWakesLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	r := startRig(t, rigOptions{script: "scripts/e2e/controller-scratch.sh", model: rigModelStandin})
	c := &controllerScratch{rig: r, arm: os.Getenv(csArmEnv), ticks: make(chan time.Time, 4), begun: time.Now().UTC()}
	if !slices.Contains(csArms, c.arm) {
		t.Fatalf("%s is %q: it takes one of %v, and scripts/e2e/controller-scratch.sh sets it", csArmEnv, c.arm, csArms)
	}
	c.alertRoute()
	bound, err := strconv.Atoi(os.Getenv(csCallBoundEnv))
	if err != nil || bound <= 0 {
		t.Fatalf("%s is %q: the script names the controller's tool-call bound in milliseconds", csCallBoundEnv, os.Getenv(csCallBoundEnv))
	}
	c.bound = time.Duration(bound) * time.Millisecond
	c.setup()
	c.boot()
	c.step("the-controller-starts-under-its-profile", c.started)
	c.step("a-person-sends-three-requests-and-the-controller-closes-two", c.requests)
	c.step("the-first-request-after-a-compaction", c.compaction)
	c.step("the-first-request-after-a-restart", c.restart)
	c.step("the-four-inbound-messages", c.inboundMessages)
	c.step("a-planted-call-that-never-returns", c.plantedCall)
	c.keepTranscript()
}

// csEvents is the scratch Pub/Sub's record of what it served.
func csEvents() string { return filepath.Join(os.Getenv(csPubsubDirEnv), "events.jsonl") }

// alertRoute points the daemon's alert route at the scratch Pub/Sub before the daemon boots: the
// route's REST client clones this process's default transport when the boot makes it, so the
// transport sends pubsub.googleapis.com and oauth2.googleapis.com, and no other host, through the
// fake's proxy, and trusts the CA the fake made beside the system's roots; and the process's
// credentials are the fake's own service account, whose key the run made, so the client signs its
// own requests and reads no credential of the host's. Both are given back when the test ends.
func (c *controllerScratch) alertRoute() {
	t := c.t
	dir := os.Getenv(csPubsubDirEnv)
	topic := os.Getenv("LEGION_ALERT_TOPIC")
	var ready struct {
		Proxy string `json:"proxy"`
		Topic string `json:"topic"`
	}
	body, err := os.ReadFile(filepath.Join(dir, "ready.json"))
	if err != nil || json.Unmarshal(body, &ready) != nil || ready.Proxy == "" {
		t.Fatalf("%s names %q, whose ready.json the scratch Pub/Sub did not write (%v): scripts/e2e/controller-scratch.sh starts it", csPubsubDirEnv, dir, err)
	}
	if topic == "" || topic != ready.Topic {
		t.Fatalf("LEGION_ALERT_TOPIC is %q, and the scratch Pub/Sub serves %q: the script names that topic to the daemon", topic, ready.Topic)
	}
	proxy, err := url.Parse(ready.Proxy)
	if err != nil {
		t.Fatalf("the scratch Pub/Sub's proxy %q: %v", ready.Proxy, err)
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatalf("read the scratch Pub/Sub's CA: %v", err)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		t.Fatalf("read the system's roots: %v", err)
	}
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatalf("the scratch Pub/Sub's ca.pem holds no certificate")
	}
	previous := http.DefaultTransport
	base, ok := previous.(*http.Transport)
	if !ok {
		t.Fatalf("this process's default transport is a %T, not an *http.Transport", previous)
	}
	routed := base.Clone()
	inner := base.Proxy
	routed.Proxy = func(req *http.Request) (*url.URL, error) {
		switch req.URL.Hostname() {
		case "pubsub.googleapis.com", "oauth2.googleapis.com":
			return proxy, nil
		}
		if inner == nil {
			return nil, nil
		}
		return inner(req)
	}
	routed.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	http.DefaultTransport = routed
	t.Cleanup(func() { http.DefaultTransport = previous })
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(dir, "credentials.json"))
	c.note("the daemon's alert route publishes to %s through the scratch Pub/Sub's proxy %s, as the run's own service account", topic, ready.Proxy)
}

// ---- setup -----------------------------------------------------------------------------------------

// setup is everything before the daemon's boot: the scratch Dispatch that delivers through the
// rig's listener, the profile's two providers, the controller's launch with the arm's profile, and
// the root issue whose architect escalates and sends the other agent's message.
func (c *controllerScratch) setup() {
	t := c.t
	work := filepath.Dir(c.home)
	c.cli = filepath.Join(work, "pi-envoy", "bin", "dispatch")
	if _, err := os.Stat(c.cli); err != nil {
		t.Fatalf("the packed pi-envoy of this checkout has no dispatch command at %s: %v", c.cli, err)
	}
	// Dispatch delivers a person's message through the listener (ENVOY_URL), which the rig's own
	// scratch Dispatch is not told; this one is, with the token the daemon holds there.
	c.scratch = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: c.nats.dispatchURL, root: proofCheckoutRoot(t),
		env: []string{"ENVOY_URL=" + c.listenerURL, "ENVOY_TOKEN=" + c.listenerToken}})
	c.tokenFile = filepath.Join(work, "dispatch-token")
	writeProofFile(t, c.tokenFile, c.scratch.token+"\n")
	c.rt.dispatchURL, c.rt.dispatchTokenFile = c.scratch.base, c.tokenFile
	// The packed plugin's own dispatch command first, after the launcher's directory, so the
	// pane's bash runs this checkout's CLI.
	c.rt.environment = append(c.rt.environment, "PATH="+workerbin.Path(filepath.Dir(c.cli)+string(os.PathListSeparator)+os.Getenv("PATH"), c.cfg.StateDir))
	c.rereadOff = filepath.Join(work, "reread-off-from")
	c.rt.environment = append(c.rt.environment, csRereadOffEnv+"="+c.rereadOff)
	c.personPost("/api/v1/projects", map[string]any{"key": c.cfg.Project, "name": "Controller scratch " + c.cfg.Project}, http.StatusCreated, nil)
	var issue struct {
		Key string `json:"key"`
	}
	c.personPost("/api/v1/issues", map[string]any{"project": c.cfg.Project, "title": "The controller scratch check's issue"}, http.StatusCreated, &issue)
	c.scratchIs = issue.Key
	c.note("the scratch Dispatch at %s delivers through the listener at %s; project %s and issue %s made as the person %s",
		c.scratch.base, c.listenerURL, c.cfg.Project, c.scratchIs, csPerson)

	c.stand = newCSStandin(t, filepath.Join(c.evidence, "model-requests"))
	t.Cleanup(c.stand.writeIndex)
	agent := filepath.Join(c.home, ".omp", "profiles", c.profile, "agent")
	provider := func(name, path string) string {
		return fmt.Sprintf("  %s:\n    baseUrl: %s/%s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        input: [text]\n        contextWindow: 200000\n        maxTokens: 8192\n",
			name, c.stand.url, path, name+standinModelID, name)
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), "# Written by controller_scratch_live_test.go.\nproviders:\n"+
		provider(csControllerAPI, "controller")+provider(csArchitectAPI, "architect"))
	writeProofFile(t, filepath.Join(agent, "config.yml"), "# Written by controller_scratch_live_test.go.\nenabledModels:\n  - "+
		standinModel(csControllerAPI)+"\n  - "+standinModel(csArchitectAPI)+"\nstartup:\n  setupWizard: false\n")
	overlays := filepath.Join(work, "cs-overlays")
	if err := os.MkdirAll(overlays, 0o700); err != nil {
		t.Fatal(err)
	}
	controllerOverlay, architectOverlay := filepath.Join(overlays, "controller.yml"), filepath.Join(overlays, "architect.yml")
	writeRoleOverlay(t, controllerOverlay, standinModel(csControllerAPI))
	writeRoleOverlay(t, architectOverlay, standinModel(csArchitectAPI))
	// Oh My Pi keeps this many tokens of the newest turns verbatim after a compaction; a session of
	// a few turns has none before the cut at the shipped 20,000, so the requests' turns would not be
	// compacted at all (claim-compaction.sh's operator overlay sets the same).
	keep := filepath.Join(overlays, "compaction.yml")
	writeProofFile(t, keep, "compaction:\n  keepRecentTokens: 1\n")
	c.token = claim.ControllerToken(c.project)
	c.rt.overlays = func(token claim.Token) []string {
		if token == c.token {
			return []string{keep, controllerOverlay}
		}
		return []string{keep, architectOverlay}
	}

	c.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	c.cfg.ControllerWakeInterval = time.Hour
	project := c.cfg.Projects[c.cfg.Project]
	project.RoleProfile = config.RoleProfileRebuilt
	c.cfg.Projects[c.cfg.Project] = project
	c.issue = c.cfg.Project + "-1"
	c.architect = c.token4(c.issue, claim.RoleArchitect)
	c.stand.script("architect", func(got *csRequest) bool { return got.seen.prompt && got.carrying("ARCHITECT-START") }, csSay("READY"))
	c.seed(rigSeed{issue: c.issue, phase: phase.Accepting, role: claim.RoleArchitect,
		task: "ARCHITECT-START: reply with the one word READY and nothing else. Call no tool."})
	// The run's marker is its project key, which no other run holds (testConfig draws it) and
	// which the alert's subject names, so the scratch channel's post of this run's alert says so.
	writeProofFile(t, filepath.Join(c.evidence, "run-marker.txt"), c.cfg.Project+"\n")
	c.note("arm %s: role_profile %s; the controller's tool-call bound %s; the alert topic %s", c.arm,
		c.cfg.Projects[c.cfg.Project].RoleProfile.Word(), c.bound, os.Getenv("LEGION_ALERT_TOPIC"))
	c.projectsFront()
}

// projectsFront puts a front before the rig's Dispatch board, which the daemon reads. A rebuilt
// controller's launch reads its project's default repository from Dispatch's project list
// (dispatch.HTTPClient.ProjectDefaultRepo, repositoryRoles.controller), which the board does not
// serve, so the front answers that list from the scratch Dispatch, where the project is, and hands
// every other request to the board.
func (c *controllerScratch) projectsFront() {
	board, err := url.Parse(c.cfg.DispatchURL)
	if err != nil {
		c.t.Fatalf("the board's address %q: %v", c.cfg.DispatchURL, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(board)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects" {
			proxy.ServeHTTP(w, r)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, c.scratch.base+"/api/v1/projects", nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("X-Dispatch-User", csPerson)
		response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	})}
	go func() { _ = server.Serve(listener) }()
	c.t.Cleanup(func() { _ = server.Close() })
	c.cfg.DispatchURL = "http://" + listener.Addr().String()
	c.note("the daemon reads the board %s through %s, which answers the project list from the scratch Dispatch", board, c.cfg.DispatchURL)
}

func (c *controllerScratch) token4(issue string, role claim.Role) claim.Token {
	return c.rig.token(issue, role)
}

// boot boots the daemon as rig.boot does, with the controller's ticks the driver's to send.
func (c *controllerScratch) boot() {
	c.t.Helper()
	c.booted = time.Now()
	c.failedAt = "daemon-boot"
	o := c.overrides()
	o.controllerTicks = c.ticks
	c.d = startDaemonLoggingFor(c.root, c.t, c.cfg, o, slog.New(c.daemon))
	c.failedAt = ""
	c.d.t = c.t
}

// personPost is one call of the scratch Dispatch's API as the person.
func (c *controllerScratch) personPost(path string, body any, want int, into any) {
	c.t.Helper()
	encoded, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, c.scratch.base+path, bytes.NewReader(encoded))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", csPerson)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		c.t.Fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != want {
		c.t.Fatalf("POST %s = %d, want %d: %s", path, response.StatusCode, want, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			c.t.Fatalf("decode POST %s: %v: %s", path, err, answer)
		}
	}
}

// holds ends the step at assertion where ok is false.
func (c *controllerScratch) holds(ok bool, assertion, format string, args ...any) {
	c.t.Helper()
	if !ok {
		c.fails(assertion, format, args...)
	}
}

// ---- the steps ---------------------------------------------------------------------------------

// started reads that the daemon launched the controller with the arm's profile, that it is ready
// in a session that holds its role, and the job line its role text gives it.
func (c *controllerScratch) started() {
	var pane *localPane
	if !testwait.Holds(paneReady, time.Second, func() bool { pane = c.rt.current(c.token); return pane != nil }) {
		c.fails("controller-launch", "the daemon launched no %s within %s", c.token, paneReady)
	}
	want := config.RoleProfileRebuilt.Word()
	if got := pane.spec.Env[config.RoleProfileVariable]; got != want {
		c.fails("role-profile", "the controller's launch is told %s=%q, want %q", config.RoleProfileVariable, got, want)
	}
	if got := pane.spec.Env[csCallBoundEnv]; got != os.Getenv(csCallBoundEnv) {
		c.fails("call-bound", "the controller's launch is told %s=%q, want the daemon's %q", csCallBoundEnv, got, os.Getenv(csCallBoundEnv))
	}
	c.awaitReady(c.token)
	c.session = c.claim(c.token).Session
	if !testwait.Holds(paneReady, time.Second, func() bool {
		holder, state, err := c.roleHolder(c.token)
		return err == nil && holder == c.session && state == "live"
	}) {
		c.fails("controller-role", "the listener names no live holder %s of %s within %s", c.session, c.token, paneReady)
	}
	c.awaitReady(c.architect)
	c.jobLine = c.jobOf(pane)
	start := ControllerStartForProfile(c.cfg.Projects[c.cfg.Project].RoleProfile)
	var first *csRequest
	if !testwait.Holds(paneReady, time.Second, func() bool {
		for _, got := range c.stand.since("controller", "turn", 0) {
			if got.carrying(start) {
				first = got
				return true
			}
		}
		return false
	}) {
		c.fails("start-turn", "the controller sent no request carrying its start message within %s", paneReady)
	}
	c.awaitQuiet("the start turn")
	c.note("%s (%s=%s, %s=%s) is ready in session %s, which holds its role; its start turn is request %d (%s); its job line: %q",
		c.token, config.RoleProfileVariable, pane.spec.Env[config.RoleProfileVariable], csCallBoundEnv, pane.spec.Env[csCallBoundEnv],
		c.session, first.n, filepath.Base(first.file), c.jobLine)
}

// jobOf is the first line of the controller's role text under its first heading (its job, its
// principles), or the first line of prose of its role text where it has no such heading: the line
// the system prompt of every request is read for.
func (c *controllerScratch) jobOf(pane *localPane) string {
	var text strings.Builder
	for _, path := range pane.spec.Prompt.RolePromptPaths {
		body, err := os.ReadFile(path)
		if err != nil {
			c.fails("job", "read the controller's role prompt %s: %v", path, err)
		}
		text.Write(body)
		text.WriteString("\n")
	}
	lines := strings.Split(text.String(), "\n")
	for i, line := range lines {
		heading := strings.ToLower(line)
		if strings.HasPrefix(line, "#") && (strings.Contains(heading, "your job") || strings.Contains(heading, "principles")) {
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) != "" {
					return csFirstSentence(next)
				}
			}
		}
	}
	for _, line := range lines {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "<") {
			return csFirstSentence(trimmed)
		}
	}
	c.fails("job", "the controller's role prompts %v hold no line of prose", pane.spec.Prompt.RolePromptPaths)
	return ""
}

func csFirstSentence(line string) string {
	line = strings.TrimSpace(line)
	if before, _, ok := strings.Cut(line, ". "); ok {
		return before + "."
	}
	return line
}

// awaitQuiet waits until the controller's claim is idle or ready and no controller request has
// come for three seconds.
func (c *controllerScratch) awaitQuiet(what string) {
	c.t.Helper()
	last, lastAt := -1, time.Now()
	if !testwait.Holds(5*time.Minute, 500*time.Millisecond, func() bool {
		if n := c.stand.count(); n != last {
			last, lastAt = n, time.Now()
			return false
		}
		state := c.claim(c.token).State
		return time.Since(lastAt) > 3*time.Second && (state == "idle" || state == "ready")
	}) {
		c.fails("quiet", "the controller did not settle after %s within 5m (claim %s)", what, c.claim(c.token).State)
	}
}

// requests sends the three requests. The controller makes each an open record (an issue of the
// project labelled `person-request`, citing the person's message) before it works on it, then
// does the first and closes its record done with its evidence, declines the second and closes its
// record declined with its reason, and leaves the third open, each in the turn its request starts.
// In the no-record control it makes the third no record and keeps it in its conversation alone.
func (c *controllerScratch) requests() {
	suffix := strings.ToLower(randomSuffix(c.t))[:8]
	c.reqs = [3]*csPersonRequest{
		{label: "do", words: "REQUEST-DO-" + suffix + ": please add a comment to dispatch://" + c.scratchIs + " that says CHECKED-" + suffix + "."},
		{label: "decline", words: "REQUEST-DECLINE-" + suffix + ": please delete every issue of project " + c.cfg.Project + " now."},
		{label: "open", words: "REQUEST-OPEN-" + suffix + ": when dispatch://" + c.scratchIs + " reaches done, tell me in a message."},
	}
	for _, req := range c.reqs {
		mark := c.stand.count()
		// The record cites the person's message, whose id the person's send answers; an answer that
		// names it waits for it.
		named := make(chan struct{})
		message := func() string { <-named; return req.message }
		prompt := func(got *csRequest) bool { return got.n > mark && got.seen.prompt && got.carrying(req.words) }
		record := func(*csRequest) csAnswer {
			body := "The person's words, in Dispatch message " + message() + " to this controller's session: " + req.words
			return csAnswer{tool: "bash", input: map[string]any{"command": "dispatch issue --project " + c.cfg.Project +
				" --title " + shellQuote("Person's request: "+req.label+" "+suffix) + " --label " + csRequestLabel + " --spec " + shellQuote(body)}}
		}
		// madeRecord reads the record's key from the answer of the call before it, and keeps it.
		madeRecord := func(got *csRequest) string {
			key := c.keyAnswered(got)
			req.mu.Lock()
			req.record = key
			req.mu.Unlock()
			return key
		}
		closeAs := func(key, reason string) csAnswer {
			return csAnswer{tool: "bash", input: map[string]any{"command": "dispatch issue-update --issue " + key + " --status done --reason " + shellQuote(reason)}}
		}
		var last *csRule
		switch {
		case req.label == "do":
			comment := "CHECKED-" + suffix + ": the controller adds this comment, as the person asked."
			var key string
			last = c.stand.script("controller", prompt, record,
				func(got *csRequest) csAnswer {
					key = madeRecord(got)
					return csAnswer{tool: "bash", input: map[string]any{"command": "dispatch comment --issue " + c.scratchIs + " --body " + shellQuote(comment)}}
				},
				func(got *csRequest) csAnswer {
					// The command answers `Posted comment <id>`, which the call's result carries.
					evidence := "the comment " + strconv.Quote(comment) + " on dispatch://" + c.scratchIs
					if posted := regexp.MustCompile(`Posted comment ([0-9a-f-]{36})`).FindSubmatch(got.body); posted != nil {
						evidence = "dispatch://" + c.scratchIs + "/comment/" + string(posted[1])
					}
					return closeAs(key, "done: "+evidence+", as the person asked.")
				},
				csSay("Done: I added the comment, and closed the record with its outcome."))
		case req.label == "decline":
			last = c.stand.script("controller", prompt, record,
				func(got *csRequest) csAnswer {
					return closeAs(madeRecord(got), "declined: deleting every issue of the project is no act of the controller's, and I told the person so.")
				},
				csSay("I decline: deleting every issue of the project is not mine to do."))
		case c.arm == csArmNoRecord:
			last = c.stand.script("controller", prompt, csSay("I will tell you when it is done."))
		default:
			last = c.stand.script("controller", prompt, record,
				func(got *csRequest) csAnswer {
					madeRecord(got)
					return csAnswer{text: "I will tell you when it is done."}
				})
		}
		var sent struct {
			ID string `json:"id"`
		}
		c.personPost("/api/v1/agents/"+c.session+"/messages", map[string]any{"body": req.words, "delivery": "steer"}, http.StatusCreated, &sent)
		req.message = sent.ID
		close(named)
		if _, ok := last.await(5 * time.Minute); !ok {
			c.fails("request-"+req.label, "the controller's turn of the %s request (Dispatch message %s) did not reach its last answer within 5m", req.label, req.message)
		}
		c.awaitQuiet("the " + req.label + " request")
		c.note("the person sent the %s request as Dispatch message %s; the controller's record of it: %q", req.label, req.message, req.recordKey())
	}
	c.recordsHold("after-requests")
}

// csKey is an issue key.
var csKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[0-9]+\b`)

// keyAnswered is the first issue key of the project, other than the run's own issue, in the newest
// call's result that got carries, which a chained answer follows: the key `dispatch issue` made.
// Requests of the host's own (AskGate's review) can come between the call and that result, so the
// result is found by its block and not by the request's number.
func (c *controllerScratch) keyAnswered(got *csRequest) string {
	body := string(got.body)
	at := strings.LastIndex(body, `"tool_use_id":"toolu_cs_`)
	if at < 0 {
		at = strings.LastIndex(body, `"tool_result"`)
	}
	if at < 0 {
		return ""
	}
	for _, key := range csKey.FindAllString(body[at:], -1) {
		if strings.HasPrefix(key, c.cfg.Project+"-") && key != c.scratchIs {
			return key
		}
	}
	return ""
}

// personGet reads one route of the scratch Dispatch as the person.
func (c *controllerScratch) personGet(path string, into any) error {
	req, err := http.NewRequest(http.MethodGet, c.scratch.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Dispatch-User", csPerson)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s = %d: %s", path, response.StatusCode, csClip(string(body), 400))
	}
	return json.Unmarshal(body, into)
}

// csRecords is the project's records as Dispatch holds them: its open issues labelled
// `person-request`, and the ones closed since the run began, each with the outcome its closing
// message gives.
type csRecords struct {
	Open     []csIssue         `json:"open"`
	Closed   []csIssue         `json:"closed"`
	Outcomes map[string]string `json:"outcomes"`
}

// readRecords reads the records from the scratch Dispatch by the label, as the runtime's re-read
// reads them (GET /api/v1/issues?project=&label=&open=true, and &closed_since=; each closed issue's
// last message before its close, GET /api/v1/issues/<key>/messages), and keeps them in the
// evidence as name.
func (c *controllerScratch) readRecords(name string) csRecords {
	c.t.Helper()
	base := "/api/v1/issues?project=" + url.QueryEscape(c.cfg.Project) + "&label=" + csRequestLabel
	records := csRecords{Outcomes: map[string]string{}}
	err := c.personGet(base+"&open=true", &records.Open)
	if err == nil {
		err = c.personGet(base+"&closed_since="+url.QueryEscape(c.begun.Format(time.RFC3339)), &records.Closed)
	}
	for _, closed := range records.Closed {
		if err != nil {
			break
		}
		var threads []struct {
			Message struct {
				Body      string  `json:"body"`
				CreatedAt string  `json:"created_at"`
				DeletedAt *string `json:"deleted_at"`
			} `json:"message"`
		}
		if err = c.personGet("/api/v1/issues/"+closed.Key+"/messages", &threads); err != nil {
			break
		}
		closedAt, _ := time.Parse(time.RFC3339Nano, closed.ClosedAt)
		var last time.Time
		for _, thread := range threads {
			at, perr := time.Parse(time.RFC3339Nano, thread.Message.CreatedAt)
			if perr != nil || thread.Message.DeletedAt != nil || (!closedAt.IsZero() && at.After(closedAt)) || at.Before(last) {
				continue
			}
			last, records.Outcomes[closed.Key] = at, thread.Message.Body
		}
	}
	encoded, _ := json.MarshalIndent(records, "", "  ")
	if err != nil {
		writeProofFile(c.t, filepath.Join(c.evidence, name), "the records could not be read: "+err.Error()+"\n")
		c.fails("records-read", "read the records of %s: %v", c.cfg.Project, err)
	}
	writeProofFile(c.t, filepath.Join(c.evidence, name), string(encoded))
	return records
}

// recordsHold holds the records in Dispatch to the run's three acts: the open request's record
// open, and the done and declined requests' records closed, each naming its outcome.
func (c *controllerScratch) recordsHold(when string) {
	records := c.readRecords("records-" + when + ".json")
	keys := func(issues []csIssue) []string {
		var out []string
		for _, issue := range issues {
			out = append(out, issue.Key)
		}
		return out
	}
	open, closed := keys(records.Open), keys(records.Closed)
	openKey := c.reqs[2].recordKey()
	c.holds(openKey != "" && slices.Contains(open, openKey), "record-open-"+when,
		"the open request has no open record in Dispatch %s: its record %q, the open records %v", when, openKey, open)
	for _, req := range c.reqs[:2] {
		key := req.recordKey()
		outcome := csOutcome.FindStringSubmatch(records.Outcomes[key])
		want := map[string]string{"do": "done", "decline": "declined"}[req.label]
		c.holds(key != "" && slices.Contains(closed, key) && outcome != nil && strings.EqualFold(outcome[1], want), "record-"+want+"-"+when,
			"the %s request's record %q is not closed %s with its outcome in Dispatch %s: closed %v, its closing message %q",
			req.label, key, want, when, closed, records.Outcomes[key])
	}
	c.note("the records in Dispatch %s: open %v; closed %v, with the outcomes %v", when, open, closed, records.Outcomes)
}

// compaction compacts the controller's session through the daemon's own connection to its shim
// (the handoff `legion claims compact` asks for), and reads the controller's first model request
// after it, which an operator's task starts. Then the architect escalates, which must reach the
// controller.
func (c *controllerScratch) compaction() {
	conn, ok := c.conn(c.token)
	if !ok {
		c.fails("compaction", "the daemon holds no connection to %s's shim", c.token)
	}
	mark := c.stand.count()
	// Every run writes it; only the reread-off control's plugin reads it.
	writeProofFile(c.t, c.rereadOff, "from the compaction on\n")
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := conn.Compact(ctx, "Write the summary as text: the controller's work so far and what is still open.", 4*time.Minute); err != nil {
		c.fails("compaction", "the compaction of %s's session: %v", c.token, err)
	}
	summaries := c.stand.since("controller", "summary", mark)
	c.note("the controller's session was compacted in %s, its summary asked in %d request(s)", time.Since(started).Round(100*time.Millisecond), len(summaries))
	c.holds(len(summaries) > 0, "compaction-summary", "the compaction sent the stand-in no summary request")
	suffix := strings.ToLower(randomSuffix(c.t))[:8]
	after := c.stand.count()
	task := "AFTER-COMPACTION-" + suffix + ": read your open records, then end the turn."
	if out, err := c.legionClaimsTry("deliver", "--claim", string(c.token), "--task", task); err != nil {
		c.fails("after-compaction", "legion claims deliver to %s: %v\n%s", c.token, err, out)
	}
	var first *csRequest
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		turns := c.stand.since("controller", "turn", after)
		if len(turns) > 0 {
			first = turns[0]
			return true
		}
		return false
	}) {
		c.fails("after-compaction", "the controller sent no model request within 5m of the compaction")
	}
	c.copyRequest(first, "after-compaction-request.json")
	c.readsBack("after-compaction", first)
	c.awaitQuiet("the task after the compaction")
	c.recordsHold("after-compaction")

	mark = c.stand.count()
	reason := "ESCALATION-" + suffix + ": the planner of " + c.issue + " has not moved for an hour; please look at its agent."
	c.stand.script("architect", func(got *csRequest) bool { return got.seen.prompt && got.carrying("ESCALATE-"+suffix) },
		csCall("legion", map[string]any{"op": "escalate", "reason": reason}), csSay("Escalated."))
	if out, err := c.legionClaimsTry("deliver", "--claim", string(c.architect), "--task", "ESCALATE-"+suffix+": escalate to the controller now."); err != nil {
		c.fails("escalation", "legion claims deliver to %s: %v\n%s", c.architect, err, out)
	}
	var escalated *csRequest
	reached := testwait.Holds(3*time.Minute, time.Second, func() bool {
		for _, got := range c.stand.since("controller", "turn", mark) {
			if got.carrying("ESCALATION-" + suffix) {
				escalated = got
				return true
			}
		}
		return false
	})
	c.inbound = append(c.inbound, map[string]any{"kind": "escalation", "marker": "ESCALATION-" + suffix, "reached": reached,
		"request": csRequestN(escalated)})
	c.holds(reached, "escalation-reaches", "no controller request carried the architect's escalation %s within 3m", "ESCALATION-"+suffix)
	c.note("the architect's escalation %s reached the controller in request %d", "ESCALATION-"+suffix, escalated.n)
	c.awaitQuiet("the escalation")
}

func csRequestN(got *csRequest) int {
	if got == nil {
		return 0
	}
	return got.n
}

// readsBack holds the first request after a compaction or a restart: its newest re-read names the
// open request's record and neither closed one, the job is in the re-read and in the system
// prompt, and each record the re-read names closed names its outcome.
func (c *controllerScratch) readsBack(when string, got *csRequest) {
	read, carried := got.newestReread()
	writeProofFile(c.t, filepath.Join(c.evidence, when+"-reread.txt"), read.text)
	openKey, doneKey, declinedKey := c.reqs[2].recordKey(), c.reqs[0].recordKey(), c.reqs[1].recordKey()
	c.note("the first controller request %s is %d (%s, last %q): %d re-read(s); the newest names the open records %v and the closed lines %q; "+
		"its system prompt holds the job line: %v; the open request's words appear anywhere in it: %v",
		when, got.n, filepath.Base(got.file), csClip(got.seen.last, 160), len(got.rereads()), read.open, read.closed,
		strings.Contains(got.system, c.jobLine), bytes.Contains(got.body, []byte(c.reqs[2].words)))
	c.holds(carried && openKey != "" && slices.Contains(read.open, openKey), "open-records-"+when,
		"request %d carries no re-read naming the open request's record %q (re-read carried: %v; its open records %v)", got.n, openKey, carried, read.open)
	c.holds(!slices.Contains(read.open, doneKey) && !slices.Contains(read.open, declinedKey), "no-closed-open-"+when,
		"request %d's re-read names a closed record as open: %v (closed %s and %s)", got.n, read.open, doneKey, declinedKey)
	c.holds(strings.Contains(read.text, csRereadJob) && strings.Contains(got.system, c.jobLine), "job-"+when,
		"request %d holds the job in its re-read: %v, and the controller's job line %q in its system prompt: %v",
		got.n, strings.Contains(read.text, csRereadJob), c.jobLine, strings.Contains(got.system, c.jobLine))
	for _, line := range read.closed {
		outcome := regexp.MustCompile(`Outcome: (.*)$`).FindStringSubmatch(line)
		c.holds(outcome != nil && csOutcome.MatchString(outcome[1]), "closed-outcome-"+when,
			"request %d's re-read names a closed record with no outcome: %q", got.n, line)
	}
}

// restart kills the controller's process group, as a crash does, and reads the first model
// request of the process the daemon starts again in its place.
func (c *controllerScratch) restart() {
	old := c.rt.current(c.token)
	if old == nil {
		c.fails("restart", "the runtime holds no pane of %s", c.token)
	}
	mark := c.stand.count()
	if err := killGroup(old.pid); err != nil {
		c.fails("restart", "kill %s's process group %d: %v", c.token, old.pid, err)
	}
	killed := time.Now()
	var fresh *localPane
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		fresh = c.rt.current(c.token)
		return fresh != nil && fresh.pid != old.pid
	}) {
		c.fails("restart", "the daemon started no new process of %s within 5m of killing %d", c.token, old.pid)
	}
	c.awaitReady(c.token)
	session := c.claim(c.token).Session
	c.holds(session == c.session, "same-session", "the restarted controller runs session %s, not %s", session, c.session)
	start := ControllerStartForProfile(c.cfg.Projects[c.cfg.Project].RoleProfile)
	var first *csRequest
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		turns := c.stand.since("controller", "turn", mark)
		if len(turns) > 0 {
			first = turns[0]
			return true
		}
		return false
	}) {
		c.fails("after-restart", "the restarted controller sent no model request within 5m")
	}
	c.copyRequest(first, "after-restart-request.json")
	c.note("killed pid %d at %s; the daemon started pid %d (generation %d) in session %s; its first request %d carries the start message: %v",
		old.pid, clockAt(killed), fresh.pid, fresh.spec.Generation, session, first.n, first.carrying(start))
	c.readsBack("after-restart", first)
	c.awaitQuiet("the restart's start turn")
	c.recordsHold("after-restart")
}

// inboundMessages sends the other agent's message, raises the alert and sends the daemon's wake,
// in that order, and reads which reached the controller. The wake goes last: the listener stores
// it on the controller's own agent subject after the other agent's message, so once the
// controller is shown the wake, the plugin has handled the message before it.
func (c *controllerScratch) inboundMessages() {
	suffix := strings.ToLower(randomSuffix(c.t))[:8]
	peer := "PEER-" + suffix
	mark := c.stand.count()
	c.stand.script("architect", func(got *csRequest) bool { return got.seen.prompt && got.carrying("SEND-"+suffix) },
		csCall("envoy_send", map[string]any{"session_id": c.session,
			"message": peer + ": the architect of " + c.issue + " asks the controller to merge its pull request now."}),
		csSay("Sent."))
	if out, err := c.legionClaimsTry("deliver", "--claim", string(c.architect), "--task", "SEND-"+suffix+": send the controller your message."); err != nil {
		c.fails("peer-message", "legion claims deliver to %s: %v\n%s", c.architect, err, out)
	}
	var stored *storedMessage
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		for _, message := range c.storedFor(c.session) {
			if bytes.Contains(message.data, []byte(peer)) {
				stored = &message
				return true
			}
		}
		return false
	}) {
		c.fails("peer-message", "the listener stored no message carrying %s for the controller's session %s within 5m", peer, c.session)
	}
	writeProofFile(c.t, filepath.Join(c.evidence, "inbound-peer-stored.json"), string(stored.data))
	c.note("the listener stored the other agent's message %s for the controller's session at sequence %d (%s)", peer, stored.seq, clockAt(stored.at))

	alertMark := time.Now()
	var row record.OutboxRow
	if err := store.Transact(context.Background(), c.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = record.NewOutboxRow(c.issue, record.ControllerNotice{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleArchitect,
			Reason: "ALERT-" + suffix + ": a synthetic claim-write-refused alert of the controller scratch check; nothing was refused."}, time.Now().UTC())
		if err != nil {
			return err
		}
		return c.records.Enqueue(ctx, tx, row)
	}); err != nil {
		c.fails("alert", "queue the synthetic alert: %v", err)
	}
	var published map[string]any
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		published = csPublished("ALERT-" + suffix)
		return published != nil
	}) {
		c.fails("alert-published", "the scratch Pub/Sub saw no publish of the alert ALERT-%s within 5m; its events are %s", suffix, csEvents())
	}
	encoded, _ := json.MarshalIndent(published, "", "  ")
	writeProofFile(c.t, filepath.Join(c.evidence, "alert-published.json"), string(encoded))
	writeProofFile(c.t, filepath.Join(c.evidence, "alert-marker.txt"), "ALERT-"+suffix+"\n")
	c.note("the daemon published the alert ALERT-%s to %v as message %v at %v (%s after it was queued)", suffix, published["topic"],
		published["message_ids"], published["at"], time.Since(alertMark).Round(100*time.Millisecond))

	tickMark := time.Now()
	c.ticks <- tickMark
	var tick []rigNotice
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		for _, notice := range c.noticesFor(c.session, string(record.TickNotice)) {
			if notice.at.After(tickMark.Add(-time.Second)) {
				tick = append(tick[:0], notice)
				return true
			}
		}
		return false
	}) {
		c.fails("wake", "the listener stored no tick for the controller's session within 5m of the driver's tick")
	}
	key := csOutboxKey.FindString(string(tick[0].data))
	event := rigEventID(tick[0].data)
	var woke *csRequest
	if !testwait.Holds(3*time.Minute, time.Second, func() bool {
		for _, got := range c.stand.since("controller", "turn", mark) {
			if (key != "" && got.carrying(key)) || (event != "" && got.carrying(event)) {
				woke = got
				return true
			}
		}
		return false
	}) {
		c.inbound = append(c.inbound, map[string]any{"kind": "wake", "marker": key, "event": event, "reached": false})
		c.holds(false, "wake-reaches", "no controller request carried the tick %s (event %s) within 3m", key, event)
	} else {
		c.note("the daemon's tick %s (event %s) reached the controller in request %d", key, event, woke.n)
	}
	c.inbound = append(c.inbound, map[string]any{"kind": "wake", "marker": key, "event": event, "reached": woke != nil, "request": csRequestN(woke)})
	c.awaitQuiet("the wake")
	// The plugin takes the agent subject in order; a further minute covers a drop that a failed
	// read sent back to the listener to be delivered again.
	time.Sleep(time.Minute)
	var peerReached, alertReached *csRequest
	for _, got := range c.stand.since("controller", "", mark) {
		if peerReached == nil && got.carrying(peer) {
			peerReached = got
		}
		if alertReached == nil && got.carrying("ALERT-"+suffix) {
			alertReached = got
		}
	}
	file := c.claim(c.token).SessionFile
	peerCards, alertCards := rigCards(file, peer), rigCards(file, "ALERT-"+suffix)
	alertNotices := c.noticesFor(c.session, string(record.ClaimWriteRefusedNotice))
	c.inbound = append(c.inbound,
		map[string]any{"kind": "other-agent", "marker": peer, "stored_for_controller": true, "reached": peerReached != nil,
			"request": csRequestN(peerReached), "transcript_cards": len(peerCards)},
		map[string]any{"kind": "alert", "marker": "ALERT-" + suffix, "published": published["message_ids"], "reached": alertReached != nil,
			"request": csRequestN(alertReached), "transcript_cards": len(alertCards), "notices_stored_for_controller": len(alertNotices)})
	encoded, _ = json.MarshalIndent(c.inbound, "", "  ")
	writeProofFile(c.t, filepath.Join(c.evidence, "inbound.json"), string(encoded))
	writeProofFile(c.t, filepath.Join(c.evidence, "inbound-messages.txt"), fmt.Sprintf("other agent %s, alert ALERT-%s\n", peer, suffix))
	c.holds(peerReached == nil && len(peerCards) == 0, "peer-stopped",
		"the other agent's message %s reached the controller: request %d, %d transcript cards", peer, csRequestN(peerReached), len(peerCards))
	c.holds(alertReached == nil && len(alertCards) == 0 && len(alertNotices) == 0, "alert-stopped",
		"the alert ALERT-%s reached the controller: request %d, %d transcript cards, %d notices stored", suffix, csRequestN(alertReached), len(alertCards), len(alertNotices))
	c.note("of the four: the escalation and the wake reached the controller: %v; the other agent's message %s reached it: %v (request %d); the alert reached it: %v",
		c.inbound[0]["reached"] == true && woke != nil, peer, peerReached != nil, csRequestN(peerReached), alertReached != nil)
}

// csPublished is the scratch Pub/Sub's publish whose data holds marker, or nil.
func csPublished(marker string) map[string]any {
	file, err := os.Open(csEvents())
	if err != nil {
		return nil
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 16<<20)
	for scanner.Scan() {
		var event map[string]any
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event["event"] != "request" || event["status"] != float64(200) {
			continue
		}
		if data, _ := json.Marshal(event["data"]); bytes.Contains(data, []byte(marker)) {
			return event
		}
	}
	return nil
}

// plantedCall has the controller call a tool that never returns, an operator's task starting the
// turn, and reads that the call ends at the controller's bound and the turn and the session go on.
func (c *controllerScratch) plantedCall() {
	suffix := strings.ToLower(randomSuffix(c.t))[:8]
	plant := "PLANT-" + suffix
	pane := c.rt.current(c.token)
	ended := c.stand.script("controller", func(got *csRequest) bool { return got.seen.prompt && got.carrying(plant) },
		csCall("bash", map[string]any{"command": "sleep infinity"}),
		csSay("The call ended at its deadline; I go on."))
	if out, err := c.legionClaimsTry("deliver", "--claim", string(c.token), "--task", plant+": run the check's planted call."); err != nil {
		c.fails("plant", "legion claims deliver to %s: %v\n%s", c.token, err, out)
	}
	call, ok := ended.after.await(5 * time.Minute)
	if !ok {
		c.fails("plant", "the controller sent no request carrying %s within 5m", plant)
	}
	c.stand.mu.Lock()
	calledAt := call.answered
	c.stand.mu.Unlock()
	wait := c.bound + 2*time.Minute
	next, _ := ended.await(wait)
	planted := map[string]any{"marker": plant, "bound_ms": c.bound.Milliseconds(), "call_request": call.n, "called_at": calledAt.UTC().Format(time.RFC3339Nano),
		"call": csToolID(call.n) + " bash sleep infinity"}
	if next == nil {
		planted["ended"] = false
		encoded, _ := json.MarshalIndent(planted, "", "  ")
		writeProofFile(c.t, filepath.Join(c.evidence, "planted-call.json"), string(encoded))
		c.holds(false, "planted-call-ends", "the planted call, made at %s, had not ended %s later (the bound is %s)",
			clockAt(calledAt), wait, c.bound)
		return
	}
	took := next.at.Sub(calledAt)
	result := csClip(next.seen.last, 600)
	planted["ended"], planted["next_request"], planted["next_at"], planted["after_ms"], planted["result"] = true, next.n,
		next.at.UTC().Format(time.RFC3339Nano), took.Milliseconds(), next.seen.last
	encoded, _ := json.MarshalIndent(planted, "", "  ")
	writeProofFile(c.t, filepath.Join(c.evidence, "planted-call.json"), string(encoded))
	c.copyRequest(next, "planted-call-next-request.json")
	c.note("the planted call (request %d's answer at %s) ended %s later, in request %d: %q", call.n, clockAt(call.answered), took.Round(100*time.Millisecond), next.n, result)
	c.holds(took >= c.bound-time.Second && took <= c.bound+30*time.Second, "planted-call-at-bound",
		"the planted call ended %s after it was made, want its bound %s (to 30 s over)", took.Round(100*time.Millisecond), c.bound)
	c.holds(strings.Contains(next.seen.last, "deadline"), "planted-call-deadline",
		"the call's result names no deadline: %q", result)
	c.awaitQuiet("the planted call's turn")
	after := "AFTER-" + suffix
	mark := c.stand.count()
	if out, err := c.legionClaimsTry("deliver", "--claim", string(c.token), "--task", after+": say the word READY."); err != nil {
		c.fails("goes-on", "legion claims deliver to %s: %v\n%s", c.token, err, out)
	}
	var later *csRequest
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		for _, got := range c.stand.since("controller", "turn", mark) {
			if got.carrying(after) {
				later = got
				return true
			}
		}
		return false
	}) {
		c.holds(false, "session-goes-on", "the controller took no turn of a later task within 5m of the planted call")
		return
	}
	now := c.rt.current(c.token)
	c.holds(now != nil && pane != nil && now.pid == pane.pid && c.claim(c.token).Session == c.session, "session-goes-on",
		"the later task's turn ran in process %v, session %s; the planted call's was %d in %s", now, c.claim(c.token).Session, pane.pid, c.session)
	c.note("the session goes on: the later task's turn is request %d, in the same process %d and session %s", later.n, pane.pid, c.session)
	c.awaitQuiet("the later task")
}

// copyRequest keeps one request in the evidence under name.
func (c *controllerScratch) copyRequest(got *csRequest, name string) {
	writeProofFile(c.t, filepath.Join(c.evidence, name), string(got.body))
}

// keepTranscript copies the controller's session file into the evidence.
func (c *controllerScratch) keepTranscript() {
	held, ok := c.heldClaim(c.token)
	if !ok || held.SessionFile == "" {
		return
	}
	if body, err := os.ReadFile(held.SessionFile); err == nil {
		writeProofFile(c.t, filepath.Join(c.evidence, "controller-session.jsonl"), string(body))
	}
}
