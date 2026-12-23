package answer

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// peerVariable makes the test binary a stand-in for an answer's Oh My Pi (TestMain) whose
// behaviour the variable's value names (peer); peerReportVariable names the file it reports in.
const (
	peerVariable       = "LEGION_ANSWER_TEST_PEER"
	peerReportVariable = "LEGION_ANSWER_TEST_PEER_REPORT"
)

// peerSession is the session every peer test's question names.
const peerSession = "01a22637-d184-752b-8683-7fca0ee608ad"

// peer is a stand-in for Oh My Pi's RPC mode, which the engine starts in place of the pin
// (peerEngine). Every mode writes the ready frame.
//   - hangs: closes its stdout, reports "closed", and reads nothing until a signal ends it, a
//     minute at most.
//   - held: closes its stdin before the ready frame, so no command can be written to it; two
//     seconds later it writes on stderr the line the pin writes as it stops a session another
//     process writes, under OMP_SESSION_EXCLUSIVE=1, and exits 1.
//   - answers: answers every command as a success with no data; at its stdin's end it reports
//     whether its working directory is still there ("present" or "gone"), and exits.
func peer(mode string) {
	report := func(text string) { _ = os.WriteFile(os.Getenv(peerReportVariable), []byte(text), 0o600) }
	write := func(line string) { _, _ = os.Stdout.WriteString(line + "\n") }
	const ready = `{"type":"ready","protocolVersion":1,"maxFrameBytes":1048576}`
	switch mode {
	case "hangs":
		write(ready)
		_ = os.Stdout.Close()
		report("closed")
		time.Sleep(time.Minute)
	case "held":
		_ = os.Stdin.Close()
		write(ready)
		time.Sleep(2 * time.Second)
		fmt.Fprintln(os.Stderr, "Session "+peerSession+" stops (open-elsewhere): another omp process holds it. OMP_SESSION_EXCLUSIVE=1 keeps it from moving to another id.")
		os.Exit(1)
	case "answers":
		work, err := os.Getwd()
		if err != nil {
			report(err.Error())
			os.Exit(1)
		}
		write(ready)
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 0, 1<<16), 1<<22)
		for scanner.Scan() {
			var command struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			}
			if json.Unmarshal(scanner.Bytes(), &command) == nil {
				write(fmt.Sprintf(`{"type":"response","id":%q,"command":%q,"success":true,"data":{}}`, command.ID, command.Type))
			}
		}
		if _, err := os.Stat(work); err != nil {
			report("gone")
			return
		}
		report("present")
	}
}

