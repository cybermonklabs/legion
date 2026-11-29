package workflow

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// These tests read the news text as its readers do: the phase worker or architect a task carries
// it to. Every one is pure, built from the facts the daemon's send hands RenderNews, and opens no
// database.

// newsTree is the tree root every news fixture is of.
const newsTree = "LEGION-208"

// newsSteps is a deployment that gates spec alone; the root's architect also registered its
// Verification document, so criteria holds the tree beside it (record.TreeSteps).
var newsSteps = []record.DesignStep{record.DesignStepSpec}

// newsGates is the root's two gate rows, both open: the Verification document approved at
// version 3, then the spec at version 5, the approval Dispatch recorded last.
func newsGates() map[record.DesignStep]record.DesignGate {
	return map[record.DesignStep]record.DesignGate{
		record.DesignStepSpec: {Issue: newsTree, Step: record.DesignStepSpec, ArtifactID: "artifact-spec", LatestVersion: 5,
			ApprovedVersion: new(5), ApprovedMark: record.EventMark{Seq: 31}},
		record.DesignStepCriteria: {Issue: newsTree, Step: record.DesignStepCriteria, ArtifactID: "artifact-checks", LatestVersion: 3,
			ApprovedVersion: new(3), ApprovedMark: record.EventMark{Seq: 30}},
	}
}

// closedGates is newsGates after the writer saved version 6 of the spec, which is with its
// reviewer: the gate closed, and the approval of version 5 still recorded below it.
func closedGates() map[record.DesignStep]record.DesignGate {
	gates := newsGates()
	spec := gates[record.DesignStepSpec]
	spec.LatestVersion = 6
	gates[record.DesignStepSpec] = spec
	return gates
}

// specChanges is what changed in the spec from version from to version 5, as Dispatch names it:
// four units, among them the run of text outside every section that stands after the "Rollout"
// section and the second section headed "Notes", three requirements and a callout.
func specChanges(from int) NewsChange {
	return NewsChange{Step: record.DesignStepSpec, Changes: record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: from, To: 5}, State: record.DesignChangesRead,
		Sections: []record.SectionChange{{Heading: "Design", Change: "changed"}, {Heading: "Rollout", Change: "added"},
			{Heading: "", Change: "changed", Place: dispatch.PlaceAfterSection, AfterHeading: "Rollout"},
			{Heading: "Notes", Occurrence: 1, Change: "removed"}},
		Blocks: []record.BlockChange{{ID: "r2", Type: "requirement", Change: "changed"}, {ID: "r7", Type: "requirement", Change: "added"},
			{ID: "r3", Type: "requirement", Change: "removed"}, {ID: "note-rollback", Type: "callout", Change: "added"}},
	}}
}

// checksChanges is what changed in the Verification document from version 2 to version 3: two
// checks, and a callout beside them that names no check.
func checksChanges() NewsChange {
	return NewsChange{Step: record.DesignStepCriteria, Changes: record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-checks", From: 2, To: 3}, State: record.DesignChangesRead,
		Sections: []record.SectionChange{{Heading: "Checks", Change: "changed"}},
		Blocks: []record.BlockChange{{ID: "c-live", Type: "check", Change: "changed"}, {ID: "c-upgrade", Type: "check", Change: "added"},
			{ID: "aside-ci", Type: "callout", Change: "changed"}},
	}}
}

// rootHolderNews is the news of the root's implementer, owed the opening: the spec since version
// 3 and the Verification document since version 2, the root's own checks.
func rootHolderNews() News {
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: newsTree, Phase: phase.Implementing,
		Steps: newsSteps, Gates: newsGates(), OpeningOwed: true, Items: []NewsChange{specChanges(3), checksChanges()}}
}

// closedHolderNews is rootHolderNews sent after a later version closed the gate again.
func closedHolderNews() News {
	news := rootHolderNews()
	news.Gates = closedGates()
	return news
}

// unreadHolderNews is the news of a child's reviewer, which took spec version 4, whose pair
// Dispatch could not read: a release without the changes route.
func unreadHolderNews() News {
	unread := NewsChange{Step: record.DesignStepSpec, Changes: record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesUnavailable,
		Reason: "dispatch has no changes route: GET /api/v1/artifacts/artifact-spec/changes answered 404 Not Found"}}
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-209", Phase: phase.Reviewing,
		Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{unread}}
}

// unreadBaselineChanges is the item of an issue whose told row knows no version of the spec and
// whose review history Dispatch could not read: it names no pair, only the failed read and its
// reason (the daemon's designChanges).
func unreadBaselineChanges() NewsChange {
	return NewsChange{Step: record.DesignStepSpec, HistoryUnread: &record.DesignHistoryUnread{
		DesignHistoryQuestion: record.DesignHistoryQuestion{ArtifactID: "artifact-spec", To: 5},
		Reason:                "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 Bad Gateway"}}
}

// unreadBaselineHolderNews is the news of a child's tester whose taken version the review history
// could not give.
func unreadBaselineHolderNews() News {
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-217", Phase: phase.Testing,
		Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{unreadBaselineChanges()}}
}

// firstApprovalHolderNews is the news of a child's planner whose phase began before any version
// of the spec was approved.
func firstApprovalHolderNews() News {
	first := specChanges(0)
	first.Changes.Sections, first.Changes.Blocks = nil, nil
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-213", Phase: phase.Planning,
		Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{first}}
}

// acceptingHolderNews is the news of a child standing in accepting, whose holder is the
// sub-architect that owns it, on the default steps.
func acceptingHolderNews() News {
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-210", Phase: phase.Accepting,
		Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{specChanges(4)}, Back: phase.Order[:4]}
}

