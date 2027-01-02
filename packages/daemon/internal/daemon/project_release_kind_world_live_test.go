//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type releaseAct struct {
	tool  string
	input func() map[string]any
}

type releaseTurn struct {
	seq    int
	at     time.Time
	token  claim.Token
	opens  bool
	prompt string
	call   string
	file   string
}

type releaseModel struct {
	t   *testing.T
	url string
	dir string

	mu      sync.Mutex
	seq     int
	scripts map[claim.Token][]releaseAct
	issued  map[string]claim.Token
	outputs map[string]string
	turns   []releaseTurn
}

func serveReleaseModel(t *testing.T, dir string) *releaseModel {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m := &releaseModel{t: t, dir: dir, scripts: map[claim.Token][]releaseAct{}, issued: map[string]claim.Token{}, outputs: map[string]string{}}
	server := httptest.NewServer(m)
	t.Cleanup(server.Close)
	m.url = server.URL
	return m
}

func (m *releaseModel) script(token claim.Token, acts ...releaseAct) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scripts[token] = acts
}

func (m *releaseModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	var parsed roleProfileMessages
	kind := "turn"
	switch {
	case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
		kind = "count"
	case json.Unmarshal(body, &parsed) != nil:
		kind = "unreadable"
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		kind = "summary"
	case bytes.Contains(body, []byte(roleProfileSkillHintMarker)):
		kind = "hint"
	case isSideQuestion(string(body)):
		kind = "side"
	}
	model := cmp.Or(parsed.Model, roleProfileModel)
	if kind != "turn" {
		switch kind {
		case "count":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		case "summary":
			streamAnthropicBlocks(w, model, "end_turn", anthropicText("The session so far: the task, what was done and what is still open."))
		case "hint":
			streamAnthropicBlocks(w, model, "max_tokens", anthropicText(""))
		default:
			streamAnthropicBlocks(w, model, "end_turn", anthropicText("PROCEEDING"))
		}
		return
	}
	results := lastToolResults(parsed)
	m.mu.Lock()
	token := claim.Token(ownTopic(parsed.systemText(), func(candidate string) bool {
		_, known := m.scripts[claim.Token(candidate)]
		return known
	}))
	m.seq++
	turn := releaseTurn{seq: m.seq, at: time.Now(), token: token, opens: len(results) == 0, prompt: lastUserText(parsed)}
	for id, text := range results {
		if _, ours := m.issued[id]; ours {
			m.outputs[id] = text
		}
	}
	var act releaseAct
	acting := false
	if token != "" && len(m.scripts[token]) > 0 {
		act, m.scripts[token], acting = m.scripts[token][0], m.scripts[token][1:], true
	}
	turn.file = filepath.Join(m.dir, fmt.Sprintf("%04d-%s.json", turn.seq, cmp.Or(string(token), "unknown")))
	if acting {
		turn.call = fmt.Sprintf("release_%s_%d", act.tool, turn.seq)
		m.issued[turn.call] = token
	}
	m.turns = append(m.turns, turn)
	m.mu.Unlock()
	_ = os.WriteFile(turn.file, body, 0o644)
	if !acting {
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("Project release proof: nothing more is due in this turn."))
		return
	}
	streamAnthropicBlocks(w, model, "tool_use", anthropicToolUse(turn.call, act.tool, act.input()))
}

func lastUserText(req roleProfileMessages) string {
	if len(req.Messages) == 0 {
		return ""
	}
	var message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(req.Messages[len(req.Messages)-1], &message) != nil || message.Role != "user" {
		return ""
	}
	var text string
	if json.Unmarshal(message.Content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(message.Content, &blocks)
	var parts []string
	for _, block := range blocks {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (m *releaseModel) left(token claim.Token) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.scripts[token])
}

func (m *releaseModel) output(token claim.Token, tool string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, turn := range m.turns {
		if turn.token == token && strings.HasPrefix(turn.call, "release_"+tool+"_") {
			if out, ok := m.outputs[turn.call]; ok {
				return out, true
			}
		}
	}
	return "", false
}

func (m *releaseModel) turnsOf(token claim.Token, since time.Time) []releaseTurn {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []releaseTurn
	for _, turn := range m.turns {
		if turn.token == token && !turn.at.Before(since) {
			out = append(out, turn)
		}
	}
	return out
}

func (m *releaseModel) lastTurn(token claim.Token) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	var last time.Time
	for _, turn := range m.turns {
		if turn.token == token {
			last = turn.at
		}
	}
	return last
}

