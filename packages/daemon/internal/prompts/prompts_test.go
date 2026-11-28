package prompts

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A broken role sequence drops the shared core, uses a root prompt for a child, or makes the Go
// daemon's instructions win before the shared role instructions. The prompt paths are what every
// launch concatenates into the one prompt file its agent reads, so their order is the contract. The
// Go daemon's text is the role's own part, then the part every architect or every phase worker
// shares.
func TestComposeOrdersSharedRolePartsBeforeTheGoDaemonParts(t *testing.T) {
	stateDir := t.TempDir()
	composer, err := New(stateDir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, tc := range []struct {
		name    string
		role    claim.Role
		isRoot  bool
		shared  []string
		goParts []string
	}{
		{"root architect", claim.RoleArchitect, true, []string{"architect-root.md"}, []string{"architect-root.md", "architect-common.md"}},
		{"sub-architect", claim.RoleArchitect, false, []string{"architect.md"}, []string{"architect.md", "architect-common.md"}},
		{"planner", claim.RolePlanner, false, []string{"core/common.md", "core/planner.md", "mechanics/headless.md", "planner.md"}, []string{"planner.md", "worker-common.md"}},
		{"implementer", claim.RoleImplementer, false, []string{"core/common.md", "core/implementer.md", "mechanics/headless.md", "implementer.md"}, []string{"implementer.md", "worker-common.md"}},
		{"tester", claim.RoleTester, false, []string{"core/common.md", "core/tester.md", "mechanics/headless.md", "tester.md"}, []string{"tester.md", "worker-common.md"}},
		{"reviewer", claim.RoleReviewer, false, []string{"core/common.md", "core/reviewer.md", "mechanics/headless.md", "reviewer.md"}, []string{"reviewer.md", "worker-common.md"}},
		{"merger", claim.RoleMerger, false, []string{"mechanics/headless.md", "merger.md"}, []string{"merger.md", "worker-common.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := composer.Compose(tc.role, tc.isRoot)
			if err != nil {
				t.Fatalf("Compose: %v", err)
			}
			want := make([]string, 0, len(tc.shared)+len(tc.goParts))
			for _, part := range tc.shared {
				want = append(want, filepath.Join(stateDir, "prompts", "shared", part))
			}
			for _, part := range tc.goParts {
				want = append(want, filepath.Join(stateDir, "prompts", "go", part))
			}
			if !reflect.DeepEqual(parts.RolePromptPaths, want) {
				t.Fatalf("RolePromptPaths = %q, want %q", parts.RolePromptPaths, want)
			}
			// A pane reads each shared part from the snapshot by path, so the snapshot holds the
			// embedded part byte for byte.
			for _, part := range tc.shared {
				got, err := os.ReadFile(filepath.Join(stateDir, "prompts", "shared", part))
				if err != nil {
					t.Fatalf("read the snapshot's %s: %v", part, err)
				}
				if string(got) != rolePart(t, part) {
					t.Errorf("the snapshot's %s is not the embedded part", part)
				}
			}
			// Every launch joins the parts byte for byte (runtime.ComposePrompt), so the role's Go
			// daemon part and the shared one must meet at one blank line, as the paragraphs within a
			// part do.
			var text strings.Builder
			for i, path := range parts.RolePromptPaths {
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read part: %v", err)
				}
				if joined := text.String(); i > len(tc.shared) {
					gap := len(joined) - len(strings.TrimRight(joined, "\n")) + len(body) - len(strings.TrimLeft(string(body), "\n"))
					if gap != 2 {
						t.Errorf("Go daemon parts %q join %s with %d newlines, want one blank line", tc.goParts, path, gap)
					}
				}
				text.Write(body)
			}
		})
	}
}

// readJoined is the bytes of each of paths, read in order and joined, as the tmux runtime appends
// a composition's parts (Parts.RolePromptPaths). A read that fails ends the test (t.Fatalf),
// naming the path.
func readJoined(t *testing.T, paths ...string) string {
	t.Helper()
	var text strings.Builder
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text.Write(body)
	}
	return text.String()
}