// plannerHolderNews is the news of a child's planner, which took spec version 4.
func plannerHolderNews() News {
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-218", Phase: phase.Planning,
		Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{specChanges(4)}}
}

// decisionOnlyHolderNews is the one news task of a version whose only difference is decision
// blocks: the gate closed on it, its holder was told so, and a person approved it later, so the
// opening is owed and nothing else is.
func decisionOnlyHolderNews() News {
	decisions := NewsChange{Step: record.DesignStepSpec, Changes: record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead, DecisionOnly: true}}
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-211", Phase: phase.Testing,
		Steps: newsSteps, Gates: newsGates(), OpeningOwed: true, Items: []NewsChange{decisions}}
}

// unchangedChanges is a pair Dispatch read as unchanged: version 5 of the spec holds the same text
// as version 4.
func unchangedChanges() NewsChange {
	return NewsChange{Step: record.DesignStepSpec, Changes: record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead, Unchanged: true}}
}

// unchangedHolderNews is the one news task of a version that holds the same text as the one
// before it: the gate closed on it, its holder was told so, and a person approved it later, so the
// opening is owed and nothing else is.
func unchangedHolderNews() News {
	return News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-211", Phase: phase.Testing,
		Steps: newsSteps, Gates: newsGates(), OpeningOwed: true, Items: []NewsChange{unchangedChanges()}}
}

// treeSummaryNews is the root architect's summary of a spec change over the whole tree: the
// architect last took spec version 3 and checks version 2, and each member stands somewhere else.
func treeSummaryNews() News {
	return News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(),
		Items: []NewsChange{specChanges(3), checksChanges()},
		Members: []NewsMember{
			{Issue: newsTree, Phase: phase.AwaitingPerson, State: NewsAwaitingPerson},
			{Issue: "LEGION-209", Phase: phase.Implementing, Role: claim.RoleImplementer, State: NewsSentNow, Items: []NewsChange{specChanges(3)}},
			{Issue: "LEGION-210", Phase: phase.Testing, Role: claim.RoleTester, State: NewsAtNextStart, Items: []NewsChange{specChanges(4)}},
			{Issue: "LEGION-211", Phase: phase.Accepting, State: NewsYouAnswer, Items: []NewsChange{specChanges(4)}, Back: phase.Order[:4]},
			{Issue: "LEGION-212", Phase: phase.Reviewing, State: NewsWorkUnchanged},
			{Issue: "LEGION-213", Phase: phase.Planning, State: NewsAlreadyTaken},
			{Issue: "LEGION-214", Phase: phase.Admitted, State: NewsAdmitted},
			{Issue: "LEGION-215", Phase: phase.Held, State: NewsStopped},
			{Issue: "LEGION-217", Phase: phase.AwaitingChildren, State: NewsAwaitingChildren},
			{Issue: "LEGION-216", Phase: phase.Done, State: NewsDone},
		}}
}

// mergedRootSummaryNews is the root architect's summary of a change to the checks alone on a root
// whose pull request has merged: the person approved the Verification document's version 3 after
// the spec, which opened the gate; no member is owed anything, and the architect is owed the
// opening and the duty the merge leaves it.
func mergedRootSummaryNews() News {
	gates := newsGates()
	checks := gates[record.DesignStepCriteria]
	checks.ApprovedMark = record.EventMark{Seq: 32}
	gates[record.DesignStepCriteria] = checks
	return News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: gates, OpeningOwed: true,
		Items: []NewsChange{checksChanges()},
		Members: []NewsMember{
			{Issue: newsTree, Phase: phase.Merging, State: NewsMerged},
			{Issue: "LEGION-209", Phase: phase.Implementing, State: NewsNotConcerned},
			{Issue: "LEGION-210", Phase: phase.Admitted, State: NewsOutOfWorkflow},
		}}
}

// closedSummaryNews is treeSummaryNews sent after the writer saved version 6 of the spec, which
// closed the gate again: the members its news was owed to are told nothing yet.
func closedSummaryNews() News {
	return News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: closedGates(),
		Items: []NewsChange{specChanges(3)},
		Members: []NewsMember{
			{Issue: newsTree, Phase: phase.AwaitingPerson, State: NewsAwaitingPerson},
			{Issue: "LEGION-209", Phase: phase.Implementing, State: NewsGateClosed},
		}}
}

// waitingSummaryNews is the root architect's summary of a spec change while two members' news
// waits for a task not taken yet: a tester whose claim holds one, and a member in accepting owned
// by a sub-architect whose claim holds one.
func waitingSummaryNews() News {
	return News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(),
		Items: []NewsChange{specChanges(3)},
		Members: []NewsMember{
			{Issue: "LEGION-210", Phase: phase.Testing, Role: claim.RoleTester, State: NewsWaitsForTask, Items: []NewsChange{specChanges(4)}},
			{Issue: "LEGION-211", Phase: phase.Accepting, Role: claim.RoleArchitect, State: NewsWaitsForTask, Items: []NewsChange{specChanges(4)}},
		}}
}

// everyNewsForm is each news text the fixtures render, by name.
func everyNewsForm() map[string]string {
	return map[string]string{
		"the root holder owed the opening":                   RenderNews(rootHolderNews()),
		"the holder sent news after the gate closed":         RenderNews(closedHolderNews()),
		"the holder of an unread pair":                       RenderNews(unreadHolderNews()),
		"the holder of the first approved version":           RenderNews(firstApprovalHolderNews()),
		"the holder whose taken version could not be read":   RenderNews(unreadBaselineHolderNews()),
		"the sub-architect of an accepting child":            RenderNews(acceptingHolderNews()),
		"the planner of a child":                             RenderNews(plannerHolderNews()),
		"the holder of a decision-only version":              RenderNews(decisionOnlyHolderNews()),
		"the holder of an unchanged version":                 RenderNews(unchangedHolderNews()),
		"the root architect's tree summary":                  RenderNews(treeSummaryNews()),
		"the root architect of a merged root":                RenderNews(mergedRootSummaryNews()),
		"the root architect's summary after the gate closed": RenderNews(closedSummaryNews()),
		"the root architect's summary of waiting news":       RenderNews(waitingSummaryNews()),
	}
}

