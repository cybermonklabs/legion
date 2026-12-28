package main

import (
	"fmt"
	"slices"
	"time"
)

type labelVerdict uint8

const (
	labelUnresolved labelVerdict = iota
	labelMet
	labelMissed
)

type labelDecisionKey struct {
	number int
	at     time.Time
}

type labelDecisionAnswer struct {
	verdict           labelVerdict
	row               journalRow
	closer            time.Time
	reason            string
	hiddenOnly        bool
	closerCouldDecide bool
}

func (r *verdictTimeRecord) labelDecisions(day, end time.Time, pulls map[int]*dayPull, bounded bool) map[labelDecisionKey]labelDecisionAnswer {
	answers := make(map[labelDecisionKey]labelDecisionAnswer)
	population := manifestLabelPopulation(r.SourceManifest)
	covered := labelMoment{day.Add(labelGitHubProcessSkew), end.Add(-labelGitHubProcessSkew)}
	for number, rows := range labelDecisionGroups(r.Decisions, day, end) {
		timeline, matches := labelTimeline(pulls[number], day, end, population[number])
		var passes []verdictPass
		if bounded {
			passes = verifiedVerdictPasses(r.DecisionPassPages[number], number, r.LatestCommittedInput)
		}
		for _, row := range rows {
			if !within(row.EventAt, day, end) {
				continue
			}
			key := labelDecisionKey{number, row.DecidedAt.UTC()}
			if _, checked := answers[key]; checked {
				continue
			}
			if !readableLabelDecision(row) {
				answers[key] = labelDecisionAnswer{row: row, reason: "the journal decision time, verdict or peer deadline is invalid"}
				continue
			}
			if !bounded || len(r.SourceManifest) == 0 || !matches {
				answers[key] = labelDecisionAnswer{row: row, reason: "the independent source manifest and GitHub timeline do not establish label coverage"}
				continue
			}
			closer, conflict := labelKnownCloser(row, rows)
			if conflict {
				answers[key] = labelDecisionAnswer{row: row, reason: "the journal has conflicting decisions at this time"}
				continue
			}
			if recorded := recordedVerdictCloser(row, passes); !recorded.IsZero() && !recorded.After(covered.last) && (closer.IsZero() || recorded.Before(closer)) {
				closer = recorded
			}
			answers[key] = decideLabel(timeline, covered, row, rows, closer)
		}
	}
	return answers
}

func decideLabel(events []labelTimelineEvent, covered labelMoment, row journalRow, rows []journalRow, closer time.Time) labelDecisionAnswer {
	answer := labelDecisionAnswer{row: row, closer: closer}
	at := *row.DecidedAt
	if at.Before(covered.first) || !at.Before(covered.last) {
		answer.reason = "the decision may fall outside the manifest's UTC day"
		return answer
	}
	if row.inPeerGap() {
		for _, event := range events {
			if event.couldBeApp() && event.couldChangeHeld() && event.mayBeBetween(at, closer) {
				answer.reason = "S2: an App label change could follow a pre-gap request or a closer absent from the journal"
				return answer
			}
		}
		if covered.last.Before(closer) {
			answer.reason = "the source manifest does not cover the latest possible gap end"
			return answer
		}
		answer.verdict = labelMet
		return answer
	}
	want := row.Verdict == "held"
	state, matching, mismatching := uint8(3), false, false
	wantState := uint8(1)
	if want {
		wantState = 2
	}
	beforeLo := 0
	for i, event := range events {
		if !event.moment.last.IsZero() && event.moment.last.Before(at) {
			beforeLo = i + 1
		}
	}
	beforeHi := 0
	for beforeHi < len(events) && !events[beforeHi].moment.first.After(at) {
		beforeHi++
	}
	firstRepair, lastCertainRepair := -1, -1
	for i, event := range events {
		if !event.couldBeApp() || !event.couldChangeHeld() || event.add != want || !event.mayBeBetween(at, closer) {
			continue
		}
		if firstRepair < 0 {
			firstRepair = i
		}
		if event.app && event.name == heldLabel && (closer.IsZero() || !event.moment.last.IsZero() && event.moment.last.Before(closer)) {
			lastCertainRepair = i
		}
	}
	possibleTamper, possibleReversal, hiddenChangesMet := true, false, true
	possibleMatchedTamper, possibleMatchedReversal := false, false
	for place := 0; place <= beforeHi; place++ {
		if place > 0 {
			event := events[place-1]
			if event.couldChangeHeld() {
				after := uint8(1)
				if event.add {
					after = 2
				}
				if event.add != want {
					possibleTamper = !event.app || event.name == "" && possibleTamper
					if !event.app {
						matched, _ := labelTriggerCandidates(row, rows, event)
						possibleMatchedTamper = matched || event.name == "" && possibleMatchedTamper
					} else if event.name != "" {
						possibleMatchedTamper = false
					}
				} else if possibleTamper && event.maybeHuman {
					possibleReversal = true
					possibleMatchedReversal = possibleMatchedReversal || possibleMatchedTamper
				}
				if event.name == "" {
					state |= after
				} else {
					if event.add == want {
						possibleTamper, possibleMatchedTamper = false, false
					}
					state = after
				}
			}
		}
		if place < beforeLo {
			continue
		}
		if state&wantState != 0 {
			if possibleReversal {
				answer.reason = "S1: a person could have reversed a label-only change before the decision"
				if !possibleMatchedReversal {
					answer.reason += ", with no matching webhook in the decision journal"
				}
				return answer
			}
			matching = true
		}
		if state&(3^wantState) != 0 {
			mismatching = true
			hiddenChangesMet = hiddenChangesMet && lastCertainRepair >= place
		}
	}
	switch {
	case !mismatching:
		answer.verdict = labelMet
	case !matching && firstRepair < 0:
		answer.verdict = labelMissed
		if closer.IsZero() || covered.last.Before(closer) {
			answer.verdict = labelUnresolved
			answer.closerCouldDecide = true
			answer.reason = "a repair could occur outside the manifest's coverage before the window closes"
		}
	case firstRepair >= 0:
		answer.closerCouldDecide = !matching
		answer.reason = "a decision missing from the journal may close the window before a possible App repair"
		answer.hiddenOnly = hiddenChangesMet
	default:
		answer.reason = "the held label may already match at the decision, depending on event order or label identity"
	}
	return answer
}

