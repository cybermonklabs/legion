// Package projection: this file holds the waiting line's own sentence — what every member of
// the line is told about its place in it (api.WaitingLineView.Reason) — and the two helpers
// that count in English for it. The fill of the line is its one caller (Project, project.go),
// and waiting_line_reason_test.go beside it renders the entries themselves and reads no
// database. The sentences of `why` are the file next to it (why.go).
package projection

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const waitingForRank = "The daemon starts no issue from the line until it reads Dispatch's delivery rank decision."

func unrankedLineReason(ranked int) string {
	return fmt.Sprintf("Dispatch's last delivery rank decision does not rank it, so it waits behind the %s "+
		"that decision ranks until the daemon reads the next decision.", issuesCounted(ranked))
}

const waitingWithNoRankRoute = "Dispatch serves no delivery-rank route, so the line takes the order before the reader release: priority first, then the work that came back, then new starts by board rank."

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

func waitingLineReason(entry record.LineEntry, partLength, returnedLength int) string {
	if entry.Band == "" {
		return waitingForRank
	}
	placed, band := "", ""
	if entry.Band != record.BandAll {
		placed = priorityPlaced(entry) + " "
		band = " " + bandWords(entry.Priority)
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
		place := fmt.Sprintf("%sIt is %s of %s%s whose work came back",
			placed, englishOrdinal(entry.PartPlace), issuesCounted(partLength), band)
		if entry.Holds {
			return came + ". " + place + "." + holdsItsSlot
		}
		if entry.Kind == record.LineWaitingOnIssue && entry.WaitingOn != "" {
			return came + ". " + place + "." + takesItsRowBack
		}
		if entry.Kind == record.LineWaitingOnIssue && len(entry.Waits) > 0 {
			return came + ". " + place + "." + waitsItsTurn
		}
		takes := "they take"
		if partLength == 1 {
			takes = "it takes"
		}
		return fmt.Sprintf("%s. %s, and %s the free slots before the issues%s that have not started.", came, place, takes, band)
	case record.PartStarting:
		started := "have"
		if partLength == 1 {
			started = "has"
		}
		place := fmt.Sprintf("%sIt is %s of %s%s that %s not started, in Dispatch's delivery rank",
			placed, englishOrdinal(entry.PartPlace), issuesCounted(partLength), band, started)
		switch {
		case entry.Holds:
			return "It has not started. " + place + "." + holdsItsSlot
		case returnedLength == 0:
			return "It has not started. " + place + "."
		}
		stand := "stand"
		if returnedLength == 1 {
			stand = "stands"
		}
		return fmt.Sprintf("It has not started. %s, and %s%s whose work came back %s ahead of all of them.",
			place, issuesCounted(returnedLength), band, stand)
	}
	return ""
}

func bandWords(priority record.Priority) string {
	if priority == record.NoPriority {
		return "with no priority"
	}
	return "at " + priority.String()
}

func priorityPlaced(entry record.LineEntry) string {
	if entry.Priority == record.NoPriority {
		return "It has no priority, so it waits after every issue at P0 to P3."
	}
	at := "It waits at " + entry.Priority.String()
	base := entry.Issue.AdmissionPriority()
	switch {
	case base == record.NoPriority || entry.Priority < base:
		return at + ", from the rank of an issue it blocks."
	case base == entry.Priority && entry.Issue.Resolved.Known && entry.Issue.Resolved.From != "":
		return at + ", the priority of " + entry.Issue.Resolved.From + ", the nearest issue above it in Dispatch that has one."
	case base == entry.Priority:
		return at + ", its own priority."
	default:
		return at + "."
	}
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
