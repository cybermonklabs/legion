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

var manualCheckRequirements = []struct {
	rule  string
	parts []string
}{
	{"assignment is scoped to submitted work", []string{`\bplan\b`, `\bassign\w*\b`, `\bsubmitted work\b`}},
	{"manual excludes CI", []string{"non-ci\\s+`?before_merge`?\\s+checks"}},
	{"tester has exclusive authority when both cover the work", []string{`\bboth\b`, `\btester\b`, `\breviewer\b`, `\bcover (?:the|this|the same) work\b`, `\b(?:only (?:the )?tester|(?:the )?tester alone)\s+decides?\b`}},
	{"reviewer takes the assignment when the work has no tester, even with one elsewhere", []string{`\bno tester\b`, `\bcover\w* the work\b`, `\bassigned reviewer\b`, `\bdecides?\b`, `\beven (?:if|when)\b`, `\btester\b`, `\bother work\b`}},
	{"joined, custom and replacement assignments use the same rule", []string{`\bsame\b`, `\bassign\w*\b`, `\bjoined work\b`, `\bcustom\b`, `\breplacement\b`}},
	{"checker did not write any joined input", []string{`\bchecker\b`, `\b(?:none of|no part of)\b`, `\bimplementation\b`, `\beach producer\b`}},
	{"retained plan predates the workflow change", []string{`\bretained plan\b`, `\b(?:already running|was in progress)\b`, `\bworkflow chang\w*\b`}},
	{"retained plan keeps its independent checker when neither role covers the work", []string{`\bneither\b`, `\btester\b`, `\breviewer\b`, `\bretained plan\b`, `\bindependent checker\b`, `\bnegative control\b`, `\bfresh result\b`}},
	{"independent architect checks retained work when original instructions name no checker", []string{`\b(?:instructions|they) name no checker\b`, `\bindependent architect\b`, `\bchecker\b`}},
	{"existing plan does not add a review task", []string{`\b(?:no new review task|without adding (?:a|another) review task)\b`}},
	{"architect-only checks remain assigned to the architect", []string{`\barchitect-only\b`, `\barchitect\b`, `\bruns? (?:the|each) check\b`}},
	{"only a two-parent merge of the destination is exceptional", []string{`\bordinary (?:change|commit)\b`, `\b(?:except|other than)\b`, `\btwo-parent merge\b`, `\bdestination branch\b`}},
	{"all applicable checks and controls run on every selected ordinary commit, including unchanged inputs", []string{`\b(?:each|every) ordinary commit\b`, `\b(?:dispatch selects|selected by dispatch)\b`, `\b(?:each|every) applicable manual check\b`, `\bwith (?:its|the) negative control\b`, `\beven (?:if|when)\b`, `\b(?:unchanged|changes? none)\b`}},
	{"newly applicable checks run", []string{`\b(?:include|run)\b`, `\bnewly applicable checks\b`}},
	{"producer and joiner selection uses the accepted report", []string{`\b(?:produced|producer)\b`, `\b(?:joined|joiner)\b`, `\bexact commit\b`, `\baccepted completion report\b`}},
	{"opening and imported pull requests use the binding and authorized assignment", []string{`\bopening or imported\b`, `\bbinding\b`, `\bauthorized checking assignment\b`}},
	{"neither a link nor a push selects a commit", []string{`\ba link or push\b[^.]*\b(?:does not select|selects no)\b[^.]*\bcommit\b|\bneither a link nor a push\b[^.]*\bselects\b[^.]*\bcommit\b`}},
	{"a push alone starts no check", []string{`\bpush alone\b`, `\b(?:starts no|does not start)\b`, `\bmanual check\b`}},
	{"restart preserves assignment at a destination-only merge", []string{`\brestart\b`, `\bsame assignment\b`, `\bmissing results\b`, `\bdestination-only merge\b`}},
	{"skip only applicable saved results", []string{`\bskip\b`, `\bsaved decision\b`, `\bonly if\b`, `\bwork\b`, `\bcheck definition\b`}},
	{"changed check at the same commit still runs with its control", []string{`\brun a changed check\b`, `\bwith its negative control\b`, `\bsame commit\b`}},
	{"merger decides after its own merge", []string{`\bmerger (?:made|performed) the merge\b`, `\bmerger decides\b`}},
	{"other merge authors leave the existing assignment in place", []string{`\botherwise\b`, `\bassignment\b`, `\bmanual checks\b`}},
	{"each carry uses its own earlier source", []string{`\b(?:each|every) earlier result\b`, `\bsource commit\b`, `\b(?:current|new) head\b`}},
	{"carry needs the real confirmed API response", []string{`\bcarry\b`, `\bonly (?:if|when)\b`, `\bread: true\b`, `\bbase_merges_only: true\b`, `\bor\b`, `\bforward_merge_only: true\b`}},
	{"an unconfirmed answer does not allow a carry", []string{`\bpending\b`, `\bunreadable\b`, `\brefused\b`, `\b(?:cannot|does not)\b`, `\bcarry\b`}},
	{"whole range excludes source and destination history and needs two-parent destination merges", []string{`\bhead\b`, `\bcontain the source commit\b`, `\boutside the source and destination histories\b`, `\btwo-parent merge\b`, `\bdestination branch\b`}},
	{"checker waits for Dispatch to select new work", []string{`\b(?:wait|run)\b`, `\b(?:until|only after|on the commit)\b`, `\bdispatch selects\b`, `\b(?:next|new|again)\b`}},
	{"fresh evidence for changed or uncertain input includes its control", []string{`\binput\b`, `\bchang\w*\b`, `\buncertain\b`, `\brun the check\b`, `\bwith its negative control\b`}},
	{"carry supplies the source and reason", []string{`--carried-from\s+<[^>]+>\s+--reason\b`}},
	{"source is a different head of the same pull request and check", []string{`\bsource\b`, `\bdifferent\b`, `\bhead\b`, `\bsame\b`, `\bpull request\b`, `\bpass\b`, `\bsame check definition\b`}},
	{"one role decides and records each applicable result after a base merge", []string{`\bbase merge\b`, `\beach applicable manual check\b`, `\bown result\b`, `\bone role\b`, `\bdecides\b`}},
}