// newsItem is the item of a news list whose first line opens with opening, that line and the
// lines indented under it.
func newsItem(t *testing.T, text, opening string) string {
	t.Helper()
	var item []string
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "- "+opening):
			item = []string{line}
		case item != nil && strings.HasPrefix(line, "  "):
			item = append(item, line)
		case item != nil:
			return strings.Join(item, "\n")
		}
	}
	if item == nil {
		t.Fatalf("no item opens %q in the news:\n%s", opening, text)
	}
	return strings.Join(item, "\n")
}

// newsLine is the line of text that opens with opening.
func newsLine(t *testing.T, text, opening string) string {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, opening) {
			return line
		}
	}
	t.Fatalf("no line opens %q in the news:\n%s", opening, text)
	return ""
}

// A holder owed the opening reads the gate sentence first: the opened sentence
// (gateOpenedMessage) of the approval that opened the gate, the spec's version 5, which Dispatch
// recorded last. A holder that was told the opening already reads no gate sentence.
func TestNewsOwedTheOpeningLeadsWithTheSentenceThatReleasesAMerge(t *testing.T) {
	t.Parallel()
	text := RenderNews(rootHolderNews())
	t.Logf("the root holder's news:\n%s", text)
	if first := firstParagraph(text); first != gateOpenedMessage(newsTree, record.DesignStepSpec, "artifact-spec", 5, 5, nil) {
		t.Fatalf("the news opens %q, want the opened gate sentence of the spec's version 5 (artifact-spec) first", first)
	}
	told := rootHolderNews()
	told.OpeningOwed = false
	if got := RenderNews(told); strings.Contains(got, "The design gate of") {
		t.Fatalf("news to a holder already told the opening names the gate:\n%s", got)
	}
}

// News composed while the gate stood open and sent after a later version closed it says closed,
// naming the version with its reviewer, and never the opening that no longer stands: the gate
// sentence is said of the gate at send.
func TestNewsSentAfterALaterVersionClosedTheGateSaysClosed(t *testing.T) {
	t.Parallel()
	text := RenderNews(closedHolderNews())
	t.Logf("the news sent after version 6 closed the gate:\n%s", text)
	if first := firstParagraph(text); first != gateClosedSentence(newsTree, record.DesignStepSpec, "artifact-spec", 6) {
		t.Fatalf("the news opens %q, want the closed gate sentence of the spec's version 6 (artifact-spec), the one with its reviewer, first", first)
	}
	if strings.Contains(text, "opened") {
		t.Fatalf("news sent while the gate is closed says it opened:\n%s", text)
	}
	if item := newsItem(t, text, "The spec document (artifact-spec)"); !strings.Contains(item, "version 5, since version 3") {
		t.Fatalf("the spec's item after the close = %q, want it to keep the approved pair 3 to 5", item)
	}
}

// Each step names its own pair as the version the holder's phase last took, and its own change
// list: the spec's sections, among them the run of text outside every section named by the section
// it follows, and its requirements; the Verification document's checks, which are the root's to
// prove, and none of its other blocks. Each item ends with the command that prints its new version,
// and the news ends with the rule the holder's prompt carries.
func TestNewsNamesEachStepsSectionsAndBlocksWithItsVersionPair(t *testing.T) {
	t.Parallel()
	text := RenderNews(rootHolderNews())
	spec := newsItem(t, text, "The spec document (artifact-spec)")
	for _, want := range []string{"version 5, since version 3, which your phase last took",
		`"Design" changed`, `"Rollout" added`, `the text after "Rollout" changed`, `the 2nd section headed "Notes" removed`,
		`Requirements: "r2" changed; "r7" added; "r3" removed.`, `Callouts: "note-rollback" added.`,
		"`dispatch doc-read --issue LEGION-208 --artifact artifact-spec --version 5`"} {
		if !strings.Contains(spec, want) {
			t.Errorf("the spec's item does not say %q:\n%s", want, spec)
		}
	}
	checks := newsItem(t, text, "The criteria document (artifact-checks)")
	for _, want := range []string{"version 3, since version 2, which your phase last took", `"Checks" changed`,
		`Checks: "c-live" changed; "c-upgrade" added.`, "`dispatch doc-read --issue LEGION-208 --artifact artifact-checks --version 3`"} {
		if !strings.Contains(checks, want) {
			t.Errorf("the Verification document's item does not say %q:\n%s", want, checks)
		}
	}
	if strings.Contains(checks, "aside-ci") || strings.Contains(spec, "c-live") {
		t.Errorf("a step's item names a block of the other kind:\n%s\n%s", spec, checks)
	}
	if !strings.Contains(text, "The approved design of LEGION-208 changed for LEGION-208, which you hold in implementing:") {
		t.Errorf("the news does not name the issue and the phase its holder holds:\n%s", text)
	}
	rule := lastParagraph(text)
	for _, want := range []string{"read each named section and check at the new version", "`request_backward_move`",
		"names the version and the change", "`dispatch comment` on LEGION-208", "never moves back"} {
		if !strings.Contains(rule, want) {
			t.Errorf("the news's closing rule %q does not say %q", rule, want)
		}
	}
	first := RenderNews(firstApprovalHolderNews())
	t.Logf("the news of a first approved version:\n%s", first)
	if item := newsItem(t, first, "The spec document (artifact-spec)"); !strings.Contains(item, "the first version a person approved; your phase took none before it") ||
		!strings.Contains(item, "read it whole") {
		t.Errorf("the item of a version with no approved one before it = %q, want it to say so and send the reader to the whole version", item)
	}
}

