package prompts

import (
	"os"
	"regexp"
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

// v-fix: during a CI fix only the fix agent pushes to the implementation's branch. Each checker role
// finishes its own work and sends its findings to the fix, and the implementer that holds the fix is
// the one agent that pushes there.
func TestOnlyTheFixAgentPushesToTheBranchDuringACIFix(t *testing.T) {
	t.Parallel()
	for name, sentence := range map[string]string{
		"implementer.md": "During an assigned CI fix, you alone push to the delivery branch.",
		"tester.md":      "If a CI fix is active, send those findings to its implementer and leave that branch's pushes to the fix agent.",
		"reviewer.md":    "Push nothing to the reviewed branch while that fix runs: only the fix agent pushes there until it reports.",
	} {
		if !strings.Contains(rolePart(t, name), sentence) {
			t.Errorf("%s does not hold %q, want its role told that only the fix agent pushes to the branch during a CI fix", name, sentence)
		}
	}
}

// The reviewer sends `pass` or `fail` to Dispatch as its verdict. So no sentence of the reviewer's
// composed text, in either review mode and with either backend's part, uses a form of the word
// approve, or the words request changes or changes requested in any spelling, with any Unicode
// White_Space or Dash character or format character between the two words
// (dispatch://INFRA-4192/spec#b-r-reviewer-verdict). Before it searches, the test replaces listed
// sentences with the marker [exempt]: every copy of each sentence about the approvals that Dispatch
// records for a spec or a plan, which R5 exempts, and one copy of each sentence of the rule for a
// merge of the base, which keeps its words until INFRA-4192's B rewrites it (R5: "Both branches of
// the forward-merge rule key on the verdict that the reviewer sent at the earlier head"). A second
// copy of a sentence of that rule stays in the text, and the search finds its word. No listed
// sentence has to be in the text, so an edit can reword or remove one. No searched pattern matches
// across the marker, and the marker cannot form a listed sentence with the text around it. Change B
// deletes forwardMergeUntilB when it rewrites those lines.
func TestTheReviewersTextUsesNoFormOfApproveAndNoRequestChanges(t *testing.T) {
	t.Parallel()
	specOrPlanApprovals := []string{
		"Judge the work against the approved spec's goal and requirements.",
		"For a child issue, use the child spec version its parent architect approved.",
		"Until then, use the parent's approved spec.",
		"If no approval applies, use the spec at the issue's entry to `in_progress`.",
		"Act on those requests only after the new spec version is approved.",
		"The issue's architect decides scope, approved design, plan authority and departures.",
		"A standing decision is an approval that Dispatch records for a spec or a plan, or a review that passed.",
		"A person's spec approval lapses only when the requirement wording changes.",
	}
	forwardMergeUntilB := []string{
		"A merge of the base under a standing approval.",
	}
	// gap is what may stand between the two words: each character that Unicode 18's PropList.txt
	// gives White_Space (\s, \pZ, U+000B and U+0085) or Dash (\p{Pd}, which holds the ASCII hyphen,
	// and U+2053, U+207B, U+208B, U+2212 and U+10D6E), every format character (\p{Cf}, such as the
	// soft hyphen), and the _ and * of `REQUEST_CHANGES` and Markdown.
	gap := `[\s\x{0B}\x{85}\pZ\p{Pd}\x{2053}\x{207B}\x{208B}\x{2212}\x{10D6E}\p{Cf}_*]`
	words := regexp.MustCompile(`(?i)approv\w*|\brequest(?:s|ed|ing)?` + gap + `*(?:for` + gap + `+)?changes\b|\bchanges` + gap + `*request(?:s|ed|ing)?\b`)
	var modes []Options
	for _, review := range reviews {
		modes = append(modes, Options{Review: review}, Options{Review: review, TaskByCommand: true})
	}
	for _, options := range modes {
		mode := string(options.Review)
		backends := []string{"claude-mechanics.md", "codex-mechanics.md"}
		if options.TaskByCommand {
			mode += " by command"
		}
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			composer, err := NewFor(t.TempDir(), options)
			if err != nil {
				t.Fatal(err)
			}
			parts, err := composer.Compose(claim.RoleReviewer, false)
			if err != nil || len(parts.RolePromptPaths) != 1 {
				t.Fatalf("compose the reviewer = %q, %v; want one text", parts.RolePromptPaths, err)
			}
			body, err := os.ReadFile(parts.RolePromptPaths[0])
			if err != nil {
				t.Fatal(err)
			}
			text := string(body)
			for _, backend := range backends {
				part, err := os.ReadFile(composer.Part(backend))
				if err != nil {
					t.Fatal(err)
				}
				text += "\n" + string(part)
			}
			for _, sentence := range specOrPlanApprovals {
				text = strings.ReplaceAll(text, sentence, "[exempt]")
			}
			for _, sentence := range forwardMergeUntilB {
				text = strings.Replace(text, sentence, "[exempt]", 1)
			}
			lines := strings.Split(text, "\n")
			for _, at := range words.FindAllStringIndex(text, -1) {
				number := strings.Count(text[:at[0]], "\n")
				t.Errorf("the reviewer's text in %s mode, line %d, uses %q; want no form of approve and no request changes outside a listed sentence: %s", mode, number+1, text[at[0]:at[1]], lines[number])
			}
		})
	}
}