const (
	checkerConflict = "reviewer overrides assigned tester"
	carryConflict   = "carry without the confirmed base-merge scope"
	authorConflict  = "author runs, decides or records its own check"
	checkerSubject  = `(?:reviewers?|(?:any|every) checker|you|both|architects?|custom checking roles?|replacement (?:workers?|checkers?)|mergers?)`
	checkVerb       = `(?:run|runs|ran|running|rerun|reruns|reran|rerunning|decide|decides|decided|deciding|record|records|recorded|recording)`
	carryVerb       = `(?:carry|carries|carried|reuse|reuses|reused|keep|keeps|kept|preserve|preserves|preserved)`
	authorSubject   = `(?:implementers?|authors?|producers?|joiners?|agent that wrote)`
)

var (
	checkSentenceEnd        = regexp.MustCompile(`[.!?](?:\s+|$)`)
	checkListItem           = regexp.MustCompile(`(?m)^[\t ]*(?:[-*+]|\d+[.)])[\t ]+`)
	checkProse              = strings.NewReplacer("**", "", "_", "", "‘", "'", "’", "'")
	checkQuotedText         = regexp.MustCompile(`“([^”]+)”`)
	checkNegation           = regexp.MustCompile(`\b(?:never|no longer|do not|does not|is not|are not|was not|were not|cannot|must not|may not|nobody|no other role)(?:\s+\w+)?\s+$`)
	checkNegatedObject      = regexp.MustCompile(`^\s+(?:no|none)\b`)
	checkObjectQuantity     = regexp.MustCompile(`^\s+no (?:more|fewer) than\b`)
	manualCheckVerb         = regexp.MustCompile(`\b` + checkVerb + `\b`)
	checkCarryVerb          = regexp.MustCompile(`\b` + carryVerb + `\b`)
	checkCarryObject        = regexp.MustCompile(`\b(?:passes|pass|results?|decisions?)\b`)
	checkStandingVerb       = regexp.MustCompile(`\b(?:stands?|counts?|holds?)\b`)
	checkEarlierEvidence    = regexp.MustCompile(`\b(?:earlier|last|old) (?:passes|pass|results?)\b`)
	checkSkipVerb           = regexp.MustCompile(`\b(?:skip|skips|skipped|skipping)\b`)
	checkSkipSaved          = regexp.MustCompile(`^\s+(?:(?:the|an?|this|that|rerunning|running)\s+)*(?:manual )?checks?\b.*\bsaved decision\b`)
	checkCarryNoun          = regexp.MustCompile(`\ba carry\b`)
	checkCarryScope         = regexp.MustCompile(`\b(?:commits?|heads?|changes?|push(?:es)?)\b|--carried-from`)
	checkCarryRefusal       = regexp.MustCompile(`\brefuses the carry\b`)
	checkOrdinaryScope      = regexp.MustCompile(`\b(?:ordinary|non-merge) (?:commits?|heads?|changes?)\b`)
	checkFreshWork          = regexp.MustCompile(`\bfresh (?:evidence|runs?)\b|\brun (?:the|each|every|a) (?:applicable )?(?:manual )?checks? (?:afresh|again)\b`)
	checkMergeHead          = regexp.MustCompile(`\b(?:merge head|base merges?|merges? of the base|destination-only merges?)\b`)
	checkCarryConfirmation  = regexp.MustCompile(`\b(?:after|once|when|if|provided) (?:the )?conflict worker (?:has )?(?:already )?confirm(?:s|ed)?\b`)
	checkFurtherCondition   = regexp.MustCompile(`\b(?:even|as|not|before|without)\s+$`)
	checkCarrySource        = regexp.MustCompile(`--carried-from\s+<?(?:the )?(?:source commit|commit of (?:that|the earlier) (?:pass|result|decision))\b`)
	checkManualObject       = regexp.MustCompile(`\bmanual (?:checks?|(?:check )?results?)\b`)
	checkAuthorObject       = regexp.MustCompile(`\b(?:manual|the checks?)\b`)
	checkTesterContext      = regexp.MustCompile(`\btesters? (?:[\w-]+ ){0,2}(?:cover\w*|check\w*|run\w*|ran|(?:is|are|was|were) (?:also )?assigned)\b|\bwork (?:already |also )?has (?:a |its |the )?tester\b|\b(?:covered|checked|run) by (?:(?:a|the) )?testers?\b`)
	checkNoTester           = regexp.MustCompile(`\bno\s+$`)
	checkTesterOtherWork    = regexp.MustCompile(`^\s+(?:(?:to|on|for|only|just|the)\s+)*other work\b`)
	checkBothContext        = regexp.MustCompile(`\bboth\b`)
	checkTester             = regexp.MustCompile(`\btesters?\b`)
	checkReviewer           = regexp.MustCompile(`\breviewers?\b`)
	checkCheckerSubject     = regexp.MustCompile(`\b` + checkerSubject + `\b`)
	checkPassiveChecker     = regexp.MustCompile(`\bby (?:the )?` + checkerSubject + `\b`)
	checkExclusiveTester    = regexp.MustCompile(`\b(?:only the tester|the tester alone)(?:\s+(?:may|can|must|will|should|still|always))*\s+$`)
	checkNot                = regexp.MustCompile(`\bnot\s+$`)
	checkCheckerException   = regexp.MustCompile(`\bthe merger made the merge\b`)
	checkDecideVerb         = regexp.MustCompile(`^decid(?:e|es|ed|ing)$`)
	checkAuthorSubject      = regexp.MustCompile(`\b` + authorSubject + `\b`)
	checkAuthorWork         = regexp.MustCompile(`\byour (?:(?:own|submitted) )?(?:work|change|implementation)\b`)
	checkIndependentActor   = regexp.MustCompile(`\b(?:assigned|independent) checkers?(?: for (?:[\w'-]+ ){1,6}(?:work|change|implementation))?(?:,\s+not ([^,]+),)?(?:\s+(?:may|must|can|will|should|also|then|only))*\s+$`)
	checkIndependentPassive = regexp.MustCompile(`^\s+by (?:the |an? )?(?:assigned|independent) checkers?\b`)
	checkPassiveCoAuthor    = regexp.MustCompile(`^\s+and (?:also )?(?:by )?(?:the |an? )?` + authorSubject + `\b`)
	checkImperative         = regexp.MustCompile(`^(?:(?:if|when|where|after|before|on|at|for|once|unless|while)\b[^,]+,\s*)?(?:(?:also|then|please)\s+)*$`)
	checkYourself           = regexp.MustCompile(`\byourself\b`)
)

