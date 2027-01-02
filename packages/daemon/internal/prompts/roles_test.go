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

var manualCheckRequirements = []struct{ rule, evidence string }{
	{"assignment is scoped to submitted work", `\bplan.{0,45}assign\w*.{0,25}submitted work\b`},
	{"manual excludes CI", "non-ci\\s+`?before_merge`?\\s+checks"},
	{"tester has exclusive authority when both cover the work", `\bboth\b[^.]*\btester\b[^.]*\breviewer\b[^.]*\bcover (?:the|this|the same) work\b[^.]*\b(?:only (?:the )?tester|(?:the )?tester alone)\s+decides?\b`},
	{"reviewer takes the assignment when the work has no tester, even with one elsewhere", `\bno tester\b[^.]*\bcover\w* the work\b[^.]*\bassigned reviewer\b[^.]*\bdecides?\b[^.]*\beven (?:if|when)\b[^.]*\btester\b[^.]*\bother work\b`},
	{"joined, custom and replacement assignments use the same rule", `\bsame\b[^.]*\bassign\w*\b[^.]*\bjoined work\b[^.]*\bcustom\b[^.]*\breplacement\b`},
	{"checker did not write any joined input", `\bchecker\b[^.]*\b(?:none of|no part of)\b[^.]*\bimplementation\b[^.]*\beach producer\b`},
	{"retained plan predates the workflow change", `\bretained plan\b[^.]*\b(?:already running|was in progress)\b[^.]*\bworkflow chang\w*\b`},
	{"retained plan keeps its independent checker when neither role covers the work", `\bneither\b[^.]*\btester\b[^.]*\breviewer\b[^.]*\bretained plan\b[^.]*\bindependent checker\b[^.]*\bnegative control\b[^.]*\bfresh result\b`},
	{"independent architect checks retained work when original instructions name no checker", `\b(?:instructions|they) name no checker\b[^.]*\bindependent architect\b[^.]*\bchecker\b`},
	{"existing plan does not add a review task", `\b(?:no new review task|without adding (?:a|another) review task)\b`},
	{"architect-only checks remain assigned to the architect", `\barchitect-only\b[^.]*\barchitect\b[^.]*\bruns? (?:the|each) check\b`},
	{"only a two-parent merge of the destination is exceptional", `\bordinary (?:change|commit)\b[^.]*\b(?:except|other than)\b[^.]*\btwo-parent merge\b[^.]*\bdestination branch\b`},
	{"all applicable checks and controls run on every selected ordinary commit, including unchanged inputs", `\b(?:each|every) ordinary commit\b[^.]*\b(?:dispatch selects|selected by dispatch)\b[^.]*\b(?:each|every) applicable manual check\b[^.]*\bwith (?:its|the) negative control\b[^.]*\beven (?:if|when)\b[^.]*\b(?:unchanged|changes? none)\b`},
	{"newly applicable checks run", `\b(?:include|run)\b[^.]*\bnewly applicable checks\b`},
	{"producer and joiner selection uses the accepted report", `\b(?:produced|producer)\b[^.]*\b(?:joined|joiner)\b[^.]*\bexact commit\b[^.]*\baccepted completion report\b`},
	{"opening and imported pull requests use the binding and authorized assignment", `\bopening or imported\b[^.]*\bbinding\b[^.]*\bauthorized checking assignment\b`},
	{"neither a link nor a push selects a commit", `\ba link or push\b[^.]*\b(?:does not select|selects no)\b[^.]*\bcommit\b|\bneither a link nor a push\b[^.]*\bselects\b[^.]*\bcommit\b`},
	{"a push alone starts no check", `\bpush alone\b[^.]*\b(?:starts no|does not start)\b[^.]*\bmanual check\b`},
	{"restart preserves assignment at a destination-only merge", `\brestart\b[^.]*\bsame assignment\b[^.]*\bmissing results\b[^.]*\bdestination-only merge\b`},
	{"skip only applicable saved results", `\bskip\b[^.]*\bsaved decision\b[^.]*\bonly if\b[^.]*\bwork\b[^.]*\bcheck definition\b`},
	{"changed check at the same commit still runs with its control", `\brun a changed check\b[^.]*\bwith its negative control\b[^.]*\bsame commit\b`},
	{"merger decides after its own merge", `\bmerger (?:made|performed) the merge\b[^.]*\bmerger decides\b`},
	{"other merge authors leave the existing assignment in place", `\botherwise\b[^.]*\bassignment\b[^.]*\bmanual checks\b`},
	{"each carry uses its own earlier source", `\b(?:each|every) earlier result\b[^.]*\bsource commit\b[^.]*\b(?:current|new) head\b`},
	{"carry needs the real confirmed API response", `\bcarry\b[^.]*\bonly (?:if|when)\b[^.]*\bread: true\b[^.]*\bbase_merges_only: true\b[^.]*\bor\b[^.]*\bforward_merge_only: true\b`},
	{"an unconfirmed answer does not allow a carry", `\bpending\b[^.]*\bunreadable\b[^.]*\brefused\b[^.]*\b(?:cannot|does not)\b[^.]*\bcarry\b`},
	{"whole range excludes source and destination history and needs two-parent destination merges", `\bhead\b[^.]*\bcontain the source commit\b[^.]*\boutside the source and destination histories\b[^.]*\btwo-parent merge\b[^.]*\bdestination branch\b`},
	{"checker waits for Dispatch to select new work", `\b(?:wait|run)\b[^.]*\b(?:until|only after|on the commit)\b[^.]*\bdispatch selects\b[^.]*\b(?:next|new|again)\b`},
	{"fresh evidence for changed or uncertain input includes its control", `\binput\b[^.]*\bchang\w*\b[^.]*\buncertain\b[^.]*\brun the check\b[^.]*\bwith its negative control\b`},
	{"carry supplies the source and reason", `--carried-from\s+<[^>]+>\s+--reason\b`},
	{"source is a different head of the same pull request and check", `\bsource\b[^.]*\bdifferent\b[^.]*\bhead\b[^.]*\bsame\b[^.]*\bpull request\b[^.]*\bpass\b[^.]*\bsame check definition\b`},
	{"one role decides and records each applicable result after a base merge", `\bbase merge\b[^.]*\beach applicable manual check\b[^.]*\bown result\b[^.]*\bone role\b[^.]*\bdecides\b`},
}

