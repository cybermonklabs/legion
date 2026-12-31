package agentsession_test

import (
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

// pComm is name as darwin's p_comm holds it: 17 bytes, NUL after the name, and whatever bytes
// were there before after that.
func pComm(name string) []byte {
	comm := []byte("\x00stale-bytes-here")
	return append([]byte(name), comm[:17-len(name)]...)
}

// sysctlTable is a fake sysctl kern.proc.pid: each process of chain, nearest first, has the next
// one as its parent, and the last one has none; any other id answers as sysctl does for no
// process, with a zeroed record.
func sysctlTable(chain []agentsession.Process) func(pid int) (agentsession.Kinfo, error) {
	table := map[int]agentsession.Kinfo{}
	for i, p := range chain {
		parent := 0
		if i+1 < len(chain) {
			parent = chain[i+1].PID
		}
		table[p.PID] = agentsession.Kinfo{PID: p.PID, Comm: pComm(p.Comm), Parent: parent}
	}
	return func(pid int) (agentsession.Kinfo, error) { return table[pid], nil }
}

var (
	darwinClaudeCode = []agentsession.Process{{PID: 7230, Comm: "zsh"}, {PID: 7101, Comm: "claude"}, {PID: 7000, Comm: "zsh"}, {PID: 1, Comm: "launchd"}}
	darwinTerminal   = []agentsession.Process{{PID: 9001, Comm: "zsh"}, {PID: 8990, Comm: "login"}, {PID: 1, Comm: "launchd"}}
)

func TestTheDarwinWalkReadsPCommAndParent(t *testing.T) {
	t.Parallel()
	chain := agentsessiontest.UnderEarlyNativeCodexOnDarwin
	got, err := agentsession.KinfoAncestry(chain[0].PID, sysctlTable(chain))
	if err != nil || !slices.Equal(got, chain) {
		t.Fatalf("KinfoAncestry = %+v, %v; want %+v, each p_comm cut at its NUL", got, err, chain)
	}
}

func TestTheDarwinWalkStopsWhereSysctlNamesNoProcess(t *testing.T) {
	t.Parallel()
	gap := []agentsession.Process{{PID: 7230, Comm: "zsh"}, {PID: 7101, Comm: "claude"}}
	read := sysctlTable(gap)
	got, err := agentsession.KinfoAncestry(7230, func(pid int) (agentsession.Kinfo, error) {
		if pid == 7101 {
			return agentsession.Kinfo{}, nil
		}
		return read(pid)
	})
	if err == nil || !strings.Contains(err.Error(), "sysctl kern.proc.pid.7101: no such process") || !slices.Equal(got, gap[:1]) {
		t.Fatalf("KinfoAncestry = %+v, %v; want process 7230 and no such process for 7101", got, err)
	}
	if d := agentsession.Detect(agentsessiontest.Case{Env: map[string]string{"CLAUDE_CODE_SESSION_ID": agentsessiontest.SessionB}}.Lookup(),
		func() ([]agentsession.Process, error) { return got, err }); !d.UnknownIdentity || d.Session != "" || d.AncestryErr == nil {
		t.Errorf("Detect on the cut walk = %+v; want an agent session of unknown identity", d)
	}
}

func TestTheDarwinWalkKeepsSysctlsError(t *testing.T) {
	t.Parallel()
	_, err := agentsession.KinfoAncestry(7230, func(int) (agentsession.Kinfo, error) { return agentsession.Kinfo{}, syscall.EPERM })
	if !errors.Is(err, syscall.EPERM) || !strings.Contains(err.Error(), "sysctl kern.proc.pid.7230") {
		t.Fatalf("KinfoAncestry error = %v; want sysctl's EPERM for process 7230", err)
	}
}

func TestTheDarwinSysctlPathDecidesTheOutcomes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		chain   []agentsession.Process
		env     map[string]string
		agent   bool
		unknown bool
		session string
		harness agentsession.Harness
	}{
		{"case 2: Codex's native binary and its thread", agentsessiontest.UnderEarlyNativeCodexOnDarwin, map[string]string{"CODEX_THREAD_ID": agentsessiontest.SessionB}, true, false, agentsessiontest.SessionB, agentsession.Codex},
		{"case 3: Claude Code with no session variable", darwinClaudeCode, map[string]string{"OMP_SESSION_ID": agentsessiontest.SessionA}, true, true, "", agentsession.ClaudeCode},
		{"case 4: a terminal with no harness and a session variable", darwinTerminal, map[string]string{"CLAUDE_CODE_SESSION_ID": agentsessiontest.SessionB, "CLAUDECODE": "1"}, false, false, "", ""},
	} {
		d := agentsession.Detect(agentsessiontest.Case{Env: c.env}.Lookup(), func() ([]agentsession.Process, error) {
			return agentsession.KinfoAncestry(c.chain[0].PID, sysctlTable(c.chain))
		})
		if d.Agent != c.agent || d.UnknownIdentity != c.unknown || d.Session != c.session || d.Harness != c.harness || d.AncestryErr != nil {
			t.Errorf("%s: Detect = %+v; want agent %t, unknown identity %t, session %q, harness %q", c.name, d, c.agent, c.unknown, c.session, c.harness)
		}
	}
}
