package projection

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const waitingForRank = "The daemon starts no issue from the line until it reads the project's order in Dispatch."

const waitingWithNoRankRoute = "Dispatch has no route for the order that the daemon reads, so the line takes the order before the reader release: priority first, then the work that came back, then new starts by board rank."

func fallbackLineReason(entry record.LineEntry) string {
	switch {
	case entry.Holds:
		return waitingWithNoRankRoute + holdsItsSlot
	case entry.Kind == record.LineWaitingOnIssue && entry.WaitingOn != "":
		return waitingWithNoRankRoute + takesItsRowBack
	case entry.Kind == record.LineWaitingOnIssue && len(entry.Waits) > 0:
		return waitingWithNoRankRoute + waitsItsTurn
	}
	return waitingWithNoRankRoute
}

func readyTaskLineReason(place, length int) string {
	return fmt.Sprintf("Its task is ready. It is %s of %s on the waiting line from Dispatch's delivery rank.",
		englishOrdinal(place), issuesCounted(length))
}

func waitingLineReason(entry record.LineEntry, partLength, returnsAhead int) string {
	if entry.PartPlace == 0 {
		return waitingForRank
	}
	switch entry.Part {
	case record.PartReturned:
		came := ""
		switch entry.Kind {
		case record.LineReturning:
			came = "Its work came back"
		case record.LineAnswered:
			came = "A person answered it, and its work came back"
		case record.LineFirstPhase:
			came = "Its design gate opened"
		case record.LineWaitingOnIssue:
			var waits []string
			if len(entry.Waits) > 0 {
				waits = append(waits, "to wait on "+strings.Join(entry.Waits, ", "))
			}
			if entry.WaitingOn != "" {
				waits = append(waits, fmt.Sprintf("for its worker's declared wait (%q)", entry.WaitingOn))
			}
			came = "It gave its admission slot back to wait on another issue"
			if len(waits) > 0 {
				came = "It gave its admission slot back " + strings.Join(waits, " and ")
			}
		}
		if !entry.Since.IsZero() {
			came += " at " + entry.Since.UTC().Format(time.RFC3339)
		}
		if entry.Kind == record.LineWaitingOnIssue && len(entry.Waits) == 0 && entry.WaitingOn == "" {
			came += ", and that wait has ended"
		}
		place := fmt.Sprintf("It is %s of %s whose work came back", englishOrdinal(entry.PartPlace), issuesCounted(partLength))
		if entry.Holds {
			return came + ". " + place + "." + holdsItsSlot
		}
		if entry.Kind == record.LineWaitingOnIssue && entry.WaitingOn != "" {
			return came + ". " + place + "." + takesItsRowBack
		}
		if entry.Kind == record.LineWaitingOnIssue && len(entry.Waits) > 0 {
			return came + ". " + place + "." + waitsItsTurn
		}
		takes := "they take the free slots"
		switch {
		case partLength == 1:
			takes = "it takes the free slots"
		case returnsAhead < partLength:
			takes = "it takes a free slot"
		}
		return fmt.Sprintf("%s. %s, and %s before the issues that have not started.", came, place, takes)
	case record.PartStarting:
		started := "have"
		if partLength == 1 {
			started = "has"
		}
		place := fmt.Sprintf("It is %s of %s that %s not started, in Dispatch's delivery rank",
			englishOrdinal(entry.PartPlace), issuesCounted(partLength), started)
		switch {
		case entry.Holds:
			return "It has not started. " + place + "." + holdsItsSlot
		case returnsAhead == 0:
			return "It has not started. " + place + "."
		}
		stand := "stand"
		if returnsAhead == 1 {
			stand = "stands"
		}
		return fmt.Sprintf("It has not started. %s, and %s whose work came back %s ahead of all of them.",
			place, issuesCounted(returnsAhead), stand)
	}
	return ""
}

const holdsItsSlot = " It already holds its admission slot, so it resumes at the next pass whatever the cap says."

const waitsItsTurn = " The promotion passes over it while that wait lasts, and after the wait it takes a free slot again by itself."

const takesItsRowBack = " The promotion passes over it while that wait lasts, and when the wait ends it takes its row back whether or not one is free."

const operatorHoldsItsTree = " The operator holds its tree: an operator spawn opened that tree under this root's key and its cleanup has not confirmed, so the promotion passes over it until the operator's close of that tree confirms its cleanup."

func operatorHeldReason(reason string, entry record.LineEntry, lifecycles map[string]treelifecycle.Lifecycle) string {
	if reason == "" || entry.Kind != record.LineQueuedRoot || !lifecycles[entry.Issue.Tree].HeldByOperator() {
		return reason
	}
	return reason + operatorHoldsItsTree
}

func englishOrdinal(n int) string {
	suffix := "th"
	if tens := n % 100; tens < 11 || tens > 13 {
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

func issuesCounted(n int) string {
	if n == 1 {
		return "1 issue"
	}
	return fmt.Sprintf("%d issues", n)
}
