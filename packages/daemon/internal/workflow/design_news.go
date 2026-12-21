package workflow

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type News struct {
	Audience record.DesignAudience
	Tree     string
	Issue    string
	Phase    phase.Phase
	Items    []NewsChange
	Members  []NewsMember
}

// NewsChange is one step's approved version as news names it: the step, and either the recorded
// change set of the pair (Changes, record.DesignChanges), whose VersionPair is the version the
// audience took (From, 0 for none approved before To) and the version approved now (To), or, where
// the audience's told row knows no version of the step and Dispatch's review history could not say
// which it took, that failed read (HistoryUnread, record.DesignHistoryUnread), with Changes unused:
// no earlier version is known, so no pair is named, and the item is said as a version the daemon
// could not read, with the reason, never as a first approval.
type NewsChange struct {
	Step          record.DesignStep
	Changes       record.DesignChanges
	HistoryUnread *record.DesignHistoryUnread
}

// newsKey is what one item of news names, once: the pair of versions of its change set, or, for
// an item whose review history could not be read, the question that history did not answer.
type newsKey struct {
	pair   record.VersionPair
	unread record.DesignHistoryQuestion
}

// key is what the item names (newsKey).
func (c NewsChange) key() newsKey {
	if c.HistoryUnread != nil {
		return newsKey{unread: c.HistoryUnread.DesignHistoryQuestion}
	}
	return newsKey{pair: c.Changes.VersionPair}
}

// artifact is the document the item names.
func (c NewsChange) artifact() string {
	if c.HistoryUnread != nil {
		return c.HistoryUnread.ArtifactID
	}
	return c.Changes.ArtifactID
}

// to is the approved version the item tells.
func (c NewsChange) to() int {
	if c.HistoryUnread != nil {
		return c.HistoryUnread.To
	}
	return c.Changes.To
}

// NewsMember identifies an affected issue and its phase's recipient. Architect identifies
// the recipient when a member in accepting is owned by an architect other than the root's.
type NewsMember struct {
	Issue     string
	Phase     phase.Phase
	Role      claim.Role
	State     NewsState
	Items     []NewsChange
	Architect string
}

// NewsState is what one member of a tree is told of an approved version, as its root architect's
// summary says it: owed news and sent now, owed news that waits until its holder takes the task it
// holds, owed news and waiting for the next start of its phase, owed news its root architect
// answers itself, or told nothing, for one reason. The daemon picks it from the same facts
// record.OwedNews reads, the delivery it queued, and the change set.
type NewsState string

const (
	// NewsSentNow is a member owed news whose holder gets a task carrying it now: a news-only
	// start to the claim given its phase's current entry, or, for a member in accepting, to the
	// child's architect that owns it (NewsMember.Architect).
	NewsSentNow NewsState = "sent-now"
	// NewsWaitsForTask is a member owed news whose holder, or the child's architect that owns it in
	// accepting, holds a task its worker has not taken yet. That claim takes no second task while
	// one is pending, so no news-only start goes to it now: the news waits until a turn takes that
	// task. The task can carry the news itself; otherwise the sweep's next reconcile queues the
	// start that tells it once the task is taken.
	NewsWaitsForTask NewsState = "waits-for-task"
	// NewsAtNextStart is a member owed news that the next start of its phase's holder carries: a
	// claim owed its phase start, or a phase whose holder has not started yet.
	NewsAtNextStart NewsState = "next-start"
	// NewsYouAnswer means the root architect already holds this member in accepting.
	NewsYouAnswer NewsState = "you-answer"
	// NewsWorkUnchanged is a member told nothing because no version it is owed changes anything of
	// its work: each approved version differs from the version it took in ask blocks alone,
	// or in nothing at all (record.DesignChanges.WorkUnchanged). One state says both, because the
	// reconcile raises such a member by one rule (the daemon's settlementOf) whatever mix of the
	// two its steps hold, so its words must be true of each mix.
	NewsWorkUnchanged NewsState = "work-unchanged"
	// NewsNotConcerned means no recorded change matches a requirement the member's running task cites.
	NewsNotConcerned NewsState = "not-concerned"
	// NewsAlreadyTaken is a member told nothing because its phase already took the approved
	// version: one released after the approval, whose first entry took it as its baseline, or
	// one whose news was confirmed.
	NewsAlreadyTaken NewsState = "already-taken"
	// NewsAdmitted is a member told nothing because it has not started: its first phase starts
	// from the approved version.
	NewsAdmitted NewsState = "admitted"
	// NewsAwaitingPerson is a member told nothing while it waits on a person, since no phase
	// holder works it.
	NewsAwaitingPerson NewsState = "awaiting-person"
	// NewsStopped is a member told nothing while it stands in held (record.UntoldHeld), whatever
	// holds it (its stopped task, the issues beneath it or its failed worker): the release that
	// moves it back into a phase carries what it is owed then.
	NewsStopped NewsState = "stopped"
	// NewsAwaitingChildren is a parent told nothing while it stands in awaiting_children, a
	// Dispatch child of it open (record.UntoldAwaitingChildren): no restart moves it back, and the
	// admission pass's return once no child of it is open (ReturnFromChildren) carries what it is
	// owed then.
	NewsAwaitingChildren NewsState = "awaiting-children"
	// NewsDone is a member told nothing because its work is done.
	NewsDone NewsState = "done"
	// NewsOutOfWorkflow is a member told nothing because its Dispatch status takes it out of the
	// workflow (record.InWorkflow).
	NewsOutOfWorkflow NewsState = "out-of-workflow"
	// NewsMerged means any necessary new work needs a task, not a move back.
	NewsMerged NewsState = "merged"
)