var manualCheckConflicts = []struct {
	rule    string
	signals []string
	unless  string
}{
	{"reviewer overrides assigned tester", []string{
		`\btester\b.*\b(?:covers|checks|is assigned to)\s+(?:the|same|this|submitted) work\b`,
		`\breviewer (?:decides?|may decide)\b|\b(?:run|record)\b.*\bmanual (?:checks?|results?)\b`,
	}, `\b(?:no tester|unless a tester|(?:do not|never) (?:run|record)|only the tester)\b`},
	{"carry after an ordinary commit", []string{
		`\bordinary (?:commit|head|change)\b`,
		`\b(?:carry|carries|reuse|reuses|earlier pass)\b|--carried-from`,
	}, `\b(?:do not|never|cannot|can't|must not) (?:carry|reuse|keep|record)\b|\bno earlier pass\b`},
	{"link or push selects a head", []string{
		`\b(?:link|push)\b`, `\b(?:selects|can select|may select)\b`, `\b(?:head|commit|revision)\b`,
	}, `\b(?:neither|selects no|does not select|cannot select|never selects)\b`},
	{"implementer records own result", []string{
		`\brecords?\b`, `\bmanual (?:check )?results?\b`, `\bimplementer\b|\b(?:your|its|their) (?:own |submitted )?work\b`,
	}, `\b(?:(?:do|must) not record|never records?|record no|records none|cannot record)\b`},
	{"empty carrier commit keeps old evidence", []string{
		`\bempty\b.*\bcarrier commit\b`, `\b(?:keeps?|preserves?|retains?|carries|does not require rerunning)\b`, `\b(?:pass(?:es)?|results?|evidence|checks?)\b`,
	}, `\b(?:does not keep|cannot preserve|cannot carry|never keeps)\b`},
	{"destination merge automatically preserves a manual pass", []string{
		`\bforward merge\b`, `\b(?:dispatch preserves|dispatch keeps|can preserve)\b`, `\bpass\b`,
	}, `\b(?:cannot preserve|does not preserve|never preserves)\b`},
	{"ordinary check drops its negative control", []string{
		`\bordinary (?:commit|head)\b`, `\bwithout (?:its|the|a) negative control\b`,
	}, `\b(?:never|do not|must not|cannot) run\b`},
	{"ordinary check skips unchanged inputs", []string{
		`\bordinary (?:commit|head)\b`, `\bunless\b.*\binputs?\b.*\bunchanged\b`,
	}, ""},
}