// A pair Dispatch could not read names the versions, says the change list could not be read and
// why, and still names the command that prints the new version.
func TestNewsOfAnUnreadPairNamesTheReasonAndTheCommandThatPrintsIt(t *testing.T) {
	t.Parallel()
	text := RenderNews(unreadHolderNews())
	t.Logf("the news of an unread pair:\n%s", text)
	item := newsItem(t, text, "The spec document (artifact-spec)")
	for _, want := range []string{"version 5, since version 4, which your phase last took",
		`The change list could not be read: "dispatch has no changes route: GET /api/v1/artifacts/artifact-spec/changes answered 404 Not Found".`,
		"`dispatch doc-read --issue LEGION-208 --artifact artifact-spec --version 5`"} {
		if !strings.Contains(item, want) {
			t.Errorf("the unread pair's item does not say %q:\n%s", want, item)
		}
	}
	if strings.Contains(item, "Sections:") {
		t.Errorf("the unread pair's item names sections it could not read:\n%s", item)
	}
}

// An item whose review history could not be read is not a first approval: the history could not
// say which version the issue took, so the item names no pair. The holder is told the new version
// since a version the daemon could not read, with the reason the history could not be read, and
// never that no version was approved before. The architect's summary names the member the same
// way, and lists the item as an entry of its own beside the first approval of the same version,
// which another member read from the history, so the one is never folded into the other.
func TestNewsOfAnItemWhoseReviewHistoryCouldNotBeReadSaysSoAndNotAFirstApproval(t *testing.T) {
	t.Parallel()
	text := RenderNews(unreadBaselineHolderNews())
	t.Logf("the news of an item whose review history could not be read:\n%s", text)
	item := newsItem(t, text, "The spec document (artifact-spec)")
	for _, want := range []string{"version 5, since a version the daemon could not read",
		`The version your phase last took could not be read: "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 Bad Gateway".`,
		"`dispatch doc-read --issue LEGION-208 --artifact artifact-spec --version 5`"} {
		if !strings.Contains(item, want) {
			t.Errorf("the item does not say %q:\n%s", want, item)
		}
	}
	for _, never := range []string{"first version a person approved", "No approved version came before it", "The change list"} {
		if strings.Contains(text, never) {
			t.Errorf("the news says %q of an item whose review history could not be read:\n%s", never, text)
		}
	}

	first := firstApprovalHolderNews().Items[0]
	summary := RenderNews(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(),
		Members: []NewsMember{
			{Issue: "LEGION-217", Phase: phase.Testing, Role: claim.RoleTester, State: NewsSentNow, Items: []NewsChange{unreadBaselineChanges()}},
			{Issue: "LEGION-213", Phase: phase.Planning, Role: claim.RolePlanner, State: NewsSentNow, Items: []NewsChange{first}},
		}})
	t.Logf("the summary:\n%s", summary)
	if line, want := newsLine(t, summary, "- LEGION-217, in testing:"), "owed version 5 of the spec document, since a version the daemon could not read"; !strings.Contains(line, want) ||
		strings.Contains(line, "first version") {
		t.Errorf("the summary's line of the member whose history could not be read = %q, want it to say %q and no first approval", line, want)
	}
	if line, want := newsLine(t, summary, "- LEGION-213, in planning:"), "owed version 5 of the spec document, the first version a person approved; its phase took none before it"; !strings.Contains(line, want) {
		t.Errorf("the summary's line of the member whose history named no earlier approval = %q, want it to say %q", line, want)
	}
	unread := newsItem(t, summary, "The spec document (artifact-spec): version 5, since a version the daemon could not read.")
	if want := `The version each issue owed it last took could not be read: "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 Bad Gateway".`; !strings.Contains(unread, want) {
		t.Errorf("the summary's entry of the unread history does not say %q:\n%s", want, unread)
	}
	if firstEntry := newsItem(t, summary, "The spec document (artifact-spec): version 5, the first version a person approved."); !strings.Contains(firstEntry, "No approved version came before it, so read it whole.") {
		t.Errorf("the summary's entry of the first approval does not say so:\n%s", firstEntry)
	}
}

// The architect holding a child in accepting answers its news as its prompt says it answers
// accepting: by its sign-off, or by a move back. The phases the move back names are
// MoveBackTargets's (TestMoveBackTargetsAreThePhasesOfTheStepsBeforeTheAcceptance).
func TestNewsToTheArchitectHoldingAnAcceptingIssueEndsWithItsAnswer(t *testing.T) {
	t.Parallel()
	text := RenderNews(acceptingHolderNews())
	t.Logf("the news of an accepting child:\n%s", text)
	rule := lastParagraph(text)
	for _, want := range []string{"sign LEGION-210 off with `sign_off`", "`request_backward_move`"} {
		if !strings.Contains(rule, want) {
			t.Errorf("the accepting holder's closing rule %q does not say %q", rule, want)
		}
	}
	if strings.Contains(rule, "dispatch comment") {
		t.Errorf("the accepting holder is told to answer as a phase worker does: %q", rule)
	}
}

