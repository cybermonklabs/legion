package tmux

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The line a launch logs of the credential it wrote names the role whose App the pane holds, not
// only the claim's: a spawn of the architect while its owner does the implementer step logs the
// implementer with the implement App, and the claim's own role, the architect, beside it. A line
// naming the architect with the implement App would read as the architect's own role acting as
// that App. The pane holds that App only while its owner does an act whose role acts as it: a step,
// or the retro of its own implementation step.
func TestTheOwnersLaunchLogsTheRoleItsPaneActsAs(t *testing.T) {
	// Not parallel: this package's tests run one at a time, so its test files write the programs they run with os.WriteFile, which the fork of a test beside them could hold open (docs/testing.md, "A file a test runs").
	var logs strings.Builder
	f := newFakeServerRuntimeWith(t, staticCredential, slog.New(slog.NewTextHandler(&logs, nil)), func(o *Options) {
		o.ActsAs = func(context.Context, claim.Token) (claim.Role, bool, error) { return claim.RoleImplementer, true, nil }
	})
	spec := f.spec(t, claim.RoleArchitect)
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn of the architect: %v", err)
	}
	// The launch's line is the one that names the claim's role beside the role its pane acts as.
	written := logLines(logs.String(), "claimRole=")
	if len(written) != 1 {
		t.Fatalf("the launch logged %d written credentials %q, want one", len(written), written)
	}
	for _, want := range []string{"role=" + string(claim.RoleImplementer), "claimRole=" + string(claim.RoleArchitect), "app=" + string(appauth.Implement)} {
		if !strings.Contains(written[0], want) {
			t.Errorf("the launch logged %q, want %q in it", written[0], want)
		}
	}
}
