package projection

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func waitingLineReason(entry record.LineEntry, partLength, otherAhead int) string {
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
			if entry.Blocked {
				waits = append(waits, "to wait on blockers Dispatch reports unfinished")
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
		waited := len(entry.Waits) > 0 || entry.Blocked
		if entry.Kind == record.LineWaitingOnIssue && !waited && entry.WaitingOn == "" {
			came += ", and that wait has ended"
		}
		place := fmt.Sprintf("It is %s of %s whose work came back", englishOrdinal(entry.PartPlace), issuesCounted(partLength))
		if entry.Holds {
			return came + ". " + place + "." + holdsItsSlot
		}
		if entry.Kind == record.LineWaitingOnIssue && entry.WaitingOn != "" {
			return came + ". " + place + "." + takesItsRowBack
		}
		if entry.Kind == record.LineWaitingOnIssue && waited {
			return came + ". " + place + "." + waitsItsTurn
		}
		if otherAhead == 0 {
			return fmt.Sprintf("%s. %s, and no issue that has not started stands ahead of it.", came, place)
		}
		return fmt.Sprintf("%s. %s, and %s that %s not started %s ahead of it in Dispatch's delivery rank.",
			came, place, issuesCounted(otherAhead), haveOrHas(otherAhead), standOrStands(otherAhead))
	case record.PartStarting:
		place := fmt.Sprintf("It is %s of %s that %s not started, in Dispatch's delivery rank",
			englishOrdinal(entry.PartPlace), issuesCounted(partLength), haveOrHas(partLength))
		switch {
		case entry.Holds:
			return "It has not started. " + place + "." + holdsItsSlot
		case otherAhead == 0:
			return "It has not started. " + place + "."
		}
		return fmt.Sprintf("It has not started. %s, and %s whose work came back %s ahead of it.",
			place, issuesCounted(otherAhead), standOrStands(otherAhead))
	}
	return ""
}

func haveOrHas(n int) string {
	if n == 1 {
		return "has"
	}
	return "have"
}

func standOrStands(n int) string {
	if n == 1 {
		return "stands"
	}
	return "stand"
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
