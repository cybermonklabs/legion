package appauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

type roleRun struct{ owner, readOnly, role string }

type roleRecorder struct {
	tokens *Manager
	calls  string
}

func newRoleRecorder(t *testing.T) roleRecorder {
	t.Helper()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	calls := filepath.Join(t.TempDir(), "calls")
	command := fmt.Sprintf(`printf '%%s|%%s|%%s\n' "$LEGION_GITHUB_OWNER" "$LEGION_GITHUB_READ_ONLY" "${LEGION_GITHUB_ROLE-unset}" >>%q
printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_acme","expires_at":"%s"}}}'`, calls, now.Add(time.Hour).Format(time.RFC3339))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	app := config.GitHubApp{AppID: "12345", TokenCommand: command}
	tokens := New(config.GitHubApps{Implement: app, Review: app, OneAppForBothRoles: true},
		Options{BaseURL: github.serve(t).URL, Now: func() time.Time { return now }, Stderr: &bytes.Buffer{}})
	t.Cleanup(tokens.Close)
	return roleRecorder{tokens: tokens, calls: calls}
}

func (r roleRecorder) runs(t *testing.T) []roleRun {
	t.Helper()
	data, err := os.ReadFile(r.calls)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []roleRun
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		fields := strings.SplitN(line, "|", 3)
		if len(fields) != 3 {
			t.Fatalf("the command recorded %q, want owner|read-only|role", line)
		}
		runs = append(runs, roleRun{owner: fields[0], readOnly: fields[1], role: fields[2]})
	}
	return runs
}

func ownersRoles(runs []roleRun) []string {
	var roles []string
	for _, run := range runs {
		if run.owner == "acme" {
			roles = append(roles, run.role)
		}
	}
	return roles
}

func TestTokenModeNamesTheRole(t *testing.T) {
	recorder := newRoleRecorder(t)
	apps := RoleApps{Plan: func(context.Context, string, claim.Role) (Planned, error) {
		return Planned{Defines: true, Type: plan.TypeImplementation}, nil
	}}
	bundles := GitHubBundles(recorder.tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, NewInstalled(), NewLeftOut(), apps, quietBundleLog())()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleMerger, claim.RoleReviewer, claim.RoleTester}
	for _, role := range roles {
		if _, err := bundles.Bundle(context.Background(), "LEGION-1", role, ghrepo.MustParse("acme/widgets")); err != nil {
			t.Fatalf("the %s's bundle: %v", role, err)
		}
	}
	runs := recorder.runs(t)
	want := []string{"implementer", "merger", "reviewer", "tester"}
	if got := ownersRoles(runs); !slices.Equal(got, want) {
		t.Errorf("the runs for acme's leases were told the roles %q, want %q, one run for each role's lease", got, want)
	}
	reads := 0
	for _, run := range runs {
		if run.owner != "" {
			continue
		}
		reads++
		if run.role != "" {
			t.Errorf("an installation read was told the role %q, want none", run.role)
		}
	}
	if reads != 1 {
		t.Errorf("the walk read the installations %d times, want once: its four roles act as one App, whose list the first read keeps", reads)
	}
}

func TestTokenModeNamesAPlanRoleByItsType(t *testing.T) {
	types := map[claim.Role]plan.Type{"checker": plan.TypeTesting, "builder": plan.TypeImplementation, "designer": plan.TypeDesign}
	apps := RoleApps{Plan: func(_ context.Context, _ string, role claim.Role) (Planned, error) {
		typ, defined := types[role]
		return Planned{Defines: defined, Type: typ}, nil
	}}
	for _, tc := range []struct {
		role claim.Role
		want string
	}{
		{"checker", "architect"},
		{"builder", "implementer"},
		{"designer", "architect"},
	} {
		recorder := newRoleRecorder(t)
		credential := GitHubCredential(recorder.tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, NewInstalled(), NewLeftOut(), apps, quietBundleLog())
		if _, err := credential(context.Background(), "LEGION-43", tc.role, ghrepo.MustParse("acme/widgets")); err != nil {
			t.Fatalf("the %s's bundle: %v", tc.role, err)
		}
		if got := ownersRoles(recorder.runs(t)); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("the %s's lease ran the command told %q, want one run told %q", tc.role, got, tc.want)
		}
	}
}