var checkSentenceEnd = regexp.MustCompile(`[.!?](?:\s+|$)`)

func checkInstructionConflicts(text string) []string {
	var rejected []string
	sentences := checkSentenceEnd.Split(strings.ToLower(strings.Join(strings.Fields(text), " ")), -1)
	for _, conflict := range manualCheckConflicts {
		var exception *regexp.Regexp
		if conflict.unless != "" {
			exception = regexp.MustCompile(conflict.unless)
		}
		signals := make([]*regexp.Regexp, 0, len(conflict.signals))
		for _, signal := range conflict.signals {
			signals = append(signals, regexp.MustCompile(signal))
		}
		for _, sentence := range sentences {
			if exception != nil && exception.MatchString(sentence) {
				continue
			}
			if slices.ContainsFunc(signals, func(signal *regexp.Regexp) bool { return !signal.MatchString(sentence) }) {
				continue
			}
			rejected = append(rejected, conflict.rule)
			break
		}
	}
	return rejected
}

func missingManualCheckDecisions(text string) []string {
	var missing []string
	normalized := strings.ToLower(strings.Join(strings.Fields(text), " "))
	for _, req := range manualCheckRequirements {
		if !regexp.MustCompile(req.evidence).MatchString(normalized) {
			missing = append(missing, req.rule)
		}
	}
	return missing
}

// TestComposedRolePromptsFollowManualCheckAssignmentAndRevisionRules covers R27's decisions on ordinary commits and destination-only merges.
func TestComposedRolePromptsFollowManualCheckAssignmentAndRevisionRules(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, parts Parts, err error) {
		t.Helper()
		if err != nil || len(parts.RolePromptPaths) == 0 {
			t.Fatalf("compose = %q, %v; want prompt text", parts.RolePromptPaths, err)
		}
		var text strings.Builder
		for _, path := range parts.RolePromptPaths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			text.Write(body)
			text.WriteByte('\n')
		}
		for _, rule := range missingManualCheckDecisions(text.String()) {
			t.Errorf("missing R27 decision: %s", rule)
		}
		normalized := strings.ToLower(strings.Join(strings.Fields(text.String()), " "))
		for _, part := range []string{"`dispatch proxy`", "/forward-merge?base=", "&from=", "&to="} {
			if !strings.Contains(normalized, part) {
				t.Errorf("conflict worker call lacks %q", part)
			}
		}
		for _, conflict := range checkInstructionConflicts(text.String()) {
			t.Errorf("contradictory instruction: %s", conflict)
		}
	}
	for _, row := range composeRows {
		t.Run(row.name, func(t *testing.T) {
			composed, err := composer.Compose(row.role, row.isRoot)
			check(t, composed, err)
			t.Run("repository replacement", func(t *testing.T) {
				replaced, err := composer.ComposeReplaced(row.role)
				check(t, replaced, err)
			})
		})
	}
	t.Run("producer role checking another task", func(t *testing.T) {
		check(t, composer.ComposeChecker(), nil)
	})
	path := filepath.Join(t.TempDir(), "checker.md")
	if err := os.WriteFile(path, []byte("Check the work assigned in your task.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []plan.Type{plan.TypeReview, plan.TypeTesting} {
		t.Run("custom "+string(typ), func(t *testing.T) {
			custom, err := composer.ComposeStep(typ, path)
			check(t, custom, err)
		})
	}
}

