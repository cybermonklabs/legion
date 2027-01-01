package main

import (
	"slices"
	"strconv"
	"time"
)

type referenceLabelAnswer struct {
	met, missed, unresolved bool
}

func (a referenceLabelAnswer) status() verdictSimStatus {
	switch {
	case a.met && !a.missed && !a.unresolved:
		return verdictSimMet
	case a.missed && !a.met && !a.unresolved:
		return verdictSimMissed
	default:
		return verdictSimUnknown
	}
}

func referenceLabelDecisions(r verdictTimeRecord, bounded bool) map[verdictSimKey]verdictSimStatus {
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		panic(err)
	}
	from, end, through := day.AddDate(0, 0, -1), day.AddDate(0, 0, 1), day.AddDate(0, 0, 2)
	pulls := make(map[int]dayPull, len(r.PullRequests))
	for _, p := range r.PullRequests {
		pulls[p.Number] = p
	}
	out := make(map[verdictSimKey]verdictSimStatus)
	for _, row := range r.Decisions {
		if row.Number == 0 || row.EventAt.Before(day) || !row.EventAt.Before(end) || row.DecidedAt == nil || row.Verdict == "" {
			continue
		}
		var evidence []journalRow
		for _, next := range r.Decisions {
			if next.Number == row.Number && !next.EventAt.Before(from) && next.EventAt.Before(through) {
				evidence = append(evidence, next)
			}
		}
		key := verdictSimKey{row.Number, row.DecidedAt.UTC()}
		out[key] = referenceOneDecision(pulls[row.Number], row, evidence, r.SourceManifest, day, end, bounded, r.MergeBotAppID).status()
	}
	return out
}