var releaseConsentWords = []string{"ready_for_update", "releases every pod", "Work that you do not push"}

func (m *releaseModel) consentAsks(since time.Time) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var asks []string
	for _, turn := range m.turns {
		if turn.at.Before(since) {
			continue
		}
		for _, word := range releaseConsentWords {
			if strings.Contains(turn.prompt, word) {
				asks = append(asks, fmt.Sprintf("request #%d of %s at %s carries %q (%s)", turn.seq, cmp.Or(string(turn.token), "an unknown session"),
					clockAt(turn.at), word, turn.file))
			}
		}
	}
	return asks
}

func releaseBash(command string, async bool) releaseAct {
	return releaseAct{tool: "bash", input: func() map[string]any {
		input := map[string]any{"command": command}
		if async {
			input["async"] = true
		}
		return input
	}}
}

func releaseDeclareWait(waitingOn string) releaseAct {
	return releaseAct{tool: "legion", input: func() map[string]any {
		return map[string]any{"op": "declare_wait", "waiting_on": waitingOn,
			"wake_at": time.Now().Add(50 * time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339)}
	}}
}

func releaseCommitWork(issue string) releaseAct {
	return releaseBash(strings.Join([]string{
		`cd "${LEGION_WORKSPACE:-$PWD}" || exit 1`,
		fmt.Sprintf(`printf '%%s\n' 'Project release proof: unpublished work of %s.' > release-proof-%s.txt`, issue, strings.ToLower(issue)),
		fmt.Sprintf(`jj commit -m 'Project release proof: unpublished work of %s' 2>&1`, issue),
		fmt.Sprintf(`printf '%%s\n' 'Project release proof: an uncommitted change of %s.' > release-proof-draft.txt`, issue),
		`echo "RELEASE-WORK $(jj log --no-graph --limit 1 -r @- -T commit_id 2>&1)"`,
	}, "\n"), false)
}

var releaseWorkLine = regexp.MustCompile(`RELEASE-WORK ([0-9a-f]{40})`)

type releaseWireFrame struct {
	At         time.Time `json:"at"`
	Frame      string    `json:"frame"`
	Route      string    `json:"route"`
	PodUID     string    `json:"podUID,omitempty"`
	Role       string    `json:"role,omitempty"`
	Generation uint64    `json:"generation,omitempty"`
}

type releaseWirePeer struct {
	route string
	uid   string
	role  string
}

type releaseWire struct {
	t        *testing.T
	mu       sync.Mutex
	reads    []releaseWireFrame
	stops    []releaseWireFrame
	accepted map[releaseWirePeer]bool
	frames   int
}

var releaseReadFrames = []string{shimwire.TypeReadUnpushed, shimwire.TypeWorkspaceWork}

func (w *releaseWire) forward(host, target string) string {
	w.t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		w.t.Fatalf("listen for the worker stream relay: %v", err)
	}
	var mu sync.Mutex
	open := map[net.Conn]struct{}{}
	track := func(c net.Conn) {
		mu.Lock()
		open[c] = struct{}{}
		mu.Unlock()
	}
	w.t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		for c := range open {
			_ = c.Close()
		}
		mu.Unlock()
	})
	go func() {
		for {
			pod, err := listener.Accept()
			if err != nil {
				return
			}
			track(pod)
			go func() {
				daemon, err := net.DialTimeout("tcp", target, 10*time.Second)
				if err != nil {
					_ = pod.Close()
					return
				}
				track(daemon)
				input := bufio.NewReader(pod)
				hello, err := input.ReadBytes('\n')
				if err != nil {
					_ = daemon.Close()
					_ = pod.Close()
					return
				}
				if _, err := daemon.Write(hello); err != nil {
					_ = daemon.Close()
					_ = pod.Close()
					return
				}
				go func() { _, _ = io.Copy(daemon, input); _ = daemon.Close() }()
				w.scan(pod, daemon, releaseWireHello(hello))
				_ = pod.Close()
			}()
		}
	}()
	return net.JoinHostPort(host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
}