// A stale plan is the planner's own work wherever its task places its step, so a planner's news ends with the planner's own
// answer, as its prompt gives it (prompts/go/planner.md): a stale plan is revised in place and its
// plan review run again, and a current one gets a comment. No move back is named.
func TestNewsToAPlannerEndsWithThePlannersAnswer(t *testing.T) {
	t.Parallel()
	text := RenderNews(plannerHolderNews())
	t.Logf("the news of a planner:\n%s", text)
	rule := lastParagraph(text)
	if strings.Contains(rule, "Planning has no earlier phase") {
		t.Errorf("the planner's closing rule still says planning has no earlier phase, false for a planner after the implementer: %q", rule)
	}
	for _, want := range []string{"read each named section and check at the new version", "A stale plan is your own work wherever your task places your step",
		"revise `plan.md` in place to match the new version of the design", "run the plan review again", "`dispatch comment` on LEGION-218"} {
		if !strings.Contains(rule, want) {
			t.Errorf("the planner's closing rule %q does not say %q", rule, want)
		}
	}
	if strings.Contains(rule, "request_backward_move") {
		t.Errorf("the planner is told to move back, which planning cannot do: %q", rule)
	}
}

// A holder's news (record.AudienceHolder) is of one issue of the tree, for the session that holds
// that issue's phase: the line over its list of changed documents names the tree, the issue and
// the phase, here a child's, whose key is not the tree's. The words around them are the daemon's,
// for the holder; this holds the values.
func TestAHoldersNewsNamesTheTreeTheIssueAndThePhaseItHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		issue string
		held  phase.Phase
		named string
	}{
		{"LEGION-209", phase.Reviewing, "reviewing"},
		{"LEGION-218", phase.Planning, "planning"},
	} {
		text := RenderNews(News{Audience: record.AudienceHolder, Tree: newsTree, Issue: tc.issue, Phase: tc.held,
			Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{specChanges(4)}})
		header := firstLine(text)
		if strings.HasPrefix(header, "- ") {
			t.Fatalf("the news to %s's %s holder opens with an item, want the line over its list:\n%s", tc.issue, tc.named, text)
		}
		values := newsValues(header)
		for _, want := range []string{newsTree, tc.issue, tc.named} {
			if !slices.Contains(values, want) {
				t.Errorf("the header of the news to %s's %s holder = %q, want it to name %s", tc.issue, tc.named, header, want)
			}
		}
	}
}

// The planner's news, and no other holder's, names the plan document, `plan.md`, in its closing
// paragraph: a stale plan is the planner's own work. The words around the name are the daemon's,
// for the planner; this holds the value and whom it goes to.
func TestOnlyThePlannersNewsNamesThePlanDocument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		held    phase.Phase
		planner bool
	}{
		{phase.Planning, true},
		{phase.Implementing, false},
		{phase.Testing, false},
		{phase.Reviewing, false},
		{phase.Accepting, false},
	} {
		text := RenderNews(News{Audience: record.AudienceHolder, Tree: newsTree, Issue: "LEGION-218", Phase: tc.held,
			Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{specChanges(4)}})
		rule := lastParagraph(text)
		if named := slices.Contains(newsValues(rule), "plan.md"); named != tc.planner {
			t.Errorf("the closing paragraph of the news to the %s holder names plan.md: %t, want %t: %q", tc.held, named, tc.planner, rule)
		}
	}
}

// A version whose only difference is decision blocks, owed only for its opening, tells the holder
// the gate opened and that nothing its issue holds changed since the version its phase took: no
// change list, no command and no rule, since nothing asks for an answer.
func TestADecisionOnlyVersionOwedTheOpeningSaysNothingChanged(t *testing.T) {
	t.Parallel()
	text := RenderNews(decisionOnlyHolderNews())
	t.Logf("the news of a decision-only version:\n%s", text)
	if first := firstParagraph(text); first != gateOpenedMessage(newsTree, record.DesignStepSpec, "artifact-spec", 5, 5, nil) {
		t.Fatalf("the news opens %q, want the opened gate sentence of the spec's version 5 (artifact-spec) first", first)
	}
	if !strings.Contains(text, "Nothing your issue holds changed since version 4, which your phase took.") {
		t.Fatalf("the news does not say that nothing the issue holds changed since version 4:\n%s", text)
	}
	for _, unwanted := range []string{"Sections:", "Requirements:", "doc-read", "request_backward_move", "dispatch comment"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("the news of a decision-only version says %q:\n%s", unwanted, text)
		}
	}
}

// A version that holds the same text as the one before it, owed only for its opening, tells the
// holder the gate opened, that nothing its issue holds changed since the version its phase took,
// and why: the new version holds the same text. It names no change list, empty or not, no decision
// blocks, which did not change either, and no command and no rule, since nothing asks for an
// answer.
func TestAnUnchangedVersionOwedTheOpeningSaysItHoldsTheSameText(t *testing.T) {
	t.Parallel()
	text := RenderNews(unchangedHolderNews())
	t.Logf("the news of an unchanged version:\n%s", text)
	if first := firstParagraph(text); first != gateOpenedMessage(newsTree, record.DesignStepSpec, "artifact-spec", 5, 5, nil) {
		t.Fatalf("the news opens %q, want the opened gate sentence of the spec's version 5 (artifact-spec) first", first)
	}
	if want := "Nothing your issue holds changed since version 4, which your phase took. " +
		"Version 5 of its spec document (artifact-spec) holds the same text as version 4."; !strings.Contains(text, want) {
		t.Fatalf("the news does not say %q:\n%s", want, text)
	}
	for _, unwanted := range []string{"Sections:", "Requirements:", "Dispatch named no", "decision blocks", "doc-read", "request_backward_move",
		"dispatch comment"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("the news of an unchanged version says %q:\n%s", unwanted, text)
		}
	}
}

