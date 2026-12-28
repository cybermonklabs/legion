package main

import (
	"slices"
	"strings"
	"time"
)

const (
	labelProcessDatabaseSkew = 2 * time.Second
	labelProcessHandoffSkew  = 2 * labelProcessDatabaseSkew
	labelGitHubProcessSkew   = 3 * time.Second
	labelGitHubDatabaseSkew  = 2 * time.Second
	labelCollectionMargin    = time.Hour
)

type labelMoment struct {
	first, last time.Time
}

func labelGitHubMoment(at time.Time, skew time.Duration, bounded bool) labelMoment {
	if !bounded {
		return labelMoment{}
	}
	second := at.Truncate(time.Second)
	return labelMoment{second.Add(-skew), second.Add(time.Second + skew - time.Nanosecond)}
}

type labelTimelineEvent struct {
	moment               labelMoment
	name, actorLogin     string
	actorAppID           int64
	add, app, maybeHuman bool
}

type labelPopulationKey struct {
	kind string
	at   time.Time
}

func labelEventKind(kind string) bool {
	return kind == "labeled" || kind == "unlabeled"
}

func manifestLabelPopulation(events []verdictManifestEvent) map[int]map[labelPopulationKey]int {
	counts := make(map[int]map[labelPopulationKey]int)
	for _, event := range events {
		if event.Source == "github" && labelEventKind(event.Kind) {
			if counts[event.Number] == nil {
				counts[event.Number] = make(map[labelPopulationKey]int)
			}
			counts[event.Number][labelPopulationKey{event.Kind, event.At.UTC()}]++
		}
	}
	return counts
}

func labelTimeline(p *dayPull, day, end time.Time, expected map[labelPopulationKey]int) ([]labelTimelineEvent, bool) {
	if p == nil || p.IssueEvents == nil {
		return nil, false
	}
	var evidence []labelTimelineEvent
	seen := make(map[int64]struct{}, len(p.IssueEvents))
	for _, e := range p.IssueEvents {
		if !labelEventKind(e.Event) {
			continue
		}
		if e.CreatedAt.IsZero() {
			return nil, false
		}
		if !within(e.CreatedAt, day, end) {
			continue
		}
		key := labelPopulationKey{e.Event, e.CreatedAt.UTC()}
		_, repeat := seen[e.ID]
		if repeat || e.ID <= 0 || expected[key] == 0 {
			return nil, false
		}
		if expected[key] == 1 {
			delete(expected, key)
		} else {
			expected[key]--
		}
		seen[e.ID] = struct{}{}
		var name string
		if e.Label != nil {
			name = e.Label.Name
		}
		event := labelTimelineEvent{
			moment: labelGitHubMoment(e.CreatedAt, labelGitHubProcessSkew, true), name: name,
			add: e.Event == "labeled", app: e.App != nil && e.App.ID == labelWriterAppID,
			maybeHuman: e.App == nil || e.App.ID <= 0,
		}
		if e.Actor != nil {
			event.actorLogin = e.Actor.Login
		}
		if e.App != nil {
			event.actorAppID = e.App.ID
		}
		evidence = append(evidence, event)
	}
	if len(expected) != 0 {
		return nil, false
	}
	for i := range evidence {
		m := &evidence[i].moment
		if i > 0 && m.first.Before(evidence[i-1].moment.first) {
			m.first = evidence[i-1].moment.first
		}
	}
	for i := len(evidence) - 2; i >= 0; i-- {
		if next := evidence[i+1].moment.last; next.Before(evidence[i].moment.last) {
			evidence[i].moment.last = next
		}
	}
	for _, e := range evidence {
		if !e.moment.last.IsZero() && e.moment.first.After(e.moment.last) {
			return nil, false
		}
	}
	return evidence, true
}

func labelDecisionGroups(rows []journalRow, day, end time.Time) map[int][]journalRow {
	groups := make(map[int][]journalRow)
	from, through := day.AddDate(0, 0, -1), end.AddDate(0, 0, 1)
	for _, row := range rows {
		if row.Number > 0 && within(row.EventAt, from, through) && row.DecidedAt != nil && row.Verdict != "" {
			groups[row.Number] = append(groups[row.Number], row)
		}
	}
	for _, group := range groups {
		slices.SortStableFunc(group, func(a, b journalRow) int { return a.DecidedAt.Compare(*b.DecidedAt) })
	}
	return groups
}

func readableLabelDecision(row journalRow) bool {
	return row.DecidedAt != nil && !row.DecidedAt.IsZero() &&
		(row.PeerReadUntil == nil || !row.PeerReadUntil.IsZero()) &&
		(row.Verdict == "free" || row.Verdict == "held" || row.Verdict == "unread")
}

