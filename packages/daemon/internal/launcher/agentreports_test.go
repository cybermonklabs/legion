package launcher

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

const leftReport = `{"v":1,"kind":"report","key":"r1","method":"PUT","path":"/","body":"{}","issue":"LEG-7","attempt":"a1","launch":1,"binding_id":"b","session":"s","saved_at":"2026-12-29T07:00:00Z"}`

func leaveReport(t *testing.T, states, role string) (journalDir string) {
	t.Helper()
	return leaveReportIn(t, states, role, "r1")
}

func leaveReportIn(t *testing.T, states, role, file string) (journalDir string) {
	t.Helper()
	journalDir = filepath.Join(states, role, agentJournalDir)
	saved := filepath.Join(states, role, agentSavedDir)
	if err := errors.Join(os.MkdirAll(journalDir, 0o700), os.MkdirAll(saved, 0o700),
		os.WriteFile(filepath.Join(saved, file+launcherwire.SavedRequestSuffix), []byte(leftReport), 0o600)); err != nil {
		t.Fatal(err)
	}
	kept, err := journal.Open(journalDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(kept.NewRun(shimwire.GenerationDir(3)), kept.SetConversation(journal.Conversation{ID: "ses-1", Directory: states}), kept.Close()); err != nil {
		t.Fatal(err)
	}
	return journalDir
}

func TestALauncherWithoutAnAgentSendsTheReportThatTheAgentLeft(t *testing.T) {
	t.Parallel()
	states := t.TempDir()
	leaveReport(t, states, "tester")
	g := newSessionRigWith(t, Config{StateHome: states}, shimwire.LauncherHelloAck{AgentRuns: true})
	if g.latest.Child != nil || g.latest.UnsentReports != 1 {
		t.Fatalf("the launcher told %+v, want no agent and one report that waits", g.latest)
	}
	sent, ok := g.next().(shimwire.LauncherSavedReport)
	if !ok || sent.Generation != 3 || string(sent.Request) != leftReport {
		t.Fatalf("the launcher sent %+v, want the report of the run 3 as its file has it", sent)
	}
	g.send(shimwire.LauncherSavedReportAnswer{ID: sent.ID, Status: 200, Body: "{}"})
	if state, ok := g.next().(shimwire.LauncherState); !ok || state.UnsentReports != 0 {
		t.Fatalf("after the answer the launcher told %+v, want a state without a report that waits", state)
	}
	if err := os.WriteFile(filepath.Join(states, "tester", agentSavedDir, "r2"+launcherwire.SavedRequestSuffix), []byte(leftReport), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, ok := g.next().(shimwire.LauncherState); !ok || state.UnsentReports != 1 {
		t.Fatalf("after another report was saved the launcher told %+v, want a state with one that waits", state)
	}
}

func TestAReportWhoseAnswerCannotBeWrittenWaitsNoLonger(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"a receipt": 200, "a refusal": 409} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			states := t.TempDir()
			// No file system takes a name of more than 255 bytes, and the name of the answer has 257.
			tooLong := strings.Repeat("r", 245)
			leaveReportIn(t, states, "tester", tooLong)
			g := newSessionRigWith(t, Config{StateHome: states}, shimwire.LauncherHelloAck{AgentRuns: true})
			if g.latest.UnsentReports != 1 {
				t.Fatalf("the launcher told %+v, want one report that waits", g.latest)
			}
			for answers := 0; ; {
				switch frame := g.next().(type) {
				case shimwire.LauncherSavedReport:
					answers++
					g.send(shimwire.LauncherSavedReportAnswer{ID: frame.ID, Status: status, Body: `{"code":"RUN_REPORT_CONFLICT"}`})
				case shimwire.LauncherState:
					if answers == 0 || frame.UnsentReports != 0 {
						t.Fatalf("after %d answers the launcher told %+v, want no report that waits", answers, frame)
					}
					return
				}
				if answers > 3 {
					t.Fatalf("Dispatch has answered the report %d times, and the launcher still counts it because it cannot write the answer", answers)
				}
			}
		})
	}
}

func TestAStoppedLauncherLeavesNoSender(t *testing.T) {
	t.Parallel()
	states := t.TempDir()
	journalDir := leaveReport(t, states, "tester")
	g := newSessionRigWith(t, Config{StateHome: states}, shimwire.LauncherHelloAck{AgentRuns: true})
	if sent, ok := g.next().(shimwire.LauncherSavedReport); !ok {
		t.Fatalf("the launcher sent %+v, want the report", sent)
	}
	g.cancel()
	testwait.Receive(t, "the end of the launcher", g.result)
	kept, err := journal.Open(journalDir, time.Now)
	if err != nil {
		t.Fatalf("the launcher has ended, and its sender still holds the journal: %v", err)
	}
	if err := kept.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestALauncherWhoseRoleHadNoAgentSendsNothing(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.cfg.StateHome, m.agentRuns = t.TempDir(), true
	m.sendReports(t.Context())
	if _, err := os.Stat(m.stateHome()); m.sender != nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a role without an agent has a sender: %t, and a state directory: %v", m.sender != nil, err)
	}
}

func TestTheRunOfAnAgentAndTheSenderTakeTurns(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	m.cfg.StateHome = t.TempDir()
	journalDir := leaveReport(t, m.cfg.StateHome, m.role)
	fromLauncher, launcherWrites := io.Pipe()
	t.Cleanup(func() { _ = fromLauncher.Close() })
	calls := &agentCalls{conn: launcherWrites, waits: map[string]chan shimwire.Frame{}}
	m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(launcherWrites), true, calls
	life, stop := context.WithCancel(context.Background())
	t.Cleanup(func() { stop(); m.takeReports(nil) })

	m.sendReports(life)
	testwait.Eventually(t, "the sender holds the journal", func() bool {
		kept, err := journal.Open(journalDir, time.Now)
		if err == nil {
			_ = kept.Close()
		}
		return err != nil
	})
	ran := make(chan error, 1)
	heldRunner(m, func(ctx context.Context, _ agentrun.Host, _ agentrun.Daemon) error {
		m.sendReports(life)
		kept, err := journal.Open(journalDir, time.Now)
		if err == nil {
			err = kept.Close()
		}
		ran <- err
		return errors.New("the run is over")
	})
	_ = m.startAgentRun(life, command, env, dir, active, startMark{stopped: make(chan struct{})})
	if err := testwait.Receive(t, "the run of the agent", ran); err != nil {
		t.Fatalf("the run of the agent does not get the journal, because the sender still has it: %v", err)
	}
	line, err := shimwire.NewReader(fromLauncher).ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	if frame, err := shimwire.Decode(line); err != nil {
		t.Fatal(err)
	} else if _, ok := frame.(shimwire.LauncherSavedReport); !ok {
		t.Errorf("after the run the launcher sent %T, want the report again", frame)
	}
}