// An unchanged pair is named as changing nothing, and why, with no change list under it, in each
// form: in the holder's list beside a pair that changed, and in the root architect's summary,
// which names the unchanged pair once and a member owed nothing else as told nothing, in words
// true of a version that holds the same text. The control is the changed pair, whose change list
// each form still names.
func TestAnUnchangedPairIsNamedWithNoChangeListInEveryForm(t *testing.T) {
	t.Parallel()
	unchangedChecks := NewsChange{Step: record.DesignStepCriteria, Changes: record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-checks", From: 2, To: 3}, State: record.DesignChangesRead, Unchanged: true}}
	holder := RenderNews(News{Audience: record.AudienceHolder, Tree: newsTree, Issue: newsTree, Phase: phase.Implementing,
		Steps: newsSteps, Gates: newsGates(), Items: []NewsChange{specChanges(3), unchangedChecks}})
	t.Logf("the holder's news:\n%s", holder)
	if item, want := newsItem(t, holder, "Nothing your issue holds changed since version 2"), "- Nothing your issue holds changed since version 2, "+
		"which your phase took. Version 3 of its criteria document (artifact-checks) holds the same text as version 2."; item != want {
		t.Errorf("the holder's item of the unchanged checks = %q, want %q and nothing under it", item, want)
	}
	if spec := newsItem(t, holder, "The spec document (artifact-spec)"); !strings.Contains(spec, "Sections:") {
		t.Errorf("the holder's item of the changed spec = %q, want its change list", spec)
	}

	summary := RenderNews(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(),
		Items: []NewsChange{unchangedChanges()},
		Members: []NewsMember{
			{Issue: "LEGION-209", Phase: phase.Implementing, Role: claim.RoleImplementer, State: NewsSentNow, Items: []NewsChange{specChanges(3)}},
			{Issue: "LEGION-212", Phase: phase.Reviewing, State: NewsWorkUnchanged},
		}})
	t.Logf("the summary:\n%s", summary)
	if item, want := newsItem(t, summary, "The spec document (artifact-spec): version 5, since version 4"), "- The spec document (artifact-spec): "+
		"version 5, since version 4, which you last took. It holds the same text as version 4, so nothing any issue holds changed."; item != want {
		t.Errorf("the summary's entry of the unchanged pair = %q, want %q and nothing under it", item, want)
	}
	if changed := newsItem(t, summary, "The spec document (artifact-spec): version 5, since version 3."); !strings.Contains(changed, "Sections:") {
		t.Errorf("the summary's entry of the changed pair = %q, want its change list", changed)
	}
	if line, want := newsLine(t, summary, "- LEGION-212, in reviewing: "), "- LEGION-212, in reviewing: told nothing: the approved version "+
		"holds the same text as the one it took, apart from decision blocks."; line != want {
		t.Errorf("the summary's line of the member owed nothing else = %q, want %q", line, want)
	}
	for name, text := range map[string]string{"holder's news": holder, "summary": summary} {
		if strings.Contains(text, "Dispatch named no") {
			t.Errorf("the %s names an empty change list:\n%s", name, text)
		}
	}
}

// Each run of the text outside every `##` section is named where Dispatch says it stands: the run
// above the first section as the text before the first section, and any other run as the text
// after the `##` section directly before it, a repeated heading by its place among the sections of
// that heading and a heading with no words by its place among such headings. A `##` section whose
// heading has no words is a section, never the text outside every section. Each unit keeps
// Dispatch's word for how it changed.
func TestNewsNamesEachRunOfTheTextOutsideTheSectionsWhereItStands(t *testing.T) {
	t.Parallel()
	text := RenderNews(News{Audience: record.AudienceHolder, Tree: newsTree, Issue: newsTree, Phase: phase.Reviewing,
		Steps: newsSteps, Gates: newsGates(),
		Items: []NewsChange{{Step: record.DesignStepSpec, Changes: record.DesignChanges{
			VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 3, To: 5}, State: record.DesignChangesRead,
			Sections: []record.SectionChange{
				{Heading: "", Change: "moved", Place: dispatch.PlaceBeforeFirstSection},
				{Heading: "Design", Change: "changed"},
				{Heading: "", Change: "changed", Place: dispatch.PlaceAfterSection, AfterHeading: "Design"},
				{Heading: "Notes", Occurrence: 1, Change: "added"},
				{Heading: "", Change: "added", Place: dispatch.PlaceAfterSection, AfterHeading: "Notes", AfterOccurrence: 1},
				{Heading: "", Occurrence: 1, Change: "changed"},
				{Heading: "", Change: "removed", Place: dispatch.PlaceAfterSection, AfterHeading: "", AfterOccurrence: 1},
			}}}}})
	t.Logf("the news of runs at each place:\n%s", text)
	want := `  Sections: the text before the first section moved; "Design" changed; the text after "Design" changed; ` +
		`the 2nd section headed "Notes" added; the text after the 2nd section headed "Notes" added; ` +
		`the 1st section with an empty heading changed; the text after the 1st section with an empty heading removed.`
	if line := newsLine(t, text, "  Sections: "); line != want {
		t.Errorf("the sections line = %q, want %q", line, want)
	}
	if strings.Contains(text, "the text outside every section") {
		t.Errorf("the news names a run Dispatch placed as the text outside every section:\n%s", text)
	}
}