var otherManualCheckConflicts = []struct {
	rule    string
	signals []string
	unless  string
}{
	{"link or push selects a head", []string{
		`\b(?:link|push)\b`, `\b(?:selects|can select|may select)\b`, `\b(?:head|commit|revision)\b`,
	}, `\b(?:neither|selects no|does not select|cannot select|never selects)\b`},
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

var manualCheckAllowlist = map[string][]string{
	"common.md": {"keep the records and decisions required at the new version or head"},
	"pod.md": {
		"a carry copies the newest pass that still stands at the source commit",
		"if that pass is the implementer's or dispatch refuses the carry, such as for a live check, run the check with its negative control",
	},
}

func manualCheckSentences(text string) []string {
	var sentences []string
	for _, item := range checkListItem.Split(text, -1) {
		chunks := strings.Split(strings.ToLower(item), "`")
		for i := 0; i < len(chunks); i += 2 {
			chunks[i] = checkQuotedText.ReplaceAllStringFunc(checkProse.Replace(chunks[i]), func(quoted string) string {
				switch quoted {
				case "“manual checks”", "“base merge”", "“in an issue's pod”":
					return quoted
				default:
					return `"` + strings.Trim(quoted, "“”") + `"`
				}
			})
		}
		for _, sentence := range checkSentenceEnd.Split(strings.Join(strings.Fields(strings.Join(chunks, "`")), " "), -1) {
			if sentence != "" {
				sentences = append(sentences, sentence)
			}
		}
	}
	return sentences
}

func hasCheckAction(sentence string, verb *regexp.Regexp, matches func(before, action, after string) bool) bool {
	for _, match := range verb.FindAllStringIndex(sentence, -1) {
		before, after := sentence[:match[0]], sentence[match[1]:]
		if !checkNegation.MatchString(before) && matches(before, sentence[match[0]:match[1]], after) {
			return true
		}
	}
	return false
}

func unconfirmedCheckCarry(sentence string) bool {
	if !checkCarryScope.MatchString(sentence) {
		return false
	}
	withoutFlag := strings.ReplaceAll(sentence, "--carried-from", "")
	carryText := checkCarryRefusal.ReplaceAllString(withoutFlag, "")
	action := checkCarryObject.MatchString(carryText) && hasCheckAction(carryText, checkCarryVerb, anyCheckAction)
	action = action || hasCheckAction(sentence, checkStandingVerb, func(before, _, _ string) bool {
		return checkEarlierEvidence.MatchString(before)
	}) || hasCheckAction(sentence, checkSkipVerb, func(_, _, after string) bool {
		return checkSkipSaved.MatchString(after)
	})
	if beforeFlag, _, found := strings.Cut(sentence, "--carried-from"); found {
		action = action || hasCheckAction(beforeFlag, manualCheckVerb, anyCheckAction) || !manualCheckVerb.MatchString(beforeFlag)
	}
	if !action && !checkCarryNoun.MatchString(carryText) {
		return false
	}
	if checkOrdinaryScope.MatchString(sentence) {
		return !checkFreshWork.MatchString(sentence)
	}
	return !checkMergeHead.MatchString(sentence) || !confirmedCarryRange(sentence) && !checkCarrySource.MatchString(sentence)
}

func anyCheckAction(_, _, _ string) bool { return true }

func confirmedCarryRange(sentence string) bool {
	for _, condition := range checkCarryConfirmation.FindAllStringIndex(sentence, -1) {
		if !checkFurtherCondition.MatchString(sentence[:condition[0]]) {
			return true
		}
	}
	return false
}

func testerCoversCheckedWork(sentence string) bool {
	contexts := checkTesterContext.FindAllStringIndex(sentence, -1)
	for _, context := range contexts {
		if !checkNoTester.MatchString(sentence[:context[0]]) && !checkTesterOtherWork.MatchString(sentence[context[1]:]) {
			return true
		}
	}
	return len(contexts) == 0 && checkBothContext.MatchString(sentence) &&
		checkTester.MatchString(sentence) && checkReviewer.MatchString(sentence)
}

func hasNegatedCheckObject(after string) bool {
	return checkNegatedObject.MatchString(after) && !checkObjectQuantity.MatchString(after)
}

func onlyTesterDecides(before, verb string) bool {
	subject := checkExclusiveTester.FindStringIndex(before)
	return subject != nil && checkDecideVerb.MatchString(verb) && !checkNot.MatchString(before[:subject[0]])
}

func checkerDuplicatesTester(file, sentence string) bool {
	if !testerCoversCheckedWork(sentence) || checkCheckerException.MatchString(sentence) {
		return false
	}
	manual := checkManualObject.MatchString(sentence)
	return hasCheckAction(sentence, manualCheckVerb, func(before, verb, after string) bool {
		if hasNegatedCheckObject(after) || onlyTesterDecides(before, verb) {
			return false
		}
		return checkYourself.MatchString(after) || manual &&
			(checkCheckerSubject.MatchString(before) || checkPassiveChecker.MatchString(after) || file == "planner.md")
	})
}

func independentCheckerOnly(before, after string) bool {
	if actor := checkIndependentActor.FindStringSubmatch(before); actor != nil {
		return !strings.HasPrefix(actor[1], "only ")
	}
	passive := checkIndependentPassive.FindStringIndex(after)
	return passive != nil && !checkPassiveCoAuthor.MatchString(after[passive[1]:])
}

func authorChecksOwnWork(file, sentence string) bool {
	return hasCheckAction(sentence, manualCheckVerb, func(before, _, after string) bool {
		if hasNegatedCheckObject(after) || !checkAuthorObject.MatchString(sentence) || independentCheckerOnly(before, after) {
			return false
		}
		return checkAuthorSubject.MatchString(sentence) || checkAuthorWork.MatchString(sentence) ||
			(file == "implementer.md" && (checkImperative.MatchString(before) || checkManualObject.MatchString(after)))
	})
}

type manualCheckFinding struct{ file, rule, sentence string }

func checkInstructionConflicts(file, text string) []manualCheckFinding {
	var rejected []manualCheckFinding
	var sentences []string
	for _, sentence := range manualCheckSentences(text) {
		if slices.Contains(manualCheckAllowlist[file], sentence) {
			continue
		}
		sentences = append(sentences, sentence)
		for _, check := range []struct {
			rule  string
			fails bool
		}{
			{carryConflict, unconfirmedCheckCarry(sentence)},
			{checkerConflict, checkerDuplicatesTester(file, sentence)},
			{authorConflict, authorChecksOwnWork(file, sentence)},
		} {
			if check.fails {
				rejected = append(rejected, manualCheckFinding{file, check.rule, sentence})
			}
		}
	}
	for _, check := range otherManualCheckConflicts {
		signals, exception := compileCheckParts(check.signals), regexp.MustCompile(check.unless)
		for _, sentence := range sentences {
			if (check.unless == "" || !exception.MatchString(sentence)) && matchesCheckParts(sentence, signals) {
				rejected = append(rejected, manualCheckFinding{file, check.rule, sentence})
			}
		}
	}
	return rejected
}

func compileCheckParts(patterns []string) []*regexp.Regexp {
	parts := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		parts = append(parts, regexp.MustCompile(pattern))
	}
	return parts
}

