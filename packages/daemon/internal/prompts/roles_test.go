package prompts

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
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

// TestEachRoleIsToldWhoDecidesAManualCheckAtABaseMerge checks the manual result rules in R27 (dispatch://INFRA-3570/spec#b-w-checks).
func TestEachRoleIsToldWhoDecidesAManualCheckAtABaseMerge(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	facts := []struct{ want, pattern string }{
		{"choose the decider for the submitted work", `(?i)assign[^.\n]*manual[^.\n]*check[^.\n]*for (?:the|their) submitted work`},
		{"only the tester decides when both roles cover the work", `(?i)\bboth\b[^.\n]*tester[^.\n]*reviewer[^.\n]*cover[^.\n]*work[^.\n]*only[^.\n]*tester[^.\n]*decides`},
		{"the assigned reviewer decides when no tester covers this work, even with a tester elsewhere", `(?i)no tester covers[^.\n]*work[^.\n]*assigned reviewer[^.\n]*decides[^.\n]*tester[^.\n]*other work`},
		{"the same assignment applies to joined work", `(?i)(?:same|this)[^.\n]*assignment[^.\n]*\bjoin(?:ed|ing)?\b`},
		{"use the checking assignment for custom roles", `(?i)(?:same|this)[^.\n]*assignment[^.\n]*custom[^.\n]*roles?`},
		{"use the same assignment for replacement workers", `(?i)(?:same|this)[^.\n]*assignment[^.\n]*replacement[^.\n]*(?:worker|checker)`},
		{"run every applicable manual check and its negative control on each ordinary commit Dispatch selects, even if inputs are unchanged", `(?i)ordinary commit[^.\n]*Dispatch selects[^.\n]*(?:each|every) applicable manual check[^.\n]*negative control[^.\n]*(?:unchanged|inputs change)`},
		{"reuse requires confirmation of two-parent merges of the destination into the work branch", `(?i)(?:carry|reuse)[^.\n]*only[^.\n]*confirm[^.\n]*two-parent merge[^.\n]*destination[^.\n]*into[^.\n]*work(?:ing)? branch`},
		{"classify the source-to-head range separately for each earlier result", `(?i)(?:each|every) earlier (?:pass|result)[^.\n]*(?:source|from)[^.\n]*(?:current|new) head`},
		{"run the check and its control on changed or uncertain inputs", `(?i)inputs?[^.\n]*chang[^.\n]*uncertain[^.\n]*run[^.\n]*check[^.\n]*negative control`},
	}
	baseMerge := []string{
		"A base merge alone does not restart a task, so the role that sees the new head tells the role that decides, or the architect when no one holds that role.",
		"At a head that is a base merge, each applicable non-CI `before_merge` check needs its own result, and one role decides it.",
		"If the merger made the merge, the merger decides.",
		`--carried-from <commit of that pass> --reason "<one line>"`,
		"No other role records a result for the check at that head, and an implementer records none for its own base merge.",
	}
	check := func(t *testing.T, text string) {
		t.Helper()
		for _, fact := range facts {
			if !regexp.MustCompile(fact.pattern).MatchString(text) {
				t.Errorf("R27 requires the prompt to say: %s", fact.want)
			}
		}
		for _, sentence := range baseMerge {
			if !strings.Contains(text, sentence) {
				t.Errorf("missing base-merge instruction %q", sentence)
			}
		}
	}
	mergerInstructions := []string{
		"If evidence is missing, tell the architect which task or check is missing and wait for it.",
		"After a base merge that you made, you decide each applicable non-CI `before_merge` check",
	}
	roleFacts := map[claim.Role]struct{ want, pattern string }{
		claim.RoleImplementer: {"leave manual check results to the assigned checker", `(?i)(?:assigned checker|role assigned)[^.\n]*decides?[^.\n]*(?:records?|result)`},
		claim.RoleTester:      {"run assigned checks with their controls at the first ordinary selected commit too", `(?i)(?:first|each|every)[^.\n]*ordinary[^.\n]*selected[^.\n]*manual check[^.\n]*negative control`},
		claim.RoleReviewer:    {"run the manual check and its control when assigned as fallback", `(?i)assigned[^.\n]*fallback[^.\n]*run[^.\n]*check[^.\n]*negative control`},
		claim.RoleArchitect:   {"assign manual checks for the submitted work", `(?i)assign[^.\n]*manual[^.\n]*check[^.\n]*submitted work`},
	}
	noOrdinaryCarry := regexp.MustCompile(`(?i)ordinary commit[^.\n]*(?:record a reused result|--carried-from)`)
	preserved := []string{"Dispatch preserves a pass across a forward merge", "forward merge of `main` can preserve a standing pass"}
	read := func(t *testing.T, paths []string, err error) string {
		t.Helper()
		if err != nil || len(paths) == 0 {
			t.Fatalf("compose = %q, %v; want prompt text", paths, err)
		}
		var text strings.Builder
		for _, path := range paths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			text.Write(body)
			text.WriteByte('\n')
		}
		return text.String()
	}
	for _, row := range composeRows {
		t.Run(row.name, func(t *testing.T) {
			composed, err := composer.Compose(row.role, row.isRoot)
			text := read(t, composed.RolePromptPaths, err)
			check(t, text)
			t.Run("repository replacement", func(t *testing.T) {
				replaced, err := composer.ComposeReplaced(row.role)
				check(t, read(t, replaced.RolePromptPaths, err))
			})
			if fact, ok := roleFacts[row.role]; ok {
				body := rolePart(t, string(row.role)+".md")
				if !regexp.MustCompile(fact.pattern).MatchString(body) {
					t.Errorf("R27 requires the %s prompt to say: %s", row.role, fact.want)
				}
				if row.role == claim.RoleImplementer && noOrdinaryCarry.MatchString(body) {
					t.Error("the implementer prompt permits carrying a result onto an ordinary commit")
				}
			}
			if row.role == claim.RoleMerger {
				for _, sentence := range mergerInstructions {
					if !strings.Contains(text, sentence) {
						t.Errorf("the merger's text lacks %q", sentence)
					}
				}
			}
			for _, words := range preserved {
				if strings.Contains(text, words) {
					t.Errorf("the %s's text says %q; want no role told that a merge of main keeps a check's pass", row.name, words)
				}
			}
		})
	}
	t.Run("custom checker", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "checker.md")
		if err := os.WriteFile(path, []byte("Check the work assigned in your task.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		custom, err := composer.ComposeStep(plan.TypeReview, path)
		check(t, read(t, custom.RolePromptPaths, err))
	})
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