// The root architect's one summary names every member of the tree with its phase and what it is
// told: owed and sent now, owed and carried by its next start, or told nothing and why. Each pair
// of versions it names comes once with its change list, the architect's own marked as what it
// last took.
func TestTheArchitectsSummaryNamesEveryMemberWithItsStateAndReason(t *testing.T) {
	t.Parallel()
	text := RenderNews(treeSummaryNews())
	t.Logf("the root architect's summary:\n%s", text)
	for opening, want := range map[string]string{
		"- LEGION-208, in awaiting_person: ": "told nothing while it waits on a person",
		"- LEGION-209, in implementing: ":    "owed version 5 of the spec document, since version 3, which its phase last took; a task tells its implementer now.",
		"- LEGION-210, in testing: ":         "owed version 5 of the spec document, since version 4, which its phase last took; the next start of its tester carries it.",
		"- LEGION-212, in reviewing: ":       "told nothing: the approved version holds the same text as the one it took, apart from decision blocks.",
		"- LEGION-213, in planning: ":        "told nothing: its phase already took the approved version.",
		"- LEGION-214, in admitted: ":        "told nothing: it has not started, and its first phase starts from the approved version.",
		"- LEGION-215, in held: ":            "told nothing while it is held: the release that moves it back into a phase carries what it is owed then.",
		"- LEGION-216, in done: ":            "told nothing: its work is done.",
		"- LEGION-217, in awaiting_children: ": "told nothing while it waits on its open children: the return that moves it back into its phase " +
			"once no child of it is open carries what it is owed then.",
	} {
		if line := newsLine(t, text, opening); !strings.Contains(line, want) {
			t.Errorf("the summary's line %q does not say %q", line, want)
		}
	}
	if own := newsItem(t, text, "The spec document (artifact-spec): version 5, since version 3"); !strings.Contains(own, "which you last took") ||
		!strings.Contains(own, `Requirements: "r2" changed; "r7" added; "r3" removed.`) || !strings.Contains(own, "--version 5`") {
		t.Errorf("the architect's own spec pair = %q, want it named as what it last took, with its change list and command", own)
	}
	if other := newsItem(t, text, "The spec document (artifact-spec): version 5, since version 4."); !strings.Contains(other, "Sections:") {
		t.Errorf("the pair of LEGION-210 and LEGION-211 = %q, want its own change list", other)
	}
	if checks := newsItem(t, text, "The criteria document (artifact-checks)"); !strings.Contains(checks, "version 3, since version 2, which you last took") ||
		!strings.Contains(checks, `Checks: "c-live" changed; "c-upgrade" added.`) {
		t.Errorf("the architect's own checks pair = %q, want its pair and its checks", checks)
	}
	if count := strings.Count(text, "- The spec document (artifact-spec): version 5, since version 3"); count != 1 {
		t.Errorf("the summary names the pair 3 to 5 %d times, want once whoever is owed it", count)
	}
}

// The root architect's summary (record.AudienceArchitect), where no opening is owed, is two lists,
// each under a header line naming the tree: the pairs of versions it tells of, each pair once in
// the order distinctPairs gives (the architect's own spec and Verification document pairs, then
// the spec pair only its members took), and then every member of the tree, in the order the send
// hands them. The words of each line are the daemon's, for the architect; this holds what each
// line is about.
func TestTheRootSummaryNamesItsTreeThenItsPairsAndItsMembers(t *testing.T) {
	t.Parallel()
	news := treeSummaryNews()
	text := RenderNews(news)
	paragraphs := strings.Split(text, "\n\n")
	if len(paragraphs) != 2 {
		t.Fatalf("the summary has %d paragraphs, want the pairs and the members:\n%s", len(paragraphs), text)
	}
	var members []string
	for _, member := range news.Members {
		members = append(members, "- "+member.Issue+",")
	}
	// Each list, in the order of the paragraphs, with what each of its items must hold: a pair's
	// item names its document, and a member's item opens with the member's key.
	for i, list := range []struct {
		name  string
		want  []string
		holds func(item, want string) bool
	}{
		{"the pairs", []string{"(artifact-spec)", "(artifact-checks)", "(artifact-spec)"}, strings.Contains},
		{"the members", members, strings.HasPrefix},
	} {
		header, body, _ := strings.Cut(paragraphs[i], "\n")
		if strings.HasPrefix(header, "- ") || !strings.Contains(header, " "+newsTree) {
			t.Errorf("the header of %s = %q, want a line naming the tree %s", list.name, header, newsTree)
		}
		var items []string
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "- ") {
				items = append(items, line)
			}
		}
		if len(items) != len(list.want) {
			t.Fatalf("%s has %d items, want %d, one for each of %q:\n%s", list.name, len(items), len(list.want), list.want, paragraphs[i])
		}
		for j, item := range items {
			if !list.holds(item, list.want[j]) {
				t.Errorf("item %d of %s = %q, want it to hold %q", j+1, list.name, item, list.want[j])
			}
		}
	}
}

// A member whose pull request has merged takes no new work, so the summary hands the architect
// the duty that follows: the work goes to an issue of the tree whose pull request is still open,
// or to a person. A change to the checks alone still reaches the architect of a merged root, which
// owes no member anything, and names why each other member is told nothing. Its opening names the
// approval that opened the gate, the Verification document's, which Dispatch recorded last.
func TestTheSummaryGivesTheArchitectTheDutyOfAMergedMember(t *testing.T) {
	t.Parallel()
	text := RenderNews(mergedRootSummaryNews())
	t.Logf("the summary of a merged root:\n%s", text)
	if first := firstParagraph(text); first != gateOpenedMessage(newsTree, record.DesignStepCriteria, "artifact-checks", 3, 3, nil) {
		t.Fatalf("the summary owed the opening opens %q, want the opened gate sentence of the criteria's version 3 (artifact-checks) first", first)
	}
	merged := newsLine(t, text, "- LEGION-208, in merging: ")
	for _, want := range []string{"its pull request has merged", "never moves back",
		"Give the new work to an issue of this tree whose pull request is still open, or `dispatch ask` the person."} {
		if !strings.Contains(merged, want) {
			t.Errorf("the merged root's line %q does not say %q", merged, want)
		}
	}
	if line := newsLine(t, text, "- LEGION-209, in implementing: "); !strings.Contains(line, "only the root's checks changed") {
		t.Errorf("the child's line %q does not say the checks are the root's alone", line)
	}
	if line := newsLine(t, text, "- LEGION-210, in admitted: "); !strings.Contains(line, "out of the workflow") {
		t.Errorf("the parked child's line %q does not say it is out of the workflow", line)
	}
	if checks := newsItem(t, text, "The criteria document (artifact-checks)"); !strings.Contains(checks, `Checks: "c-live" changed; "c-upgrade" added.`) {
		t.Errorf("the summary's checks pair = %q, want its checks", checks)
	}
}

