package prompts

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A role file's front matter says how it applies: no front matter, or none that names a mode, is
// overlay, as is `mode: overlay`, and `mode: replace` is replace. The front matter is no part of
// the text a launch composes, nor are the blank lines after it, and a file kept with Windows line
// ends reads the same. A mode of any other value, front matter no line closes and front matter
// that is no mapping are refused, naming what is wrong.
func TestARepositoryRoleFilesFrontMatterSaysHowItApplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file string
		want RepositoryRole
	}{
		{"no front matter", "# Tester\n\nRun the slow suite.\n", RepositoryRole{Mode: Overlay, Text: "# Tester\n\nRun the slow suite.\n"}},
		{"a thematic break past the first line", "# Tester\n---\nmode: replace\n---\n", RepositoryRole{Mode: Overlay, Text: "# Tester\n---\nmode: replace\n---\n"}},
		{"front matter with no mode", "---\nowner: platform\n---\n\n# Tester\n", RepositoryRole{Mode: Overlay, Text: "# Tester\n"}},
		{"empty front matter", "---\n---\n# Tester\n", RepositoryRole{Mode: Overlay, Text: "# Tester\n"}},
		{"mode: overlay", "---\nmode: overlay\n---\n# Tester\n", RepositoryRole{Mode: Overlay, Text: "# Tester\n"}},
		{"mode: replace", "---\nmode: replace\n---\n# Tester\n", RepositoryRole{Mode: Replace, Text: "# Tester\n"}},
		{"mode: replace with Windows line ends", "---\r\nmode: replace\r\n---\r\n# Tester\r\n", RepositoryRole{Mode: Replace, Text: "# Tester\r\n"}},
		{"front matter and nothing after it", "---\nmode: replace\n---", RepositoryRole{Mode: Replace}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRepositoryRole(tc.file)
			if err != nil || got != tc.want {
				t.Fatalf("ParseRepositoryRole(%q) = %+v, %v; want %+v", tc.file, got, err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		file  string
		names string
	}{
		{"an unknown mode", "---\nmode: merge\n---\n# Tester\n", `"merge"`},
		{"a mode of another case", "---\nmode: Replace\n---\n# Tester\n", `"Replace"`},
		{"a mode that is no word", "---\nmode: 1\n---\n# Tester\n", `"1"`},
		{"a mode with no value", "---\nmode:\n---\n# Tester\n", "mode"},
		{"front matter no line closes", "---\nmode: replace\n# Tester\n", "closes"},
		{"front matter that is no mapping", "---\n- replace\n---\n# Tester\n", "mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRepositoryRole(tc.file)
			if err == nil || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("ParseRepositoryRole(%q) = %+v, %v; want a refusal naming %s", tc.file, got, err, tc.names)
			}
		})
	}
}

// Under a role file's `mode: replace`, the file takes the place of the role's own parts, and a
// launch keeps of Legion's text the parts its role shares, which tell it its task, its handoff and
// its `legion` operations, each whole. The architect has its own replace test because it keeps
// its operations part as well. Other issue roles keep the pod part then the common part. The
// controller keeps the common part then its launch part, not its own part.
func TestAReplacedLaunchKeepsOnlyTheSharedParts(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, role := range ComposedRoles() {
		if role == claim.RoleArchitect {
			continue
		}
		t.Run(string(role), func(t *testing.T) {
			parts, err := composer.ComposeReplaced(role)
			checkJoins(t, source, parts.RolePromptPaths, err, []string{podPart, commonPart})
		})
	}
	for _, row := range controllerRows {
		t.Run("controller "+row.name, func(t *testing.T) {
			paths, err := composer.ControllerReplacedPromptPaths(row.headless)
			checkJoins(t, source, paths, err, row.parts[1:])
		})
	}
}