func TestTokenModeGivesNoTokenToAPlanRoleOfNoKnownType(t *testing.T) {
	recorder := newRoleRecorder(t)
	types := map[claim.Role]plan.Type{"untyped": "", "nothing": "none", "auditor": "security"}
	apps := RoleApps{Plan: func(_ context.Context, _ string, role claim.Role) (Planned, error) {
		typ, defined := types[role]
		return Planned{Defines: defined, Type: typ}, nil
	}}
	credential := GitHubCredential(recorder.tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, NewInstalled(), NewLeftOut(), apps, quietBundleLog())
	keyed := GitHubCredential(sourceOf(ownerTokens{}, installedEverywhere("acme/widgets")), servesOneOf("acme/widgets"), ghrepo.Renames{}, nil, nil, apps, quietBundleLog())
	for role := range types {
		bundle, err := credential(context.Background(), "LEGION-1", role, ghrepo.MustParse("acme/widgets"))
		if !errors.Is(err, ErrUnknownRoleType) || !strings.Contains(err.Error(), string(role)) || len(bundle.Dirs) != 0 {
			t.Errorf("the %s's bundle in token mode = %v holding %q, want ErrUnknownRoleType naming the role and no directory", role, err, bundle.DirNames())
		}
		if _, err := keyed(context.Background(), "LEGION-1", role, ghrepo.MustParse("acme/widgets")); err != nil {
			t.Errorf("the %s's bundle in key mode: %v, want it built as before", role, err)
		}
	}
	if got := ownersRoles(recorder.runs(t)); len(got) != 0 {
		t.Errorf("the command was asked for acme's lease told %q, want no lease asked for a role of no known type", got)
	}
}

func TestOutsideTaskBundlePreservesAppAndLeaseMode(t *testing.T) {
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name    string
		role    claim.Role
		kind    plan.Type
		app     AppRole
		profile string
	}{
		{"authored retro", claim.RoleRetro, plan.TypeImplementation, Implement, ""},
		{"generated retro", claim.RoleRetro, plan.TypeReview, Review, ""},
		{"named implementation role", "builder", plan.TypeImplementation, Implement, "implementer"},
		{"rolled-back repository attester", "source-checker", plan.TypeReview, Review, "architect"},
		{"custom key-backed role", "auditor", "security", Review, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := OutsideTaskLease{Repository: repo, Role: tc.role, Planned: Planned{Defines: true, Type: tc.kind}}
			key := GitHubBundles(sourceOf(ownerTokens{}, installedEverywhere("acme/widgets")), servesOneOf("acme/widgets"),
				ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())()
			bundle, err := key.OutsideTaskBundle(t.Context(), scope)
			if err != nil || bundle.Default != "acme" || bundle.Dirs["acme"].App != string(tc.app) {
				t.Fatalf("key-backed outside role %s gave App %q in %q: %v", tc.role, bundle.Dirs["acme"].App, bundle.Default, err)
			}
			recorder := newRoleRecorder(t)
			named := GitHubBundles(recorder.tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, nil, nil, RoleApps{}, quietBundleLog())()
			bundle, err = named.OutsideTaskBundle(t.Context(), scope)
			if tc.kind == "security" {
				if !errors.Is(err, ErrUnknownRoleType) || len(bundle.Dirs) != 0 || len(recorder.runs(t)) != 0 {
					t.Fatalf("the named command was not refused before minting for %s: %v", tc.role, err)
				}
				return
			}
			runs := recorder.runs(t)
			if err != nil || bundle.Default != "acme" || bundle.Dirs["acme"].App != string(tc.app) ||
				!slices.Equal(ownersRoles(runs), []string{tc.profile}) {
				t.Fatalf("named outside role %s gave App %q and leases %v: %v", tc.role, bundle.Dirs["acme"].App, runs, err)
			}
			if tc.role == claim.RoleRetro && !slices.Contains(runs, roleRun{owner: "acme", readOnly: "1"}) {
				t.Fatalf("the retro's named command did not preserve its read-only lease without a caller profile: %v", runs)
			}
		})
	}
}

func TestTokenModeNamesNoRoleForTheDaemonsOwnCalls(t *testing.T) {
	t.Setenv("LEGION_GITHUB_ROLE", "merger")
	recorder := newRoleRecorder(t)
	ctx := context.Background()
	if _, err := recorder.tokens.InstalledOwners(ctx, Implement); err != nil {
		t.Fatalf("InstalledOwners: %v", err)
	}
	if _, err := recorder.tokens.AppLogin(ctx, Review); err != nil {
		t.Fatalf("AppLogin: %v", err)
	}
	if _, err := recorder.tokens.ReadToken(ctx, Implement, "acme"); err != nil {
		t.Fatalf("ReadToken: %v", err)
	}
	if _, err := recorder.tokens.Token(ctx, Review, "acme"); err != nil {
		t.Fatalf("Token: %v", err)
	}
	runs := recorder.runs(t)
	if len(runs) != 4 {
		t.Fatalf("the command ran %d times (%v), want once for each call", len(runs), runs)
	}
	for _, run := range runs {
		if run.role != "" {
			t.Errorf("a run for owner %q read-only %q was told the role %q, want it set and empty", run.owner, run.readOnly, run.role)
		}
	}
}
