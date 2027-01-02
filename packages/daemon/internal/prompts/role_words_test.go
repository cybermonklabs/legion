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
	"HANDOFF_ALREADY_RECORDED", "register_plan", "take_task", "sign_off", "close_root", "escalate`", "withdraw_defect", "<!--",
}

// pluginsName is a skill or a helper under the name of a plugin that an agent does not load.
var pluginsName = regexp.MustCompile("(legion|superpowers|compound-engineering):[a-z<]")

var rolesByCommand = []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger}

func TestTheTextOfEachRoleNamesNoLegionOperation(t *testing.T) {
	t.Parallel()
	texts := func() map[string]string {
		composer, err := New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		paths := map[string]string{"the Claude Code part": composer.Part("claude-mechanics.md"), "the Codex part": composer.Part("codex-mechanics.md")}
		for _, role := range rolesByCommand {
			composed, err := composer.Compose(role, false)
			if err != nil {
				t.Fatal(err)
			}
			if role == claim.RoleArchitect {
				root, err := composer.Compose(role, true)
				if err != nil {
					t.Fatal(err)
				}
				paths["the text of a root's architect"] = root.RolePromptPaths[0]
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
	for name, text := range texts() {
		if words := named(text); len(words) != 0 {
			t.Errorf("%s holds %q, want none of them", name, words)
		}
		if name != "the Claude Code part" && name != "the Codex part" {
			for _, words := range []string{
				"on a relaunch, on a wake or after a compaction of your conversation, run `dispatch task start` before you act",
				"Load `skill://dispatch-first` before you search, record, report or ask in Dispatch. Dispatch is your only way to ask a person.",
			} {
				if !strings.Contains(text, words) {
					t.Errorf("%s does not say %q", name, words)
				}
			}
		}
		if prefixed := pluginsName.FindString(text); prefixed != "" {
			t.Errorf("%s names a skill or a helper as %q, and the agent knows it by its name alone", name, prefixed)
		}
		if name == "the Codex part" && (strings.Contains(text, "envoy_") || !strings.Contains(text, "`envoy --help`")) {
			t.Errorf("%s names a tool of Envoy or not `envoy --help`, and Codex has only the command", name)
		}
		if name == "the Claude Code part" {
			for _, words := range []string{"with the name of the skill alone", "select `fresh-reader`", "Run `dispatch` and `envoy` from `PATH`", "starting with `envoy:` or `Envoy message`",
				"no prefix either: `using-dispatch`, `asking-well`, `dispatch-writing-specs`, `plain-words`, `envoy` and `agent-secrets`"} {
				if !strings.Contains(text, words) {
					t.Errorf("%s does not say %q", name, words)
				}
			}
		}
	}
}

func TestTheTextOfAPlansRoleNamesNoLegionOperation(t *testing.T) {
	t.Parallel()
	composer, err := NewFor(t.TempDir(), ReviewApprove)
	if err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(t.TempDir(), "checker.md")
	if err := os.WriteFile(own, []byte("Check only the error messages.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for typ, title := range map[plan.Type]string{plan.TypePlanning: "# Planner", plan.TypeImplementation: "# Implementer",
		plan.TypeTesting: "# Tester", plan.TypeReview: "# Reviewer",
		plan.TypeDesign: ""} {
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
				t.Errorf("the text of a role of the type %s holds %q, which an agent does not have", typ, word)
			}
		}
	}
}

var controllerToolWords = append(slices.Clone(legionToolWords), "read_state", "fresh_session", "interactive `ask` tool")

func TestTheTextOfAControllerNamesCommandsAndNoOperation(t *testing.T) {
	t.Parallel()
	texts := func() []string {
		composer, err := New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var read []string
		for _, paths := range []func(bool) ([]string, error){composer.ControllerPromptPaths, composer.ControllerReplacedPromptPaths} {
			files, err := paths(true)
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(files[0])
			if err != nil {
				t.Fatal(err)
			}
			read = append(read, string(body))
		}
		return read
	}
	named := func(text string) []string {
		return slices.DeleteFunc(slices.Clone(controllerToolWords), func(word string) bool { return !strings.Contains(text, word) })
	}
	for i, text := range texts() {
		if words := named(text); len(words) != 0 {
			t.Errorf("text %d of a controller holds %q, want none of them", i, words)
		}
		if i > 0 {
			continue
		}
		for _, command := range []string{"`legion controller state`", "`legion controller state --json`", "`legion controller stop`", "`legion controller retry`", "`legion controller compact`", "`legion controller new-conversation`"} {
			if !strings.Contains(text, command) {
				t.Errorf("the text of a controller does not name %s", command)
			}
		}
	}
}

func TestTheComposerWritesEachPartAndEachTextOfARole(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	if _, err := New(stateDir); err != nil {
		t.Fatal(err)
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
	want := []string{"architect-child.md", "architect-operations.md", "architect-root.md", "architect.md", "checker.md", "claude-mechanics.md", "codex-mechanics.md", "common.md",
		"architect+architect-child+architect-operations+pod+common.md", "architect+architect-root+architect-operations+pod+common.md", "architect-operations+pod+common.md",
		"checker+pod+common.md", "common+controller-headless.md", "common+controller-interactive.md", "controller+common+controller-headless.md", "controller+common+controller-interactive.md",
		"implementer+pod+common.md", "merger+pod+common.md", "planner+pod+common.md", "pod+common.md", "reviewer+pod+common.md", "tester+pod+common.md",
		"controller-headless.md", "controller-interactive.md", "controller.md", "implementer.md", "merger.md", "planner.md", "pod.md", "reviewer.md", "tester.md"}
	if !slices.Equal(written, want) {
		t.Errorf("the composer writes %q, want only %q", written, want)
	}
}
