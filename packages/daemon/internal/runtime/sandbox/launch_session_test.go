package sandbox

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudelaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func exchangeKeyed() rigOption {
	return withOptions(func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: keptBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: testExchangeAudience}
	})
}

func launchSessions(r *Runtime) map[claim.Token]launchedSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.sessions)
}

func TestAClaudeLaunchNamesItsSessionToTheDaemon(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, exchangeKeyed())
	loc := g.spawn(claudeWorkerSpec(t))
	started := startEnv(lastStart(t, g, workerToken))[claudelaunch.SessionVariable]
	if started == "" {
		t.Fatalf("the Claude launch's start command names no %s", claudelaunch.SessionVariable)
	}
	if session, named := g.r.LaunchSession(loc); !named || session != started {
		t.Errorf("LaunchSession(%s) = %q, %t; want the session the start names, %q", loc.Incarnation, session, named, started)
	}
	earlier := loc
	earlier.Incarnation = runtime.SandboxIncarnation(loc.Sandbox.PodUID, loc.Sandbox.Generation+1)
	if session, named := g.r.LaunchSession(earlier); named {
		t.Errorf("LaunchSession of an incarnation the launch did not start as = %q, want none", session)
	}

	omp := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	ompStart := lastStart(t, g, otherToken)
	if session, named := g.r.LaunchSession(omp); !named || session == started || !slices.Equal(sessionWords(ompStart.Argv), []string{"--session-id", session}) {
		t.Errorf("LaunchSession of an Oh My Pi launch whose pod trades = %q, %t; want the id its start's %q names", session, named, sessionWords(ompStart.Argv))
	}
}

func TestTheLaunchSessionRecordFollowsTheKeyAndTheProcess(t *testing.T) {
	t.Parallel()
	t.Run("without the key", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(claudeWorkerSpec(t))
		if named := launchSessions(g.r); len(named) != 0 {
			t.Errorf("with exchange_audience unset the runtime recorded %+v after a Claude launch, want nothing", named)
		}
		if session, named := g.r.LaunchSession(loc); named {
			t.Errorf("with exchange_audience unset LaunchSession(%s) = %q, want none", loc.Incarnation, session)
		}
	})
	for name, letGo := range map[string]func(g *rig, loc runtime.Locator) error{
		"suspended": func(g *rig, loc runtime.Locator) error { return g.r.Stop(g.ctx, loc) },
		"released": func(g *rig, loc runtime.Locator) error {
			return g.r.Release(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc})
		},
	} {
		t.Run("with the key, "+name, func(t *testing.T) {
			g := newRig(t, nil, exchangeKeyed())
			loc := g.spawn(claudeWorkerSpec(t))
			if named, ok := launchSessions(g.r)[workerToken]; !ok || named.incarnation != loc.Incarnation {
				t.Fatalf("with exchange_audience set the runtime recorded %+v for %s after its Claude launch, want its incarnation %s", named, workerToken, loc.Incarnation)
			}
			if err := letGo(g, loc); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if named, ok := launchSessions(g.r)[workerToken]; ok {
				t.Errorf("after the process was %s the runtime still records %+v for %s, want no entry", name, named, workerToken)
			}
		})
	}
}
