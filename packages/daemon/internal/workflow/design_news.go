package workflow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/documents"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type News struct {
	Audience    record.DesignAudience
	Tree        string
	Issue       string
	Phase       phase.Phase
	Steps       []record.DesignStep
	Gates       map[record.DesignStep]record.DesignGate
	OpeningOwed bool
	Items       []NewsChange
	Back        []phase.Phase
	Members     []NewsMember
}

type NewsChange struct {
	Step          record.DesignStep
	Changes       record.DesignChanges
	HistoryUnread *record.DesignHistoryUnread
}

type newsKey struct {
	pair   record.VersionPair
	unread record.DesignHistoryQuestion
}

func (c NewsChange) key() newsKey {
	if c.HistoryUnread != nil {
		return newsKey{unread: c.HistoryUnread.DesignHistoryQuestion}
	}
	return newsKey{pair: c.Changes.VersionPair}
}

func (c NewsChange) artifact() string {
	if c.HistoryUnread != nil {
		return c.HistoryUnread.ArtifactID
	}
	return c.Changes.ArtifactID
}

func (c NewsChange) to() int {
	if c.HistoryUnread != nil {
		return c.HistoryUnread.To
	}
	return c.Changes.To
}

type NewsMember struct {
	Issue     string
	Phase     phase.Phase
	Role      claim.Role
	State     NewsState
	Items     []NewsChange
	Architect string
	Back      []phase.Phase
}

type NewsState string

const (
	NewsSentNow          NewsState = "sent-now"
	NewsWaitsForTask     NewsState = "waits-for-task"
	NewsAtNextStart      NewsState = "next-start"
	NewsYouAnswer        NewsState = "you-answer"
	NewsWorkUnchanged    NewsState = "work-unchanged"
	NewsNotConcerned     NewsState = "not-concerned"
	NewsAlreadyTaken     NewsState = "already-taken"
	NewsAdmitted         NewsState = "admitted"
	NewsAwaitingPerson   NewsState = "awaiting-person"
	NewsStopped          NewsState = "stopped"
	NewsAwaitingChildren NewsState = "awaiting-children"
	NewsDone             NewsState = "done"
	NewsOutOfWorkflow    NewsState = "out-of-workflow"
	NewsMerged           NewsState = "merged"
	NewsGateClosed       NewsState = "gate-closed"
)

func RenderNews(news News) string {
	var paragraphs []string
	if news.OpeningOwed {
		merger := news.Audience == record.AudienceHolder && news.Phase == phase.Merging
		if sentence := gateAtSend(news.Tree, news.Steps, news.Gates, merger); sentence != "" {
			paragraphs = append(paragraphs, sentence)
		}
	}
	if news.Audience == record.AudienceArchitect {
		paragraphs = append(paragraphs, architectNews(news)...)
	} else {
		paragraphs = append(paragraphs, holderNews(news)...)
	}
	return strings.Join(paragraphs, "\n\n")
}

func gateAtSend(tree string, steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate, merger bool) string {
	if held, closed := classify.StandingGate(steps, gates); closed {
		return gateClosedSentence(tree, held.Step.OrSpec(), held.ArtifactID, held.LatestVersion, merger)
	}
	var opened record.DesignGate
	var openedStep record.DesignStep
	for _, step := range (record.TreeGate{Steps: steps, Rows: gates}).Required() {
		row, ok := gates[step]
		if !ok || row.ApprovedVersion == nil {
			continue
		}
		if openedStep == "" || row.ApprovedMark.After(opened.ApprovedMark) {
			opened, openedStep = row, step
		}
	}
	if openedStep == "" {
		return ""
	}
	return gateOpenedMessage(tree, openedStep, opened.ArtifactID, *opened.ApprovedVersion, opened.LatestVersion, basisStepsOf(steps, gates))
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
	list = append(list, changedDocuments(news.Tree, "your phase", news.Gates, news.Items)...)
	return []string{strings.Join(list, "\n"), holderRule(news.Issue, news.Phase, news.Back)}
}