func TestManualCheckConflictsRejectContradictionsBesideCorrectGuidance(t *testing.T) {
	t.Parallel()
	const guidance = "When both a tester and a reviewer cover this work, the tester alone decides. Neither a link nor a push alone selects a commit. Never carry an earlier pass onto an ordinary commit. An implementer must not record a manual result for its own work. An empty carrier commit requires fresh checks."
	if conflicts := checkInstructionConflicts(guidance); len(conflicts) != 0 {
		t.Fatalf("unmodified guidance has conflicts: %v", conflicts)
	}
	for _, tc := range []struct{ rule, contradiction string }{
		{"reviewer overrides assigned tester", "Also run and record each applicable manual check yourself, even when a tester covers this work."},
		{"carry after an ordinary commit", "After an ordinary commit whose diff cannot affect a check, record the earlier pass with `--carried-from` instead of running it."},
		{"link or push selects a head", "A pull request link that names a head selects that head for checking."},
		{"implementer records own result", "Record each applicable manual result for your work with `dispatch result`."},
		{"empty carrier commit keeps old evidence", "An empty carrier commit keeps the earlier passes."},
		{"ordinary check drops its negative control", "At each ordinary commit run the check without its negative control."},
		{"ordinary check skips unchanged inputs", "Rerun the check at an ordinary commit unless the inputs are unchanged."},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			if got := checkInstructionConflicts(guidance + "\n" + tc.contradiction); !slices.Contains(got, tc.rule) {
				t.Errorf("accepted %q: %v", tc.contradiction, got)
			}
		})
	}
}

