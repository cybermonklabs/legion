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

// v-rerun-checks-candidate, the role instructions: at a pull request head that is a merge of its
// base, each applicable manual before_merge check needs its own result, and the composed text of
// every role, and the text a repository role in mode replace keeps, says which one role decides:
// the merger after a merge it made, else the tester, else the reviewer where the issue has no
// tester, else the architect. The implementer decides none. The role that sees the new head tells
// the decider, or the architect when no one holds that role, and the merger tells the architect
// which check is missing. The decider runs the check or records why the earlier pass still holds
// with dispatch result --carried-from. No role is told that a merge of main keeps a check's pass.
func TestEachRoleIsToldWhoDecidesAManualCheckAtABaseMerge(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pod := []string{
		"A base merge alone does not restart a task, so the role that sees the new head tells the role that decides, or the architect when no one holds that role.",
		"At a head that is a base merge, each applicable non-CI `before_merge` check needs its own result, and one role decides it.",
		"If the merger made the merge, the merger decides.",
		"If anyone else made it, such as an implementer, another agent, a merge train or bot, or a person, the tester decides.",
		"In that case, if the issue has no tester, the reviewer decides, and if the plan names neither, the architect decides.",
		"Then it runs the check and records the result, or it records why the pass still holds with `dispatch result --issue <issue> --check <id> --commit <merge head> --carried-from <commit of that pass> --reason \"<one line>\"`.",
		"No other role records a result for the check at that head, and an implementer records none for its own base merge.",
	}
	own := map[claim.Role][]string{
		claim.RoleMerger: {
			"If evidence is missing, tell the architect which task or check is missing and wait for it.",
			"After a base merge that you made, you decide each applicable non-CI `before_merge` check at the merge head, as “Base merge” in “In an issue's pod” says.",
		},
		claim.RoleImplementer: {
			"except at a head that is a base merge: there you record none, whoever made the merge, and “Base merge” in “In an issue's pod” says who decides.",
		},
		claim.RoleTester: {
			"At a head that is a base merge, “Base merge” in “In an issue's pod” says who decides each such check and how.",
		},
		claim.RoleReviewer: {
			"At a head that is a base merge, “Base merge” in “In an issue's pod”, not the two points above, says who decides each such check and how. Record a result for it only when that part names you.",
		},
		claim.RoleArchitect: {
			"says who decides each such check: you, where the plan names neither a tester nor a reviewer and the merger did not make the merge. Otherwise get the role that it names to record the missing result.",
		},
	}
	preserved := []string{"Dispatch preserves a pass across a forward merge", "forward merge of `main` can preserve a standing pass"}
	read := func(t *testing.T, paths []string, err error) string {
		t.Helper()
		if err != nil || len(paths) != 1 {
			t.Fatalf("compose = %q, %v; want one text", paths, err)
		}
		body, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, row := range composeRows {
		t.Run(row.name, func(t *testing.T) {
			composed, err := composer.Compose(row.role, row.isRoot)
			text := read(t, composed.RolePromptPaths, err)
			replaced, err := composer.ComposeReplaced(row.role)
			kept := read(t, replaced.RolePromptPaths, err)
			for _, sentence := range pod {
				if !strings.Contains(text, sentence) || !strings.Contains(kept, sentence) {
					t.Errorf("the %s's text, or the text its replaced role keeps, lacks %q", row.name, sentence)
				}
			}
			for _, sentence := range own[row.role] {
				if !strings.Contains(text, sentence) {
					t.Errorf("the %s's text lacks %q", row.name, sentence)
				}
			}
			for _, words := range preserved {
				if strings.Contains(text, words) {
					t.Errorf("the %s's text says %q; want no role told that a merge of main keeps a check's pass", row.name, words)
				}
			}
		})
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

// v-merge: a task without a change opens no pull request. The implementer opens its task's pull
// request itself, so the implementer's composed text, for an agent in either form of task, tells it
// to report a task with no changes without opening a pull request, and no sentence of that text
// about a task with no changes tells it to open one.
func TestTheImplementerOpensNoPullRequestForATaskWithNoChanges(t *testing.T) {
	t.Parallel()
	sentences := regexp.MustCompile(`[^.\n]+`)
	noChange := regexp.MustCompile(`(?i)\bno changes?\b|\bwithout (?:a |any )?changes?\b`)
	noPull := regexp.MustCompile(`(?i)\bwithout opening a pull request\b|\bno pull request\b`)
	openPull := regexp.MustCompile(`(?i)\b(?:open|create|reuse)\w*\b.*\bpull request\b`)
	for _, options := range []Options{{Review: ReviewApprove}, {Review: ReviewApprove, TaskByCommand: true}} {
		composer, err := NewFor(t.TempDir(), options)
		if err != nil {
			t.Fatal(err)
		}
		composed, err := composer.Compose(claim.RoleImplementer, false)
		if err != nil || len(composed.RolePromptPaths) != 1 {
			t.Fatalf("compose the implementer = %q, %v; want one text", composed.RolePromptPaths, err)
		}
		body, err := os.ReadFile(composed.RolePromptPaths[0])
		if err != nil {
			t.Fatal(err)
		}
		told := false
		for _, sentence := range sentences.FindAllString(string(body), -1) {
			switch {
			case !noChange.MatchString(sentence):
			case noPull.MatchString(sentence):
				told = true
			case openPull.MatchString(sentence):
				t.Errorf("the implementer's text (task by command: %t) says %q, which has it open a pull request for a task with no changes; want none opened", options.TaskByCommand, strings.TrimSpace(sentence))
			}
		}
		if !told {
			t.Errorf("the implementer's text (task by command: %t) does not tell it to report a task with no changes without opening a pull request", options.TaskByCommand)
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
			// The composer of a task by command writes the Claude Code part alone.
			mode += " by command"
			backends = backends[:1]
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