// RenderTaskNews presents a newer approval as information for the current assignment, not a new task.
func RenderTaskNews(tree, issue, task string, steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate, items []NewsChange, opening bool) string {
	list := []string{fmt.Sprintf("The approved design of %s changed while you hold task %s of %s:", tree, task, issue)}
	list = append(list, changedDocuments(tree, "your task", gates, items)...)
	text := strings.Join(list, "\n")
	if opening {
		text += "\n\n" + gateAtSend(tree, steps, gates, false)
	}
	return text + "\n\nRead the named sections and checks before you report. If the new version affects your work, address it in this task."
}

func changedDocuments(tree, taker string, gates map[record.DesignStep]record.DesignGate, items []NewsChange) []string {
	var list []string
	for _, item := range items {
		if item.Changes.WorkUnchanged() {
			list = append(list, "- "+nothingChanged(item))
			continue
		}
		basis := basisWords(gates, item)
		list = append(list, fmt.Sprintf("- The %s document (%s): %s.%s", item.Step, item.artifact(), pairWords(item, taker, basis != ""), basis))
		list = append(list, indented(changeLines(tree, item, taker))...)
	}
	return list
}

func nothingChanged(item NewsChange) string {
	changes := item.Changes
	why := "differs from it only in ask blocks"
	if changes.Unchanged {
		why = fmt.Sprintf("holds the same text as version %d", changes.From)
	}
	return fmt.Sprintf("%s Version %d of its %s document (%s) %s.", nothingChangedSince(changes.From), changes.To, item.Step, changes.ArtifactID, why)
}

func holderRule(issue string, p phase.Phase, back []phase.Phase) string {
	switch p {
	case phase.Accepting:
		return "As your prompt says, read each named section and check at the new version, then " + acceptingAnswer(issue, back) +
			", with a reason that names the version and the change."
	case phase.Planning:
		return fmt.Sprintf("As your role's prompt says, read each named section and check at the new version. A stale plan is your own work "+
			"wherever your task places your step, so it does not move back. If your plan is stale, revise `plan.md` in place to match the new version of the design, "+
			"then run the plan review again. If your plan is current, write a `dispatch comment` on %s that names the version and why.", issue)
	}
	return fmt.Sprintf("As your role's prompt says, read each named section and check at the new version: if your work is stale, "+
		"call `request_backward_move` with a reason that names the version and the change; if it is current, write a `dispatch comment` "+
		"on %s that names the version and why; an issue whose pull request has merged never moves back.", issue)
}

func acceptingAnswer(subject string, back []phase.Phase) string {
	if len(back) == 0 {
		return fmt.Sprintf("sign %s off with `sign_off`; its task has no step before the acceptance to move it back to", subject)
	}
	named := make([]string, len(back))
	for i, p := range back {
		named[i] = string(p)
	}
	return fmt.Sprintf("sign %s off with `sign_off`, or call `request_backward_move` to move it back to %s", subject, listed(named, "or"))
}

func MoveBackTargets(line []phase.Phase) ([]phase.Phase, error) {
	at := slices.Index(line, phase.Accepting)
	if at < 0 {
		return nil, fmt.Errorf("the line %v holds no acceptance", line)
	}
	before := line[:at]
	back := []phase.Phase{}
	for i, p := range before {
		if !slices.Contains(before[:i], p) && !slices.Contains(before[i+1:], p) {
			back = append(back, p)
		}
	}
	if len(before) > 0 && len(back) == 0 {
		return nil, fmt.Errorf("the line %v holds no step before an acceptance that a move back reaches", line)
	}
	return back, nil
}

