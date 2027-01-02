package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheStateOfARunCarriesItsConversationAndItsLogin(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	login := &shimwire.AgentSecretsHello{Thumbprint: "C5WQkXy3u2nFSfiNT7VQ0ZQ6nLhxr9Dv4KpYmJ1t8Ag", PodToken: "head.body.signature"}
	m.child = &child{generation: 9, pid: 42, agentSecrets: login}
	if err := m.state(); err != nil {
		t.Fatal(err)
	}
	m.child.agentRun = &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1", Turn: "turn-1"}
	if err := m.state(); err != nil {
		t.Fatal(err)
	}
	states := decodeStates(t, out.String())
	if len(states) != 2 {
		t.Fatalf("the launcher sent %d states, want 2:\n%s", len(states), out.String())
	}
	if first := states[0].Child; first == nil || first.Agent != nil || first.AgentSecrets == nil || first.AgentSecrets.Thumbprint != login.Thumbprint {
		t.Errorf("the state before the conversation = %#v, want the login and no conversation", first)
	}
	if open := states[1].Child; open == nil || open.Agent == nil || open.Agent.Conversation != "ses-1" || open.Agent.Turn != "turn-1" {
		t.Errorf("the state of the open turn = %#v, want the conversation and the turn", open)
	}
}

func TestTheStateOfARunSaysThatItsLauncherHoldsAnEnd(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	m.child = &child{generation: 9, pid: 42}
	daemon := &agentDaemon{m: m, generation: 9, active: m.child}
	for i, says := range []bool{true, false} {
		daemon.Changed(agentrun.State{Conversation: "ses-1", EndsUnsent: says})
		testwait.Eventually(t, "the launcher sends its state", func() bool { return strings.Count(out.String(), "\n") > i })
		if last := decodeStates(t, out.String())[i].Child; last == nil || last.Agent == nil || last.Agent.EndsUnsent != says {
			t.Errorf("the state = %#v, want that its launcher holds an end: %t", last, says)
		}
	}
}

// The state of a run carries the run's work outside a turn as the runner tells it, so that the daemon starts an issue's
// quiet period only when the last of it ends.
//
// Control (run first): a launcher that leaves any of the three out of its state fails a case.
func TestTheStateOfARunCarriesItsWorkOutsideATurn(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	m.child = &child{generation: 9, pid: 42}
	daemon := &agentDaemon{m: m, generation: 9, active: m.child}
	for i, told := range []agentrun.State{
		{Conversation: "ses-1", JobsRunning: true},
		{Conversation: "ses-1", ResultWaiting: true},
		{Conversation: "ses-1", WorkOwed: true},
		{Conversation: "ses-1"},
	} {
		daemon.Changed(told)
		testwait.Eventually(t, "the launcher sends its state", func() bool { return strings.Count(out.String(), "\n") > i })
		sent := decodeStates(t, out.String())[i].Child
		if sent == nil || sent.Agent == nil || sent.Agent.JobsRunning != told.JobsRunning || sent.Agent.ResultWaiting != told.ResultWaiting ||
			sent.Agent.WorkOwed != told.WorkOwed {
			t.Errorf("the runner told %+v, and the launcher sent the state %#v", told, sent)
		}
	}
}

