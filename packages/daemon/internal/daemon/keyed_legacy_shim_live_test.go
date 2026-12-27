//go:build e2e

package daemon

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	keyedShimReleaseTag    = "legion-v34.1.0"
	keyedShimArchiveEnv    = "LEGION_E2E_V34_RELEASE_ARCHIVE"
	keyedShimArchiveSHA256 = "8ab62d389e1a72ecf4a7b48fcf01135f1720f0a94967669be9e75e3d27f39474"
	keyedShimBinarySHA256  = "8ebd00d7c83469d9aeea39755a39fadd926d0c6a8d27998c1ee45a71423f9a1e"
)

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestAPromptResultOfTheReleaseShimSettlesItsLegacyTaskOnceLive(t *testing.T) {
	runKeyedLegacyShim(t, false)
}

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestAPromptResultTheReleaseShimKeptWhileDisconnectedSettlesItsLegacyTaskOnceLive(t *testing.T) {
	runKeyedLegacyShim(t, true)
}

func runKeyedLegacyShim(t *testing.T, whileDisconnected bool) {
	var relay *keyedShimRelay
	p := newKeyedTaskPaneWith(t, false, func(work, _ string) string {
		relay = newKeyedShimRelay(t)
		return relay.wrapper(t, work, keyedShimRelease(t, work))
	})
	pane := p.rt.current(p.token)
	oldShim, connected := p.rt.conns.Conn(p.token)
	if pane == nil || !pane.running() || !connected || relay.relayedCount() == 0 {
		t.Fatalf("setup: the release shim's pane is not connected to the daemon through the stream relay (relayed connections %d)", relay.relayedCount())
	}
	launch := p.stored().Generation
	p.note("session %s runs under %s's worker-shim (binary sha256 %s) at launch %d; its stream passes the test relay", p.session, keyedShimReleaseTag, keyedShimBinarySHA256, launch)

	relay.asPeer.Store(true)
	p.d.stop()
	if !pane.running() {
		t.Fatalf("setup: pane PID %d did not outlive the daemon's stop", pane.pid)
	}
	peer := relay.takePeer(t, 30*time.Second)
	hello := peer.read(t, 10*time.Second)
	if hello.Type != "hello2" || hello.BootToken == "" {
		t.Fatalf("setup: the release shim opened its stream with %+v, want its hello2 with a boot token", hello)
	}
	peer.write(t, map[string]any{"type": "hello_ack"})
	legacy := newKeyedTaskLegacy(t)
	relay.resultToHold.Store(&legacy.mark)
	p.model.holdTurn()
	peer.write(t, map[string]any{"type": "prompt", "id": legacy.mark, "deliveryId": legacy.id, "message": legacy.text})
	ack := peer.awaitResponse(t, legacy.mark)
	if !ack.Success {
		t.Fatalf("setup: the release shim answered the old daemon's prompt %s with %+v, want it accepted", legacy.mark, ack)
	}
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { return p.model.turnsHolding(legacy.nonce) == 1 }) {
		t.Fatalf("setup: the pane made no model request carrying %s after the release shim accepted its prompt", legacy.id)
	}
	relay.asPeer.Store(false)
	_ = peer.conn.Close()
	p.plantLegacy(launch, legacy)
	marked := p.markedBy(legacy.id)
	if marked != legacy.mark {
		t.Fatalf("setup: the store marks %s by %q, want the old daemon's send %s", legacy.id, marked, legacy.mark)
	}
	p.note("old-daemon peer: hello2, then prompt %s for %s accepted (%s); the model request carrying it is held; the peer disconnected; marked_by is %s",
		legacy.mark, legacy.id, ack.Command, marked)

	resultAtMachine := make(chan struct{}, 1)
	resultCanApply := make(chan struct{})
	releaseMachine := sync.OnceFunc(func() { close(resultCanApply) })
	t.Cleanup(releaseMachine)
	if whileDisconnected {
		p.releaseLegacyRun(legacy)
		p.note("the run of %s ended while no daemon was connected; the release shim keeps its frames for the next connection", legacy.id)
		p.overrides.beforeDecision = func(token claim.Token, event supervise.Event) {
			result, ok := event.(supervise.StreamLegacyPrompt)
			if !ok || token != p.token || result.Send != legacy.mark {
				return
			}
			resultAtMachine <- struct{}{}
			<-resultCanApply
		}
	}
	p.d = startDaemonLogging(t, p.cfg, p.overrides, slog.New(p.daemon))
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		conn, ok := p.rt.conns.Conn(p.token)
		return ok && conn != oldShim
	}) {
		t.Fatal("setup: the release shim did not reconnect to the restarted daemon")
	}
	if c := p.stored(); c.Generation != launch || p.rt.current(p.token) != pane || len(p.rt.LaunchesOf(p.token)) != 1 {
		t.Fatalf("setup: the restart moved the claim to launch %d or another pane; the mark names launch %d", c.Generation, launch)
	}
	if !whileDisconnected {
		before := keyedTaskPendingText(p.stored().Pending)
		if !p.legacyOwed(p.stored().Pending, legacy) {
			t.Fatalf("FAIL legacy-shim-settled-early: %s was settled before its run's model request was answered: pending %s", legacy.id, before)
		}
		p.releaseLegacyRun(legacy)
		p.note("released the held model request of %s after the restart; before that the store read %s", legacy.id, before)
	}

	testwait.ReceiveWithin(t, 30*time.Second, "the actual release-shim result", "setup: the relay holds the result", relay.resultHeld)
	settledEarly := testwait.Holds(3*time.Second, 50*time.Millisecond, func() bool {
		d := p.stored().Pending
		return !p.legacyOwed(d, legacy) || !d.ConfirmedAt.IsZero()
	})
	close(relay.releaseResult)
	if settledEarly {
		p.cutoverControl()
		t.Fatalf("FAIL legacy-shim-settled-early: the daemon settled %s while the released shim's matching result was still held at the relay", legacy.id)
	}
	if whileDisconnected {
		testwait.ReceiveWithin(t, 30*time.Second, "the release shim's result queued at the supervisor",
			"setup: pause the matching result before application", resultAtMachine)
		if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { return relay.idleAfterResult(legacy.mark) }) {
			t.Fatalf("setup: no idle response followed the result while its supervisor decision was paused: %s", relay.evidence())
		}
		if !p.legacyOwed(p.stored().Pending, legacy) || len(p.cardsCarrying(legacy.nonce)) != 0 {
			t.Fatalf("FAIL legacy-shim-idle-overtook-result: the idle response changed %s before its queued result was applied", legacy.id)
		}
		p.note("the shim's idle response came after result %s on the same connection while its supervisor decision waited", legacy.mark)
		releaseMachine()
	}

	var result keyedShimFrame
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		var seen bool
		result, seen = relay.result(legacy.mark)
		return seen
	}) {
		t.Fatalf("setup: the release shim sent no prompt_result for %s on its connection to the restarted daemon; frames it sent there: %s", legacy.mark, relay.evidence())
	}
	if !result.AgentInvoked || (len(result.Error) != 0 && string(result.Error) != "null") {
		t.Fatalf("setup: the release shim's result for %s is %+v, want a turn that ran without error", legacy.mark, result)
	}
	p.note("relayed connection %d: the release shim's prompt_result %s (agentInvoked=%t status=%q turnSequence=%d) reached the restarted daemon",
		result.conn, result.ID, result.AgentInvoked, result.Status, result.TurnSequence)

	if !testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool { return !p.legacyOwed(p.stored().Pending, legacy) }) {
		t.Fatalf("FAIL legacy-shim-result-not-settled: the release shim's matching prompt_result %s reached the daemon, and %s is still owed: pending %s",
			legacy.mark, legacy.id, keyedTaskPendingText(p.stored().Pending))
	}
	if testwait.Holds(liveSettle, 50*time.Millisecond, func() bool {
		return len(p.cardsCarrying(legacy.nonce)) != 0 || p.model.turnsHolding(legacy.nonce) != 1
	}) {
		t.Fatalf("FAIL legacy-shim-ran-again: after its matching result settled %s, %d card(s) and %d model requests carried it to session %s, want none and one",
			legacy.id, len(p.cardsCarrying(legacy.nonce)), p.model.turnsHolding(legacy.nonce), p.session)
	}
	if asks := p.front.asks.Load(); asks != 0 {
		t.Fatalf("FAIL legacy-shim-asked: the pane asked the daemon for its task %d time(s) after its legacy prompt", asks)
	}
	p.note("%s settled once: one model request carried it, no card offered it again, and the pane asked for no task", legacy.id)
	p.cutoverControl()
}

