package prompts

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

var manualCheckRules = []struct{ name, required string }{
	{"check scope", "Use the plan's checking assignment for the submitted work."},
	{"one term for manual checks", "Manual checks are non-CI `before_merge` checks."},
	{"tester precedence", "If both a tester and a reviewer cover the work, only the tester decides."},
	{"reviewer fallback", "If no tester covers the work, only its assigned reviewer decides, even when a tester covers other work."},
	{"joined, custom, and replacement assignments", "Use the same checking assignment rule for joined work, custom checking roles and replacement workers."},
	{"independence across joined inputs", "The checker must have written none of the implementation being checked, including the work of each producer in a join."},
	{"retained plan continues", "If neither role covers the work on a retained plan, the originally assigned checker runs the check with its negative control and records a fresh result."},
	{"independent architect fallback", "When the original assignment names the independent architect, that architect decides the check."},
	{"no extra review task", "The retained plan needs no new review task."},
	{"architect working alone", "In the architect-only experiment, the architect runs the check."},
	{"ordinary commit definition", "An ordinary commit is any commit except a two-parent merge of the pull request's destination branch into its working branch."},
	{"ordinary run and control", "On each ordinary commit that Dispatch selects, run every applicable manual check with its negative control, even when its inputs are unchanged."},
	{"newly applicable checks", "Include newly applicable checks."},
	{"producer or joiner selection", "If an agent produced or joined the work, use the exact commit in its accepted completion report."},
	{"imported or opening pull request selection", "For an opening or imported pull request with neither, use the recorded pull request binding and the plan's authorized checking assignment."},
	{"link and push do not select", "A link or push alone does not select a commit."},
	{"push alone starts no check", "A push alone starts no manual check."},
	{"restart keeps assignment", "After a restart, use the same assignment order for missing results after a destination-only merge."},
	{"restart preserves applicable saved result", "Skip a saved decision only if it still counts for this work and check definition."},
	{"restart reruns a changed check", "Run a changed check with its negative control even at the same commit."},
	{"merger's own merge", "If the merger made the merge, the merger decides."},
	{"other actor's merge", "Otherwise use the assignment for this work under “Manual checks”."},
	{"retained plan's destination merge", "When neither role covers the work on a retained plan, the independent architect named in the original instructions decides."},
	{"conflict worker range", "For each earlier result, classify its range from that result's source commit to the current head."},
	{"conflict worker route", "Use `dispatch proxy` and its socket to GET `/api/v2/repositories/<owner>/<repo>/forward-merge?base=<destination branch>&from=<source commit>&to=<current head>`. URL-encode the destination branch."},
	{"conflict worker confirmation", "Carry a pass only if the reply has `read: true` and either `base_merges_only: true` or `forward_merge_only: true`."},
	{"unconfirmed range", "A pending, unreadable or refused answer cannot carry the result."},
	{"eligibility across the whole range", "The current head must contain the source commit, and every commit outside the source and destination histories must be a two-parent merge of the destination branch into the working branch."},
	{"ordinary commit or rewritten history", "An ordinary commit in the range or a history that omits the source commit requires fresh evidence."},
	{"select the work again first", "If the producer's reported commit no longer qualifies, select the work again before running checks at the new head."},
	{"changed or uncertain inputs", "If an input changed or is uncertain, run the check with its negative control."},
	{"carry source and reason", `--carried-from <commit of that pass> --reason "<one line>"`},
	{"carry requires an eligible earlier pass", "The source must be a different current or former head of the same open or merged pull request and have a standing pass for the same check definition."},
	{"implementer cannot decide a base merge", "No other role records a result for the check at that head, and an implementer records none for its own base merge."},
	{"one result after a base merge", "At a head that is a base merge, each applicable manual check needs its own result, and one role decides it."},
	{"notice after a base merge", "A base merge alone does not restart a task, so the role that sees the new head tells the role that decides, or the architect when no one holds that role."},
}

func missingManualCheckRules(text string) []string {
	text = strings.Join(strings.Fields(text), " ")
	var missing []string
	for _, rule := range manualCheckRules {
		if !strings.Contains(text, rule.required) {
			missing = append(missing, rule.name)
		}
	}
	return missing
}

