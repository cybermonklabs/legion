package prompts

import (
	"os"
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

// Under a role file's `mode: replace`, a launch keeps of Legion's text its composition's
// `Working with Legion` section, which tells the role its task, its handoff and its `legion`
// operations, whole and under the composition's own title, and none of its other sections: for
// each worker, both architects and both controller launches. The legacy profile reads no role
// file and has no such text.
func TestWorkingWithLegionKeepsOnlyThatSectionOfEachComposition(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir(), "rebuilt")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	type pair struct {
		name       string
		whole, cut func() ([]string, error)
	}
	var pairs []pair
	for _, role := range ComposedRoles() {
		roots := []bool{false}
		if role == claim.RoleArchitect {
			roots = []bool{false, true}
		}
		for _, isRoot := range roots {
			pairs = append(pairs, pair{
				name: string(role),
				whole: func() ([]string, error) {
					parts, err := composer.Compose(role, isRoot)
					return parts.RolePromptPaths, err
				},
				cut: func() ([]string, error) {
					parts, err := composer.WorkingWithLegion(role, isRoot)
					return parts.RolePromptPaths, err
				},
			})
		}
	}
	for _, headless := range []bool{false, true} {
		pairs = append(pairs, pair{
			name:  "controller",
			whole: func() ([]string, error) { return composer.ControllerPromptPaths(headless) },
			cut:   func() ([]string, error) { return composer.ControllerWorkingWithLegion(headless) },
		})
	}
	read := func(t *testing.T, paths func() ([]string, error)) string {
		t.Helper()
		files, err := paths()
		if err != nil || len(files) != 1 {
			t.Fatalf("compose = %q, %v; want one file", files, err)
		}
		text, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	section := "\n## " + roleSections[workingWithLegion] + "\n"
	for _, p := range pairs {
		whole, cut := read(t, p.whole), read(t, p.cut)
		title, _, _ := strings.Cut(whole, "\n")
		at := strings.Index(whole, section)
		if at < 0 || len(whole) == at+len(section) {
			t.Fatalf("the %s's whole text has no %q section to keep", p.name, strings.TrimSpace(section))
		}
		if want := title + "\n" + whole[at:]; cut != want {
			t.Errorf("the %s keeps %q under replace, want its title and its whole %q section, %q", p.name, cut, strings.TrimSpace(section), want)
		}
		for _, other := range roleSections[:workingWithLegion] {
			if strings.Contains(cut, "\n## "+other+"\n") {
				t.Errorf("the %s keeps its %q section under replace, want it left out", p.name, other)
			}
		}
	}
	legacy, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if parts, err := legacy.WorkingWithLegion(claim.RoleTester, false); err == nil {
		t.Errorf("the legacy profile's WorkingWithLegion = %q, want a refusal", parts.RolePromptPaths)
	}
	if paths, err := legacy.ControllerWorkingWithLegion(true); err == nil {
		t.Errorf("the legacy profile's ControllerWorkingWithLegion = %q, want a refusal", paths)
	}
}