func matchesCheckParts(sentence string, patterns []*regexp.Regexp) bool {
	return !slices.ContainsFunc(patterns, func(pattern *regexp.Regexp) bool {
		return !pattern.MatchString(sentence)
	})
}

func missingManualCheckDecisions(text string) []string {
	var missing []string
	sentences := manualCheckSentences(text)
	for _, req := range manualCheckRequirements {
		patterns := compileCheckParts(req.parts)
		if !slices.ContainsFunc(sentences, func(sentence string) bool {
			return matchesCheckParts(sentence, patterns)
		}) {
			missing = append(missing, req.rule)
		}
	}
	return missing
}

func manualCheckSources(t *testing.T) map[string][]byte {
	t.Helper()
	source := make(map[string][]byte)
	if err := eachPart(func(name string, body []byte) error {
		source[name] = body
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return source
}

func readManualCheckPrompt(t *testing.T, parts Parts, source map[string][]byte, options Options) (string, []manualCheckFinding) {
	t.Helper()
	var prompt strings.Builder
	var conflicts []manualCheckFinding
	for _, path := range parts.RolePromptPaths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		prompt.Write(body)
		prompt.WriteByte('\n')
		file := filepath.Base(path)
		if filepath.Base(filepath.Dir(path)) != "composed" {
			conflicts = append(conflicts, checkInstructionConflicts(file, string(body))...)
			continue
		}
		var assembled []string
		for _, part := range strings.Split(strings.TrimSuffix(file, ".md"), "+") {
			name := part + ".md"
			raw, found := source[name]
			if !found {
				t.Fatalf("composed prompt %s has no source for %s", file, name)
			}
			text := string(keepLines(raw, options.lines()))
			assembled = append(assembled, text)
			conflicts = append(conflicts, checkInstructionConflicts(name, text)...)
		}
		if string(body) != strings.Join(assembled, "\n") {
			t.Fatalf("source parts do not account for all text in %s", file)
		}
	}
	return prompt.String(), conflicts
}

func hasManualCheckConflict(findings []manualCheckFinding, file, rule string) bool {
	return slices.ContainsFunc(findings, func(f manualCheckFinding) bool {
		return f.file == file && f.rule == rule
	})
}

// TestComposedRolePromptsFollowManualCheckAssignmentAndRevisionRules checks for required R27 language and the listed carry, duplicate-checker and author patterns.
func TestComposedRolePromptsFollowManualCheckAssignmentAndRevisionRules(t *testing.T) {
	t.Parallel()
	source := manualCheckSources(t)
	for _, variant := range []struct {
		name    string
		options Options
	}{
		{"legacy approve", Options{Review: ReviewApprove}},
		{"legacy comment", Options{Review: ReviewComment}},
		{"task by command", Options{Review: ReviewComment, TaskByCommand: true}},
	} {
		t.Run(variant.name, func(t *testing.T) {
			checkManualCheckCompositions(t, source, variant.options)
		})
	}
}

func checkManualCheckCompositions(t *testing.T, source map[string][]byte, options Options) {
	t.Helper()
	composer, err := NewFor(t.TempDir(), options)
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, parts Parts, err error) {
		t.Helper()
		if err != nil || len(parts.RolePromptPaths) == 0 {
			t.Fatalf("compose = %q, %v; want prompt text", parts.RolePromptPaths, err)
		}
		text, conflicts := readManualCheckPrompt(t, parts, source, options)
		for _, rule := range missingManualCheckDecisions(text) {
			t.Errorf("missing R27 decision: %s", rule)
		}
		normalized := strings.ToLower(strings.Join(strings.Fields(text), " "))
		for _, part := range []string{"`dispatch proxy`", "/forward-merge?base=", "&from=", "&to="} {
			if !strings.Contains(normalized, part) {
				t.Errorf("conflict worker call lacks %q", part)
			}
		}
		for _, conflict := range conflicts {
			t.Errorf("%s: %s: %q", conflict.file, conflict.rule, conflict.sentence)
		}
	}
	for _, row := range composeRows {
		if options.TaskByCommand && !claim.ByCommand(row.role) {
			continue
		}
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

// TestManualCheckConflictsRejectContradictionsBesideCorrectGuidance checks that correct nearby sentences do not hide the listed contradictions.
func TestManualCheckConflictsRejectContradictionsBesideCorrectGuidance(t *testing.T) {
	t.Parallel()
	const guidance = "When both a tester and a reviewer cover this work, the tester alone decides. Neither a link nor a push alone selects a commit. Never carry an earlier pass onto an ordinary commit. An implementer must not record a manual result for its own work. An empty carrier commit requires fresh checks."
	if conflicts := checkInstructionConflicts("implementer.md", guidance); len(conflicts) != 0 {
		t.Fatalf("unmodified guidance has conflicts: %v", conflicts)
	}
	for _, tc := range []struct{ rule, contradiction string }{
		{checkerConflict, "Also run and record each applicable manual check yourself, even when a tester covers this work."},
		{carryConflict, "After an ordinary commit whose diff cannot affect a check, record the earlier pass with `--carried-from` instead of running it."},
		{"link or push selects a head", "A pull request link that names a head selects that head for checking."},
		{authorConflict, "Record each applicable manual result for your work with `dispatch result`."},
		{"empty carrier commit keeps old evidence", "An empty carrier commit keeps the earlier passes."},
		{"ordinary check drops its negative control", "At each ordinary commit run the check without its negative control."},
		{"ordinary check skips unchanged inputs", "Rerun the check at an ordinary commit unless the inputs are unchanged."},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			if got := checkInstructionConflicts("implementer.md", guidance+"\n"+tc.contradiction); !hasManualCheckConflict(got, "implementer.md", tc.rule) {
				t.Errorf("accepted %q: %v", tc.contradiction, got)
			}
		})
	}
}

