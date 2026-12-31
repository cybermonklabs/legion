package tmux

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRealTmuxFindsOnlyTheExactTaskProcessAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	t.Run("without Cipher", func(t *testing.T) {
		checkRealTmuxTaskProcessRecovery(t, nil)
	})
	t.Run("with Cipher", func(t *testing.T) {
		checkRealTmuxTaskProcessRecovery(t, &GitHubSession{
			BrokerURL: "https://cipher.example",
			Binary:    "/opt/tools/agent-secrets",
		})
	})
}

func checkRealTmuxTaskProcessRecovery(t *testing.T, github *GitHubSession) {
	t.Helper()
	r := newRig(t, func(options *Options) {
		options.GitHubSession = github
	})
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-4", "LEGION-4", claim.RoleImplementer)
	spec.Generation = 17
	original, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if (original.GitHubEnrollmentThumbprint != "") != (github != nil) {
		t.Fatalf("the new pane's route thumbprint = %q with Cipher configured = %t", original.GitHubEnrollmentThumbprint, github != nil)
	}
	sibling := r.spec("LEGION-4", "LEGION-4", claim.RoleTester)
	sibling.Generation = spec.Generation
	if _, err := r.rt.Spawn(ctx, sibling); err != nil {
		t.Fatal(err)
	}
	restarted := r.newRuntime()
	finder, ok := any(restarted).(interface {
		FindTaskProcess(context.Context, claim.Token, uint64) (runtime.Locator, bool, error)
	})
	if !ok {
		t.Fatal("the restarted tmux runtime cannot find a task process without a locator")
	}
	found, live, err := finder.FindTaskProcess(ctx, spec.Claim, spec.Generation)
	if err != nil || !live || found.Incarnation != original.Incarnation || found.Tmux == nil || *found.Tmux != *original.Tmux {
		t.Fatalf("recover generation %d = %+v, %t, %v, want %+v", spec.Generation, found, live, err, original)
	}
	if found.GitHubEnrollmentThumbprint != original.GitHubEnrollmentThumbprint {
		t.Fatalf("the recovered task process lost its route thumbprint: got %q, want %q",
			found.GitHubEnrollmentThumbprint, original.GitHubEnrollmentThumbprint)
	}
	if wrong, live, err := finder.FindTaskProcess(ctx, spec.Claim, spec.Generation-1); err != nil || live {
		t.Fatalf("wrong generation recovered %+v, %t, %v", wrong, live, err)
	}
}
