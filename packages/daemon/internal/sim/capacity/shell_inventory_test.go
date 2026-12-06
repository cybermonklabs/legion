package capacity

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Called by the wait inventory so its prescribed surface also exercises the
// syntax reader. These shell inputs are parsed as data and are never executed.
func testShellInventoryCommandPositions(t *testing.T) {
	input, readErr := os.ReadFile("testdata/shell-command-positions.txt")
	if readErr != nil {
		t.Fatal(readErr)
	}
	inputs := map[string]string{
		"root.sh": string(input),
		"child.sh": `child_wait() { sleep 7; }
source "$script_dir/leaf.sh"
`,
		"leaf.sh": `leaf_wait() { sleep 8; }
`,
	}
	directory := t.TempDir()
	for name, input := range inputs {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.ToSlash(filepath.Join(directory, "root.sh"))
	facts := scriptFacts(t, root, nil)
	var got []string
	for _, site := range facts.waits {
		name := filepath.Base(site.Script)
		got = append(got, fmt.Sprintf("%s#%s=%s", name, site.Function, site.Argument))
		chain := []string{root}
		if name == "child.sh" || name == "leaf.sh" {
			chain = append(chain, filepath.ToSlash(filepath.Join(directory, "child.sh")))
		}
		if name == "leaf.sh" {
			chain = append(chain, filepath.ToSlash(filepath.Join(directory, "leaf.sh")))
		}
		if !slices.Equal(site.SourceChain, chain) {
			t.Errorf("%s has source chain %v, want %v", name, site.SourceChain, chain)
		}
		if site.Line <= 0 || site.Line > len(strings.Split(inputs[name], "\n")) {
			t.Errorf("%s has invalid source line %d", name, site.Line)
		}
	}
	want := []string{
		"root.sh#probe=1", "root.sh#probe=2", "root.sh#probe=3", "root.sh#probe=4", "root.sh#probe=5", "root.sh#probe=6", "root.sh#probe=11",
		"child.sh#child_wait=7", "child.sh#child_wait=7", "leaf.sh#leaf_wait=8", "leaf.sh#leaf_wait=8",
		"root.sh#nested=9", "root.sh#top-level=10",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("shell command waits = %v, want %v", got, want)
	}
	var routes []string
	for _, site := range facts.cancels {
		if site.Script != root || site.Function != "probe" || !slices.Equal(site.SourceChain, []string{root}) {
			t.Errorf("cancellation has wrong source/function provenance: %+v", site)
		}
		routes = append(routes, site.Argument)
	}
	wantRoutes := []string{
		"repos/o/r/actions/runs/$id/force-cancel",
		"repos/o/r/actions/runs/$id/cancel",
		"https://api.github.com/repos/o/r/actions/runs/$id/cancel",
	}
	slices.Sort(routes)
	slices.Sort(wantRoutes)
	if !slices.Equal(routes, wantRoutes) {
		t.Errorf("API cancellation calls = %v, want %v", routes, wantRoutes)
	}
	for _, source := range []string{"$unknown/child.sh", "$script_dir/$unknown.sh", "$(unknown)/child.sh"} {
		if path, err := sourcedScriptPath(root, source); err == nil {
			t.Errorf("unresolved source %q silently became %q", source, path)
		}
	}

	// Actions expressions are opaque to the shell reader, including UTF-8.
	// Their masking must preserve offsets of subsequent actual command nodes.
	var arguments []string
	workflow := `printf '%s' "${{ format('é😀{0}', github.ref) }}"; sleep 12`
	err := walkShellCommands(workflow, "workflow-probe", true, func(command shellCommand) {
		args := executableShellArgs(command)
		if len(args) > 1 && shellWordText(args[0], command.Source) == "sleep" {
			arguments = append(arguments, shellWordText(args[1], command.Source))
		}
	})
	if err != nil || !slices.Equal(arguments, []string{"12"}) {
		t.Errorf("workflow shell calls = %v, %v; want sleep 12", arguments, err)
	}
}