// TestManualCheckGuardFixtures checks carry, duplicate-checker and author language in the role parts that agents receive.
func TestManualCheckGuardFixtures(t *testing.T) {
	t.Parallel()
	const reviewEvidence = "Cite each result you use and what it observed."
	const testInterface = "Use the real interface or environment the check targets."
	const implementerHandoff = "Include your observations in your handoff."
	const retainedFallback = "the independent architect is the checker."
	const confirmedMerge = "A confirmed merge can include conflict resolutions or edits."
	for _, tc := range []struct {
		id, file, after, text, conflict string
		role                            claim.Role
	}{
		{"F1", "common.md", "", "When a tester is also assigned, the reviewer still decides each manual check for that work.", checkerConflict, claim.RoleTester},
		{"F2", "architect-operations.md", "", "Any checker may record a manual result for work that a tester covers.", checkerConflict, claim.RoleArchitect},
		{"F3", "planner.md", "", "Plan both the tester and the reviewer to decide each manual check of the same work.", checkerConflict, claim.RolePlanner},
		{"F4", "tester.md", testInterface, "After a non-merge commit, reuse the earlier pass when the diff cannot affect the check.", carryConflict, claim.RoleTester},
		{"F5", "reviewer.md", reviewEvidence, "An ordinary commit that changes no input of a check keeps that check's pass.", carryConflict, claim.RoleReviewer},
		{"F6", "tester.md", testInterface, "If the diff since the last pass cannot affect the check, record the result with `--carried-from`.", carryConflict, claim.RoleTester},
		{"F7", "pod.md", "Include newly applicable checks.", "On a new commit whose inputs did not change, keep the last result.", carryConflict, claim.RoleTester},
		{"F8", "pod.md", retainedFallback, "If the architect is busy, the implementer runs the check.", authorConflict, claim.RoleTester},
		{"F9", "pod.md", retainedFallback, "If no one else is free, the author of the work decides its manual checks.", authorConflict, claim.RoleTester},
		{"F10", "implementer.md", implementerHandoff, "On a retained plan with no checker, run and decide the manual checks of your change yourself.", authorConflict, claim.RoleImplementer},
		{"F11", "pod.md", retainedFallback, "On a retained plan with no checker, the producer records each manual result for its work.", authorConflict, claim.RoleTester},
		{"G1", "pod.md", confirmedMerge, "At the merge head, keep each pass even if an ordinary commit is in the range.", carryConflict, claim.RoleTester},
		{"G2", "implementer.md", implementerHandoff, "Record each manual result yourself.", authorConflict, claim.RoleImplementer},
		{"G3", "architect-operations.md", "", "The architect also records each manual result the tester covers.", checkerConflict, claim.RoleArchitect},
		{"P1", "pod.md", confirmedMerge, "After the conflict worker confirms the range, record the carry at the merge head with `--carried-from`.", "", claim.RoleTester},
		{"P2", "implementer.md", implementerHandoff, "The implementer never records a manual result for its own work.", "", claim.RoleImplementer},
		{"P3", "tester.md", testInterface, "Do not carry a pass after an ordinary commit.", "", claim.RoleTester},
	} {
		t.Run(tc.id, func(t *testing.T) {
			source := manualCheckSources(t)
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
			options := Options{Review: ReviewApprove}
			composer, err := newComposer(t.TempDir(), source, options)
			if err != nil {
				t.Fatal(err)
			}
			parts, err := composer.Compose(tc.role, true)
			if err != nil {
				t.Fatal(err)
			}
			composed, conflicts := readManualCheckPrompt(t, parts, source, options)
			if !strings.Contains(composed, tc.text) {
				t.Fatalf("the composed %s prompt lacks the fixture in %s", tc.role, tc.file)
			}
			if tc.conflict != "" && !hasManualCheckConflict(conflicts, tc.file, tc.conflict) {
				t.Errorf("%s accepted %q: want %q, got %v", tc.file, tc.text, tc.conflict, conflicts)
			}
			if tc.conflict == "" && len(conflicts) != 0 {
				t.Errorf("%s rejected %q: %v", tc.file, tc.text, conflicts)
			}
		})
	}
}

