package prompts

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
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

// A role file for a name none of Legion's defines that role, as a plan_role block does: its front
// matter names the role's type, a word of the role grammar, and may name its model, and the text
// after the front matter, with the blank lines it opens with dropped, is the role's prompt. A type
// is a label, so any word of that grammar is taken, as for a block. A file of MostRoleFileBytes is
// taken. Each file that defines no role is refused, naming what is wrong: a file of more than
// MostRoleFileBytes, text that is not UTF-8 or holds a NUL byte, no front matter, front matter no
// line closes or that is no mapping, a mode, which says how a file applies to one of Legion's
// roles, a type that is missing, empty, outside the role grammar or no string, a model that is no
// string, and no prompt.
func TestARoleFileForANameOfItsOwnDefinesThatRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file string
		want plan.PlanRole
	}{
		{"a type, a model and a prompt", "---\ntype: testing\nmodel: fuzz-model\n---\n\n# Fuzzer\n\nFuzz the parser.\n",
			plan.PlanRole{Name: "fuzzer", Type: plan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n\nFuzz the parser.\n"}},
		{"a type and no model", "---\ntype: review\n---\n# Fuzzer\n", plan.PlanRole{Name: "fuzzer", Type: plan.TypeReview, Prompt: "# Fuzzer\n"}},
		{"a type the parser leaves to plan.Validate", "---\ntype: fuzzing\n---\n# Fuzzer\n", plan.PlanRole{Name: "fuzzer", Type: "fuzzing", Prompt: "# Fuzzer\n"}},
		{"Windows line ends", "---\r\ntype: testing\r\n---\r\n# Fuzzer\r\n", plan.PlanRole{Name: "fuzzer", Type: plan.TypeTesting, Prompt: "# Fuzzer\r\n"}},
		{"a key that says nothing to Legion", "---\ntype: testing\nowner: platform\n---\n# Fuzzer\n", plan.PlanRole{Name: "fuzzer", Type: plan.TypeTesting, Prompt: "# Fuzzer\n"}},
		{"a file of the most bytes a role file holds", "---\ntype: testing\n---\n" + strings.Repeat("p", 65536-22),
			plan.PlanRole{Name: "fuzzer", Type: plan.TypeTesting, Prompt: strings.Repeat("p", 65536-22)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRepositoryRoleDefinition("fuzzer", tc.file)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseRepositoryRoleDefinition(%q) = %+v, %v; want %+v", tc.file, got, err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		file  string
		names []string
	}{
		{"a file of one byte more than a role file holds", "---\ntype: testing\n---\n" + strings.Repeat("p", 65536-21), []string{"65537 bytes", "65536"}},
		{"text that is not UTF-8", "---\ntype: testing\n---\n# Fuzzer \xff\n", []string{"UTF-8"}},
		{"text that holds a NUL byte", "---\ntype: testing\n---\n# Fuzzer \x00\n", []string{"NUL"}},
		{"no front matter", "# Fuzzer\n", []string{"no front matter", "type"}},
		{"front matter no line closes", "---\ntype: testing\n# Fuzzer\n", []string{"closes"}},
		{"front matter that is no mapping", "---\n- testing\n---\n# Fuzzer\n", []string{"mapping"}},
		{"a mode", "---\nmode: overlay\ntype: testing\n---\n# Fuzzer\n", []string{"mode", "one of Legion's roles"}},
		{"no type", "---\nmodel: fuzz-model\n---\n# Fuzzer\n", []string{"names no type"}},
		{"an empty type", "---\ntype: \"\"\n---\n# Fuzzer\n", []string{"type is empty"}},
		{"a type outside the role grammar", "---\ntype: Fuzz Tester\n---\n# Fuzzer\n", []string{`"Fuzz Tester"`, "[a-z][a-z0-9-]*"}},
		{"a type that is no string", "---\ntype: [testing]\n---\n# Fuzzer\n", []string{"[testing]", "no string"}},
		{"a model that is no word", "---\ntype: testing\nmodel: [a, b]\n---\n# Fuzzer\n", []string{"model", "[a b]"}},
		{"no prompt", "---\ntype: testing\n---\n", []string{"prompt"}},
		{"a prompt of blank lines", "---\ntype: testing\n---\n\n  \n", []string{"prompt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRepositoryRoleDefinition("fuzzer", tc.file)
			if err == nil {
				t.Fatalf("ParseRepositoryRoleDefinition(%q) = %+v; want a refusal naming %q", tc.file, got, tc.names)
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("ParseRepositoryRoleDefinition(%q) refused with %q, want it to name %q", tc.file, err, name)
				}
			}
		})
	}
}

// Under a role file's `mode: replace`, the file takes the place of the role's own parts, and a
// launch keeps of Legion's text the parts its role shares, which tell it its task, its handoff and
// its `legion` operations, each whole: for every role Compose takes, the pod part then the common
// part, and none of its own parts; for each controller launch, the common part then the part of
// how it was launched (its row of controllerRows after the controller's own part), and not the
// controller's own part.
func TestAReplacedLaunchKeepsOnlyTheSharedParts(t *testing.T) {
	t.Parallel()
	composer, source := syntheticComposer(t)
	for _, role := range ComposedRoles() {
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