func labelPeerDeadline(row journalRow) time.Time {
	if row.PeerReadUntil != nil {
		return *row.PeerReadUntil
	}
	return time.Time{}
}

func labelKnownCloser(row journalRow, others []journalRow) (closer time.Time, conflict bool) {
	gap := row.inPeerGap()
	if gap {
		closer = *row.PeerReadUntil
	}
	latestSubject := row.DecidedAt.Add(labelProcessHandoffSkew)
	for _, next := range others {
		if next.DecidedAt.Equal(*row.DecidedAt) {
			if next.Verdict != row.Verdict || next.Head != row.Head || !labelPeerDeadline(next).Equal(labelPeerDeadline(row)) {
				return time.Time{}, true
			}
			continue
		}
		if !next.DecidedAt.After(latestSubject) || !readableLabelDecision(next) {
			continue
		}
		differentState := next.inPeerGap() != gap || (row.Verdict == "held") != (next.Verdict == "held") ||
			row.Head != "" && next.Head != "" && row.Head != next.Head
		if differentState || gap && (next.Changed || next.Kind == "peer_read_decision") {
			latestNext := next.DecidedAt.Add(labelProcessHandoffSkew)
			if closer.IsZero() || latestNext.Before(closer) {
				closer = latestNext
			}
		}
	}
	return closer, false
}

type labelAttribution struct {
	Name, Login string
	AppID       int64
}

func labelAttributionsCompatible(source, event labelAttribution) bool {
	switch {
	case source.Name != "" && event.Name != "" && !strings.EqualFold(source.Name, event.Name):
		return false
	case source.AppID > 0 && event.AppID > 0:
		return source.AppID == event.AppID
	case source.AppID == 0 && event.AppID == 0 &&
		source.Login != "" && event.Login != "" && !strings.EqualFold(source.Login, "ghost") && !strings.EqualFold(event.Login, "ghost"):
		return strings.EqualFold(source.Login, event.Login)
	default:
		return true
	}
}

func labelTriggerCandidates(row journalRow, rows []journalRow, event labelTimelineEvent) (compatible, missing bool) {
	kind := "unlabeled"
	if event.add {
		kind = "labeled"
	}
	attribution := labelAttribution{Name: event.name, Login: event.actorLogin, AppID: event.actorAppID}
	for _, source := range rows {
		if source.DecidedAt == nil || !source.DecidedAt.Equal(*row.DecidedAt) || source.Number != row.Number || source.Source != "github" || source.Kind != kind {
			continue
		}
		candidate := labelAttribution{Name: source.LabelName, Login: source.ActorLogin, AppID: source.ActorAppID}
		if labelAttributionsCompatible(candidate, attribution) {
			compatible = true
		} else {
			missing = true
		}
	}
	return compatible, missing || !compatible
}

func labelUnmatchedWrites(rows []labelWrite, pulls map[int]*dayPull, day, end time.Time) (attempts int, unmatched, unread []labelWrite) {
	for _, row := range rows {
		if !within(row.WrittenAt, day, end) {
			continue
		}
		attempts++
		if row.Outcome != "written" {
			continue
		}
		p := pulls[row.Number]
		if p == nil || p.IssueEvents == nil {
			unread = append(unread, row)
			continue
		}
		if !slices.ContainsFunc(p.IssueEvents, func(e issueEvent) bool { return labelAttemptCandidate(row, e) }) {
			unmatched = append(unmatched, row)
		}
	}
	return attempts, unmatched, unread
}

func labelAttemptCandidate(row labelWrite, event issueEvent) bool {
	if row.Outcome != "written" && row.Outcome != "unknown" || row.Action != "add" && row.Action != "remove" {
		return false
	}
	if event.App != nil && event.App.ID > 0 && event.App.ID != labelWriterAppID || event.CreatedAt.IsZero() ||
		event.Label != nil && event.Label.Name != "" && event.Label.Name != heldLabel {
		return false
	}
	if event.Event != "labeled" && event.Event != "unlabeled" || (row.Action == "add") != (event.Event == "labeled") {
		return false
	}
	if sent := row.SentAt; sent != nil && !sent.IsZero() && !sent.After(row.WrittenAt.Add(labelProcessDatabaseSkew)) &&
		(row.DecidedAt == nil || !row.DecidedAt.After(*sent)) &&
		labelGitHubMoment(event.CreatedAt, labelGitHubProcessSkew, true).last.Before(*sent) {
		return false
	}
	return row.Outcome == "unknown" || !labelGitHubMoment(event.CreatedAt, labelGitHubDatabaseSkew, true).first.After(row.WrittenAt)
}