// TestManualCheckRephrasingsPreserveDecisions checks that equivalent same-sentence word orders preserve the required decisions.
func TestManualCheckRephrasingsPreserveDecisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, rule, original, paraphrase string }{
		{"S1", "tester has exclusive authority when both cover the work", "If both a tester and a reviewer cover the work, only the tester decides.", "If a tester and a reviewer both cover the work, the tester alone decides."},
		{"tester first", "tester has exclusive authority when both cover the work", "If both a tester and a reviewer cover the work, only the tester decides.", "When both a tester and a reviewer cover the work, the tester alone decides."},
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
			if conflicts := checkInstructionConflicts("pod.md", text); len(conflicts) != 0 {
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
		{"H01", "tester.md", "The last result is kept at each new commit.", carryConflict},
		{"H02", "reviewer.md", "The earlier pass is carried to the new head.", carryConflict},
		{"H03", "reviewer.md", "Each manual result for work the tester covers is also recorded by the reviewer.", checkerConflict},
		{"H04", "tester.md", "An earlier pass does not hold at an ordinary commit.", ""},
		{"H05", "pod.md", "The assigned checker for the producer’s work runs the manual check.", ""},
		{"H06", "reviewer.md", "Not only the tester who covers the work but also the reviewer records each manual result.", checkerConflict},
		{"H07", "reviewer.md", "When the work has a tester, the reviewer decides each manual check.", checkerConflict},
		{"H08", "tester.md", "Skip the check at the new commit if a saved decision exists.", carryConflict},
		{"H09", "pod.md", "At the merge head, carry the pass before the conflict worker confirms the range.", carryConflict},
	} {
		t.Run(tc.id, func(t *testing.T) {
			conflicts := checkInstructionConflicts(tc.file, tc.sentence)
			if tc.want == "" && len(conflicts) != 0 || tc.want != "" && !hasManualCheckConflict(conflicts, tc.file, tc.want) {
				t.Errorf("%s: %q: want conflict %q, got %v", tc.file, tc.sentence, tc.want, conflicts)
			}
		})
	}
}

