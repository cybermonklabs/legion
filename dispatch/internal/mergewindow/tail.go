package mergewindow

import "fmt"

type QueuePlace struct {
	Place int
	QueueEntry
}

type TailPlan struct {
	Refused  string
	Remove   []QueuePlace
	Building []QueuePlace
}

const QueuedState = "QUEUED"

func TailRemovals(s Snapshot) TailPlan {
	disorder := queueDisorder(s.Queue)
	switch {
	case s.QueueCap == 0:
		return TailPlan{Refused: s.Repo + " has no queue cap"}
	case s.Unread != "":
		return TailPlan{Refused: s.Unread}
	case disorder != "":
		return TailPlan{Refused: disorder}
	case s.QueueUnread != "":
		return TailPlan{Refused: s.QueueUnread + " not read"}
	}
	var plan TailPlan
	hindmost := -1
	for k, entry := range s.Queue {
		switch {
		case entry.State == "":
			return TailPlan{Refused: fmt.Sprintf("the state of the merge queue entry at place %d was not recorded", k+1)}
		case entry.State != QueuedState:
			plan.Building = append(plan.Building, QueuePlace{Place: k + 1, QueueEntry: entry})
			hindmost = k
		}
	}
	for k := len(s.Queue) - 1; k > hindmost; k-- {
		plan.Remove = append(plan.Remove, QueuePlace{Place: k + 1, QueueEntry: s.Queue[k]})
	}
	return plan
}

func queueDisorder(queue []QueueEntry) string {
	return QueueDisorder(queue, func(entry QueueEntry) int { return entry.Position })
}

func QueueDisorder[E any](queue []E, position func(E) int) string {
	for k, entry := range queue {
		if at := position(entry); at != k+1 {
			return fmt.Sprintf("the recorded order and GitHub's positions disagree: the entry at place %d is at position %d", k+1, at)
		}
	}
	return ""
}