func RenderNews(news News) string {
	if news.Audience == record.AudienceArchitect {
		return strings.Join(architectNews(news), "\n\n")
	}
	return strings.Join(holderNews(news), "\n\n")
}

func holderNews(news News) []string {
	if len(news.Items) == 0 {
		return nil
	}
	if workUnchanged(news.Items) {
		sentences := make([]string, len(news.Items))
		for i, item := range news.Items {
			sentences[i] = nothingChanged(item)
		}
		return []string{strings.Join(sentences, " ")}
	}
	list := []string{fmt.Sprintf("The approved design of %s changed for %s, which you hold in %s:", news.Tree, news.Issue, news.Phase)}
	for _, item := range news.Items {
		if item.Changes.WorkUnchanged() {
			list = append(list, "- "+nothingChanged(item))
			continue
		}
		list = append(list, fmt.Sprintf("- The %s document (%s): %s.", item.Step, item.artifact(), pairWords(item, "your phase")))
		list = append(list, indented(changeLines(news.Tree, item, "your phase"))...)
	}
	return []string{strings.Join(list, "\n"), holderRule(news.Issue, news.Phase)}
}

// nothingChanged is the words that tell a holder an item's new version changed nothing its issue
// holds (record.DesignChanges.WorkUnchanged), and why: the new version holds the same text as the
// version its phase took, or differs from it in ask blocks alone. It names no change list:
// such an item has none.
func nothingChanged(item NewsChange) string {
	changes := item.Changes
	why := "differs from it only in ask blocks"
	if changes.Unchanged {
		why = fmt.Sprintf("holds the same text as version %d", changes.From)
	}
	return fmt.Sprintf("%s Version %d of its %s document (%s) %s.", nothingChangedSince(changes.From), changes.To, item.Step, changes.ArtifactID, why)
}

func holderRule(issue string, p phase.Phase) string {
	if p == phase.Accepting {
		return "Read the named requirements and checks before accepting. Accept only work that meets them. " +
			"If new implementation is needed, add a task for it. Leave other work in place."
	}
	return fmt.Sprintf("Read the named requirements and checks. If the change affects your work, report the version and the effect to the architect of %s. "+
		"Continue work that the change does not affect.", issue)
}

func architectNews(news News) []string {
	var paragraphs []string
	own := make(map[newsKey]bool, len(news.Items))
	for _, item := range news.Items {
		own[item.key()] = true
	}
	if pairs := distinctPairs(news); len(pairs) > 0 {
		list := []string{fmt.Sprintf("The approved design of %s has a new version. What changed, for each pair of versions this news names:", news.Tree)}
		for _, item := range pairs {
			taker := ""
			if own[item.key()] {
				taker = "you"
			}
			line := fmt.Sprintf("- The %s document (%s): %s.", item.Step, item.artifact(), pairWords(item, taker))
			if item.Changes.WorkUnchanged() {
				why := "Only its ask blocks changed"
				if item.Changes.Unchanged {
					why = fmt.Sprintf("It holds the same text as version %d", item.Changes.From)
				}
				list = append(list, line+" "+why+", so nothing any issue holds changed.")
				continue
			}
			list = append(list, line)
			list = append(list, indented(changeLines(news.Tree, item, taker))...)
		}
		paragraphs = append(paragraphs, strings.Join(list, "\n"))
		paragraphs = append(paragraphs, "Change only work that has not started and that this approval makes obsolete. Add tasks for the rest. Other work can continue and merge.")
	}
	if len(news.Members) > 0 {
		list := []string{fmt.Sprintf("Each issue of the tree of %s, with its phase and what it is told:", news.Tree)}
		for _, member := range news.Members {
			list = append(list, fmt.Sprintf("- %s, in %s: %s", member.Issue, member.Phase, memberWords(member)))
		}
		paragraphs = append(paragraphs, strings.Join(list, "\n"))
	}
	return paragraphs
}

