package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Where a release cannot tell whether the next boot starts a claim it stopped, it writes why after the detail it
// already holds for that claim, joined with "; ", so the claim's line keeps both texts: the one does not replace the
// other.
func TestProjectReleaseJoinsAnUnknownForecastToTheClaimsDetail(t *testing.T) {
	t.Parallel()
	const held = "not stored stopped within the stop timeout of 1s after the later of its stop and the bound: it stands working"
	for _, tc := range []struct {
		name     string
		why      string
		forecast func(claim.Token, string) (bootForecast, error)
	}{
		{name: "the forecast failed", why: "the task roster forecast was unavailable",
			forecast: func(_ claim.Token, why string) (bootForecast, error) { return bootForecast{}, errors.New(why) }},
		{name: "the forecast could not read the claim's start", why: "Dispatch has not caught up with LEGION-208",
			forecast: func(token claim.Token, why string) (bootForecast, error) {
				return bootForecast{leaves: map[claim.Token]bool{token: true}, unknown: map[claim.Token]string{token: why}}, nil
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			owner := stoppedByRelease(t, claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, ctx, owner); err != nil {
				t.Fatalf("supervise %s: %v", owner.Token, err)
			}
			released := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), stop: []store.ProjectReleaseClaim{{Token: owner.Token,
				Tree: owner.Tree, Issue: owner.Issue, Role: owner.Role, Session: owner.Session, State: supervise.StateWorking}}}
			r := testReleaser(ctx, &projectRelease{}, released, sup, &releasePods{})
			r.bootLeaves = func(context.Context, []store.ProjectReleaseClaim) (bootForecast, error) {
				return tc.forecast(owner.Token, tc.why)
			}
			run := &releaseRun{id: 1, stop: released.stop, detail: map[claim.Token]string{owner.Token: held}}
			r.inventory(run, nil)
			r.writeClaims(ctx, run, nil)
			run.mu.Lock()
			lines := run.result.Claims
			run.mu.Unlock()
			if len(lines) != 1 {
				t.Fatalf("release recorded %+v, want exactly the stopped architect", lines)
			}
			got := lines[0]
			if got.Token != owner.Token || got.Ended != api.ReleasedClaimStopped || got.BootStarts || !got.BootStartUnknown {
				t.Errorf("release recorded %+v for %s, want it stopped by the release with whether the next boot starts it not known", got, owner.Token)
			}
			if !strings.HasPrefix(got.Detail, held+"; ") || !strings.Contains(got.Detail, tc.why) {
				t.Errorf("the detail of %s is %q, want the detail it held, %q, then \"; \" and why the forecast is not known, %q",
					owner.Token, got.Detail, held, tc.why)
			}
		})
	}
}
