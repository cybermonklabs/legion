package launcherconn

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The lines of a launcher of release v49.2.0 (tag legion-v49.2.0), which pods that run now can still hold. The hello
// is what its launcher/launcher.go:372-376 writes. A saved report is what its agentDaemon.SendReport
// (launcher/agentrun.go:432-434) writes: the request is the file of a report as that tag's
// packages/contracts/fixtures/launcher/lines.json has it ("the file of a report"), or its shimwire package's note of a
// file that cannot be read (UnreadableReport.MarshalJSON) or of a report that Dispatch refused to the agent's own
// command (RefusedReport.MarshalJSON, with the report as launcherwire.SavedReport.MarshalJSON writes it and without
// its body, agentrun/refused.go:98-100).
const (
	v49Hello = `{"type":"launcher_hello","token":"t","sandbox":"legion-legion-legion-208","role":"tester","podUid":"pod",` +
		`"launcherId":"launcher","resumesBySession":true,"readsWorkspace":true,"credentialWait":true,"actsAfterGiveUp":true,` +
		`"nestedFiles":true,"agentPrograms":["claude-code","codex"],"orders":["cancel-turn","compact"]}`
	v49ReportFile = `{"v":1,"key":"9d2f6b1a-7c3e-4d58-a1b2-c3d4e5f60718","kind":"report","method":"PUT",` +
		`"path":"/api/v2/issues/LEGION-311/runs/3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d/reports",` +
		`"body":"{\"launch\": 2, \"summary\": \"Built <the> API & its tests\",\n  \"body\": \"\", \"saved_at\": \"2026-12-28T06:52:42.123Z\"}",` +
		`"issue":"LEGION-311","attempt":"3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d","launch":2,` +
		`"binding_id":"c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0","session":"f2a7a0a4-6c55-4f0e-8a3a-0f3b9f0e2d61",` +
		`"saved_at":"2026-12-28T06:52:42.123Z"}`
	v49ReportKey = "9d2f6b1a-7c3e-4d58-a1b2-c3d4e5f60718"
)

// v49SavedReports are the requests that a launcher of v49.2.0 puts into a launcher_saved_report, with the word of
// each that the daemon's log must name.
var v49SavedReports = map[string]struct{ request, named string }{
	"the file of a report": {v49ReportFile, "key=" + v49ReportKey},
	"a file that cannot be read": {`{"kind":"unreadable","file":"/state/tester/agent/saved/k1.json","error":"unexpected end of JSON input"}`,
		"file=/state/tester/agent/saved/k1.json"},
	"a report refused to the agent's own command": {`{"kind":"refused","report":{"v":1,"kind":"report",` +
		`"key":"9d2f6b1a-7c3e-4d58-a1b2-c3d4e5f60718","method":"PUT",` +
		`"path":"/api/v2/issues/LEGION-311/runs/3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d/reports","body":"",` +
		`"issue":"LEGION-311","attempt":"3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d","launch":2,` +
		`"binding_id":"c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0","session":"f2a7a0a4-6c55-4f0e-8a3a-0f3b9f0e2d61",` +
		`"saved_at":"2026-12-28T06:52:42.123Z"},"status":422,` +
		`"answer":"{\"error\":\"summary is required\",\"code\":\"MISSING_FIELD\"}\n"}`,
		"key=" + v49ReportKey},
}

func v49SavedReport(id, request string) string {
	return `{"type":"launcher_saved_report","id":"` + id + `","generation":9,"request":` + request + "}\n"
}

