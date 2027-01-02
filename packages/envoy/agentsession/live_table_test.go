package agentsession_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

func withState(f fakeProc, state string) fakeProc {
	for name, stat := range f.files {
		if name == "/proc/self/stat" || !strings.HasSuffix(name, "/stat") {
			continue
		}
		end := strings.LastIndexByte(stat, ')')
		f.files[name] = stat[:end+2] + state + stat[end+3:]
	}
	return f
}

func chainTo(first, depth int) agentsession.Ancestry {
	return func() ([]agentsession.Process, error) {
		var chain []agentsession.Process
		for pid := first; pid > first-depth; pid-- {
			chain = append(chain, agentsession.Process{PID: pid, Comm: "sh"})
		}
		chain = append(chain, agentsessiontest.UnderOhMyPi...)
		return chain, nil
	}
}

func TestLiveAncestryTable(t *testing.T) {
	t.Parallel()
	env := map[string]string{"OMP_SESSION_ID": agentsessiontest.SessionA}
	for _, row := range []struct {
		id      string
		fs      fakeProc
		session string
	}{
		{"T5/host-running", withState(newProc(ownStatus, agentsessiontest.UnderOhMyPi), "S"), agentsessiontest.SessionA},
		{"T5/host-zombie", withState(newProc(ownStatus, agentsessiontest.UnderOhMyPi), "Z"), ""},
		{"T5/host-dead", withState(newProc(ownStatus, agentsessiontest.UnderOhMyPi), "X"), ""},
	} {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			if got := detectOn(row.fs, env); got.Session != row.session {
				t.Errorf("session %q (%s); want %q", got.Session, got.Reason, row.session)
			}
		})
	}
	for _, depth := range []int{10, 63, 64, 200, 5000} {
		t.Run(fmt.Sprintf("T20/host-above-%d-shells", depth), func(t *testing.T) {
			t.Parallel()
			ancestry := chainTo(900000, depth)
			chain, _ := ancestry()
			fs := newProc(ownStatus, chain)
			if got := detectOn(fs, env); got.Session != agentsessiontest.SessionA {
				t.Errorf("session %q (%s); want the Oh My Pi host's %s above %d shells", got.Session, got.Reason, agentsessiontest.SessionA, depth)
			}
		})
	}
}
