package prompts

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func rolePart(t *testing.T, name string) string {
	t.Helper()
	body, err := roleParts.ReadFile("roles/" + name)
	if err != nil {
		t.Fatalf("read role prompt part %s: %v", name, err)
	}
	return string(body)
}

// v-controller-list: no automatic controller message or prompt lists or copies the wait of an issue. Each wait and
// its deadline belong to the architect of the issue that owns it (dispatch://INFRA-3570/spec#b-w-controller).
func TestTheControllerPromptListsNoIssueWait(t *testing.T) {
	t.Parallel()
	parts := []string{"controller.md", "controller-headless.md", "controller-interactive.md"}
	for _, name := range parts {
		body := rolePart(t, name)
		if strings.TrimSpace(body) == "" {
			t.Fatalf("role prompt part %s is empty, so it cannot show that it names no issue wait", name)
		}
		for _, wait := range []string{"close_waits", "awaiting_children", "stalledMerges", "StalledMerges"} {
			if strings.Contains(body, wait) {
				t.Errorf("role prompt part %s names the issue wait %s, want none: the architect of the issue owns that wait", name, wait)
			}
		}
	}
	controller := rolePart(t, "controller.md")
	for _, sentence := range []string{
		"A merged issue that waits for verification is not a candidate for admission.",
		"Its architect owns that wait and its deadline.",
	} {
		if !strings.Contains(controller, sentence) {
			t.Errorf("controller.md does not hold %q, want the controller told that the architect owns the verification wait", sentence)
		}
	}
}

const (
	mergeOrderCheck  = "`Legion merge order`"
	mergeWindowCheck = "`merge-window`"
)

// mergerWindowRead is the window read of roles/merger.md, each clause in the order that the one line
// holding the read gives it. It holds INFRA-4843's v-rename-readers clauses (window-read row) and
// names the first read's check: `Legion merge order`, then `merge-window` only after a read that
// succeeds and finds no `Legion merge order` run. The read passes the name to GitHub's check_name
// filter URL-encoded and pins the App that the rule names (spec R40, step 1).
var mergerWindowRead = []string{
	"If the base requires " + mergeOrderCheck + ",",
	"read the newest " + mergeOrderCheck + " run for the head from the required App, or any App if the rule names none.",
	"Only where that read succeeds and finds no " + mergeOrderCheck + " run, read the newest " + mergeWindowCheck + " run the same way.",
	"check_name=<name>",
	"&per_page=100&app_id=<integration_id>' --jq",
	"`Legion%20merge%20order`",
	"Wait to merge if the read fails or the check has not passed.",
	"Only a completed run whose conclusion is `success` has passed.",
	"A head with no run of either name has not passed, so it waits.",
	"An advisory check adds no gate.",
}

// mergerBotRoute is the merge bot's route of roles/merger.md: where main requires both `merge-bot`
// and the window's check, the window's hold keeps the merger's wait on the bot and returns nothing
// (INFRA-7964 t-merger-role).
var mergerBotRoute = []string{
	"If the base requires `merge-bot`,",
	"let Dispatch's merge bot merge it.",
	"Where the base also requires the window's check, a read above that has not passed holds the head on this route too: keep the wait, and return nothing for it.",
}

// lineWith answers the one line of text that holds start, or fails the test.
func lineWith(t *testing.T, name, text, start string) string {
	t.Helper()
	var found []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, start) {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s: %d lines hold %q, want exactly one: %q", name, len(found), start, found)
	}
	return found[0]
}

// missingInOrder answers the first clause that text does not hold after the clauses before it.
func missingInOrder(text string, clauses []string) (string, bool) {
	rest := text
	for _, clause := range clauses {
		at := strings.Index(rest, clause)
		if at < 0 {
			return clause, true
		}
		rest = rest[at+len(clause):]
	}
	return "", false
}

// namesOldNameFirst reports whether line names `merge-window` before `Legion merge order`, or names
// `merge-window` alone.
func namesOldNameFirst(line string) bool {
	old := strings.Index(line, mergeWindowCheck)
	if old < 0 {
		return false
	}
	renamed := strings.Index(line, mergeOrderCheck)
	return renamed < 0 || old < renamed
}

// v-rename-readers (dispatch://INFRA-4843/spec#b-r40): the texts that the daemon writes at its boot
// and launches a merger with read the window's check as `Legion merge order`, and `merge-window` only
// where the head has no `Legion merge order` run. The merger waits while the read fails or the check
// has not passed, so a head with no run of either name waits where the base requires the check. Where
// main requires `merge-bot` beside the window's check, the hold keeps the wait on the bot.
func TestTheMergerReadsTheWindowsCheckAsLegionMergeOrder(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the embedded role parts: %v", err)
	}
	merger, err := composer.Compose(claim.RoleMerger, false)
	if err != nil || len(merger.RolePromptPaths) != 1 {
		t.Fatalf("compose the merger's text = %q, %v; want one text", merger.RolePromptPaths, err)
	}
	read := func(path string) string {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the text the daemon writes at its boot: %v", err)
		}
		return string(body)
	}
	composed := read(merger.RolePromptPaths[0])
	texts := []struct{ name, body string }{
		{"the merger's composed text", composed},
		{"merger.md", read(composer.Part("merger.md"))},
	}
	for _, text := range texts {
		line := lineWith(t, text.name, text.body, mergerWindowRead[0])
		if missing, ok := missingInOrder(line, mergerWindowRead); ok {
			t.Errorf("the window read of %s lacks %q after the clauses before it: %q", text.name, missing, strings.TrimSpace(line))
		}
		bot := lineWith(t, text.name, text.body, mergerBotRoute[0])
		if missing, ok := missingInOrder(bot, mergerBotRoute); ok {
			t.Errorf("the merge bot's route of %s lacks %q after the clauses before it: %q", text.name, missing, strings.TrimSpace(bot))
		}
	}
	for _, text := range []struct{ name, body string }{
		{"the merger's composed text", composed},
		{"pod.md", read(composer.Part("pod.md"))},
	} {
		line := lineWith(t, text.name, text.body, "- **Merge checks.**")
		for _, check := range []string{mergeOrderCheck, "`merge-bot`", "`Dispatch verification`"} {
			if !strings.Contains(line, check) {
				t.Errorf("the merge-checks line of %s does not name %s: %q", text.name, check, strings.TrimSpace(line))
			}
		}
	}
	for number, line := range strings.Split(composed, "\n") {
		if namesOldNameFirst(line) {
			t.Errorf("line %d of the merger's composed text names %s without %s before it: %q",
				number+1, mergeWindowCheck, mergeOrderCheck, strings.TrimSpace(line))
		}
	}
}
