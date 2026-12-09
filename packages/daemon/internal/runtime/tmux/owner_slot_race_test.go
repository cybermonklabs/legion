package tmux

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type ownerPaneRig struct {
	*fakeServerRuntime
	spec    runtime.SpawnSpec
	acting  atomic.Value
	minting atomic.Bool
	hooked  atomic.Bool
	hook    func()
}

func newOwnerPaneRig(t *testing.T) *ownerPaneRig {
	t.Helper()
	g := &ownerPaneRig{}
	g.acting.Store(claim.Role(""))
	var owner atomic.Value
	owner.Store(claim.Token(""))
	g.fakeServerRuntime = newFakeServerRuntimeWith(t, func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		if role == claim.RoleArchitect && g.minting.Load() && g.hooked.CompareAndSwap(false, true) {
			g.hook()
		}
		return staticCredential(ctx, issue, role, repo)
	}, nil, func(o *Options) {
		o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			if role := g.acting.Load().(claim.Role); token == owner.Load().(claim.Token) && role != "" {
				return role, true, nil
			}
			return "", false, nil
		}
	})
	g.spec = g.fakeServerRuntime.spec(t, claim.RoleArchitect)
	owner.Store(g.spec.Claim)
	return g
}
func (g *ownerPaneRig) held(t *testing.T) string {
	t.Helper()
	return readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(g.stateDir, g.spec.Claim), "acme"))
}
func (g *ownerPaneRig) stepTold(ctx context.Context, t *testing.T) error {
	t.Helper()
	if err := g.WriteSlotCredential(ctx, g.spec.Claim); err != nil {
		t.Errorf("write owner's slot: %v", err)
	}
	return g.SlotHoldsCredential(ctx, g.spec.Claim, claim.RoleImplementer)
}

func TestAStepsWriteInARefreshsMintIsNotUndoneByTheRefresh(t *testing.T) {
	// Not parallel: the package's executable fixtures are shared with forked tests.
	for _, starts := range []bool{false, true} {
		t.Run(map[bool]string{false: "control: no step", true: "step starts during mint"}[starts], func(t *testing.T) {
			ctx := context.Background()
			g := newOwnerPaneRig(t)
			if _, err := g.Spawn(ctx, g.spec); err != nil {
				t.Fatal(err)
			}
			implement, review := staticCredentialToken(claim.RoleImplementer), staticCredentialToken(claim.RoleArchitect)
			if got := g.held(t); got != review {
				t.Fatalf("initial token = %q, want %q", got, review)
			}
			var told error
			var heldWhenTold string
			g.hook = func() {
				if starts {
					g.acting.Store(claim.RoleImplementer)
					told = g.stepTold(ctx, t)
					heldWhenTold = g.held(t)
				}
			}
			g.minting.Store(true)
			g.refreshGitHubCredentials(ctx)
			g.minting.Store(false)
			if !g.hooked.Load() {
				t.Fatal("refresh never entered the mint window")
			}
			want := review
			if starts {
				want = implement
				if told != nil || heldWhenTold != implement {
					t.Fatalf("proof at telling = %v, held %q", told, heldWhenTold)
				}
			}
			if got := g.held(t); got != want {
				t.Fatalf("refresh overwrote the promised App: held %q, want %q", got, want)
			}
		})
	}
}

func TestAStepThatStartsInALaunchsMintIsToldOnlyOnceThePaneHoldsItsApp(t *testing.T) {
	ctx := context.Background()
	g := newOwnerPaneRig(t)
	var told error
	g.hook = func() { g.acting.Store(claim.RoleImplementer); told = g.stepTold(ctx, t) }
	g.minting.Store(true)
	if _, err := g.Spawn(ctx, g.spec); err != nil {
		t.Fatal(err)
	}
	g.minting.Store(false)
	if !g.hooked.Load() {
		t.Fatal("launch never entered mint window")
	}
	implement := staticCredentialToken(claim.RoleImplementer)
	if told == nil && g.held(t) != implement {
		t.Fatal("launch acknowledged an App its files do not hold")
	}
	if told != nil && !errors.Is(told, runtime.ErrSlotCredentialPending) {
		t.Fatalf("proof during mint = %v", told)
	}
	if err := g.stepTold(ctx, t); err != nil {
		t.Fatalf("proof after launch = %v", err)
	}
	if got := g.held(t); got != implement {
		t.Fatalf("after launch held %q, want %q", got, implement)
	}
}

