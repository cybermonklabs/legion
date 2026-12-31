package prompts

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

var legionToolWords = []string{
	"read_record", "handoff_complete", "request_backward_move", "ready_for_update", "declare_wait",
	"acknowledge_wait", "read_build", "report_defect", "`legion` tool", "mcp__legion__legion",
	"task_report", "after_receipt", "wake_at", "prepare_working_copy", "<!--",
}

func TestTheImplementersTextForATaskByCommandNamesNoLegionOperation(t *testing.T) {
	t.Parallel()
	texts := func(options Options) map[string]string {
		composer, err := NewFor(t.TempDir(), options)
		if err != nil {
			t.Fatal(err)
		}
		composed, err := composer.Compose(claim.RoleImplementer, false)
		if err != nil {
			t.Fatal(err)
		}
		replaced, err := composer.ComposeReplaced(claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		read := make(map[string]string)
		for name, path := range map[string]string{
			"the implementer's text": composed.RolePromptPaths[0],
			"the text of an implementer whose repository replaces its role": replaced.RolePromptPaths[0],
			"the Claude Code part": composer.Part("claude-mechanics.md"),
			"the Codex part":       composer.Part("codex-mechanics.md"),
		} {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			read[name] = string(body)
		}
		return read
	}
	named := func(text string) []string {
		return slices.DeleteFunc(slices.Clone(legionToolWords), func(word string) bool { return !strings.Contains(text, word) })
	}
	today := texts(Options{Review: ReviewApprove})
	for name, text := range texts(Options{Review: ReviewApprove, TaskByCommand: true}) {
		if words := named(text); len(words) != 0 {
			t.Errorf("%s for a task by command holds %q, want none of them", name, words)
		}
		if len(named(today[name])) == 0 {
			t.Errorf("today's %s holds none of %q, so this test could not see one", name, legionToolWords)
		}
		if !strings.HasSuffix(name, " part") && !strings.Contains(text, "`dispatch start-task`") {
			t.Errorf("%s for a task by command does not name `dispatch start-task`", name)
		}
	}
}

func TestATaskByCommandHasATextForTheImplementerOnly(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	composer, err := NewFor(stateDir, Options{Review: ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	refused := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "not ready") {
			t.Errorf("the text of %q for a task by command: %v, want a refusal that names it and says its text is not ready", name, err)
		}
	}
	others := slices.DeleteFunc(ComposedRoles(), func(role claim.Role) bool { return role == claim.RoleImplementer })
	if len(others) == 0 {
		t.Fatal("the composer composes no role but the implementer")
	}
	for _, role := range others {
		_, err := composer.Compose(role, false)
		refused(string(role), err)
		_, err = composer.ComposeReplaced(role)
		refused(string(role), err)
	}
	for _, typ := range append(slices.Collect(maps.Keys(stepParts)), plan.TypeDesign, "curation") {
		_, err := composer.ComposeStep(typ, "checker.md")
		refused(string(typ), err)
	}
	for _, headless := range []bool{false, true} {
		_, err := composer.ControllerPromptPaths(headless)
		refused("controller", err)
		_, err = composer.ControllerReplacedPromptPaths(headless)
		refused("controller", err)
	}
	var written []string
	if err := filepath.WalkDir(stateDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			written = append(written, entry.Name())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"claude-mechanics.md", "codex-mechanics.md", "implementer+pod+common.md", "pod+common.md"}; !slices.Equal(written, want) {
		t.Errorf("the composer for tasks by command writes %q, want only %q", written, want)
	}
}
