package ghroute

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// A role's token names the repositories of its claim alone, which the bundle lists
// (ghconfig.RepositoriesFile). ClaimNote says so of a repository a request names that the list
// does not hold, after the bundle's configured renames route it to the name GitHub serves it under,
// and says how a repository of the project joins the claim: a link on the issue. A repository the
// list holds, in any case or by a configured rename's old name, gets no note, and neither does a
// request that names an owner alone or a bundle with no list, a pod launched before the list
// existed, which knows nothing of the claim.
func TestARepositoryOutsideTheClaimIsNamedWithHowItJoins(t *testing.T) {
	root := filepath.Join(t.TempDir(), "gh")
	expires := time.Now().Add(time.Hour)
	bundle := ghconfig.Bundle{
		Default: "cybermonklabs",
		Dirs: map[string]ghconfig.Rendered{
			"cybermonklabs": ghconfig.Render("ghs_cml", "implement", expires),
			"sjawhar":       ghconfig.Render("ghs_cml", "implement", expires),
		},
		Pairs:        []ghrepo.Rename{ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion")},
		Repositories: []string{"cybermonklabs/legion", "cybermonklabs/oh-my-pi"},
	}
	if _, err := ghconfig.WriteBundle(root, bundle, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ owner, name, outside string }{
		{"cybermonklabs", "legion", ""},
		{"CyberMonkLabs", "Oh-My-Pi", ""},
		{"sjawhar", "legion", ""},
		{"sjawhar", "", ""},
		{"sjawhar", ".knives-ledger", "sjawhar/.knives-ledger"},
		{"cybermonklabs", "verification-skills", "cybermonklabs/verification-skills"},
	} {
		note, err := ClaimNote(root, tc.owner, tc.name)
		if err != nil {
			t.Fatalf("ClaimNote(%s, %s): %v", tc.owner, tc.name, err)
		}
		if tc.outside == "" {
			if note != "" {
				t.Errorf("ClaimNote(%s, %s) = %q, want none: the claim holds it", tc.owner, tc.name, note)
			}
			continue
		}
		for _, want := range []string{
			tc.outside + " is no repository of this role's claim (cybermonklabs/legion, cybermonklabs/oh-my-pi)",
			"GitHub refuses this token a write there, and a read unless the repository is public",
			`dispatch issue-update --issue "$LEGION_ISSUE" --external-link https://github.com/` + tc.outside,
			"A repository outside the project is reached through a secrets-broker profile that names it, not through this token.",
		} {
			if !strings.Contains(note, want) {
				t.Errorf("ClaimNote(%s, %s) = %q, want it to say %q", tc.owner, tc.name, note, want)
			}
		}
		if strings.ContainsAny(note, "\r\n") {
			t.Errorf("ClaimNote(%s, %s) = %q, more than one line", tc.owner, tc.name, note)
		}
	}
	unlisted := filepath.Join(t.TempDir(), "gh")
	bundle.Repositories = nil
	if _, err := ghconfig.WriteBundle(unlisted, bundle, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	if note, err := ClaimNote(unlisted, "sjawhar", ".knives-ledger"); err != nil || note != "" {
		t.Errorf("ClaimNote over a bundle with no list = %q, %v, want none: such a pod knows nothing of its claim", note, err)
	}
}