// distinctPairs is each step's pair of versions the architect's summary tells of, and each
// question of a review history it could not read, once each (newsKey): the architect's own items
// first, then each member's in the order the members are named.
func distinctPairs(news News) []NewsChange {
	var pairs []NewsChange
	seen := map[newsKey]bool{}
	add := func(items []NewsChange) {
		for _, item := range items {
			if key := item.key(); !seen[key] {
				seen[key] = true
				pairs = append(pairs, item)
			}
		}
	}
	add(news.Items)
	for _, member := range news.Members {
		add(member.Items)
	}
	return pairs
}

func memberWords(member NewsMember) string {
	owes := "owed news of the approved design"
	if len(member.Items) > 0 {
		owed := make([]string, len(member.Items))
		for i, item := range member.Items {
			owed[i] = fmt.Sprintf("version %d of the %s document, %s", item.to(), item.Step, sinceWords(item, "its phase"))
		}
		owes = "owed " + strings.Join(owed, ", and ")
	}
	holder := "the holder of its phase"
	switch {
	case member.Architect == member.Issue:
		holder = "its own architect"
	case member.Architect != "":
		holder = "the architect of " + member.Architect
	case member.Role != "":
		holder = "its " + string(member.Role)
	}
	switch member.State {
	case NewsSentNow:
		return fmt.Sprintf("%s; a task tells %s now.", owes, holder)
	case NewsWaitsForTask:
		return fmt.Sprintf("%s; %s holds a task it has not taken yet, and the news waits until it takes that task.", owes, holder)
	case NewsAtNextStart:
		return fmt.Sprintf("%s; the next start of %s carries it.", owes, holder)
	case NewsYouAnswer:
		return fmt.Sprintf("%s. You hold it in accepting. Accept only work that meets the changed requirements and approved Verification.", owes)
	case NewsWorkUnchanged:
		return "told nothing: the approved version holds the same text as the one it took, apart from ask blocks."
	case NewsNotConcerned:
		return "told nothing: no recorded change matches a requirement its running task cites."
	case NewsAlreadyTaken:
		return "told nothing: its phase already took the approved version."
	case NewsAdmitted:
		return "told nothing: it has not started, and its first phase starts from the approved version."
	case NewsAwaitingPerson:
		return "told nothing while it waits on a person: no phase holder works it."
	case NewsStopped:
		return "told nothing while it is held: the release that moves it back into a phase carries what it is owed then."
	case NewsAwaitingChildren:
		return "told nothing while it waits on its open children: the return that moves it back into its phase once no child " +
			"of it is open carries what it is owed then."
	case NewsDone:
		return "told nothing: its work is done."
	case NewsOutOfWorkflow:
		return "told nothing: its status takes it out of the workflow."
	case NewsMerged:
		return "told nothing: its pull request has merged. Add a task for any new work the approval makes necessary."
	}
	return "told nothing."
}

func pairWords(item NewsChange, taker string) string {
	return fmt.Sprintf("version %d, %s", item.to(), sinceWords(item, taker))
}

func sinceWords(item NewsChange, taker string) string {
	if item.HistoryUnread != nil {
		return "since a version the daemon could not read"
	}
	const first = "the first approved version"
	from := item.Changes.From
	switch {
	case from == 0 && taker == "":
		return first
	case from == 0:
		return fmt.Sprintf("%s; %s took none before it", first, taker)
	case taker == "":
		return fmt.Sprintf("since version %d", from)
	}
	return fmt.Sprintf("since version %d, which %s last took", from, taker)
}

// changeLines is what one item says, line by line: the sections and the blocks of its change set
// that changed, or why the list could not be read, or, for an item whose review history could not
// be read, why the version taker last took could not be read; then the command that prints the new
// version. An empty taker, in the architect's summary, names each issue the item is owed to. An
// item that changed nothing of the work (record.DesignChanges.WorkUnchanged) never reaches it: its
// callers say why nothing changed in place of a list (nothingChanged, architectNews). So a read set
// that names nothing here is a first approval (from version 0, which the reconcile records read with
// nothing named and never asks Dispatch about, handled by the From 0 case below), or one from a
// Dispatch that predates its unchanged answer, which says neither, and the line says only what that
// Dispatch said.
func changeLines(tree string, item NewsChange, taker string) []string {
	changes := item.Changes
	var lines []string
	switch {
	case item.HistoryUnread != nil:
		if taker == "" {
			taker = "each issue owed it"
		}
		lines = append(lines, couldNotRead(fmt.Sprintf("The version %s last took", taker), item.HistoryUnread.Reason))
	case changes.State == record.DesignChangesUnavailable:
		lines = append(lines, couldNotRead("The change list", changes.Reason))
	default:
		if len(changes.Sections) > 0 {
			lines = append(lines, sectionsLine(changes.Sections))
		}
		lines = append(lines, blockLines(item.Step, changes.Blocks)...)
		switch {
		case len(lines) > 0:
		case changes.From == 0:
			lines = append(lines, "No approved version came before it, so read it whole.")
		default:
			lines = append(lines, "Dispatch named no changed section or block of it.")
		}
	}
	return append(lines, fmt.Sprintf("Read it: `dispatch doc-read --issue %s --artifact %s --version %d`", tree, item.artifact(), item.to()))
}