func releaseWireHello(line []byte) releaseWirePeer {
	var hello struct {
		Type   string `json:"type"`
		PodUID string `json:"podUid"`
		Role   string `json:"role"`
	}
	if json.Unmarshal(line, &hello) == nil {
		switch hello.Type {
		case shimwire.TypeHello:
			return releaseWirePeer{route: "shim"}
		case shimwire.TypeLauncherHello:
			return releaseWirePeer{route: "launcher", uid: hello.PodUID, role: hello.Role}
		}
	}
	return releaseWirePeer{route: "unknown"}
}

func (w *releaseWire) scan(pod io.Writer, daemon io.Reader, peer releaseWirePeer) {
	var pending []byte
	buf := make([]byte, 64*1024)
	for {
		n, err := daemon.Read(buf)
		if n > 0 {
			if _, werr := pod.Write(buf[:n]); werr != nil {
				return
			}
			pending = append(pending, buf[:n]...)
			for {
				at := bytes.IndexByte(pending, '\n')
				if at < 0 {
					break
				}
				w.frame(peer, pending[:at])
				pending = pending[at+1:]
			}
			if len(pending) > 1<<20 {
				w.frame(peer, pending)
				pending = nil
			}
		}
		if err != nil {
			return
		}
	}
}

func (w *releaseWire) frame(peer releaseWirePeer, line []byte) {
	var head struct {
		Type       string `json:"type"`
		Generation uint64 `json:"generation"`
	}
	if json.Unmarshal(line, &head) != nil || head.Type == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.frames++
	frame := releaseWireFrame{At: time.Now(), Frame: head.Type, Route: peer.route, PodUID: peer.uid, Role: peer.role, Generation: head.Generation}
	switch {
	case slices.Contains(releaseReadFrames, head.Type):
		w.reads = append(w.reads, frame)
	case head.Type == shimwire.TypeLauncherStop:
		w.stops = append(w.stops, frame)
	case head.Type == shimwire.TypeLauncherHelloAck && peer.route == "launcher" && peer.uid != "":
		if w.accepted == nil {
			w.accepted = make(map[releaseWirePeer]bool)
		}
		w.accepted[peer] = true
	}
}

func (w *releaseWire) readsSince(since time.Time) []releaseWireFrame {
	w.mu.Lock()
	defer w.mu.Unlock()
	return releaseWireSince(w.reads, since)
}

func (w *releaseWire) stopsSince(since time.Time) []releaseWireFrame {
	w.mu.Lock()
	defer w.mu.Unlock()
	return releaseWireSince(w.stops, since)
}

func releaseWireSince(frames []releaseWireFrame, since time.Time) []releaseWireFrame {
	var out []releaseWireFrame
	for _, frame := range frames {
		if !frame.At.Before(since) {
			out = append(out, frame)
		}
	}
	return out
}

func (w *releaseWire) launcherSeen(podUID, role string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.accepted[releaseWirePeer{route: "launcher", uid: podUID, role: role}]
}

func (w *releaseWire) seen() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.frames
}

type releasePodProcess struct {
	PID     int    `json:"pid"`
	Started string `json:"started"`
	Args    string `json:"args"`
}

func readPodRoleProcess(kubeconfig, context, namespace, pod string, role claim.Role) (releasePodProcess, bool, error) {
	out, err := exec.Command("kubectl", "--kubeconfig", kubeconfig, "--context", context, "-n", namespace,
		"exec", pod, "-c", runtime.IssuePodContainer, "--", "ps", "-eo", "pid=,lstart=,args=").CombinedOutput()
	if err != nil {
		return releasePodProcess{}, false, fmt.Errorf("list the processes of pod %s: %v: %s", pod, err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		words := strings.Fields(line)
		if len(words) < 10 || words[7] != "launcher" || words[8] != "role-init" {
			continue
		}
		for i := 9; i+1 < len(words); i++ {
			if words[i] == "--role" && words[i+1] == string(role) {
				pid, err := strconv.Atoi(words[0])
				if err != nil {
					return releasePodProcess{}, false, fmt.Errorf("pod %s lists %q, whose first word is no process id", pod, line)
				}
				return releasePodProcess{PID: pid, Started: strings.Join(words[1:6], " "), Args: strings.Join(words[6:], " ")}, true, nil
			}
		}
	}
	return releasePodProcess{}, false, nil
}
