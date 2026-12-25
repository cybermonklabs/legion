package daemon

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func staleIdleClaims(t *testing.T, n int) []supervise.Claim {
	t.Helper()
	project, _ := claim.ProjectToken("legion")
	var claims []supervise.Claim
	for i := range n {
		issue := fmt.Sprintf("LEGION-%d", i+1)
		token, err := claim.NewToken(project, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		claims = append(claims, supervise.Claim{
			Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateIdle, Session: "ses_" + issue, SessionFile: "/sessions/" + issue + ".jsonl",
			PluginContract: 1, Locator: pluginTestLocator(token),
		})
	}
	return claims
}

func grantedAfter(gate *supervise.RefreshGate, limit int) int {
	granted := 0
	for granted <= limit && gate.Admit() != nil {
		granted++
	}
	return granted
}

func TestARefreshPassTheStopHaltsGivesBackEveryCreditItCouldNotPost(t *testing.T) {
	t.Parallel()
	const rate = 8
	sup, _ := newPluginSupervisor(t, 24, true)
	claims := reportedSettled(t, sup, staleIdleClaims(t, rate)...)
	if _, err := sup.restore(t.Context(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	gate := supervise.NewRefreshGate(rate)
	admitted := 0
	s := &supervision{log: quietLogger(), supervisor: sup, claims: claims, plan: plan{pluginRelaunchable: true},
		refreshGate: gate,
		afterRefreshAdmit: func(claim.Token, *supervise.RefreshCredit) {
			admitted++
			if admitted == 1 {
				sup.halt()
			}
		}}

	s.refreshStalePlugins(context.Background(), s.claims, "sweep")

	if admitted != rate {
		t.Fatalf("the pass admitted %d claims, want the rate, %d: every claim is stale and idle, so the gate grants each one",
			admitted, rate)
	}
	if granted := grantedAfter(gate, rate); granted != rate {
		t.Fatalf("the gate granted %d admissions after a pass whose every post the stop dropped, want %d: each dropped post's credit goes back to the gate",
			granted, rate)
	}
}

func TestAStopAfterTheRefreshPassDeliveredItsPostsGivesBackEveryCreditTheyCarry(t *testing.T) {
	t.Parallel()
	const rate = 8
	sup, _ := newPluginSupervisor(t, 24, true)
	hold := make(chan struct{})
	var holding sync.WaitGroup
	holding.Add(rate)
	var letGoOnce sync.Once
	letGo := func() { letGoOnce.Do(func() { close(hold) }) }
	t.Cleanup(letGo)
	sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
		if timer, first := ev.(supervise.Timer); first && timer.Kind == supervise.TimerPromptRetry {
			holding.Done()
			<-hold
		}
	}
	claims := reportedSettled(t, sup, staleIdleClaims(t, rate)...)
	if _, err := sup.restore(t.Context(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	for _, c := range claims {
		if !sup.post(c.Token, supervise.Timer{Claim: c.Token, Kind: supervise.TimerPromptRetry}) {
			t.Fatalf("the event that holds %s's feed was not delivered", c.Token)
		}
	}
	testwait.Returns(t, "every machine's feed to take its first event", holding.Wait)

	gate := supervise.NewRefreshGate(rate)
	s := &supervision{log: quietLogger(), supervisor: sup, claims: claims, plan: plan{pluginRelaunchable: true},
		refreshGate: gate}
	s.refreshStalePlugins(context.Background(), s.claims, "sweep")
	if credit := gate.Admit(); credit != nil {
		credit.Release()
		t.Fatalf("the gate still grants after the pass, want its %d credits out on the posts waiting in the inboxes", rate)
	}

	sup.halt()
	letGo()
	testwait.Returns(t, "the supervisor's feeds to end after the halt", sup.feeding.Wait)

	if granted := grantedAfter(gate, rate); granted != rate {
		t.Fatalf("the gate granted %d admissions after a stop dropped the pass's %d delivered posts, want %d: each dropped post's credit goes back to the gate",
			granted, rate, rate)
	}
}

func TestARefreshPassSpendsNoCreditOnAClaimThatLeftTheLaneSinceItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		now    func(supervise.Claim) supervise.Claim
		posted bool
	}{
		{name: "suspended since the snapshot", now: func(c supervise.Claim) supervise.Claim {
			c.State, c.SuspendedBy, c.Locator = supervise.StateSuspended, supervise.SuspendedByOperator, nil
			return c
		}},
		{name: "in a turn since the snapshot", now: func(c supervise.Claim) supervise.Claim {
			c.State = supervise.StateWorking
			return c
		}, posted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newPluginSupervisor(t, 24, true)
			snapshot := reportedSettled(t, sup, staleIdleClaims(t, 2)...)
			first, second := snapshot[0].Token, snapshot[1].Token
			hold := make(chan struct{})
			var letGoOnce sync.Once
			letGo := func() { letGoOnce.Do(func() { close(hold) }) }
			t.Cleanup(letGo)
			var (
				mu   sync.Mutex
				took []supervise.StalePlugin
			)
			sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
				stale, ok := ev.(supervise.StalePlugin)
				if !ok || token != first {
					return
				}
				mu.Lock()
				took = append(took, stale)
				mu.Unlock()
				<-hold
			}
			restored := slices.Clone(snapshot)
			restored[0] = tc.now(restored[0])
			if _, err := sup.restore(t.Context(), restored); err != nil {
				t.Fatalf("restore: %v", err)
			}
			var admitted []claim.Token
			s := &supervision{log: quietLogger(), supervisor: sup, claims: snapshot, plan: plan{pluginRelaunchable: true},
				refreshGate: supervise.NewRefreshGate(1),
				afterRefreshAdmit: func(token claim.Token, _ *supervise.RefreshCredit) {
					admitted = append(admitted, token)
				}}

			s.refreshStalePlugins(context.Background(), snapshot, "sweep")

			if !slices.Equal(admitted, []claim.Token{second}) {
				t.Fatalf("the pass admitted %v, want only %s: %s is %s now, so the gate's one credit goes to the idle claim after it",
					admitted, second, first, restored[0].State)
			}
			if tc.posted {
				testwait.Eventually(t, "the first claim's feed to take the pass's post", func() bool {
					mu.Lock()
					defer mu.Unlock()
					return len(took) > 0
				})
			}
			letGo()
			sup.halt()
			testwait.Returns(t, "the supervisor's feeds to end after the halt", sup.feeding.Wait)
			mu.Lock()
			defer mu.Unlock()
			want := 0
			if tc.posted {
				want = 1
			}
			if len(took) != want {
				t.Fatalf("the first claim's feed took %d refresh posts, want %d", len(took), want)
			}
			if len(took) == 1 && took[0].Credit != nil {
				t.Fatalf("the claim in a turn was posted a credit, want none: its relaunch waits for the turn's end, which asks the gate itself")
			}
		})
	}
}