func referenceOneDecision(p dayPull, row journalRow, rows []journalRow, manifest []verdictManifestEvent, day, end time.Time, bounded bool, app int64) referenceLabelAnswer {
	if p.Number == 0 || p.IssueEvents == nil || row.DecidedAt == nil || row.DecidedAt.IsZero() ||
		row.PeerReadUntil != nil && row.PeerReadUntil.IsZero() {
		return referenceLabelAnswer{unresolved: true}
	}
	lastCovered := end.Add(-3 * time.Second)
	if len(manifest) == 0 || !bounded || row.DecidedAt.Add(-3*time.Second).Before(day) || !row.DecidedAt.Before(lastCovered) {
		return referenceLabelAnswer{unresolved: true}
	}
	switch row.Verdict {
	case "held", "free", "unread":
	default:
		return referenceLabelAnswer{unresolved: true}
	}
	gap := row.Verdict == "unread" && row.PeerReadUntil != nil && row.DecidedAt.Before(*row.PeerReadUntil)
	var closeAt time.Time
	if gap {
		closeAt = *row.PeerReadUntil
	}
	for _, next := range rows {
		if next.DecidedAt == nil || next.Verdict == "" {
			continue
		}
		peer := next.Verdict == "unread" && next.PeerReadUntil != nil && next.DecidedAt.Before(*next.PeerReadUntil)
		if next.DecidedAt.Equal(*row.DecidedAt) {
			differentDeadline := (next.PeerReadUntil == nil) != (row.PeerReadUntil == nil)
			if next.PeerReadUntil != nil && row.PeerReadUntil != nil {
				differentDeadline = !next.PeerReadUntil.Equal(*row.PeerReadUntil)
			}
			if next.Verdict != row.Verdict || next.Head != row.Head || differentDeadline {
				return referenceLabelAnswer{unresolved: true}
			}
		}
		nextEarliest, nextLatest := next.DecidedAt.Add(-2*time.Second), next.DecidedAt.Add(2*time.Second)
		subjectEarliest, subjectLatest := row.DecidedAt.Add(-2*time.Second), row.DecidedAt.Add(2*time.Second)
		if !nextEarliest.After(subjectLatest) || next.PeerReadUntil != nil && next.PeerReadUntil.IsZero() {
			continue
		}
		switch next.Verdict {
		case "held", "free", "unread":
		default:
			continue
		}
		sameHead := next.Head == row.Head || next.Head == "" || row.Head == ""
		sameObligation := (next.Verdict == "held") == (row.Verdict == "held") && peer == gap
		if !sameHead || !sameObligation || gap && (next.Changed || next.Kind == "peer_read_decision") {
			last := row.DecidedAt.Add(nextLatest.Sub(subjectEarliest))
			if closeAt.IsZero() || last.Before(closeAt) {
				closeAt = last
			}
		}
	}
	labelRows := make([]verdictManifestEvent, 0)
	for _, item := range manifest {
		if item.Number == p.Number && item.Source == "github" && (item.Kind == "labeled" || item.Kind == "unlabeled") {
			labelRows = append(labelRows, item)
		}
	}
	used := make([]bool, len(labelRows))
	type choice struct {
		event                       issueEvent
		label, unnamed, app, person bool
		begin, end                  time.Time
	}
	var events []choice
	seen := map[int64]bool{}
	for _, event := range p.IssueEvents {
		if event.Event != "labeled" && event.Event != "unlabeled" {
			continue
		}
		if event.CreatedAt.IsZero() {
			return referenceLabelAnswer{unresolved: true}
		}
		if event.CreatedAt.Before(day) || !event.CreatedAt.Before(end) {
			continue
		}
		found := false
		for j, item := range labelRows {
			if !used[j] && item.Kind == event.Event && item.At.Equal(event.CreatedAt) {
				found, used[j] = true, true
				break
			}
		}
		if !found || event.ID <= 0 || seen[event.ID] {
			return referenceLabelAnswer{unresolved: true}
		}
		seen[event.ID] = true
		label := event.Label != nil && event.Label.Name == "merge-window:held"
		unnamed := event.Label == nil || event.Label.Name == ""
		c := choice{event: event, label: label, unnamed: unnamed,
			app: event.App != nil && event.App.ID == app, person: event.App == nil || event.App.ID <= 0}
		c.begin = event.CreatedAt.Truncate(time.Second).Add(-3 * time.Second)
		c.end = event.CreatedAt.Truncate(time.Second).Add(4*time.Second - time.Nanosecond)
		events = append(events, c)
	}
	if len(labelRows) != len(events) || gap && closeAt.After(lastCovered) {
		return referenceLabelAnswer{unresolved: true}
	}
	repairWindowCovered := !closeAt.IsZero() && !closeAt.After(lastCovered)

	want := row.Verdict == "held"
	before, during, after := 0, 1, 2
	var answer referenceLabelAnswer
	minimum := time.Date(1700, 1, 1, 0, 0, 0, 0, time.UTC)
	wantedWrites := make([]bool, len(events))
	places := make([]int, len(events))
	var walk func(int, int, time.Time)
	walk = func(i, place int, timeAt time.Time) {
		if answer.unresolved && answer.met && answer.missed {
			return
		}
		if i == len(events) {
			for _, initial := range []bool{false, true} {
				state, tamper, repaired, disturbed := initial, initial != want, false, false
				reversed := false
				for j, e := range events {
					if !wantedWrites[j] {
						continue
					}
					on := e.event.Event == "labeled"
					switch places[j] {
					case before:
						if on != want {
							tamper = !e.app
						} else {
							reversed = reversed || tamper && e.person
							tamper = false
						}
						state = on
					case during:
						if e.app || e.person {
							disturbed = true
							repaired = repaired || on == want
						}
					}
				}
				if gap {
					answer.met = true
					answer.unresolved = answer.unresolved || disturbed
				} else {
					answer.met = answer.met || state == want || repaired
					answer.missed = answer.missed || state != want
					answer.unresolved = answer.unresolved || state == want && reversed || state != want && !repairWindowCovered
				}
			}
			return
		}
		event := events[i]
		for location := place; location <= after; location++ {
			if location == after && closeAt.IsZero() {
				continue
			}
			candidate, deadline := timeAt, event.end
			if event.begin.After(candidate) {
				candidate = event.begin
			}
			switch location {
			case before:
				if deadline.IsZero() || row.DecidedAt.Before(deadline) {
					deadline = *row.DecidedAt
				}
			case during:
				if row.DecidedAt.After(candidate) {
					candidate = *row.DecidedAt
				}
				if !closeAt.IsZero() {
					last := closeAt.Add(-time.Nanosecond)
					if deadline.IsZero() || last.Before(deadline) {
						deadline = last
					}
				}
			case after:
				if closeAt.After(candidate) {
					candidate = closeAt
				}
			}
			if !deadline.IsZero() && candidate.After(deadline) {
				continue
			}
			places[i], wantedWrites[i] = location, event.label
			walk(i+1, location, candidate)
			if event.unnamed {
				wantedWrites[i] = true
				walk(i+1, location, candidate)
			}
		}
	}
	walk(0, before, minimum)
	return answer
}