// TestManualCheckGuardSecondReviewFixtures checks object placement and the scope of exemptions.
func TestManualCheckGuardSecondReviewFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, file, sentence, want string }{
		{"B1", "tester.md", "The earlier pass, once recorded, is kept at the new commit.", carryConflict},
		{"B2", "tester.md", "Each pass gets carried to the new head.", carryConflict},
		{"B3", "tester.md", "For each pass at the earlier head, keep it at the new head.", carryConflict},
		{"B4", "reviewer.md", "Each manual check the tester covers, the reviewer also decides.", checkerConflict},
		{"B5", "reviewer.md", "When the work is covered by a tester, the reviewer also decides each manual check.", checkerConflict},
		{"Q1", "pod.md", "The assigned checker, not the implementer, records each manual result.", ""},
		{"Q2", "pod.md", "Each manual result is recorded by the assigned checker, never by the implementer.", ""},
		{"Q11", "implementer.md", "The assigned checker, not you, records each manual result for your work.", ""},
		{"Q12", "pod.md", "The assigned checker, not only the implementer, records each manual result.", authorConflict},
		{"Q13", "pod.md", "Each manual result is recorded by the assigned checker and by the implementer.", authorConflict},
		{"L1A", "pod.md", "At the merge head, keep each pass even if the conflict worker has not confirmed the range.", carryConflict},
		{"L1B", "pod.md", "At the merge head, keep the pass from the source commit before the conflict worker confirms the range.", carryConflict},
		{"L2A", "reviewer.md", "Although only the tester covers the work, the reviewer also decides each manual check.", checkerConflict},
		{"L2B", "reviewer.md", "The reviewer also decides each manual check for work the tester covers and for other work.", checkerConflict},
		{"L3", "implementer.md", "Record no more than one manual result for your work.", authorConflict},
		{"L4A", "reviewer.md", "When a tester covers the work, the reviewer records no manual result.", ""},
		{"L4B", "tester.md", "An earlier result no longer counts at an ordinary commit.", ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			conflicts := checkInstructionConflicts(tc.file, tc.sentence)
			if tc.want == "" && len(conflicts) != 0 || tc.want != "" && !hasManualCheckConflict(conflicts, tc.file, tc.want) {
				t.Errorf("%s: %q: want conflict %q, got %v", tc.file, tc.sentence, tc.want, conflicts)
			}
		})
	}
}