func (p *keyedTaskPane) releaseLegacyRun(l keyedTaskLegacy) {
	p.t.Helper()
	frames := readMidTurnFrames(p.t, p.rpcLog)
	before := 0
	if len(frames) > 0 {
		before = frames[len(frames)-1].line
	}
	p.model.releaseTurn()
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool { return p.runEndedAfter(before) }) {
		p.t.Fatalf("setup: the run of %s did not end after its model request was released", l.id)
	}
}

func (p *keyedTaskPane) markedBy(delivery string) string {
	p.t.Helper()
	var marked *string
	if err := p.st.Pool().QueryRow(p.t.Context(), `select marked_by from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
		string(p.token), delivery).Scan(&marked); err != nil {
		p.t.Fatalf("setup: read marked_by of %s: %v", delivery, err)
	}
	if marked == nil {
		return ""
	}
	return *marked
}

func keyedShimRelease(t *testing.T, work string) string {
	t.Helper()
	asset := os.Getenv(keyedShimArchiveEnv)
	if asset == "" {
		t.Skipf("%s is unset; the proof needs %s's legion-linux-amd64.tar.gz", keyedShimArchiveEnv, keyedShimReleaseTag)
	}
	if !filepath.IsAbs(asset) {
		t.Fatalf("%s must name %s's legion-linux-amd64.tar.gz by its absolute path", keyedShimArchiveEnv, keyedShimReleaseTag)
	}
	body, err := os.ReadFile(asset)
	if err != nil {
		t.Fatalf("read %s's asset: %v", keyedShimReleaseTag, err)
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != keyedShimArchiveSHA256 {
		t.Fatalf("%s's legion-linux-amd64.tar.gz has sha256 %x, want %s", keyedShimReleaseTag, sum, keyedShimArchiveSHA256)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewReader(unzipped)
	path := filepath.Join(work, "release", "legion")
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			t.Fatalf("%s's asset holds no legion-linux-amd64/legion", keyedShimReleaseTag)
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name != "legion-linux-amd64/legion" || header.Typeflag != tar.TypeReg {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.New()
		if _, err := io.Copy(io.MultiWriter(out, digest), archive); err != nil {
			_ = out.Close()
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if sum := hex.EncodeToString(digest.Sum(nil)); sum != keyedShimBinarySHA256 {
			t.Fatalf("%s's legion has sha256 %s, want %s", keyedShimReleaseTag, sum, keyedShimBinarySHA256)
		}
		return path
	}
}

type keyedShimFrame struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Command      string          `json:"command"`
	Success      bool            `json:"success"`
	Error        json.RawMessage `json:"error"`
	DeliveryID   string          `json:"deliveryId"`
	AgentInvoked bool            `json:"agentInvoked"`
	Status       string          `json:"status"`
	TurnSequence uint64          `json:"turnSequence"`
	BootToken    string          `json:"bootToken"`
	Data         struct {
		IsStreaming *bool `json:"isStreaming"`
	} `json:"data"`

	conn int
	at   time.Time
}

type keyedShimRelay struct {
	dir           string
	listener      net.Listener
	asPeer        atomic.Bool
	peers         chan net.Conn
	done          chan struct{}
	resultToHold  atomic.Pointer[string]
	resultHeld    chan struct{}
	releaseResult chan struct{}

	mu      sync.Mutex
	relayed int
	frames  []keyedShimFrame
}

func newKeyedShimRelay(t *testing.T) *keyedShimRelay {
	t.Helper()
	dir, err := os.MkdirTemp("", "kr")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatalf("setup: listen for the release shim's stream: %v", err)
	}
	r := &keyedShimRelay{dir: dir, listener: listener, peers: make(chan net.Conn, 4), done: make(chan struct{}),
		resultHeld: make(chan struct{}, 1), releaseResult: make(chan struct{})}
	go r.accept()
	t.Cleanup(func() {
		close(r.done)
		_ = listener.Close()
		_ = os.RemoveAll(dir)
	})
	return r
}

func (r *keyedShimRelay) wrapper(t *testing.T, work, release string) string {
	t.Helper()
	path := filepath.Join(work, "release-worker-shim")
	script := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
args=()
while [ $# -gt 0 ]; do
  case $1 in
    --connect) printf '%%s\n' "$2" >%[1]s; args+=(--connect %[2]s); shift 2 ;;
    --) args+=("$@"); break ;;
    *) args+=("$1"); shift ;;
  esac
done
exec %[3]s "${args[@]}"
`, shellprefix.Word(filepath.Join(r.dir, "daemon")), shellprefix.Word("unix://"+filepath.Join(r.dir, "s")), shellprefix.Word(release))
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func (r *keyedShimRelay) accept() {
	for n := 1; ; n++ {
		shim, err := r.listener.Accept()
		if err != nil {
			return
		}
		if r.asPeer.Load() {
			select {
			case r.peers <- shim:
			default:
				_ = shim.Close()
			}
			continue
		}
		go r.relay(n, shim)
	}
}

func (r *keyedShimRelay) relay(n int, shim net.Conn) {
	defer shim.Close()
	var daemon net.Conn
	for daemon == nil {
		address, _ := os.ReadFile(filepath.Join(r.dir, "daemon"))
		network, addr, _ := strings.Cut(strings.TrimSpace(string(address)), "://")
		if conn, err := net.Dial(network, addr); err == nil {
			daemon = conn
			break
		}
		select {
		case <-r.done:
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer daemon.Close()
	r.mu.Lock()
	r.relayed++
	r.mu.Unlock()
	go func() {
		_, _ = io.Copy(shim, daemon)
		_ = shim.Close()
		_ = daemon.Close()
	}()
	reader := bufio.NewReader(shim)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if id := r.resultToHold.Load(); id != nil && bytes.Contains(line, []byte(`"prompt_result"`)) {
				var result keyedShimFrame
				if json.Unmarshal(line, &result) == nil && result.Type == "prompt_result" &&
					result.ID == *id && r.resultToHold.CompareAndSwap(id, nil) {
					r.resultHeld <- struct{}{}
					select {
					case <-r.releaseResult:
					case <-r.done:
						return
					}
				}
			}
			if _, err := daemon.Write(line); err != nil {
				return
			}
			r.record(n, line)
		}
		if err != nil {
			return
		}
	}
}

func (r *keyedShimRelay) record(n int, line []byte) {
	if !bytes.Contains(line, []byte(`"prompt_result"`)) && !bytes.Contains(line, []byte(`"agent_start"`)) &&
		!bytes.Contains(line, []byte(`"agent_end"`)) && !bytes.Contains(line, []byte(`"get_state"`)) {
		return
	}
	var f keyedShimFrame
	if json.Unmarshal(line, &f) != nil || (f.Type != "prompt_result" && f.Type != "agent_start" &&
		f.Type != "agent_end" && (f.Type != "response" || f.Command != "get_state")) {
		return
	}
	f.conn, f.at = n, time.Now()
	r.mu.Lock()
	r.frames = append(r.frames, f)
	r.mu.Unlock()
}

func (r *keyedShimRelay) relayedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.relayed
}