func referenceVerdictTimeExit(record verdictTimeRecord, baseline []verdictManifestEvent) int {
	day, err := time.Parse(time.DateOnly, record.Day)
	if err != nil {
		return 3
	}
	end := day.Add(24 * time.Hour)
	active := record.LabelWrites != nil
	if record.Branch == "" || record.MergeBotAppID <= 0 {
		return 3
	}
	if !active {
		if !record.LabelsAbsent {
			return 3
		}
		if writer := record.LabelWriter; writer != nil {
			if writer.MergedAt == nil && writer.State != "open" || writer.MergedAt != nil && writer.MergedAt.Before(end) {
				return 3
			}
		} else {
			for _, pull := range record.PullRequests {
				for _, event := range pull.IssueEvents {
					if (event.Event == "labeled" || event.Event == "unlabeled") && event.Label != nil && event.Label.Name == "merge-window:held" &&
						event.App != nil && event.App.ID == record.MergeBotAppID && event.CreatedAt.Before(end) {
						return 3
					}
				}
			}
		}
	}
	sourceExit, compareLabels := referenceSourceExit(record, baseline, day, end)
	if !active || !compareLabels || sourceExit == 1 {
		return sourceExit
	}
	if !record.CollectionStartedAt.IsZero() && record.CollectionStartedAt.Before(day.Add(49*time.Hour)) {
		return 3
	}
	labels := referenceLabelDecisions(record, true)
	exit := sourceExit
	for _, decision := range labels {
		switch decision {
		case verdictSimMissed:
			return 1
		case verdictSimUnknown:
			exit = 3
		}
	}
	if len(labels) == 0 {
		return 3
	}
	return exit
}

func referenceSourceExit(record verdictTimeRecord, baseline []verdictManifestEvent, day, end time.Time) (int, bool) {
	if len(record.ReadErrors) > 0 || record.WorkflowChanges == nil {
		return 3, false
	}
	for _, pull := range record.PullRequests {
		if pull.IssueEvents == nil {
			return 3, false
		}
	}
	events := referenceReplayEvents(record, baseline, day, end)
	if len(events) == 0 {
		return 3, false
	}
	missing := false
	if manifest := record.SourceManifest; manifest != nil {
		switch referenceManifestExit(manifest, events, day, end) {
		case 3:
			return 3, false
		case 1:
			missing = true
		}
	}
	slices.SortStableFunc(events, func(a, b sourceEvent) int { return a.at.Compare(b.at) })
	rows := slices.Clone(record.Decisions)
	measured, late, malformed := 0, 0, false
	for _, event := range events {
		next := referenceDecisionRow(rows, event)
		if next < 0 {
			missing = true
			continue
		}
		row := rows[next]
		rows = slices.Delete(rows, next, next+1)
		if event.source == "dispatch" && (row.EventAt.Before(event.at) || row.EventAt.After(event.at.Add(event.lag))) {
			missing = true
		}
		switch {
		case row.DecidedAt == nil:
			missing = true
		case row.DecidedAt.IsZero():
			malformed = true
		default:
			measured++
			if row.DecidedAt.After(event.at.Add(30 * time.Second)) {
				late++
			}
		}
	}
	if malformed {
		return 3, true
	}
	if missing || late > measured/20 {
		return 1, true
	}
	return 0, true
}

