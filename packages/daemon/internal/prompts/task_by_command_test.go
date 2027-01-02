package prompts

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

var legionToolWords = []string{
	"read_record", "handoff_complete", "request_backward_move", "ready_for_update", "declare_wait",
	"declare a wait", "acknowledge_wait", "read_build", "report_defect", "`legion` tool", "mcp__legion__legion",
	"task_report", "Task report identity", "after_receipt", "wake_at", "look_id", "check_opened_at",
	"HANDOFF_ALREADY_RECORDED", "<!--",
}

// pluginsName is a skill or a helper under the name of a plugin that an agent by command does not load.
var pluginsName = regexp.MustCompile("(legion|superpowers|compound-engineering):[a-z<]")

// workersByCommand are the roles that work on an issue's tasks and get them with a command.
var workersByCommand = []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger}

func TestAWorkersTextForATaskByCommandNamesNoLegionOperation(t *testing.T) {
	t.Parallel()
	texts := func(options Options) map[string]string {
		composer, err := NewFor(t.TempDir(), options)
		if err != nil {
			t.Fatal(err)
		}
		paths := map[string]string{"the Claude Code part": composer.Part("claude-mechanics.md"), "the Codex part": composer.Part("codex-mechanics.md")}
		for _, role := range workersByCommand {
			composed, err := composer.Compose(role, false)
			if err != nil {
				t.Fatal(err)
			}
			replaced, err := composer.ComposeReplaced(role)
			if err != nil {
				t.Fatal(err)
			}
			paths["the "+string(role)+"'s text"] = composed.RolePromptPaths[0]
			paths["the text of a "+string(role)+" whose repository replaces its role"] = replaced.RolePromptPaths[0]
		}
		read := make(map[string]string)
		for name, path := range paths {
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
		if name != "the Claude Code part" && name != "the Codex part" && !strings.Contains(text, "`dispatch task start`") {
			t.Errorf("%s for a task by command does not name `dispatch task start`", name)
		}
		if prefixed := pluginsName.FindString(text); prefixed != "" {
			t.Errorf("%s for a task by command names a skill or a helper as %q, and the agent knows it by its name alone", name, prefixed)
		}
		if name == "the Claude Code part" {
			for _, words := range []string{"with the name of the skill alone", "select `fresh-reader`"} {
				if !strings.Contains(text, words) {
					t.Errorf("%s for a task by command does not say %q", name, words)
				}
			}
			if !pluginsName.MatchString(today[name]) {
				t.Errorf("today's %s names no plugin's helper, so this test could not see one", name)
			}
		}
	}
}

func TestTheTextOfAPlansRoleByCommandNamesNoLegionOperation(t *testing.T) {
	t.Parallel()
	composer, err := NewFor(t.TempDir(), Options{Review: ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(t.TempDir(), "checker.md")
	if err := os.WriteFile(own, []byte("Check only the error messages.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for typ, title := range map[plan.Type]string{plan.TypePlanning: "# Planner", plan.TypeImplementation: "# Implementer",
		plan.TypeTesting: "# Tester", plan.TypeReview: "# Reviewer"} {
		parts, err := composer.ComposeStep(typ, own)
		if err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		for _, path := range parts.RolePromptPaths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the text of a role of the type %s: %v", typ, err)
			}
			text.Write(body)
		}
		for _, want := range []string{title + "\n", "Check only the error messages.\n", "`dispatch task start`"} {
			if !strings.Contains(text.String(), want) {
				t.Errorf("the text of a role of the type %s lacks %q", typ, want)
			}
		}
		for _, word := range legionToolWords {
			if strings.Contains(text.String(), word) {
				t.Errorf("the text of a role of the type %s holds %q, which an agent by command does not have", typ, word)
			}
		}
	}
}

func TestATaskByCommandHasNoTextForTheArchitectTheControllerAndATypeThatNoWorkerHas(t *testing.T) {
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
	for _, child := range []bool{false, true} {
		_, err := composer.Compose(claim.RoleArchitect, child)
		refused("architect", err)
	}
	_, err = composer.ComposeReplaced(claim.RoleArchitect)
	refused("architect", err)
	for _, typ := range []plan.Type{plan.TypeDesign, "curation"} {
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
	want := []string{"claude-mechanics.md", "codex-mechanics.md", "common.md", "checker+pod+common.md",
		"implementer+pod+common.md", "merger+pod+common.md", "planner+pod+common.md", "pod+common.md", "reviewer+pod+common.md", "tester+pod+common.md",
		"implementer.md", "planner.md", "pod.md", "reviewer.md", "tester.md"}
	if !slices.Equal(written, want) {
		t.Errorf("the composer for tasks by command writes %q, want only %q", written, want)
	}
}
