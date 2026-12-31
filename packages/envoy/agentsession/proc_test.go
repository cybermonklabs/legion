package agentsession_test

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

const (
	nestedStatus  = "Name:\tenvoy\nTgid:\t2496317\nPid:\t2496317\nPPid:\t0\nNStgid:\t2496317\t2\nNSpid:\t2496317\t2\nNSpgid:\t2496292\t1\n"
	ownStatus     = "Name:\tenvoy\nTgid:\t9999\nPid:\t9999\nPPid:\t4021\nNStgid:\t9999\nNSpid:\t9999\nNSpgid:\t9999\n"
	noNSpidStatus = "Name:\tenvoy\nTgid:\t9999\nPid:\t9999\nPPid:\t4021\n"
)

type fakeProc struct {
	files, links map[string]string
}

func (f fakeProc) ReadFile(name string) ([]byte, error) {
	if data, ok := f.files[name]; ok {
		return []byte(data), nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

func (f fakeProc) Readlink(name string) (string, error) {
	if target, ok := f.links[name]; ok {
		return target, nil
	}
	return "", &fs.PathError{Op: "readlink", Path: name, Err: fs.ErrPermission}
}

// newProc is a /proc whose self has the given status (none when empty) and the parent chain[0],
// each process of chain the parent of the one before it and the last one with no parent.
func newProc(status string, chain []agentsession.Process) fakeProc {
	f := fakeProc{files: map[string]string{}, links: map[string]string{}}
	if status != "" {
		f.files["/proc/self/status"] = status
	}
	parent := 0
	if len(chain) > 0 {
		parent = chain[0].PID
	}
	f.files["/proc/self/stat"] = fmt.Sprintf("9999 (envoy) R %d 9999 9999 0 -1 4194304", parent)
	for i, p := range chain {
		next := 0
		if i+1 < len(chain) {
			next = chain[i+1].PID
		}
		f.files[fmt.Sprintf("/proc/%d/stat", p.PID)] = fmt.Sprintf("%d (%s) S %d %d %d 0 -1 4194560", p.PID, p.Comm, next, p.PID, p.PID)
		if p.Exe != "" {
			f.links[fmt.Sprintf("/proc/%d/exe", p.PID)] = p.Exe
		}
	}
	return f
}

func detectOn(f fakeProc, env map[string]string) agentsession.Detection {
	return agentsession.Detect(agentsessiontest.Case{Env: env}.Lookup(), func() ([]agentsession.Process, error) { return agentsession.ProcAncestry(f) })
}

func TestTheProcAncestryReadsEachStatAndExe(t *testing.T) {
	t.Parallel()
	got, err := agentsession.ProcAncestry(newProc(ownStatus, agentsessiontest.UnderOhMyPi))
	if err != nil || !slices.Equal(got, agentsessiontest.UnderOhMyPi) {
		t.Fatalf("ProcAncestry = %+v, %v; want %+v", got, err, agentsessiontest.UnderOhMyPi)
	}
}

func TestANestedPIDNamespaceLeavesTheAncestryIncomplete(t *testing.T) {
	t.Parallel()
	f := newProc(nestedStatus, agentsessiontest.InNestedNamespace)
	got, err := agentsession.ProcAncestry(f)
	if !errors.Is(err, agentsession.ErrNestedPIDNamespace) || !strings.Contains(err.Error(), "NSpid 2496317 2") {
		t.Fatalf("ProcAncestry error = %v; want ErrNestedPIDNamespace naming NSpid 2496317 2", err)
	}
	if !slices.Equal(got, agentsessiontest.InNestedNamespace) {
		t.Errorf("ProcAncestry = %+v; want the whole chain it read, %+v", got, agentsessiontest.InNestedNamespace)
	}
	for _, c := range []struct {
		name    string
		env     map[string]string
		unknown bool
	}{
		{"a session variable: an agent session of unknown identity", map[string]string{"OMP_SESSION_ID": agentsessiontest.SessionA}, true},
		{"a marker alone: no session", map[string]string{"OMPCODE": "1"}, false},
		{"a fixed service name: no session", map[string]string{"DISPATCH_SESSION_ID": "image-check"}, false},
	} {
		d := detectOn(f, c.env)
		if d.Agent != c.unknown || d.UnknownIdentity != c.unknown || d.Session != "" || d.Harness != "" || !errors.Is(d.AncestryErr, agentsession.ErrNestedPIDNamespace) {
			t.Errorf("%s: Detect = %+v; want agent and unknown identity %t, no session, and the nested namespace as the ancestry's error", c.name, d, c.unknown)
		}
	}
}

func TestANestedPIDNamespaceWhoseWalkReachesTheHarnessIsItsSession(t *testing.T) {
	t.Parallel()
	f := newProc(nestedStatus, agentsessiontest.UnderCodexSandbox)
	if got, err := agentsession.ProcAncestry(f); !errors.Is(err, agentsession.ErrNestedPIDNamespace) || len(got) != len(agentsessiontest.UnderCodexSandbox) {
		t.Fatalf("ProcAncestry = %+v, %v; want the whole chain and ErrNestedPIDNamespace", got, err)
	}
	d := detectOn(f, map[string]string{"CODEX_THREAD_ID": agentsessiontest.SessionB, "OMP_SESSION_ID": agentsessiontest.SessionC})
	if !d.Agent || d.UnknownIdentity || d.Session != agentsessiontest.SessionB || d.Harness != agentsession.Codex || d.AncestryErr != nil {
		t.Fatalf("Detect = %+v; want session %s under codex, which the walk reached", d, agentsessiontest.SessionB)
	}
}

func TestOneNSpidOrNoneIsACompleteAncestry(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]string{"one id": ownStatus, "no NSpid line": noNSpidStatus} {
		f := newProc(status, agentsessiontest.Timer)
		if got, err := agentsession.ProcAncestry(f); err != nil || !slices.Equal(got, agentsessiontest.Timer) {
			t.Errorf("%s: ProcAncestry = %+v, %v; want %+v and no error", name, got, err, agentsessiontest.Timer)
		}
		if d := detectOn(f, map[string]string{"OMP_SESSION_ID": agentsessiontest.SessionA}); d.Agent || d.UnknownIdentity || d.Session != "" || d.AncestryErr != nil {
			t.Errorf("%s: Detect = %+v; want no session: the ancestry is complete and holds no harness", name, d)
		}
	}
}

func TestAnUnreadableStatusLeavesTheAncestryIncomplete(t *testing.T) {
	t.Parallel()
	f := newProc("", agentsessiontest.Timer)
	if _, err := agentsession.ProcAncestry(f); err == nil || !strings.Contains(err.Error(), "/proc/self/status") {
		t.Fatalf("ProcAncestry error = %v; want one naming the unread /proc/self/status", err)
	}
	if d := detectOn(f, map[string]string{"OMP_SESSION_ID": agentsessiontest.SessionA}); !d.Agent || !d.UnknownIdentity || d.Session != "" {
		t.Fatalf("Detect = %+v; want an agent session of unknown identity", d)
	}
}