func (e labelTimelineEvent) couldChangeHeld() bool { return e.name == "" || e.name == heldLabel }

func (e labelTimelineEvent) couldBeApp() bool { return e.app || e.maybeHuman }

func (e labelTimelineEvent) mayBeBetween(after, before time.Time) bool {
	return (e.moment.last.IsZero() || !e.moment.last.Before(after)) && (before.IsZero() || e.moment.first.IsZero() || e.moment.first.Before(before))
}

func (r *verdictTimeRecord) checkLabelWrites(day, end time.Time, pulls map[int]*dayPull, _ map[int][]repoActivity, out *result) {
	if !r.CollectionStartedAt.IsZero() {
		ready := end.AddDate(0, 0, 1).Add(labelCollectionMargin)
		if r.CollectionStartedAt.Before(ready) {
			out.unread("label decision collection may still change; record the day at or after %s", ready.Format(time.RFC3339Nano))
			return
		}
	}
	bounded, unordered := r.labelDecisions(day, end, pulls, true), r.labelDecisions(day, end, pulls, false)
	if len(bounded) == 0 {
		out.unread("the label writer is active, but the journal holds no pull request decisions on %s", day.Format(time.DateOnly))
	}
	keys := make([]labelDecisionKey, 0, len(bounded))
	for key := range bounded {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b labelDecisionKey) int {
		if cmp := a.at.Compare(b.at); cmp != 0 {
			return cmp
		}
		return a.number - b.number
	})
	var met, missed, unknown, skew, hidden int
	for _, key := range keys {
		answer := bounded[key]
		if answer.verdict != labelUnresolved && unordered[key].verdict == labelUnresolved {
			skew++
		}
		if answer.hiddenOnly {
			hidden++
		}
		at := key.at.Format(time.RFC3339Nano)
		switch answer.verdict {
		case labelMet:
			met++
		case labelMissed:
			missed++
			out.decisiveFailure = true
			close := ""
			if !answer.closer.IsZero() {
				close = " before its window closed at " + answer.closer.Format(time.RFC3339Nano)
			}
			change := "stayed"
			if answer.row.Changed {
				change = "changed to"
			}
			out.fail("#%d %s %s at %s while %s did not match it, and no repair by App %d follows%s",
				key.number, change, answer.row.Verdict, at, heldLabel, labelWriterAppID, close)
		case labelUnresolved:
			unknown++
			out.unread("#%d's %s decision at %s: %s", key.number, answer.row.Verdict, at, answer.reason)
		}
	}
	out.summary = append(out.summary, r.DecisionPassNotes...)
	attempts, unmatched, unread := labelUnmatchedWrites(r.LabelWrites, pulls, day, end)
	out.summary = append(out.summary,
		fmt.Sprintf("label decisions on %s: %d met, %d missed, %d unknown, %d unknown due to a possible hidden closer; %d attempts, %d successful rows with no plausible observed App event, %d with unread issue events",
			day.Format(time.DateOnly), met, missed, unknown, hidden, attempts, len(unmatched), len(unread)),
		fmt.Sprintf("label clock assumptions: Dispatch/PostgreSQL %s, GitHub/Dispatch %s, GitHub/PostgreSQL %s; %d decisions depend on these bounds",
			labelProcessDatabaseSkew, labelGitHubProcessSkew, labelGitHubDatabaseSkew, skew))
	for _, write := range unmatched {
		out.summary = append(out.summary, fmt.Sprintf("label write #%d %s on %s at %s has no plausible observed App event",
			write.Number, write.Action, write.Head, write.WrittenAt.Format(time.RFC3339Nano)))
	}
	for _, write := range unread {
		out.summary = append(out.summary, fmt.Sprintf("label write #%d %s on %s at %s has no readable issue history",
			write.Number, write.Action, write.Head, write.WrittenAt.Format(time.RFC3339Nano)))
	}
}
