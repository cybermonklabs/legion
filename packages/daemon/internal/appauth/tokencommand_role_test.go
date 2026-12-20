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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// roleRun is one run of a roleRecorder's command: what the daemon told it in the LEGION_GITHUB_
// namespace, the role "unset" where the command's environment held no TokenCommandRole at all.
type roleRun struct{ owner, readOnly, role string }

// roleRecorder is one App, in one-App mode, configured with a token_command that releases acme's
// one installation whatever it is asked and records each run (runs).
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

// ownersRoles is the role each run that named owner acme was told, in the order they ran.
func ownersRoles(runs []roleRun) []string {
	var roles []string
	for _, run := range runs {
		if run.owner == "acme" {
			roles = append(roles, run.role)
		}
	}
	return roles
}

// The bundle of each role names that role to the token_command: one walk's memo asks for an
// implementer's, a merger's, a reviewer's and a tester's bundle on one repository, and the
// command runs once for each of them, told that role. In token mode the role is part of what a
// lease is, so the memo shares no bundle between two roles and the Manager no lease, as the
// implementer and the merger act as one App and the reviewer and the tester as another. A role of
// Legion's is named by its name whatever the deployment's types say of that name. The walk still
// reads each App's installations once, as it did while its roles shared one bundle, and that read
// names no owner and no role.
func TestTokenModeNamesTheRole(t *testing.T) {
	recorder := newRoleRecorder(t)
	apps := RoleApps{Types: DeploymentTypes{claim.RoleMerger: "", claim.RoleTester: plan.TypeImplementation}}
	bundles := GitHubBundles(recorder.tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, NewInstalled(), NewLeftOut(), apps, nil, quietBundleLog())()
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
	if reads != 2 {
		t.Errorf("the walk read the installations %d times, want twice: once for each App its four roles act as", reads)
	}
}

// A role the deployment defines, in its settings or in an issue's plan, is named by its type, as
// its permission set is: `implementer` for the type implementation and `architect` for each other
// of Legion's five. The type decides, not the App the role's github_app names: the deployment's
// checker of the type testing works as the implement App and is named architect, and its builder
// of the type implementation works as the review App and is named implementer. Each role is asked
// of a Manager of its own, since two roles told one name share one lease of their App.
func TestTokenModeNamesADeploymentRoleByItsType(t *testing.T) {
	apps := RoleApps{
		Deployed: DeploymentApps{"checker": Implement, "builder": Review, "designer": Review},
		Types:    DeploymentTypes{"checker": plan.TypeTesting, "builder": plan.TypeImplementation, "designer": plan.TypeDesign},
		Plan:     planOf43,
	}
	for _, tc := range []struct {
		role claim.Role
		want string
	}{
		{"checker", "architect"},
		{"builder", "implementer"},
		{"designer", "architect"},
		// LEGION-43's plan defines coder of the type implementation and prober of the type testing.
		{"coder", "implementer"},
		{"prober", "architect"},
	} {
		recorder := newRoleRecorder(t)
		credential := GitHubCredential(recorder.tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, NewInstalled(), NewLeftOut(), apps, nil, quietBundleLog())
		if _, err := credential(context.Background(), "LEGION-43", tc.role, ghrepo.MustParse("acme/widgets")); err != nil {
			t.Fatalf("the %s's bundle: %v", tc.role, err)
		}
		if got := ownersRoles(recorder.runs(t)); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("the %s's lease ran the command told %q, want one run told %q", tc.role, got, tc.want)
		}
	}
}

// A role the deployment defines whose type is none of Legion's five — no type at all, the word
// none, or a type of the deployment's own role_types — has no permission set to name, so in token
// mode its bundle fails naming the role and the command is asked for no lease of it. In key mode,
// where a role's App alone decides what it mints, the same role's bundle is built as before.
func TestTokenModeGivesNoTokenToADeploymentRoleOfNoKnownType(t *testing.T) {
	recorder := newRoleRecorder(t)
	deployed := DeploymentApps{"untyped": Review, "nothing": Review, "auditor": Implement}
	apps := RoleApps{Deployed: deployed, Types: DeploymentTypes{"untyped": "", "nothing": "none", "auditor": "security"}}
	credential := GitHubCredential(recorder.tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, NewInstalled(), NewLeftOut(), apps, nil, quietBundleLog())
	keyed := GitHubCredential(sourceOf(ownerTokens{}, installedEverywhere("acme/widgets")), servesOneOf("acme/widgets"), ghrepo.Renames{}, nil, nil, apps, nil, quietBundleLog())
	for role := range deployed {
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

// The daemon's own calls are no role's, so each names none, set and empty: the boot's read of the
// App's login (AppLogin), the installation read (InstalledOwners), a read lease (ReadToken) and a
// write lease the daemon asks for itself (Token, as its handoff and default-branch reads do). A
// LEGION_GITHUB_ROLE the daemon inherited reaches none of them.
func TestTokenModeNamesNoRoleForTheDaemonsOwnCalls(t *testing.T) {
	t.Setenv("LEGION_GITHUB_ROLE", "merger")
	recorder := newRoleRecorder(t)
	ctx := context.Background()
	if _, err := recorder.tokens.AppLogin(ctx, Review); err != nil {
		t.Fatalf("AppLogin: %v", err)
	}
	if _, err := recorder.tokens.InstalledOwners(ctx, Implement); err != nil {
		t.Fatalf("InstalledOwners: %v", err)
	}
	if _, err := recorder.tokens.ReadToken(ctx, Implement, "acme", []string{"widgets"}); err != nil {
		t.Fatalf("ReadToken: %v", err)
	}
	if _, err := recorder.tokens.Token(ctx, Review, "acme", []string{"widgets"}); err != nil {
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