// peerEngine is an engine whose answers run the stand-in peer in mode (TestMain) in place of Oh My
// Pi, each answer bounded at bound, the peer reporting in the file report.
func peerEngine(t *testing.T, mode string, bound time.Duration, report string) *Engine {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	routes := filepath.Join(dir, "agents-models.yml")
	writeFile(t, routes, agentRoutes(anthropicMessages, "http://127.0.0.1:9/agents"))
	invocation := "env " + peerVariable + "=" + mode + " " + peerReportVariable + "=" + shellprefix.Literal(report) + " " + shellprefix.Literal(self)
	e, err := New(Config{
		OMP: HostOMP{Invocation: invocation, Release: "omp/18.18.6"}, Dir: filepath.Join(dir, "engine"), Start: procgroup.NoReaper,
		Answers: config.Answers{
			RoutesFile: routes,
			Providers: map[config.AnswerProvider]config.AnswerEndpoint{
				"anthropic": {BaseURL: "http://127.0.0.1:9/anthropic", Credential: unrunCredential},
			},
			Bounds: config.AnswerBounds{Answer: bound, ModelCalls: 8, OutputTokens: 4000},
		},
		Environ: []string{"PATH=/usr/bin:/bin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// startPeerAnswer starts an answer of e's on peerSession, and answers the channel its reply comes on.
func startPeerAnswer(t *testing.T, e *Engine) <-chan Reply {
	t.Helper()
	req := Request{
		Agent: Agent{Role: claim.RoleImplementer, Issue: "INFRA-7", Session: peerSession, Phase: "implement",
			GHUsage: ghtool.Usage{Repository: ghrepo.MustParse("acme/widgets")}},
		Store:    Store{SessionDir: t.TempDir()},
		Question: Question{ID: "q-1", Text: "Is it open?", Asker: "Sami", Where: "a comment thread on INFRA-7"},
		GH:       &fakeGH{},
	}
	replies := make(chan Reply, 1)
	go func() {
		reply, err := e.Answer(context.Background(), req)
		if err != nil {
			t.Error(err)
		}
		replies <- reply
	}()
	return replies
}

// TestAnswerEndsWhereOMPDoesNotExitOnceItsOutputEnded has the stand-in close its stdout and not
// exit (hangs): the answer's wait for its exit ends at the answer's time bound (AnswerSeconds), as
// the daemon ends the answer (Engine.End, Ended), or once exitWait has passed (OmpFailed), and stop
// ends the process, so neither the answer nor End waits on it any longer.
func TestAnswerEndsWhereOMPDoesNotExitOnceItsOutputEnded(t *testing.T) {
	t.Parallel()
	// Each end is its wait, then stop's: the abort, the grace Close gives the process, its signal.
	const within = exitWait + omprpc.DefaultGrace + 20*time.Second
	t.Run("the time bound", func(t *testing.T) {
		t.Parallel()
		const bound = 3 * time.Second
		e := peerEngine(t, "hangs", bound, filepath.Join(t.TempDir(), "report"))
		reply := testwait.ReceiveWithin(t, within, "the answer's reply", "the answer waits past its time bound on a process that does not exit", startPeerAnswer(t, e))
		if reply.Fault != AnswerSeconds || reply.Text != "" || !strings.Contains(reply.Detail, bound.String()) {
			t.Fatalf("reply = %+v; want the answer_seconds fault naming %s, and nothing to post", reply, bound)
		}
	})
	t.Run("End", func(t *testing.T) {
		t.Parallel()
		report := filepath.Join(t.TempDir(), "report")
		e := peerEngine(t, "hangs", 2*time.Minute, report)
		replies := startPeerAnswer(t, e)
		envoytestwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, `the peer to report "closed"`, func() bool {
			raw, err := os.ReadFile(report)
			return err == nil && string(raw) == "closed"
		})
		// The engine reads the end of the output, and waits for the exit, as soon as it comes.
		time.Sleep(500 * time.Millisecond)
		found := make(chan bool, 1)
		go func() { found <- e.End(peerSession) }()
		if !testwait.ReceiveWithin(t, within, "End's return", "End waits on a process that does not exit", found) {
			t.Fatal("End found no answer running on the session")
		}
		if reply := testwait.ReceiveWithin(t, 5*time.Second, "the answer's reply", "the answer goes on once End has returned", replies); reply.Fault != Ended || reply.Text != "" || !strings.Contains(reply.Detail, "Engine.End") {
			t.Fatalf("reply = %+v; want the ended fault naming Engine.End, and nothing to post", reply)
		}
	})
	t.Run("the exit wait", func(t *testing.T) {
		t.Parallel()
		e := peerEngine(t, "hangs", 2*time.Minute, filepath.Join(t.TempDir(), "report"))
		start := time.Now()
		reply := testwait.ReceiveWithin(t, within, "the answer's reply", "the answer waits past the exit wait on a process that does not exit", startPeerAnswer(t, e))
		if reply.Fault != OmpFailed || !strings.Contains(reply.Detail, "had not exited "+exitWait.String()+" later") {
			t.Fatalf("reply = %+v; want the omp_failed fault naming the exit wait", reply)
		}
		if took := time.Since(start); took < exitWait {
			t.Errorf("the answer took %s; want it ended once the %s exit wait had passed", took, exitWait)
		}
	})
}

// TestAnswerReadsAWriteErrorAsTheExitBehindIt has the stand-in close its stdin and then stop as
// the pin stops a session another process writes (held): the engine's first command cannot be
// written, the process exits within the exit wait, and the answer ends as that exit, Lease, which
// posts nothing.
func TestAnswerReadsAWriteErrorAsTheExitBehindIt(t *testing.T) {
	e := peerEngine(t, "held", 2*time.Minute, filepath.Join(t.TempDir(), "report"))
	reply := testwait.ReceiveWithin(t, 30*time.Second, "the answer's reply", "the answer waits on a process that took no command and exited", startPeerAnswer(t, e))
	if reply.Fault != Lease || reply.Text != "" || !strings.Contains(reply.Detail, "negotiate_protocol") || !strings.Contains(reply.Detail, peerSession) {
		t.Fatalf("reply = %+v; want the lease fault at negotiate_protocol, the engine's first command, naming the session, and nothing to post", reply)
	}
}

// TestAnswerRemovesItsWorkingDirectoryOnceItsProcessHasEnded runs the stand-in that answers every
// command and holds no tool (answers), so the answer ends at the tool check (ToolList): the process
// still finds its working directory as its stdin closes, which ends it, and once Answer has
// returned the directory is gone.
func TestAnswerRemovesItsWorkingDirectoryOnceItsProcessHasEnded(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report")
	e := peerEngine(t, "answers", 2*time.Minute, report)
	if reply := testwait.ReceiveWithin(t, 30*time.Second, "the answer's reply", "the answer does not end at the tool check", startPeerAnswer(t, e)); reply.Fault != ToolList {
		t.Fatalf("reply = %+v; want the tool_list fault", reply)
	}
	if raw, err := os.ReadFile(report); err != nil || string(raw) != "present" {
		t.Errorf("the process found its working directory %q (%v) as it ended; want it present", raw, err)
	}
	if entries, err := os.ReadDir(e.work); err != nil || len(entries) != 0 {
		t.Errorf("the engine's work directory after the answer holds %v (%v); want the answer's directory removed", entries, err)
	}
}