// v49KeepsTheReport reads an answer as a launcher of v49.2.0 does. Its LauncherSavedReportAnswer.Validate
// (shimwire/launcheragent.go:489-497) takes exactly one of a status and an error, and its SendReport
// (launcher/agentrun.go:443-445) turns an error into "the saved report has no final answer". The runner and the sender
// then keep the file and send it again (agentrun/saved.go:237-240, launcher/agentrun.go:925-935).
func v49KeepsTheReport(t *testing.T, line []byte, id string) {
	t.Helper()
	var answer struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Status int    `json:"status"`
		Body   string `json:"body"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(line, &answer); err != nil {
		t.Fatalf("the launcher of v49.2.0 cannot read the answer %s: %v", line, err)
	}
	if answer.Type != "launcher_saved_report_answer" || answer.ID != id || answer.Status != 0 || answer.Body != "" || answer.Error == "" {
		t.Fatalf("the daemon answered %s, want a launcher_saved_report_answer for %s with an error alone, "+
			"which tells the launcher to keep the report and send it again", line, id)
	}
}

// v49Launcher is the far end of the connection of a launcher of v49.2.0.
type v49Launcher struct {
	conn  net.Conn
	lines chan readLine
}

type readLine struct {
	line []byte
	err  error
}

func connectV49(t *testing.T, launchers *Launchers) (*Session, *v49Launcher) {
	t.Helper()
	frame, err := shimwire.Decode([]byte(v49Hello))
	if err != nil {
		t.Fatal(err)
	}
	session := launchers.Accept(workerToken, testTree, time.Time{}, frame.(shimwire.LauncherHello))
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	launcher := &v49Launcher{conn: peer, lines: make(chan readLine)}
	go func() {
		reader := shimwire.NewReader(peer)
		for {
			line, err := reader.ReadLine()
			select {
			case launcher.lines <- readLine{line: append([]byte(nil), line...), err: err}:
			case <-t.Context().Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	launcher.write(t, `{"type":"launcher_state"}`+"\n")
	testwait.Eventually(t, "the launcher's first state", session.Ready)
	return session, launcher
}

func (l *v49Launcher) write(t *testing.T, line string) {
	t.Helper()
	if _, err := l.conn.Write([]byte(line)); err != nil {
		t.Fatalf("the launcher of v49.2.0 cannot write %s: %v", strings.TrimSpace(line), err)
	}
}

func (l *v49Launcher) read(t *testing.T, what string) []byte {
	t.Helper()
	got := testwait.Receive(t, what, l.lines)
	if got.err != nil {
		t.Fatalf("%s: the connection ended: %v", what, got.err)
	}
	return got.line
}

func (l *v49Launcher) answerStop(t *testing.T, id string) {
	t.Helper()
	line := l.read(t, "the stop "+id)
	frame, err := shimwire.Decode(line)
	if stop, ok := frame.(shimwire.LauncherStop); err != nil || !ok || stop.ID != id {
		t.Fatalf("the launcher read %s, want the stop %s", line, id)
	}
	l.write(t, `{"type":"launcher_stop_result","id":"`+id+`","ok":true}`+"\n")
}

func TestALauncherOfV49KeepsItsConnectionAndItsReportWhenItGivesTheDaemonASavedReport(t *testing.T) {
	t.Parallel()
	for name, saved := range v49SavedReports {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := &testlog.Buffer{}
			launchers := New(nil, nil, slog.New(slog.NewTextHandler(log, nil)))
			session, launcher := connectV49(t, launchers)
			ctx := testwait.Context(t)

			// The launcher sends the report again after each error, on the same connection.
			for try := range 2 {
				id := "rep-" + strconv.Itoa(try)
				launcher.write(t, v49SavedReport(id, saved.request))
				v49KeepsTheReport(t, launcher.read(t, "the answer to the saved report "+id), id)
			}
			if !session.Ready() {
				t.Fatal("the connection of the launcher is closed after its saved reports")
			}
			if told := strings.Count(log.String(), saved.named); told != 2 {
				t.Errorf("the daemon's log names %q %d times, want once for each try, so that the report that waits on "+
					"the disk is not lost in silence:\n%s", saved.named, told, log)
			}
			stopped := make(chan error, 1)
			go func() {
				stopped <- launchers.Stop(ctx, workerToken, "pod", shimwire.LauncherStop{ID: "stop-after", Generation: 9})
			}()
			launcher.answerStop(t, "stop-after")
			if err := testwait.Receive(t, "the stop after the saved reports", stopped); err != nil {
				t.Fatalf("a stop after the saved reports = %v, want it answered", err)
			}
		})
	}
}

func TestAStopDuringASavedReportOfALauncherOfV49GetsItsAnswer(t *testing.T) {
	t.Parallel()
	for name, saved := range v49SavedReports {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			launchers := testLaunchers()
			_, launcher := connectV49(t, launchers)
			ctx := testwait.Context(t)
			stopped := make(chan error, 1)
			go func() {
				stopped <- launchers.Stop(ctx, workerToken, "pod", shimwire.LauncherStop{ID: "stop-9", Generation: 9})
			}()
			line := launcher.read(t, "the stop")
			if frame, err := shimwire.Decode(line); err != nil || frame.FrameType() != shimwire.TypeLauncherStop {
				t.Fatalf("the launcher read %s, want the stop", line)
			}
			launcher.write(t, v49SavedReport("rep-during", saved.request))
			v49KeepsTheReport(t, launcher.read(t, "the answer to the saved report"), "rep-during")
			launcher.write(t, `{"type":"launcher_stop_result","id":"stop-9","ok":true}`+"\n")
			if err := testwait.Receive(t, "the stop", stopped); err != nil {
				t.Fatalf("a stop during a saved report = %v, want the launcher's answer", err)
			}
		})
	}
}

func TestOnlyALauncherThatSendsItsReportsAndHasTheTaskCommandTakesAStartThroughACP(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		hello string
		takes map[string]bool
	}{
		"a launcher of v49.2.0, which gives its reports to the daemon": {v49Hello,
			map[string]bool{shimwire.AgentProgramClaudeCode: false, shimwire.AgentProgramCodex: false}},
		"a launcher of v54.2.0, whose image has no dispatch task start": {strings.Replace(v49Hello, `"orders"`, `"sendsReports":true,"orders"`, 1),
			map[string]bool{shimwire.AgentProgramClaudeCode: false, shimwire.AgentProgramCodex: false}},
		"a launcher that has the command and gives its reports to the daemon": {strings.Replace(v49Hello, `"orders"`, `"dispatchTaskStart":true,"orders"`, 1),
			map[string]bool{shimwire.AgentProgramClaudeCode: false}},
		"a launcher that sends its reports to Dispatch and has the command": {strings.Replace(v49Hello, `"orders"`, `"sendsReports":true,"dispatchTaskStart":true,"orders"`, 1),
			map[string]bool{shimwire.AgentProgramClaudeCode: true, shimwire.AgentProgramCodex: true, "another": false}},
		"a launcher that sends reports and names no program": {
			`{"type":"launcher_hello","token":"t","sandbox":"s","role":"tester","podUid":"pod","launcherId":"l","sendsReports":true,"dispatchTaskStart":true}`,
			map[string]bool{shimwire.AgentProgramClaudeCode: false}},
	} {
		frame, err := shimwire.Decode([]byte(tc.hello))
		if err != nil {
			t.Fatal(err)
		}
		session := testLaunchers().Accept(workerToken, testTree, time.Time{}, frame.(shimwire.LauncherHello))
		for program, want := range tc.takes {
			if got := session.TakesAgentRun(program); got != want {
				t.Errorf("%s: TakesAgentRun(%q) = %t, want %t", name, program, got, want)
			}
		}
	}
}
