package supervise

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const (
	launchedLine         = "supervise: launched"
	goneForgetLine       = "supervise: the recorded session is found nowhere"
	notResumedForgetLine = "supervise: the pod's launcher cannot look the recorded session up by its id"
	unchargedEndLine     = "supervise: a start that had Oh My Pi resume the recorded session by its id did not register"
)

func (l *logRecords) prefixed(prefix string) []loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var matched []loggedRecord
	for _, r := range l.kept {
		if strings.HasPrefix(r.message, prefix) {
			matched = append(matched, r)
		}
	}
	return matched
}

func (rec loggedRecord) carries(value string) bool {
	for _, a := range rec.attrs {
		if a.Value.String() == value {
			return true
		}
	}
	return false
}

func wantNamesTheLaunch(t *testing.T, rec loggedRecord, session string, generation uint64) {
	t.Helper()
	if !rec.carries(session) {
		t.Errorf("the line %q carries %v; want it to name session %s", rec.message, rec.attrs, session)
	}
	if g, ok := rec.attr("generation"); !ok || g.String() != fmt.Sprint(generation) {
		t.Errorf("the line %q carries generation %v (present %t); want %d", rec.message, g, ok, generation)
	}
}

func TestTheEndOfAProcessThatRegisteredAsAnotherSessionIsCharged(t *testing.T) {
	t.Parallel()
	const failures = 2
	limit := func(h *harness) { h.deps.Limits.LaunchFailures = 3 }
	adopted := func() Claim {
		c := byIDClaim(StateLaunching, 3)
		c.Budgets.LaunchFailures = failures
		return c
	}
	refuse := func(r *byIDRig) {
		r.t.Helper()
		r.connect()
		if err := r.registerAs(otherSession, otherSessionFile); !errors.Is(err, claim.SameAgentRefusal) {
			r.t.Fatalf("the registration as %s = %v; want the same-agent refusal, 409", otherSession, err)
		}
		if c := r.claim(); c.Session != idSession || c.SessionFile != "" {
			r.t.Fatalf("the refused registration left the claim recording %q and %q; want %s and no file", c.Session, c.SessionFile, idSession)
		}
	}
	wantCharged := func(r *byIDRig) {
		r.t.Helper()
		r.wantState(StateExhausted)
		r.wantBudgets(Budgets{LaunchFailures: 3})
	}

	t.Run("a process registers as another session and dies", func(t *testing.T) {
		r := newByIDRig(t, adopted(), limit)
		refuse(r)

		r.observe(runtime.Gone)

		wantCharged(r)
	})

	t.Run("this daemon run's own resume by id comes back as another session and dies", func(t *testing.T) {
		c := byIDQueued(failures)
		r := newByIDRig(t, c, limit)
		r.must(RequestSpawn{Claim: testToken})
		r.wantFirstStartResumesByID(0)
		refuse(r)

		r.observe(runtime.Gone)

		wantCharged(r)
	})
}

func TestTheLaunchedLineNamesTheWayTheLaunchResumed(t *testing.T) {
	t.Parallel()
	withFile := byIDClaim(StateQueued, 2)
	withFile.SessionFile = idSessionFile

	t.Run("the launched line", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			claim     Claim
			resumedBy string
			resumed   bool
		}{
			{"a resume of the file the claim records", withFile, "file", true},
			{"a resume of a session the runtime finds by its id", byIDClaim(StateQueued, 2), "id", true},
			{"a fresh spawn of a claim that records no session", queuedClaim(), "none", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newByIDRig(t, tc.claim, nil)

				r.must(RequestSpawn{Claim: testToken})

				launched := r.records.of(launchedLine)
				if len(launched) != 1 {
					t.Fatalf("the launch logged %d %q lines; want one", len(launched), launchedLine)
				}
				if by, ok := launched[0].attr("resumedBy"); !ok || by.String() != tc.resumedBy {
					t.Errorf("the launched line says resumedBy %v (present %t); want %q", by, ok, tc.resumedBy)
				}
				if resumed, ok := launched[0].attr("resumed"); !ok || resumed.Kind() != slog.KindBool || resumed.Bool() != tc.resumed {
					t.Errorf("the launched line says resumed %v (present %t); want %t", resumed, ok, tc.resumed)
				}
			})
		}
	})

	t.Run("the forget lines", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			claim  Claim
			deps   func(h *harness)
			script bool
			line   string
		}{
			{"a session no store holds, for a claim that records its id alone", byIDClaim(StateQueued, 2), nil, true, goneForgetLine},
			{"a session no store holds, for a claim that records its file", withFile, nil, true, goneForgetLine},
			{"a session Oh My Pi did not resume by its id, through a launcher without the lookup", markedClaim(0), olderLauncher, false, notResumedForgetLine},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newByIDRig(t, tc.claim, tc.deps)
				if tc.script {
					r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()})
				}

				r.must(RequestSpawn{Claim: testToken})

				if lines := r.records.prefixed(tc.line); len(lines) != 1 {
					t.Errorf("the forget wrote %d lines starting %q; want one", len(lines), tc.line)
				}
			})
		}
	})

	t.Run("the line of a start by Oh My Pi's own lookup that did not register", func(t *testing.T) {
		r := newByIDRig(t, byIDQueued(0), olderLauncher)
		g := r.startByAgentLookup()

		r.observe(runtime.Gone)

		ends := r.records.prefixed(unchargedEndLine)
		if len(ends) != 1 {
			t.Fatalf("the end wrote %d lines starting %q; want one", len(ends), unchargedEndLine)
		}
		wantNamesTheLaunch(t, ends[0], idSession, g)
	})

}