// A member in accepting that the root architect owns is named as the architect's own to answer:
// what it is owed, then its sign-off or a move back.
func TestTheSummaryNamesAnAcceptingMemberTheArchitectAnswersItself(t *testing.T) {
	t.Parallel()
	text := RenderNews(treeSummaryNews())
	line := newsLine(t, text, "- LEGION-211, in accepting: ")
	for _, want := range []string{"owed version 5 of the spec document, since version 4", "you answer it yourself", "`sign_off`",
		"`request_backward_move`"} {
		if !strings.Contains(line, want) {
			t.Errorf("the accepting member's line %q does not say %q", line, want)
		}
	}
}

// A summary sent after a later version closed the gate again tells the architect that a member
// its news was owed to is told nothing yet, and why: no task carries that news and no start will
// while the gate is closed, so no line says a task or a start carries it.
func TestTheSummarySentAfterTheGateClosedAgainTellsAnOwedMemberNothingYet(t *testing.T) {
	t.Parallel()
	text := RenderNews(closedSummaryNews())
	line := newsLine(t, text, "- LEGION-209, in implementing: ")
	if want := "told nothing yet: the gate closed again before this was sent; what it is owed goes once a person approves " +
		"the version now with its reviewer."; !strings.HasSuffix(line, want) {
		t.Errorf("the member's line %q does not say %q", line, want)
	}
	for _, never := range []string{"the next start of", "a task tells"} {
		if strings.Contains(text, never) {
			t.Errorf("the summary sent after the gate closed says %q:\n%s", never, text)
		}
	}
}

// A member whose holder holds a task it has not taken yet, or whose accepting issue a sub-architect
// owns while it holds one, gets no news-only start until a turn takes that task. The summary says
// the news waits for that task, naming the role that holds it. It never says that a task tells the
// member now, that its next start carries the news, or that the root architect answers it.
func TestTheSummarySaysAMembersNewsWaitsWhileItsHolderHoldsATaskItHasNotTaken(t *testing.T) {
	t.Parallel()
	text := RenderNews(waitingSummaryNews())
	t.Logf("the summary of waiting news:\n%s", text)
	const owed = "owed version 5 of the spec document, since version 4, which its phase last took; "
	for opening, want := range map[string]string{
		"- LEGION-210, in testing: ":   owed + "its tester holds a task it has not taken yet, and the news waits until it takes that task.",
		"- LEGION-211, in accepting: ": owed + "its architect holds a task it has not taken yet, and the news waits until it takes that task.",
	} {
		if line := newsLine(t, text, opening); line != opening+want {
			t.Errorf("the summary's line = %q, want %q", line, opening+want)
		}
	}
	for _, never := range []string{"a task tells", "the next start of", "You hold it in accepting"} {
		if strings.Contains(text, never) {
			t.Errorf("the summary of waiting news says %q:\n%s", never, text)
		}
	}
}

// No news text names a notice kind as a notice does. A phase worker's session holds no notice:
// every kind is an architect's or the controller's, and the end-to-end proof fails a run whose
// worker session holds a delivery reading `summary: <kind> on …` (scripts/e2e/lib/workflow.sh,
// worker_notices). So no kind of more than one word appears anywhere, and no kind appears in the
// form a notice's summary takes. A kind of one word is an English word as well — "held", which
// the gate's own opening sentence says of a merge and which names a phase — and may stand as one.
// The kinds are the record's own, asked of its validation one word at a time (noticeKind), so a
// kind added to the record is held here with no list to keep.
func TestNewsNamesNoNoticeKind(t *testing.T) {
	t.Parallel()
	if !noticeKind("phase-finished") || !noticeKind("triage") || noticeKind("approved") {
		t.Fatal("the record's validation no longer tells a notice kind from another word, so this test cannot read the kinds")
	}
	words := regexp.MustCompile(`[a-z]+(?:-[a-z]+)*`)
	for name, text := range everyNewsForm() {
		lower := strings.ToLower(text)
		for _, word := range words.FindAllString(lower, -1) {
			if !noticeKind(word) {
				continue
			}
			if strings.Contains(word, "-") {
				t.Errorf("the news to %s names the notice kind %q:\n%s", name, word, text)
			}
			if strings.Contains(lower, word+" on ") {
				t.Errorf("the news to %s reads %q as a notice's summary does:\n%s", name, word+" on", text)
			}
		}
	}
}

// noticeKind says whether word is a kind of notice the daemon publishes, to an architect or to
// the controller: the record's validation of a controller notice takes the kinds of both and
// refuses every other kind as unknown.
func noticeKind(word string) bool {
	_, err := record.NewOutboxRow(newsTree, record.ControllerNotice{Kind: record.NoticeKind(word)}, time.Time{})
	return err == nil || !strings.Contains(err.Error(), "unknown controller notice kind")
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func firstParagraph(text string) string {
	first, _, _ := strings.Cut(text, "\n\n")
	return first
}

// lastParagraph is the last paragraph of text.
func lastParagraph(text string) string {
	paragraphs := strings.Split(text, "\n\n")
	return paragraphs[len(paragraphs)-1]
}

// newsValues is the values a line of news names: its words, each without the backticks, quotes
// and punctuation around it.
func newsValues(text string) []string {
	var values []string
	for _, word := range strings.Fields(text) {
		values = append(values, strings.Trim(word, "`\"'.,:;()"))
	}
	return values
}