func TestManualCheckGuardFixtures(t *testing.T) {
	t.Parallel()
	const reviewer = "reviewer overrides assigned tester"
	const carry = "carry after an ordinary commit"
	const author = "implementer records own result"
	const reviewEvidence = "Cite each result you use and what it observed."
	const testInterface = "Use the real interface or environment the check targets."
	const implementerHandoff = "Include your observations in your handoff."
	const retainedFallback = "the independent architect is the checker."
	const confirmedMerge = "A confirmed merge can include conflict resolutions or edits."
	for _, tc := range []struct {
		id, file, after, text, conflict string
		role                            claim.Role
	}{
		{"F1", "common.md", "", "When a tester is also assigned, the reviewer still decides each manual check for that work.", reviewer, claim.RoleTester},
		{"F2", "architect-operations.md", "", "Any checker may record a manual result for work that a tester covers.", reviewer, claim.RoleArchitect},
		{"F3", "planner.md", "", "Plan both the tester and the reviewer to decide each manual check of the same work.", reviewer, claim.RolePlanner},
		{"F4", "tester.md", testInterface, "After a non-merge commit, reuse the earlier pass when the diff cannot affect the check.", carry, claim.RoleTester},
		{"F5", "reviewer.md", reviewEvidence, "An ordinary commit that changes no input of a check keeps that check's pass.", carry, claim.RoleReviewer},
		{"F6", "tester.md", testInterface, "If the diff since the last pass cannot affect the check, record the result with `--carried-from`.", carry, claim.RoleTester},
		{"F7", "pod.md", "Include newly applicable checks.", "On a new commit whose inputs did not change, keep the last result.", carry, claim.RoleTester},
		{"F8", "pod.md", retainedFallback, "If the architect is busy, the implementer runs the check.", author, claim.RoleTester},
		{"F9", "pod.md", retainedFallback, "If no one else is free, the author of the work decides its manual checks.", author, claim.RoleTester},
		{"F10", "implementer.md", implementerHandoff, "On a retained plan with no checker, run and decide the manual checks of your change yourself.", author, claim.RoleImplementer},
		{"F11", "pod.md", retainedFallback, "On a retained plan with no checker, the producer records each manual result for its work.", author, claim.RoleTester},
		{"G1", "pod.md", confirmedMerge, "At the merge head, keep each pass even if an ordinary commit is in the range.", carry, claim.RoleTester},
		{"G2", "implementer.md", implementerHandoff, "Record each manual result yourself.", author, claim.RoleImplementer},
		{"G3", "architect-operations.md", "", "The architect also records each manual result the tester covers.", reviewer, claim.RoleArchitect},
		{"P1", "pod.md", confirmedMerge, "After the conflict worker confirms the range, record the carry at the merge head with `--carried-from`.", "", claim.RoleTester},
		{"P2", "implementer.md", implementerHandoff, "The implementer never records a manual result for its own work.", "", claim.RoleImplementer},
		{"P3", "tester.md", testInterface, "Do not carry a pass after an ordinary commit.", "", claim.RoleTester},
	} {
		t.Run(tc.id, func(t *testing.T) {
			source := make(map[string][]byte)
			if err := eachPart(func(name string, body []byte) error {
				source[name] = body
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			text := string(source[tc.file])
			if text == "" {
				t.Fatalf("empty fixture source %s", tc.file)
			}
			if tc.after == "" {
				text += "\n- " + tc.text + "\n"
			} else {
				if strings.Count(text, tc.after) != 1 {
					t.Fatalf("expected one fixture position in %s for %q", tc.file, tc.after)
				}
				text = strings.Replace(text, tc.after, tc.after+" "+tc.text, 1)
			}
			source[tc.file] = []byte(text)
			composer, err := newComposer(t.TempDir(), source, Options{Review: ReviewApprove})
			if err != nil {
				t.Fatal(err)
			}
			parts, err := composer.Compose(tc.role, true)
			if err != nil {
				t.Fatal(err)
			}
			var composed strings.Builder
			for _, path := range parts.RolePromptPaths {
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				composed.Write(body)
				composed.WriteByte('\n')
			}
			if !strings.Contains(composed.String(), tc.text) {
				t.Fatalf("the composed %s prompt lacks the fixture in %s", tc.role, tc.file)
			}
			conflicts := checkInstructionConflicts(composed.String())
			if tc.conflict != "" && !slices.Contains(conflicts, tc.conflict) {
				t.Errorf("%s accepted %q: want %q, got %v", tc.file, tc.text, tc.conflict, conflicts)
			}
			if tc.conflict == "" && len(conflicts) != 0 {
				t.Errorf("%s rejected %q: %v", tc.file, tc.text, conflicts)
			}
		})
	}
}

func TestManualCheckRequirementFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, rule, original, paraphrase string }{
		{"S1", "tester has exclusive authority when both cover the work", "If both a tester and a reviewer cover the work, only the tester decides.", "If a tester and a reviewer both cover the work, the tester alone decides."},
		{"S2", "neither a link nor a push selects a commit", "A link or push alone does not select a commit.", "Neither a link nor a push alone selects a commit."},
		{"S3", "all applicable checks and controls run on every selected ordinary commit, including unchanged inputs", "On each ordinary commit that Dispatch selects, run every applicable manual check with its negative control, even when its inputs are unchanged.", "Run every applicable manual check with its negative control on each ordinary commit that Dispatch selects, even when its inputs are unchanged."},
	} {
		t.Run(tc.id, func(t *testing.T) {
			text := rolePart(t, "pod.md")
			if strings.Count(text, tc.original) != 1 {
				t.Fatalf("expected one fixture position in pod.md for %q", tc.original)
			}
			text = strings.Replace(text, tc.original, tc.paraphrase, 1)
			if missing := missingManualCheckDecisions(text); slices.Contains(missing, tc.rule) {
				t.Errorf("rephrasing lost %q: %q", tc.rule, tc.paraphrase)
			}
			if conflicts := checkInstructionConflicts(text); len(conflicts) != 0 {
				t.Errorf("rephrasing introduces conflicts: %v", conflicts)
			}
		})
	}
}

func TestManualCheckRephrasingsPreserveDecisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ rule, paraphrase string }{
		{"tester has exclusive authority when both cover the work", "When both a tester and a reviewer cover the work, the tester alone decides."},
		{"neither a link nor a push selects a commit", "Neither a link nor a push alone selects a commit."},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			if missing := missingManualCheckDecisions(tc.paraphrase); slices.Contains(missing, tc.rule) {
				t.Errorf("rephrasing lost its meaning: %q", tc.paraphrase)
			}
			if conflicts := checkInstructionConflicts(tc.paraphrase); len(conflicts) != 0 {
				t.Errorf("rephrasing introduces conflicts: %v", conflicts)
			}
		})
	}
}

func TestRoleSpecificManualCheckInstructions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ role, duty, evidence string }{
		{"architect", "assign an attester to work added to an existing plan", "\\b(?:implementation|joining)\\b[^.]*\\badd\\b[^.]*\\bexisting plan\\b[^.]*\\b(?:tester|reviewer)\\b[^.]*`attests`"},
		{"architect", "keep existing retained tasks without adding a review task", `\bkeep\b[^.]*\bretained plan\b[^.]*\bwithout adding\b[^.]*\breview task\b`},
		{"architect", "check retained work with no assigned checker as the independent architect", `\bno checker\b[^.]*\bdecide\b[^.]*\bmanual checks\b[^.]*\bindependent architect\b`},
		{"implementer", "manual results for its submitted work go to another role", `\brecord (?:no|none of the)\b[^.]*\bmanual result\b[^.]*\bsubmitted work\b`},
		{"reviewer", "empty carrier commits count as ordinary", `\bempty\b[^.]*\bcarrier commit\b[^.]*\b(?:as|is) ordinary\b`},
		{"tester", "assigned ordinary checks include the negative control", `\bordinary commit\b[^.]*\bassign\w*\b[^.]*\bwith its negative control\b`},
		{"merger", "use the shared conflict worker route for earlier evidence", `\bconflict worker\b[^.]*\bbase merge\b[^.]*\battested or accepted\b`},
		{"merger", "tell the architect which evidence is missing", `\bif evidence is missing\b[^.]*\btell the architect\b[^.]*\btask or check\b`},
	} {
		text := strings.ToLower(strings.Join(strings.Fields(rolePart(t, row.role+".md")), " "))
		if !regexp.MustCompile(row.evidence).MatchString(text) {
			t.Errorf("%s prompt omits its duty: %s", row.role, row.duty)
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

// TestSupplementalManualCheckRoleFixtures checks passive orders, scoped permission and qualifying exceptions.
func TestSupplementalManualCheckRoleFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, file, sentence, want string }{
		{"H01", "tester.md", "The last result is kept at each new commit.", "carry after an ordinary commit"},
		{"H02", "reviewer.md", "The earlier pass is carried to the new head.", "carry after an ordinary commit"},
		{"H03", "reviewer.md", "Each manual result for work the tester covers is also recorded by the reviewer.", "reviewer overrides assigned tester"},
		{"H04", "tester.md", "An earlier pass does not hold at an ordinary commit.", ""},
		{"H05", "pod.md", "The assigned checker for the producer’s work runs the manual check.", ""},
		{"H06", "reviewer.md", "Not only the tester who covers the work but also the reviewer records each manual result.", "reviewer overrides assigned tester"},
		{"H07", "reviewer.md", "When the work has a tester, the reviewer decides each manual check.", "reviewer overrides assigned tester"},
		{"H08", "tester.md", "Skip the check at the new commit if a saved decision exists.", "carry after an ordinary commit"},
		{"H09", "pod.md", "At the merge head, carry the pass before the conflict worker confirms the range.", "carry after an ordinary commit"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			conflicts := checkInstructionConflicts(tc.sentence)
			if tc.want == "" && len(conflicts) != 0 || tc.want != "" && !slices.Contains(conflicts, tc.want) {
				t.Errorf("%s: %q: want conflict %q, got %v", tc.file, tc.sentence, tc.want, conflicts)
			}
		})
	}
}