func referenceReplayEvents(record verdictTimeRecord, baseline []verdictManifestEvent, day, end time.Time) []sourceEvent {
	var events []sourceEvent
	add := func(event sourceEvent) {
		if !event.at.Before(day) && event.at.Before(end) {
			events = append(events, event)
		}
	}
	for _, entry := range baseline {
		if len(record.PullRequests) == 0 {
			break
		}
		event := sourceEvent{source: entry.Source, kind: entry.Kind, sourceID: entry.SourceID,
			number: entry.Number, head: entry.Head, at: entry.At}
		switch entry.Kind {
		case "push", "main_push", "check_run", "design_gate", "result":
			for _, write := range record.WorkflowChanges {
				if entry.SourceID == write.Node {
					event.lag = 2 * time.Second
				}
			}
			add(event)
		case "rank":
			for _, update := range record.Events {
				if strconv.FormatInt(update.ID, 10) == entry.SourceID {
					event.at = update.CreatedAt
					add(event)
				}
			}
		}
	}
	for _, pull := range record.PullRequests {
		for _, issue := range pull.IssueEvents {
			switch issue.Event {
			case "base_ref_changed", "convert_to_draft", "ready_for_review", "labeled", "unlabeled":
				add(sourceEvent{source: "github", kind: issue.Event, number: pull.Number,
					head: referenceIssueEventHead(record, pull, issue.CreatedAt), at: issue.CreatedAt})
			}
		}
		for _, review := range pull.Reviews {
			var kind string
			switch review.State {
			case "APPROVED":
				kind = "approved"
			case "CHANGES_REQUESTED":
				kind = "changes_requested"
			default:
				continue
			}
			add(sourceEvent{source: "github", kind: kind, sourceID: strconv.FormatInt(review.ID, 10),
				number: pull.Number, head: review.CommitID, at: review.SubmittedAt})
		}
	}
	addGroup := func(kind string, staging stagingSpan, at time.Time) {
		for _, member := range staging.Members {
			add(sourceEvent{source: "dispatch", kind: kind, sourceID: staging.ID,
				number: member.Number, head: member.Head, at: at})
		}
	}
	for _, staging := range record.StagingsStarted {
		addGroup("group_started", staging, staging.StartedAt)
	}
	for _, staging := range record.StagingsEnded {
		if staging.EndedAt != nil {
			addGroup("group_ended", staging, *staging.EndedAt)
		}
	}
	return events
}

func referenceIssueEventHead(record verdictTimeRecord, pull dayPull, when time.Time) string {
	branch := record.Activity
	if pull.HeadRepo != "" {
		branch = record.HeadActivity[pull.HeadRepo]
	}
	head, next := pull.Head, time.Time{}
	for _, change := range branch {
		if change.Ref == "refs/heads/"+pull.HeadRef && change.Timestamp.After(when) &&
			(next.IsZero() || change.Timestamp.Before(next)) {
			head, next = change.Before, change.Timestamp
		}
	}
	return head
}

func referenceManifestExit(manifest []verdictManifestEvent, events []sourceEvent, day, end time.Time) int {
	if len(manifest) == 0 {
		return 3
	}
	for _, item := range manifest {
		validNumber := item.Number > 0
		if item.Source == "github" && item.Kind == "main_push" {
			validNumber = item.Number == 0
		}
		if !validNumber || item.Head == "" || item.Kind == "" ||
			item.Source != "dispatch" && item.Source != "github" ||
			item.At.Before(day) || !item.At.Before(end) {
			return 3
		}
	}
	unused := slices.Clone(manifest)
	for _, event := range events {
		index := slices.IndexFunc(unused, func(item verdictManifestEvent) bool {
			return event.number == item.Number && event.head == item.Head && event.source == item.Source &&
				event.kind == item.Kind && event.sourceID == item.SourceID && event.at.Equal(item.At)
		})
		if index == -1 {
			return 3
		}
		unused = slices.Delete(unused, index, index+1)
	}
	if len(unused) > 0 {
		return 1
	}
	return 0
}

func referenceDecisionRow(rows []journalRow, event sourceEvent) int {
	closest := -1
	distance := 2*time.Second + time.Nanosecond
	for i, row := range rows {
		if row.Number != event.number || row.Source != event.source || row.Kind != event.kind {
			continue
		}
		if row.SourceID != "" && event.sourceID != "" {
			if row.SourceID == event.sourceID {
				return i
			}
			continue
		}
		delta := event.at.Sub(row.EventAt).Abs()
		if row.Head == event.head && delta < distance {
			closest, distance = i, delta
		}
	}
	return closest
}
