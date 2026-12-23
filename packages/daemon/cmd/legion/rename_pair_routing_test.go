package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

type bothOwnersInstalled struct{ namedTokens }

func (bothOwnersInstalled) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"cybermonklabs", "sjawhar"}, nil
}

func pairRoutedBundle(t *testing.T) string {
	t.Helper()
	pair := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	served := servesOneOf([]ghrepo.Repository{ghrepo.MustParse("cybermonklabs/legion")})
	credential := appauth.GitHubCredential(bothOwnersInstalled{}, served, pair, nil, nil, appauth.RoleApps{}, slog.Default())
	bundle, err := credential(context.Background(), "", legionclaim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("build the bundle: %v", err)
	}
	root := filepath.Join(t.TempDir(), "gh")
	if _, err := ghconfig.WriteBundle(root, bundle, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestThePairsRepositoryTakesTheDirectoryOfTheOwnerHoldingItAndItsSiblingsTheirOwn(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable gitCredentialStdin (runGitCredentialHere).
	root := pairRoutedBundle(t)
	for _, tc := range []struct{ name, owner, repository, dir string }{
		{"the pair's from repository", "sjawhar", "legion", "cybermonklabs"},
		{"the pair's to repository", "cybermonklabs", "legion", "cybermonklabs"},
		{"a sibling of the from owner", "sjawhar", "ygo", "sjawhar"},
		{"an unlisted sibling of the from owner", "sjawhar", "unmapped", "sjawhar"},
		{"the from owner with no repository named", "sjawhar", "", "sjawhar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := ghroute.DirFor(root, tc.owner, tc.repository)
			if err != nil || dir != ghconfig.Dir(root, tc.dir) {
				t.Fatalf("ghroute.DirFor(%q, %q) = %q, %v; want %s's directory", tc.owner, tc.repository, dir, err, tc.dir)
			}
		})
	}
	for _, tc := range []struct{ path, token string }{
		{"/sjawhar/legion.git", "ghs_implement_write_cybermonklabs"},
		{"/sjawhar/ygo.git", "ghs_implement_write_sjawhar"},
		{"/sjawhar/unmapped.git", "ghs_implement_write_sjawhar"},
	} {
		t.Run("git-credential "+tc.path, func(t *testing.T) {
			t.Setenv("GH_CONFIG_DIR", ghconfig.Dir(root, "sjawhar"))
			t.Setenv("LEGION_GH_OWNERS_DIR", root)
			code, stdout, stderr := runGitCredentialHere(t, "protocol=https\nhost=github.com\npath="+tc.path+"\n\n", "get")
			want := "username=x-access-token\npassword=" + tc.token + "\n"
			if code != 0 || stdout != want || stderr != "" {
				t.Fatalf("legion git-credential get for %s = exit %d, stdout %q, stderr %q; want exit 0 and %q", tc.path, code, stdout, stderr, want)
			}
		})
	}
}

func TestAGhCommandRunsWithTheOneDirectoryEveryRepositoryItNamesRoutesTo(t *testing.T) {
	t.Parallel()
	root := pairRoutedBundle(t)
	routed := func(owner, name string) (string, error) { return ghroute.DirFor(root, owner, name) }
	for _, tc := range []struct {
		argv        []string
		dir         string
		owner, repo string
		refuse      []string
	}{
		{argv: []string{"search", "issues", "--repo", "sjawhar/legion"}, dir: "cybermonklabs", owner: "sjawhar", repo: "legion"},
		{argv: []string{"api", "repos/sjawhar/legion/pulls"}, dir: "cybermonklabs", owner: "sjawhar", repo: "legion"},
		{argv: []string{"search", "issues", "--repo", "sjawhar/ygo"}, dir: "sjawhar", owner: "sjawhar", repo: "ygo"},
		{argv: []string{"search", "issues", "--repo", "sjawhar/unmapped"}, dir: "sjawhar", owner: "sjawhar", repo: "unmapped"},
		{argv: []string{"search", "issues", "--owner", "sjawhar"}, dir: "sjawhar", owner: "sjawhar"},
		{argv: []string{"search", "issues", "--repo", "sjawhar/ygo", "--repo", "sjawhar/other"}, dir: "sjawhar", owner: "sjawhar"},
		{argv: []string{"search", "issues", "--repo", "cybermonklabs/legion", "--repo", "sjawhar/legion"}, dir: "cybermonklabs"},
		{argv: []string{"search", "issues", "--owner", "cybermonklabs", "--repo", "sjawhar/legion"}, dir: "cybermonklabs"},
		{argv: []string{"search", "issues", "--repo", "sjawhar/legion", "--repo", "sjawhar/ygo"},
			refuse: []string{"more than one owner", "cybermonklabs (a -R value naming sjawhar/legion)", "sjawhar (a -R value naming sjawhar/ygo)", "sends no token"}},
		{argv: []string{"search", "issues", "repo:sjawhar/ygo", "repo:sjawhar/legion"},
			refuse: []string{"cybermonklabs (a repo: qualifier naming sjawhar/legion)", "sjawhar (a repo: qualifier naming sjawhar/ygo)"}},
		{argv: []string{"search", "issues", "--owner", "sjawhar", "--repo", "sjawhar/legion"},
			refuse: []string{"cybermonklabs (a -R value naming sjawhar/legion)", "sjawhar (a --owner value naming sjawhar)"}},
		{argv: []string{"search", "issues", "--repo", "sjawhar/ygo", "--repo", "other/thing"}, refuse: []string{`the role's GitHub App is not installed on "other"`}},
	} {
		target, err := ghTargetOfKept(t, tc.argv, nil, savedGhHelp, noGitRepository, routed)
		if tc.refuse != nil {
			if err == nil {
				t.Errorf("ghroute.TargetOf(%q) = %+v, want a refusal", tc.argv, target)
				continue
			}
			for _, want := range tc.refuse {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("ghroute.TargetOf(%q) refused with %q, want it to name %q", tc.argv, err, want)
				}
			}
			continue
		}
		if err != nil || target.Dir != ghconfig.Dir(root, tc.dir) || target.Owner != tc.owner || target.Repo != tc.repo {
			t.Errorf("ghroute.TargetOf(%q) = %+v, %v; want %s's directory and the repository %q of %q", tc.argv, target, err, tc.dir, tc.repo, tc.owner)
		}
	}

	missing := filepath.Join(t.TempDir(), "gh")
	if _, err := ghconfig.WriteBundle(missing, ghconfig.Bundle{
		Default: "sjawhar",
		Dirs:    map[string]ghconfig.Rendered{"sjawhar": ghconfig.Render("ghs_implement_write_sjawhar", "implement", time.Now().Add(time.Hour))},
		Pairs:   []ghrepo.Rename{ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion")},
	}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	routedMissing := func(owner, name string) (string, error) { return ghroute.DirFor(missing, owner, name) }
	argv := []string{"search", "issues", "--repo", "sjawhar/ygo", "--repo", "sjawhar/legion"}
	if target, err := ghTargetOfKept(t, argv, nil, savedGhHelp, noGitRepository, routedMissing); err == nil || !strings.Contains(err.Error(), "sjawhar/legion -> cybermonklabs/legion") {
		t.Errorf("ghroute.TargetOf(%q) = %+v, %v; want a refusal naming the pair", argv, target, err)
	}
	argv = []string{"search", "issues", "--repo", "sjawhar/ygo", "--repo", "sjawhar/other"}
	if target, err := ghTargetOfKept(t, argv, nil, savedGhHelp, noGitRepository, routedMissing); err != nil || target.Dir != ghconfig.Dir(missing, "sjawhar") {
		t.Errorf("ghroute.TargetOf(%q) = %+v, %v; want sjawhar's directory", argv, target, err)
	}
}

func TestAPairWhoseNewOwnerHasNoDirectoryRefusesNamingThePair(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable gitCredentialStdin (runGitCredentialHere).
	root := filepath.Join(t.TempDir(), "gh")
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{
		Default: "sjawhar",
		Dirs:    map[string]ghconfig.Rendered{"sjawhar": ghconfig.Render("ghs_implement_write_sjawhar", "implement", time.Now().Add(time.Hour))},
		Pairs:   []ghrepo.Rename{ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion")},
	}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	if dir, err := ghroute.DirFor(root, "sjawhar", "legion"); err == nil {
		t.Fatalf("ghroute.DirFor answered %q, want a refusal: the bundle holds no cybermonklabs directory", dir)
	} else {
		for _, want := range []string{"sjawhar/legion -> cybermonklabs/legion", "cybermonklabs", "holds no gh directory"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("ghroute.DirFor refused with %q, want it to name %q", err, want)
			}
		}
	}
	t.Setenv("GH_CONFIG_DIR", ghconfig.Dir(root, "sjawhar"))
	t.Setenv("LEGION_GH_OWNERS_DIR", root)
	code, stdout, stderr := runGitCredentialHere(t, "protocol=https\nhost=github.com\npath=/sjawhar/legion.git\n\n", "get")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "sjawhar/legion -> cybermonklabs/legion") {
		t.Fatalf("legion git-credential get for /sjawhar/legion.git = exit %d, stdout %q, stderr %q; want exit 1, nothing answered and the pair named", code, stdout, stderr)
	}
	if code, stdout, _ := runGitCredentialHere(t, "protocol=https\nhost=github.com\npath=/sjawhar/ygo.git\n\n", "get"); code != 0 ||
		stdout != "username=x-access-token\npassword=ghs_implement_write_sjawhar\n" {
		t.Fatalf("legion git-credential get for /sjawhar/ygo.git = exit %d, stdout %q; want sjawhar's own token", code, stdout)
	}
}

func TestAMalformedPairsFileRefusesNamingTheLine(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable gitCredentialStdin (runGitCredentialHere).
	root := pairRoutedBundle(t)
	if err := os.WriteFile(filepath.Join(root, ghconfig.PairsFile), []byte("sjawhar/legion cybermonklabs/legion\nsjawhar/ygo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dir, err := ghroute.DirFor(root, "sjawhar", "legion"); err == nil {
		t.Fatalf("ghroute.DirFor answered %q, want a refusal: line 2 of %s is no pair", dir, ghconfig.PairsFile)
	} else {
		for _, want := range []string{"line 2", ghconfig.PairsFile, "sjawhar/ygo"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("ghroute.DirFor refused with %q, want it to name %q", err, want)
			}
		}
	}
	t.Setenv("GH_CONFIG_DIR", ghconfig.Dir(root, "sjawhar"))
	t.Setenv("LEGION_GH_OWNERS_DIR", root)
	code, stdout, stderr := runGitCredentialHere(t, "protocol=https\nhost=github.com\npath=/sjawhar/legion.git\n\n", "get")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "line 2") {
		t.Fatalf("legion git-credential get over a damaged %s = exit %d, stdout %q, stderr %q; want exit 1, nothing answered and the line named", ghconfig.PairsFile, code, stdout, stderr)
	}
}