func TestARelaunchJudgedBeforeAStepDoesNotUndoTheWriteTheOwnerWasToldOf(t *testing.T) {
	ctx := context.Background()
	g := newOwnerPaneRig(t)
	if _, err := g.Spawn(ctx, g.spec); err != nil {
		t.Fatal(err)
	}
	implement := staticCredentialToken(claim.RoleImplementer)
	var told error
	var heldWhenTold string
	g.hook = func() { g.acting.Store(claim.RoleImplementer); told = g.stepTold(ctx, t); heldWhenTold = g.held(t) }
	g.minting.Store(true)
	if _, err := g.Spawn(ctx, g.spec); err != nil {
		t.Fatal(err)
	}
	g.minting.Store(false)
	if !g.hooked.Load() {
		t.Fatal("relaunch never entered mint window")
	}
	if told != nil || heldWhenTold != implement {
		t.Fatalf("earlier watched pane's proof = %v, held %q", told, heldWhenTold)
	}
	if got := g.held(t); got != implement {
		t.Fatalf("relaunch overwrote step's App with %q", got)
	}
}

func TestATmuxPaneHoldingAnotherAppIsNotSaidToHoldTheStepsApp(t *testing.T) {
	ctx := context.Background()
	g := newOwnerPaneRig(t)
	if _, err := g.Spawn(ctx, g.spec); err != nil {
		t.Fatal(err)
	}
	if got := g.held(t); got != staticCredentialToken(claim.RoleArchitect) {
		t.Fatalf("initial owner's token = %q", got)
	}
	if err := g.SlotHoldsCredential(ctx, g.spec.Claim, claim.RoleImplementer); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("another App was acknowledged: %v", err)
	}
	g.acting.Store(claim.RoleImplementer)
	if err := g.stepTold(ctx, t); err != nil {
		t.Fatalf("proof after write = %v", err)
	}
}

func TestTheOwnersRetroHoldsTheImplementAppUnderTmux(t *testing.T) {
	for _, tc := range []struct {
		name      string
		steps     []record.PlanStep
		implement bool
	}{
		{"owner implementation retro", []record.PlanStep{{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "owner"}, {Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview}}, true},
		{"control: acceptance-only retro", []record.PlanStep{{Task: "a", Position: 1, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"}}, false},
		{"control: another implementer's retro", []record.PlanStep{{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation}, {Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			g := newOwnerPaneRig(t)
			if _, err := g.Spawn(ctx, g.spec); err != nil {
				t.Fatal(err)
			}
			review := staticCredentialToken(claim.RoleArchitect)
			if got := g.held(t); got != review {
				t.Fatalf("reviewing owner's token = %q", got)
			}
			retro := record.TaskPlace{Kind: record.PlaceRetro}
			step, hasImplementation := record.StepOfPlace(tc.steps, retro)
			role := claim.RoleArchitect
			if hasImplementation && record.OwnerWorksPlace(tc.steps, retro) {
				role = claim.Role(step.Role)
				g.acting.Store(role)
			}
			want := review
			if tc.implement {
				want = staticCredentialToken(claim.RoleImplementer)
				if err := g.SlotHoldsCredential(ctx, g.spec.Claim, role); !errors.Is(err, runtime.ErrSlotCredentialPending) {
					t.Fatalf("retro proof before write = %v", err)
				}
			}
			if err := g.WriteSlotCredential(ctx, g.spec.Claim); err != nil {
				t.Fatal(err)
			}
			if err := g.SlotHoldsCredential(ctx, g.spec.Claim, role); err != nil {
				t.Fatal(err)
			}
			if got := g.held(t); got != want {
				t.Fatalf("retro write held %q, want %q", got, want)
			}
			g.refreshGitHubCredentials(ctx)
			if got := g.held(t); got != want {
				t.Fatalf("retro refresh held %q, want %q", got, want)
			}
			if _, err := g.Spawn(ctx, g.spec); err != nil {
				t.Fatal(err)
			}
			if got := g.held(t); got != want {
				t.Fatalf("retro relaunch held %q, want %q", got, want)
			}
			g.acting.Store(claim.Role(""))
			if err := g.WriteSlotCredential(ctx, g.spec.Claim); err != nil {
				t.Fatal(err)
			}
			if got := g.held(t); got != review {
				t.Fatalf("retro's end failed to restore review App: %q", got)
			}
		})
	}
}
