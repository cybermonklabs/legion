package main

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolenotice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const leftNamesShown = 8

func joinLines(first string, lines []string, last string) string {
	return first + "\n- " + strings.Join(lines, "\n- ") + "\n" + last
}

func shownTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func namesATime(change native.TransferChange, mailFrom time.Time) bool {
	back := change.Start.Back
	return !missingInReturn(change, mailFrom).IsZero() || back != nil && back.Left != nil && !back.Left.OldestAt.IsZero()
}

func linesOfLoss(change native.TransferChange, from time.Time) (lines []string) {
	start := change.Start
	since, _ := start.MissingSince()
	open := len(start.Lost) > 0 && start.Lost[0].OpenStart
	switch {
	case !since.IsZero() && open:
		lines = append(lines, "Messages from "+shownTime(since)+" on can be missing, and older ones too.")
	case !since.IsZero():
		lines = append(lines, "Messages from "+shownTime(since)+" on can be missing.")
	}
	if start.Reason != "" {
		lines = append(lines, "Envoy does not know which message your session read last. Messages from "+shownTime(from)+" on can come again, and older ones can be missing.")
	}
	if start.Reason == native.FloorUnknownNoList {
		lines = append(lines, "Envoy no longer knows which topics your session followed last, so check which topics it follows now.")
	}
	if start.Back == nil {
		return lines
	}
	if unread := start.Back.UnreadSince; !unread.IsZero() {
		lines = append(lines, "Your session had not read all messages from "+shownTime(unread)+" on. Those on topics that it has stopped following since then do not come again.")
	}
	if went := start.Back.WentTo; went != nil {
		lines = append(lines, "Messages for your session from "+shownTime(went.Since)+" on went to the session "+rolenotice.ShownValue(went.SessionID)+".")
	}
	return lines
}

func linesOfTopics(sessionID string, topics []string) []string {
	var gone int
	var names []string
	for _, topic := range topics {
		if !bus.ReachesPrivateStreamSubject(sessionID, topic, nil) {
			continue
		}
		if gone++; len(topic) <= native.LeftNameMaxBytes {
			names = append(names, topic)
		}
	}
	if gone == 0 {
		return nil
	}
	them := "it"
	if gone > 1 {
		them = "them"
	}
	which := cmp.Or(shownNames(names, len(names) < gone), "a topic with a very long name")
	return []string{"Your session no longer follows " + which + ", because this path does not bring " + them + ". Follow narrower topics instead."}
}

func linesOfLeft(back *native.TransferBack) (lines []string) {
	if back == nil || back.Left == nil {
		return nil
	}
	left := back.Left
	switch {
	case !left.Known:
		lines = append(lines, "Messages can have been left behind that wait unread. Envoy could not count them.")
	case left.Messages > 0:
		line := fmt.Sprintf("%d messages wait unread and do not come to your session", left.Messages)
		if !left.OldestAt.IsZero() {
			line += ", the oldest from " + shownTime(left.OldestAt)
		}
		if sessions := shownNames(left.Sessions, left.MoreSessions > 0); sessions != "" {
			line += ". They are for " + sessions
		}
		if senders := shownNames(left.Senders, left.MoreSenders); senders != "" {
			line += ". They are from " + senders
		}
		lines = append(lines, line+".")
	}
	if subagents := shownNames(left.Subagents, left.MoreSubagents > 0); subagents != "" {
		lines = append(lines, "Messages to these subagents of your session do not come again: "+subagents+".")
	} else if left.MoreSubagents > 0 {
		lines = append(lines, "Messages to some subagents of your session do not come again. Envoy cannot show their names.")
	}
	return lines
}

func shownNames(names []string, more bool) string {
	if len(names) > leftNamesShown {
		names, more = names[:leftNamesShown], true
	}
	shown := strings.Join(names, ", ")
	switch {
	case shown == "":
		return ""
	case more:
		return shown + " and others"
	}
	return shown
}