// couldNotRead is the sentence that says subject could not be read, and why where reason says. The
// reason is Dispatch's own error text, or the reconcile's record of it, so it is quoted as a Go
// string (%q), as a heading is (headingName): the quotes mark where text from outside the daemon
// begins and ends, and a newline or a quote inside it is escaped rather than read as words of the
// daemon's own. Its own closing stop and spaces are trimmed first, so the quoted reason ends where
// its words do.
func couldNotRead(subject, reason string) string {
	reason = strings.TrimRight(reason, ". ")
	if reason == "" {
		return subject + " could not be read."
	}
	return fmt.Sprintf("%s could not be read: %q.", subject, reason)
}

// sectionsLine names each top-level unit that changed (sectionName), and how, in Dispatch's own
// word for it: changed, added, removed, or moved for a unit that kept its text and changed its
// place (record.SectionChange).
func sectionsLine(sections []record.SectionChange) string {
	named := make([]string, len(sections))
	for i, section := range sections {
		named[i] = sectionName(section) + " " + section.Change
	}
	return "Sections: " + strings.Join(named, "; ") + "."
}

// sectionName is how a top-level unit is named. A `##` section is named by its heading
// (headingName). A run of the text outside every section, the heading "" with occurrence 0, is
// named by the place Dispatch names it at: before the first section, or after the `##` section
// directly before it. A run with no place, as a Dispatch from before the place names one, is the
// text outside every section, which places it nowhere: such a run can follow any `#` heading, and
// calling it the text before the first section would send the reader to the top of the document
// for a change that stands lower down.
func sectionName(section record.SectionChange) string {
	if section.Heading != "" || section.Occurrence != 0 {
		return headingName(section.Heading, section.Occurrence)
	}
	switch section.Place {
	case dispatch.PlaceBeforeFirstSection:
		return "the text before the first section"
	case dispatch.PlaceAfterSection:
		return "the text after " + headingName(section.AfterHeading, section.AfterOccurrence)
	}
	return "the text outside every section"
}

// headingName is how the `##` section of heading and occurrence is named: its heading quoted, with
// its place among the sections of that heading when an earlier one carries it too. A heading with
// no words, which Dispatch counts from occurrence 1, is named by its place among such headings.
func headingName(heading string, occurrence int) string {
	switch {
	case heading == "":
		return fmt.Sprintf("the %s section with an empty heading", ordinal(occurrence))
	case occurrence > 0:
		return fmt.Sprintf("the %s section headed %q", ordinal(occurrence+1), heading)
	}
	return fmt.Sprintf("%q", heading)
}

// ordinal is n as an ordinal number: 1st, 2nd, 3rd, 4th, 11th, 21st.
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}

// blockLines names the typed blocks of step's document that changed, one line for each type in
// the order the types first appear: the checks of the Verification document (criteria), and
// every other block of the spec. A block's id is the document's own
// text, so it is quoted (%q), as a heading is (headingName).
func blockLines(step record.DesignStep, blocks []record.BlockChange) []string {
	var types []string
	byType := map[string][]string{}
	for _, block := range blocks {
		if (block.Type == "check") != (step == record.DesignStepCriteria) {
			continue
		}
		if _, seen := byType[block.Type]; !seen {
			types = append(types, block.Type)
		}
		byType[block.Type] = append(byType[block.Type], fmt.Sprintf("%q %s", block.ID, block.Change))
	}
	lines := make([]string, len(types))
	for i, blockType := range types {
		lines[i] = blockKind(blockType) + ": " + strings.Join(byType[blockType], "; ") + "."
	}
	return lines
}

// blockKind is the words a line of changed blocks of one type opens with. A type the daemon does
// not name is the document's own text, so it is quoted (%q).
func blockKind(blockType string) string {
	switch blockType {
	case "requirement":
		return "Requirements"
	case "check":
		return "Checks"
	case "plan_task":
		return "Plan tasks"
	case "callout":
		return "Callouts"
	}
	return fmt.Sprintf("Blocks of type %q", blockType)
}

// workUnchanged says whether no item changed anything of the work
// (record.DesignChanges.WorkUnchanged): each changed ask blocks alone, or nothing at all.
func workUnchanged(items []NewsChange) bool {
	for _, item := range items {
		if !item.Changes.WorkUnchanged() {
			return false
		}
	}
	return true
}

// indented is lines under a list item.
func indented(lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = "  " + line
	}
	return out
}