// TestEachRoleIsToldWhoDecidesAManualCheckAtABaseMerge checks the manual result rules in R27 (dispatch://INFRA-3570/spec#b-w-checks).
func TestEachRoleIsToldWhoDecidesAManualCheckAtABaseMerge(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, paths []string, err error) {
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
		for _, rule := range missingManualCheckRules(text.String()) {
			t.Errorf("missing R27 rule: %s", rule)
		}
		for _, words := range []string{"Dispatch preserves a pass across a forward merge", "forward merge of `main` can preserve a standing pass"} {
			if strings.Contains(text.String(), words) {
				t.Errorf("the prompt says %q, which treats a merge as preserving a manual result", words)
			}
		}
	}
	for _, row := range composeRows {
		t.Run(row.name, func(t *testing.T) {
			composed, err := composer.Compose(row.role, row.isRoot)
			check(t, composed.RolePromptPaths, err)
			t.Run("repository replacement", func(t *testing.T) {
				replaced, err := composer.ComposeReplaced(row.role)
				check(t, replaced.RolePromptPaths, err)
			})
		})
	}
	t.Run("producer role checking another task", func(t *testing.T) {
		check(t, composer.ComposeChecker().RolePromptPaths, nil)
	})
	path := filepath.Join(t.TempDir(), "checker.md")
	if err := os.WriteFile(path, []byte("Check the work assigned in your task.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []plan.Type{plan.TypeReview, plan.TypeTesting} {
		t.Run("custom "+string(typ), func(t *testing.T) {
			custom, err := composer.ComposeStep(typ, path)
			check(t, custom.RolePromptPaths, err)
		})
	}
}

func TestManualCheckInstructionsRejectReversedRules(t *testing.T) {
	t.Parallel()
	pod := strings.Join(strings.Fields(rolePart(t, "pod.md")), " ")
	for _, tc := range []struct{ rule, from, to string }{
		{"tester precedence", "only the tester decides", "the tester and reviewer decide"},
		{"reviewer fallback", "even when a tester covers other work", "unless a tester covers other work"},
		{"joined, custom, and replacement assignments", "the same checking assignment rule", "a different checking assignment rule"},
		{"ordinary run and control", "with its negative control", "without its negative control"},
		{"ordinary run and control", "even when its inputs are unchanged", "unless its inputs are unchanged"},
		{"conflict worker range", "For each earlier result", "For the latest earlier result only"},
		{"conflict worker confirmation", "only if the reply has", "even if the reply lacks"},
		{"eligibility across the whole range", "a two-parent merge", "a merge with any number of parents"},
		{"changed or uncertain inputs", "run the check", "reuse an earlier pass"},
		{"select the work again first", "before running checks", "after running checks"},
		{"restart preserves applicable saved result", "only if it still counts", "even if it no longer counts"},
	} {
		t.Run(tc.rule+"/"+tc.from, func(t *testing.T) {
			for _, rule := range manualCheckRules {
				if rule.name != tc.rule {
					continue
				}
				if !strings.Contains(rule.required, tc.from) || strings.Count(pod, rule.required) != 1 {
					t.Fatalf("cannot reverse %q in the shared prompt", tc.from)
				}
				reversed := strings.Replace(rule.required, tc.from, tc.to, 1)
				mutant := strings.Replace(pod, rule.required, reversed, 1)
				if missing := missingManualCheckRules(mutant); !slices.Contains(missing, tc.rule) {
					t.Errorf("accepted the reversed rule %q", reversed)
				}
				return
			}
			t.Fatalf("unknown rule %q", tc.rule)
		})
	}
}

func TestManualCheckDutiesInRoleSpecificPrompts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ role, want, forbid string }{
		{"architect", "If you are the independent architect assigned under a retained plan, decide the manual check. Keep the existing assignment without adding a review task.", ""},
		{"implementer", "Record no manual result for your submitted work.", "After an ordinary commit, record a reused result"},
		{"reviewer", "Treat an empty pull request carrier commit as ordinary and follow “Manual checks” for the selected commit.", "An empty pull request carrier commit does not require rerunning non-CI checks"},
		{"tester", "At each ordinary commit selected by Dispatch, run every applicable manual check that your task assigns to this work with its negative control.", ""},
		{"merger", "Use the conflict worker procedure in “Base merge” for each attested or accepted head.", "/forward-merge?"},
		{"merger", "If evidence is missing, tell the architect which task or check is missing and wait for it.", ""},
	} {
		text := strings.Join(strings.Fields(rolePart(t, row.role+".md")), " ")
		if !strings.Contains(text, row.want) {
			t.Errorf("%s prompt must say %q", row.role, row.want)
		}
		if row.forbid != "" && strings.Contains(text, row.forbid) {
			t.Errorf("%s prompt still says %q", row.role, row.forbid)
		}
	}
}

func TestAttestingLaunchOnlyRequestsAssignedManualChecks(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../daemon/specs.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you.") ||
		strings.Contains(text, "Run the applicable manual checks at the assigned revision.") {
		t.Error("an attesting launch must ask for manual checks only where the shared manual-check instructions assign them to the worker")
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