// The prompt of the sub-owner of a task is the shared parts of the role its task names, then the
// owners' part every architect composes (go/architect-common.md), then the sub-owner's own
// (go/sub-owner.md), in that order. The shared parts are those Compose gives the role, the
// sub-architect's for architect. It joins neither the role's own part of this daemon
// (go/architect.md, go/architect-root.md, go/<role>.md) nor the phase workers' (go/worker-common.md),
// and its two daemon parts meet at one blank line, as Compose's do. Any other role has no such
// prompt, and the error names it: a role nobody defines, acceptance, which has no prompt in this
// release, the merger and the controller. This reads the paths ComposeSubOwner answers and the
// newlines where two parts meet, never the words of a part.
func TestASubOwnersPromptIsAnOwnersPart(t *testing.T) {
	stateDir := t.TempDir()
	composer, err := New(stateDir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	shared := func(part string) string { return filepath.Join(stateDir, "prompts", "shared", part) }
	daemon := func(part string) string { return filepath.Join(stateDir, "prompts", "go", part) }
	for _, tc := range []struct {
		role   claim.Role
		shared []string
	}{
		{claim.RoleArchitect, []string{"architect.md"}},
		{claim.RolePlanner, []string{"core/common.md", "core/planner.md", "mechanics/headless.md", "planner.md"}},
		{claim.RoleImplementer, []string{"core/common.md", "core/implementer.md", "mechanics/headless.md", "implementer.md"}},
		{claim.RoleTester, []string{"core/common.md", "core/tester.md", "mechanics/headless.md", "tester.md"}},
		{claim.RoleReviewer, []string{"core/common.md", "core/reviewer.md", "mechanics/headless.md", "reviewer.md"}},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			parts, err := composer.ComposeSubOwner(string(tc.role))
			if err != nil {
				t.Fatalf("ComposeSubOwner(%q): %v", tc.role, err)
			}
			got := parts.RolePromptPaths
			want := make([]string, 0, len(tc.shared)+2)
			for _, part := range tc.shared {
				want = append(want, shared(part))
			}
			want = append(want, daemon("architect-common.md"), daemon("sub-owner.md"))
			if !slices.Equal(got, want) {
				t.Errorf("ComposeSubOwner(%q) = %q, want the role's shared parts, then go/architect-common.md, then go/sub-owner.md: %q", tc.role, got, want)
			}
			for _, absent := range []string{daemon(string(tc.role) + ".md"), daemon("architect.md"), daemon("architect-root.md"), daemon("worker-common.md"), shared("architect-root.md")} {
				if slices.Contains(got, absent) {
					t.Errorf("ComposeSubOwner(%q) holds %s, which no sub-owner's prompt joins", tc.role, absent)
				}
			}
			own, err := composer.Compose(tc.role, false)
			if err != nil {
				t.Fatalf("Compose(%q, child): %v", tc.role, err)
			}
			if composed := own.RolePromptPaths[:min(len(tc.shared), len(own.RolePromptPaths))]; !slices.Equal(composed, want[:len(tc.shared)]) {
				t.Errorf("Compose(%q, child) gives the shared parts %q, and the sub-owner's table %q", tc.role, composed, want[:len(tc.shared)])
			}
			if len(got) < 2 {
				return
			}
			joined := readJoined(t, got[len(got)-2])
			next := readJoined(t, got[len(got)-1])
			if gap := len(joined) - len(strings.TrimRight(joined, "\n")) + len(next) - len(strings.TrimLeft(next, "\n")); gap != 2 {
				t.Errorf("%s meets %s with %d newlines, want one blank line", got[len(got)-2], got[len(got)-1], gap)
			}
		})
	}
	for _, role := range []string{"no-such-role", "acceptance", "merger", "controller"} {
		t.Run("refuses "+role, func(t *testing.T) {
			if parts, err := composer.ComposeSubOwner(role); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", role)) {
				t.Errorf("ComposeSubOwner(%q) = %q, %v; want an error that names the role", role, parts.RolePromptPaths, err)
			}
		})
	}
}

// A state directory outlives the daemon binary that wrote its prompt snapshot, so a boot of a newer
// daemon finds the older daemon's words there. A part whose content is not the running binary's is
// rewritten, shared or the daemon's own: a prompt that contradicts the daemon's own behaviour (who
// posts the merge) is the defect, and nothing treats these files as the operator's to edit (the
// operator's text is `instructions`). A part already holding the running binary's content is left
// as it is, so an ordinary restart writes nothing.
func TestNewRewritesAPartTheRunningDaemonDidNotWrite(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := New(stateDir); err != nil {
		t.Fatalf("first New: %v", err)
	}
	snapshot := func(name string) string { return filepath.Join(stateDir, "prompts", name) }
	embedded := map[string]string{
		"go/merger.md":          "go/merger.md",
		"go/tester.md":          "go/tester.md",
		"shared/merger.md":      "roles/merger.md",
		"shared/core/tester.md": "roles/core/tester.md",
	}
	stale := []string{"go/merger.md", "shared/merger.md"}
	current := []string{"go/tester.md", "shared/core/tester.md"}
	for _, name := range stale {
		if err := os.WriteFile(snapshot(name), []byte("an older daemon's "+name+"\n"), 0o600); err != nil {
			t.Fatalf("write the older part: %v", err)
		}
	}
	written := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, name := range current {
		if err := os.Chtimes(snapshot(name), written, written); err != nil {
			t.Fatalf("date the current part: %v", err)
		}
	}
	if _, err := New(stateDir); err != nil {
		t.Fatalf("second New: %v", err)
	}
	for name, source := range embedded {
		parts := goParts
		if strings.HasPrefix(source, "roles/") {
			parts = roleParts
		}
		want, err := parts.ReadFile(source)
		if err != nil {
			t.Fatalf("read embedded %s: %v", source, err)
		}
		got, err := os.ReadFile(snapshot(name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s after the second New = %q, want the running daemon's part", name, got)
		}
	}
	for _, name := range current {
		if info, err := os.Stat(snapshot(name)); err != nil || !info.ModTime().Equal(written) {
			t.Errorf("%s, already holding the running daemon's content, was written again: %v", name, err)
		}
	}
}