func TestTheStateOfARunSaysWhetherItsTurnHasAskedTheModel(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	m.child = &child{generation: 9, pid: 42}
	daemon := &agentDaemon{m: m, generation: 9, active: m.child}
	for i, unasked := range []bool{true, false} {
		daemon.Changed(agentrun.State{Conversation: "ses-1", Turn: "turn-1", Unasked: unasked})
		testwait.Eventually(t, "the launcher sends its state", func() bool { return strings.Count(out.String(), "\n") > i })
		if last := decodeStates(t, out.String())[i].Child; last == nil || last.Agent == nil || last.Agent.Turn != "turn-1" || last.Agent.Unasked != unasked {
			t.Errorf("the state = %#v, want that turn-1 runs, and that it has asked the model nothing: %t", last, unasked)
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("the connection is gone") }

// A daemon that starts again learns from the name which turn the daemon before it had heard of.
func TestAStateNamesTheLastTurnThatADaemonHeardWithoutARequest(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	m.child = &child{generation: 9, pid: 42}
	for _, tc := range []struct {
		turn       string
		unasked    bool
		compacting bool
		daemon     string
		want       string
	}{
		{turn: "turn-1", unasked: true, daemon: "hears it"},
		{turn: "turn-1", daemon: "hears it", want: "turn-1"},
		{turn: "", daemon: "hears it", want: "turn-1"},
		{turn: "turn-2", unasked: true, daemon: "loses the line"},
		{turn: "turn-3", unasked: true, daemon: "is down"},
		{turn: "turn-4", unasked: true, daemon: "hears it", want: "turn-1"},
		{turn: "turn-4", unasked: true, daemon: "hears it", want: "turn-4"},
		{turn: "turn-5", daemon: "hears it", want: "turn-4"},
		{turn: "turn-6", compacting: true, daemon: "hears it", want: "turn-4"},
		{turn: "", daemon: "hears it", want: "turn-6"},
	} {
		out := &lockedBuffer{}
		m.writer = map[string]*shimwire.Writer{"hears it": shimwire.NewWriter(out), "loses the line": shimwire.NewWriter(brokenWriter{})}[tc.daemon]
		m.child.agentRun = &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1", Turn: tc.turn, Unasked: tc.unasked, Compacting: tc.compacting}
		if err := m.state(); (err != nil) != (tc.daemon == "loses the line") {
			t.Fatalf("the state of %q to a daemon that %s: %v", tc.turn, tc.daemon, err)
		}
		if tc.daemon != "hears it" {
			continue
		}
		if got := decodeStates(t, out.String())[0].Child.Agent; got.Turn != tc.turn || got.Unasked != tc.unasked || got.LastUnasked != tc.want {
			t.Errorf("the state of %q (no request yet: %t) = %+v, want it to name %q", tc.turn, tc.unasked, got, tc.want)
		}
	}
}

// The state of the turn's start is held up at the token's file, and the turn ends meanwhile.
func TestTheLastStateOfATurnThatEndedAtOnceNamesNoTurn(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	token := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(token, 0o600); err != nil {
		t.Fatal(err)
	}
	m := &manager{role: "tester", writer: shimwire.NewWriter(out)}
	m.child = &child{generation: 9, pid: 42, login: &AgentLogin{tokenFile: token, thumbprint: "key"}}
	daemon := &agentDaemon{m: m, generation: 9, active: m.child}

	daemon.Changed(agentrun.State{Conversation: "ses-1", Turn: "turn-1"})
	held, err := os.OpenFile(token, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token+".next", []byte("pod-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(token+".next", token); err != nil {
		t.Fatal(err)
	}
	daemon.Changed(agentrun.State{Conversation: "ses-1"})
	for end := time.Now().Add(time.Second / 4); out.String() == "" && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if _, err := held.WriteString("pod-token"); err != nil {
		t.Fatal(err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}

	for end := time.Now().Add(10 * time.Second); strings.Count(out.String(), "\n") < 2; {
		if time.Now().After(end) {
			t.Fatalf("the launcher sent %q, want two states", out.String())
		}
		time.Sleep(time.Millisecond)
	}
	if last := decodeStates(t, out.String())[1].Child.Agent; last.Turn != "" {
		t.Errorf("the last state says that %s runs, and it has ended", last.Turn)
	}
}

func TestTheStateSaysWhenNobodyCanListTheReports(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		leave   func(saved string) error
		unknown bool
	}{
		"a directory that nobody can list": {func(saved string) error { return os.WriteFile(saved, nil, 0o600) }, true},
		"an empty directory":               {func(saved string) error { return os.Mkdir(saved, 0o700) }, false},
		"no directory yet":                 {func(string) error { return nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, errs := &lockedBuffer{}, &lockedBuffer{}
			m := &manager{role: "tester", cfg: Config{StateHome: t.TempDir()}, stderr: errs, requests: map[string]request{}, writer: shimwire.NewWriter(out)}
			saved := filepath.Join(m.stateHome(), agentSavedDir)
			if err := errors.Join(os.MkdirAll(filepath.Dir(saved), 0o700), tc.leave(saved), m.state()); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(errs.String(), saved) != tc.unknown {
				t.Errorf("the launcher logged %q, want a line that names %s: %t", errs.String(), saved, tc.unknown)
			}
			states := decodeStates(t, out.String())
			if len(states) != 1 || states[0].UnsentReports != 0 || states[0].UnsentReportsUnknown != tc.unknown {
				t.Fatalf("the launcher told %+v, want one state whose reports are not known: %t", states, tc.unknown)
			}
		})
	}
}

func TestTheStateCountsTheReportsThatWaitOnTheDisk(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	m := &manager{role: "tester", cfg: Config{StateHome: t.TempDir(), PaneDispatch: noPaneLogin}, requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	saved := filepath.Join(m.stateHome(), agentSavedDir)
	if err := os.MkdirAll(saved, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"sent.json": leftReport, "sent.answer.json": `{"status":200,"body":"{}","at":"2026-12-31T06:00:01Z"}`, "waits.json": leftReport} {
		if err := os.WriteFile(filepath.Join(saved, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.state(); err != nil {
		t.Fatal(err)
	}
	states := decodeStates(t, out.String())
	if len(states) != 1 || states[0].Child != nil || states[0].UnsentReports != 1 {
		t.Fatalf("the launcher told %+v, want one state without a process and with one report that waits", states)
	}
}

func decodeStates(t *testing.T, lines string) []shimwire.LauncherState {
	t.Helper()
	var states []shimwire.LauncherState
	for _, line := range strings.Split(strings.TrimSpace(lines), "\n") {
		frame, err := shimwire.Decode([]byte(line))
		if err != nil {
			t.Fatalf("decode %s: %v", line, err)
		}
		state, ok := frame.(shimwire.LauncherState)
		if !ok {
			t.Fatalf("the launcher sent %T, want a state", frame)
		}
		states = append(states, state)
	}
	return states
}