func architectNews(news News) []string {
	var paragraphs []string
	own := make(map[newsKey]bool, len(news.Items))
	for _, item := range news.Items {
		own[item.key()] = true
	}
	if pairs := distinctPairs(news); len(pairs) > 0 {
		opener := fmt.Sprintf("A person approved a new version of the design of %s.", news.Tree)
		if !slices.ContainsFunc(pairs, func(item NewsChange) bool { return basisWords(news.Gates, item) == "" }) {
			opener = fmt.Sprintf("A new version of the design of %s stands approved on an ancestor's approval.", news.Tree)
		}
		list := []string{opener + " What changed, for each pair of versions this news names:"}
		for _, item := range pairs {
			taker := ""
			if own[item.key()] {
				taker = "you"
			}
			basis := basisWords(news.Gates, item)
			line := fmt.Sprintf("- The %s document (%s): %s.%s", item.Step, item.artifact(), pairWords(item, taker, basis != ""), basis)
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
	}
	if len(news.Members) > 0 {
		list := []string{fmt.Sprintf("Each issue of the tree of %s, with its phase and what it is told:", news.Tree)}
		for _, member := range news.Members {
			list = append(list, fmt.Sprintf("- %s, in %s: %s", member.Issue, member.Phase, memberWords(member, news.Gates)))
		}
		paragraphs = append(paragraphs, strings.Join(list, "\n"))
	}
	return paragraphs
}

func basisWords(gates map[record.DesignStep]record.DesignGate, item NewsChange) string {
	gate, ok := gates[item.Step]
	if !ok || !gate.OnBasis() || gate.ApprovedVersion == nil || *gate.ApprovedVersion != item.to() {
		return ""
	}
	return " " + basisSentence(gate)
}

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

func memberWords(member NewsMember, gates map[record.DesignStep]record.DesignGate) string {
	owes := "owed news of the approved design"
	if len(member.Items) > 0 {
		owed := make([]string, len(member.Items))
		for i, item := range member.Items {
			owed[i] = fmt.Sprintf("version %d of the %s document, %s", item.to(), item.Step, sinceWords(item, "its phase", basisWords(gates, item) != ""))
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
		return fmt.Sprintf("%s. You hold it in accepting, so you answer it yourself: read what changed, then %s.", owes, acceptingAnswer("it", member.Back))
	case NewsWorkUnchanged:
		return "told nothing: the approved version holds the same text as the one it took, apart from ask blocks."
	case NewsNotConcerned:
		return "told nothing: only the root's checks changed, and they are the root's alone to prove."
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
		return "told nothing: its pull request has merged, and merged work never moves back. Give the new work to an issue of this tree " +
			"whose pull request is still open, or `dispatch ask` the person."
	case NewsGateClosed:
		return "told nothing yet: the gate closed again before this was sent; what it is owed goes once a person approves the version " +
			"now with its reviewer."
	}
	return "told nothing."
}

func pairWords(item NewsChange, taker string, onBasis bool) string {
	return fmt.Sprintf("version %d, %s", item.to(), sinceWords(item, taker, onBasis))
}

func sinceWords(item NewsChange, taker string, onBasis bool) string {
	if item.HistoryUnread != nil {
		return "since a version the daemon could not read"
	}
	first := "the first version a person approved"
	if onBasis {
		first = "the first approved version"
	}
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

func couldNotRead(subject, reason string) string {
	reason = strings.TrimRight(reason, ". ")
	if reason == "" {
		return subject + " could not be read."
	}
	return fmt.Sprintf("%s could not be read: %q.", subject, reason)
}

func sectionsLine(sections []record.SectionChange) string {
	named := make([]string, len(sections))
	for i, section := range sections {
		named[i] = sectionName(section) + " " + section.Change
	}
	return "Sections: " + strings.Join(named, "; ") + "."
}

func sectionName(section record.SectionChange) string {
	if section.Heading != "" || section.Occurrence != 0 {
		return headingName(section.Heading, section.Occurrence)
	}
	switch section.Place {
	case documents.PlaceBeforeFirstSection:
		return "the text before the first section"
	case documents.PlaceAfterSection:
		return "the text after " + headingName(section.AfterHeading, section.AfterOccurrence)
	}
	return "the text outside every section"
}

func headingName(heading string, occurrence int) string {
	switch {
	case heading == "":
		return fmt.Sprintf("the %s section with an empty heading", ordinal(occurrence))
	case occurrence > 0:
		return fmt.Sprintf("the %s section headed %q", ordinal(occurrence+1), heading)
	}
	return fmt.Sprintf("%q", heading)
}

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

func workUnchanged(items []NewsChange) bool {
	for _, item := range items {
		if !item.Changes.WorkUnchanged() {
			return false
		}
	}
	return true
}

func indented(lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = "  " + line
	}
	return out
}