func (r *keyedShimRelay) result(id string) (keyedShimFrame, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.frames {
		if f.Type == "prompt_result" && f.ID == id {
			return f, true
		}
	}
	return keyedShimFrame{}, false
}

func (r *keyedShimRelay) idleAfterResult(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	connection := -1
	for _, f := range r.frames {
		if f.Type == "prompt_result" && f.ID == id {
			connection = f.conn
		}
		if f.conn == connection && f.Type == "response" && f.Command == "get_state" &&
			f.Success && f.Data.IsStreaming != nil && !*f.Data.IsStreaming {
			return true
		}
	}
	return false
}

func (r *keyedShimRelay) evidence() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var lines []string
	for _, f := range r.frames {
		lines = append(lines, fmt.Sprintf("connection %d at %s: %s id=%q deliveryId=%q agentInvoked=%t", f.conn, f.at.UTC().Format(time.RFC3339Nano), f.Type, f.ID, f.DeliveryID, f.AgentInvoked))
	}
	return strings.Join(lines, "; ")
}

type keyedShimPeer struct {
	conn   net.Conn
	reader *bufio.Reader
}

func (r *keyedShimRelay) takePeer(t *testing.T, within time.Duration) *keyedShimPeer {
	t.Helper()
	select {
	case conn := <-r.peers:
		t.Cleanup(func() { _ = conn.Close() })
		return &keyedShimPeer{conn: conn, reader: bufio.NewReader(conn)}
	case <-time.After(within):
		t.Fatalf("setup: the release shim did not reconnect to the old-daemon peer within %s", within)
		return nil
	}
}

func (s *keyedShimPeer) read(t *testing.T, within time.Duration) keyedShimFrame {
	t.Helper()
	if err := s.conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatal(err)
	}
	line, err := s.reader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("setup: read the release shim's stream: %v", err)
	}
	var f keyedShimFrame
	if err := json.Unmarshal(line, &f); err != nil {
		t.Fatalf("setup: the release shim wrote %q: %v", line, err)
	}
	return f
}

func (s *keyedShimPeer) write(t *testing.T, frame map[string]any) {
	t.Helper()
	line, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.Write(append(line, '\n')); err != nil {
		t.Fatalf("setup: write %s to the release shim: %v", frame["type"], err)
	}
}

func (s *keyedShimPeer) awaitResponse(t *testing.T, id string) keyedShimFrame {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		f := s.read(t, time.Until(deadline))
		if f.Type == "response" && f.ID == id {
			return f
		}
	}
	t.Fatalf("setup: the release shim sent no response to prompt %s", id)
	return keyedShimFrame{}
}
