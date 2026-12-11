package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Separate resolutions of the same definition must agree, including after a new plan version or
// generation carries the role unchanged: a restarted daemon must not find a change just because
// it resolved the role again. Only the plan role's type, model and prompt define its fingerprint.
func TestAPlanRolesFingerprintTracksItsResolvedDefinition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	original := record.PlanRole{Role: "prober", Type: "testing", Model: "probe-model", Prompt: "Probe the change."}
	cfg := config.Config{Roles: []config.Role{{Name: "checker", Type: "testing", Model: "checker-model"}}}
	fingerprint := func(t *testing.T, defined record.PlanRole, role claim.Role) string {
		t.Helper()
		resolved, err := resolveClaimRole(ctx, planRoleOn("LEGION-43", defined), cfg.RoleOf, nil, "LEGION-43", role)
		if err != nil {
			t.Fatal(err)
		}
		return resolved.fingerprint()
	}
	before := fingerprint(t, original, "prober")
	if before == "" {
		t.Fatal("a plan role's fingerprint is empty")
	}
	for _, tc := range []struct {
		name   string
		change func(*record.PlanRole)
		same   bool
	}{
		{"separate resolution", func(*record.PlanRole) {}, true},
		{"unchanged role in a later version and generation", func(r *record.PlanRole) { r.Generation, r.PlanVersion = 3, 7 }, true},
		{"prompt changed", func(r *record.PlanRole) { r.Prompt = "Probe the error paths." }, false},
		{"model changed", func(r *record.PlanRole) { r.Model = "another-model" }, false},
		{"type changed", func(r *record.PlanRole) { r.Type = "implementation" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defined := original
			tc.change(&defined)
			after := fingerprint(t, defined, "prober")
			if (before == after) != tc.same {
				t.Fatalf("fingerprints before %q and after %q: equal = %t, want %t", before, after, before == after, tc.same)
			}
		})
	}
	for _, role := range []claim.Role{"undefined", "checker", claim.RoleTester} {
		if got := fingerprint(t, original, role); got != "" {
			t.Fatalf("role %s, which no plan defines, has fingerprint %q, want empty", role, got)
		}
	}
}

// The process's recorded definition is compared with a fresh resolution, not with the plan's
// version: an unchanged role stays unchanged, and each part of its definition can change alone.
// Legion's roles and deployment roles have no plan definition to compare. An older release's
// launch leaves a definition of another generation, which cannot describe the process it started.
func TestRoleDefinitionChangedComparesTheProcessWithTheResolvedRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	original := record.PlanRole{Role: "prober", Type: "testing", Model: "probe-model", Prompt: "Probe the change."}
	cfg := config.Config{Roles: []config.Role{{Name: "checker", Type: "testing", Model: "checker-model"}}}
	for _, tc := range []struct {
		name       string
		role       claim.Role
		change     func(*record.PlanRole)
		unrecorded bool
		changed    bool
	}{
		{name: "unchanged plan role", role: "prober"},
		{name: "prompt changed", role: "prober", change: func(r *record.PlanRole) { r.Prompt = "Probe the error paths." }, changed: true},
		{name: "model changed", role: "prober", change: func(r *record.PlanRole) { r.Model = "another-model" }, changed: true},
		{name: "type changed", role: "prober", change: func(r *record.PlanRole) { r.Type = "implementation" }, changed: true},
		{name: "Legion role", role: claim.RoleTester},
		{name: "deployment role", role: "checker"},
		{name: "definition belongs to another generation", role: "prober", unrecorded: true, changed: true},
		{name: "unrecorded deployment role", role: "checker", unrecorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := claim.NewToken("s1", "LEGION-43", tc.role)
			if err != nil {
				t.Fatal(err)
			}
			held := supervise.Claim{
				Token: token, Project: "s1", Issue: "LEGION-43", Tree: "LEGION-42",
				Role: tc.role, State: supervise.StateIdle, Generation: 4, LaunchedGeneration: 4,
				Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31001:900001",
					Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%41"}},
			}
			launched := specs{planRole: planRoleOn(held.Issue, original), roleOf: cfg.RoleOf}
			held.LaunchedDefinition, err = launched.roleDefinition(ctx, held)
			if err != nil {
				t.Fatal(err)
			}
			current := original
			if tc.change != nil {
				tc.change(&current)
			}
			if tc.unrecorded {
				held.Generation++
			}
			now := specs{planRole: planRoleOn(held.Issue, current), roleOf: cfg.RoleOf}
			runner := outbox{roleDefinition: now.roleDefinition}
			machines := supervisorOf(t, held).all.Load()
			reason, err := runner.roleDefinitionChanged(ctx, (*machines)[0])
			if err != nil || (reason != "") != tc.changed {
				t.Fatalf("roleDefinitionChanged = %q, %v; want changed = %t", reason, err, tc.changed)
			}
			if tc.changed && (!strings.Contains(reason, string(held.Role)) || !strings.Contains(reason, held.Issue)) {
				t.Fatalf("the reason %q must name role %s and issue %s", reason, held.Role, held.Issue)
			}
		})
	}
}

// A process that is absent or no longer runs has nothing to compare, and a test's outbox with no
// reader asks nothing. A failed read of a running process's current definition is not unchanged.
func TestRoleDefinitionChangedRequiresAProcessAndAReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	failed := errors.New("the role could not be read")
	for _, tc := range []struct {
		name      string
		state     supervise.ClaimState
		locator   bool
		reader    bool
		wantError bool
	}{
		{"claim runs nothing", supervise.StateSuspended, true, true, false},
		{"claim records no locator", supervise.StateIdle, false, true, false},
		{"outbox has no reader", supervise.StateIdle, true, false, false},
		{"current definition could not be read", supervise.StateIdle, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := supervise.Claim{Token: "legion-s1-legion-43-prober", Role: "prober", State: tc.state, Generation: 4}
			if tc.locator {
				held.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Incarnation: "31001:900001"}
			}
			runner := outbox{}
			if tc.reader {
				runner.roleDefinition = func(context.Context, supervise.Claim) (string, error) { return "", failed }
			}
			machines := supervisorOf(t, held).all.Load()
			reason, err := runner.roleDefinitionChanged(ctx, (*machines)[0])
			if reason != "" || (err != nil && !tc.wantError) || errors.Is(err, failed) != tc.wantError {
				t.Fatalf("roleDefinitionChanged = %q, %v; want no reason and read error = %t", reason, err, tc.wantError)
			}
		})
	}
}
