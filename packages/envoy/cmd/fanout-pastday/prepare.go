package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server/gsl"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

// prepareRun is the prepare command's inputs: the stream copy, the log read, the gauge read and
// the measured day.
type prepareRun struct {
	stream   string
	logs     string
	gauge    string
	out      string
	from, to time.Time
	// filterOf is the session's consumer filter of topics; the listener's in every run but a
	// test's control.
	filterOf func(sessionID string, topics []string) []string
}

// listenerFilter is the filter the listener builds for a session's topics (bus.SessionTopicFilter,
// cmd/listener's sessionFilter) before the consumer reduces its forms (bus.SessionConsumerFilters).
// It is built from the topics as they are, with no read of role claims, so a controller notice
// lane the session named is kept: the step a rebuild from the stored row takes first
// (store.LaneHolders.Keeps) would drop each lane whose role the session does not hold.
func listenerFilter(sessionID string, topics []string) []string {
	filter, _ := bus.SessionTopicFilter(sessionID, topics)
	return filter
}

func runPrepare(_ context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday prepare", flag.ContinueOnError)
	flags.SetOutput(stderr)
	run := prepareRun{filterOf: listenerFilter}
	var from, to string
	flags.StringVar(&run.stream, "stream", "", "the stream copy's directory (required)")
	flags.StringVar(&run.logs, "logs", "", "the log read's directory (required)")
	flags.StringVar(&run.gauge, "gauge", "", "the directory of the gauge and entries reads (required)")
	flags.StringVar(&run.out, "out", "", "the directory the prepared files go in (required)")
	flags.StringVar(&from, "from", "2026-12-23T00:00:00Z", "the start of the day, RFC 3339")
	flags.StringVar(&to, "to", "2026-12-24T00:00:00Z", "the end of the day, RFC 3339, not included")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var ok bool
	if run.from, run.to, ok = parseBounds("prepare", from, to, stderr); !ok {
		return 2
	}
	if run.stream == "" || run.logs == "" || run.gauge == "" || run.out == "" || !run.from.Before(run.to) {
		fmt.Fprintln(stderr, "fanout-pastday prepare: -stream, -logs, -gauge and -out are required, and -from must be before -to")
		flags.Usage()
		return 2
	}
	if err := prepare(run, stderr); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday prepare: %v\n", err)
		return 1
	}
	return 0
}

// The kinds of session line, in the order lines of one instant are applied, and the reads of the
// log read each comes from.
const (
	subscribeKind = iota
	refusalKind
	keptKind
	reapedKind
)

var kindNames = []string{"subscribe", "refusal", "kept", "reaped"}

var kindReads = map[string]int{
	"subscribe":         subscribeKind,
	"refused-principal": refusalKind,
	"refused-store":     refusalKind,
	"kept":              keptKind,
	"reaped":            reapedKind,
}

// sessionLine is one session line of the log read.
type sessionLine struct {
	at      time.Time
	kind    int
	session string
	pod     string
	topics  []string
}

// epoch is one session's topic set: the union of the topics of all its subscribe lines, or, for a
// session with a refusal line and no subscribe line, the day's most recipient-heavy topic set.
type epoch struct {
	ID          int      `json:"epoch"`
	SessionID   string   `json:"session_id"`
	Topics      []string `json:"topics"`
	LaneTopics  []string `json:"lane_topics"`
	Filters     []string `json:"filters"`
	LeftOut     []string `json:"left_out"`
	RefusalOnly bool     `json:"refusal_only"`
	Heavy       bool     `json:"heavy"`
}

// filterClass is what fed one of an epoch's filters: the session's own agent subject, a kept
// controller notice lane, or any other topic.
type filterClass uint8

const (
	byOwnAgent filterClass = 1 << iota
	byLane
	byTopic
)

// sessionRead is what prepare keeps of one session while it reads the log: its topics' union, its
// newest subscribe or refusal line, kept line and reaper line before the cutoff, and what decides
// whether it can be a candidate in the day.
type sessionRead struct {
	topics        []string
	subscribed    bool
	newestBefore  *sessionLine
	keptBefore    *sessionLine
	reapedBefore  *sessionLine
	lastBeforeDay time.Time
	reapBeforeDay time.Time
	firstInDay    time.Time
	lastInDay     time.Time
	lastKept      time.Time
}

func (s *sessionRead) unreaped() bool {
	return !s.firstInDay.IsZero() || (!s.lastBeforeDay.IsZero() && !s.reapBeforeDay.After(s.lastBeforeDay))
}

func (s *sessionRead) candidate(least int64) bool {
	keptAfter := func(at time.Time) bool {
		return !s.lastKept.IsZero() && s.lastKept.UnixMicro() > at.UnixMicro()
	}
	if !s.firstInDay.IsZero() && (s.lastInDay.UnixMicro() >= least || keptAfter(s.firstInDay)) {
		return true
	}
	return !s.lastBeforeDay.IsZero() && !s.reapBeforeDay.After(s.lastBeforeDay) &&
		(s.lastBeforeDay.UnixMicro() >= least || keptAfter(s.lastBeforeDay))
}

type (
	lineRow struct {
		Kind      string    `json:"kind"`
		Pod       string    `json:"pod"`
		SessionID string    `json:"session_id"`
		Timestamp time.Time `json:"timestamp"`
	}
	podRow struct {
		FirstMark time.Time `json:"first_mark"`
		Pod       string    `json:"pod"`
	}
	subjectRow struct {
		Family  string `json:"family"`
		Subject string `json:"subject"`
	}
	matchRow struct {
		Epoch     int    `json:"epoch"`
		Lane      bool   `json:"lane"`
		Own       bool   `json:"own"`
		SessionID string `json:"session_id"`
		Subject   string `json:"subject"`
		Topic     bool   `json:"topic"`
	}
	versionRow struct {
		Epoch     int        `json:"epoch"`
		SessionID string     `json:"session_id"`
		Since     time.Time  `json:"since"`
		Until     *time.Time `json:"until"`
		Topics    []string   `json:"topics"`
		Subjects  []string   `json:"subjects"`
	}
	heavyRow struct {
		Bytes     int      `json:"bytes"`
		Epoch     *int     `json:"epoch"`
		Messages  int      `json:"messages"`
		SessionID string   `json:"session_id"`
		Topics    []string `json:"topics"`
	}
)

var preparedFiles = []string{"lines.jsonl", "pods.jsonl", "epochs.jsonl", "subjects.jsonl", "matches.jsonl", "versions.jsonl", "heavy.jsonl"}

// prepare writes, from the copies:
//
//   - lines.jsonl: each subscribe, refusal, kept and reaper line from 72 hours before the day on,
//     with its pod, and, for each session, its newest subscribe or refusal line, kept line and
//     reaper line before then, which are all a candidacy from 72 hours before the day on reads;
//   - pods.jsonl: each pod's first subscribe or refusal line in the log read, which shows from when
//     it took registrations;
//   - epochs.jsonl: each session that can be a candidate in the day, its topics and the filter the
//     listener builds for them: a session with a subscribe or refusal line in the day, or with no
//     reaper line after its newest one before the day, whose line that is its newest at a time of
//     the day is at or after the least S of the day's minutes or has a kept line after it. S is
//     read as pastday_fanout.sql reads it, from the start lines, pods.jsonl and the minutes the
//     gauge and entries reads show each pod ran, to the microsecond as DuckDB reads a time; a
//     minute of the day with no S bounds nothing;
//   - subjects.jsonl: each subject the day's stream copy holds, with its family;
//   - matches.jsonl: for each such subject, each epoch whose filter matches it, matched by
//     nats-server's own subject list (gsl), and the classes of the filters that do;
//   - versions.jsonl: for each subscribed epoch, its topics from each unsubscribe line of its
//     session before the day's end on, removed as the listener removes them (store.Remove) from
//     the union, until the next such line, where that reaches into the day and leaves out a topic,
//     with the day's subjects their filter matches;
//   - heavy.jsonl: the day's most recipient-heavy topic set, the first session in order that holds
//     it, that session's epoch if it is one, and the messages and bytes its filters match.
//
// It writes each row as it makes it, and matches each distinct filter once for every epoch that
// carries it.
func prepare(run prepareRun, stderr io.Writer) error {
	if err := os.MkdirAll(run.out, 0o755); err != nil {
		return err
	}
	files := map[string]*rowFile{}
	for _, name := range preparedFiles {
		file, err := createRows(filepath.Join(run.out, name))
		if err != nil {
			return err
		}
		defer file.discard()
		files[name] = file
	}
	cutoff := run.from.Add(-72 * time.Hour)
	sessions := map[string]*sessionRead{}
	firstMarks := map[string]time.Time{}
	read := 0
	keep := func(line sessionLine) error {
		return files["lines.jsonl"].write(lineRow{Kind: kindNames[line.kind], Pod: line.pod, SessionID: line.session, Timestamp: line.at})
	}
	err := eachSpan(run.logs, func(line sessionLine) error {
		read++
		s := sessions[line.session]
		if s == nil {
			s = &sessionRead{}
			sessions[line.session] = s
		}
		if line.kind == subscribeKind {
			s.subscribed = true
			s.topics = store.Merge(store.Interest{Topics: s.topics}, line.topics).Topics
		}
		marks := line.kind == subscribeKind || line.kind == refusalKind
		if first, seen := firstMarks[line.pod]; marks && line.pod != "" && (!seen || line.at.Before(first)) {
			firstMarks[line.pod] = line.at
		}
		switch {
		case !line.at.Before(run.from) && line.at.Before(run.to):
			if marks && (s.firstInDay.IsZero() || line.at.Before(s.firstInDay)) {
				s.firstInDay = line.at
			}
			if marks && line.at.After(s.lastInDay) {
				s.lastInDay = line.at
			}
		case line.at.Before(run.from) && line.kind == reapedKind && line.at.After(s.reapBeforeDay):
			s.reapBeforeDay = line.at
		case line.at.Before(run.from) && marks && line.at.After(s.lastBeforeDay):
			s.lastBeforeDay = line.at
		}
		if line.kind == keptKind && line.at.After(s.lastKept) {
			s.lastKept = line.at
		}
		if !line.at.Before(cutoff) {
			return keep(line)
		}
		newest := &s.newestBefore
		switch line.kind {
		case reapedKind:
			newest = &s.reapedBefore
		case keptKind:
			newest = &s.keptBefore
		}
		if *newest == nil || line.at.After((*newest).at) || line.at.Equal((*newest).at) && line.kind >= (*newest).kind {
			copied := line
			copied.topics = nil
			*newest = &copied
		}
		return nil
	})
	if err != nil {
		return err
	}
	ids := slices.Sorted(maps.Keys(sessions))
	for _, id := range ids {
		s := sessions[id]
		for _, line := range []*sessionLine{s.newestBefore, s.keptBefore, s.reapedBefore} {
			if line != nil {
				if err := keep(*line); err != nil {
					return err
				}
			}
		}
	}
	for _, pod := range slices.Sorted(maps.Keys(firstMarks)) {
		if err := files["pods.jsonl"].write(podRow{FirstMark: firstMarks[pod], Pod: pod}); err != nil {
			return err
		}
	}

	least, bounded, err := leastBound(run, firstMarks)
	if err != nil {
		return err
	}
	lowest := int64(math.MinInt64)
	if bounded {
		lowest = least.UnixMicro()
	}
	subjects, err := daySubjects(run.stream, run.from, run.to)
	if err != nil {
		return err
	}
	filters := newFilterSet()
	sets := map[string]*topicSet{}
	var epochs []*epoch
	var refusalOnly []string
	unreaped := 0
	for _, id := range ids {
		s := sessions[id]
		if !s.unreaped() {
			continue
		}
		unreaped++
		if !s.subscribed {
			if s.candidate(lowest) {
				refusalOnly = append(refusalOnly, id)
			}
			continue
		}
		topics := slices.Clone(s.topics)
		slices.Sort(topics)
		lanes := laneTopics(id, topics)
		var e *epoch
		if s.candidate(lowest) {
			e = newEpoch(len(epochs), id, topics, false)
			epochs = append(epochs, e)
			topics = e.Topics
		}
		key := strings.Join(topics, " ")
		for _, filter := range classedFilters(run, id, topics, lanes) {
			fid, ok := filters.add(filter.subject)
			if !ok {
				continue
			}
			if e != nil {
				filters.carry(fid, e, filter)
			}
			if filter.class&(byTopic|byLane) != 0 {
				set := sets[key]
				if set == nil {
					set = &topicSet{topics: topics, session: id}
					sets[key] = set
				}
				set.filters = append(set.filters, fid)
			}
		}
	}
	heavy := heaviest(filters, sets, subjects)
	var heavyTopics []string
	if heavy != nil {
		heavyTopics = heavy.topics
	}
	for _, e := range epochs {
		e.Heavy = heavy != nil && slices.Equal(e.Topics, heavyTopics)
	}
	for _, id := range refusalOnly {
		e := newEpoch(len(epochs), id, slices.Clone(heavyTopics), true)
		e.Heavy = heavy != nil
		epochs = append(epochs, e)
		for _, filter := range classedFilters(run, id, e.Topics, e.LaneTopics) {
			if fid, ok := filters.add(filter.subject); ok {
				filters.carry(fid, e, filter)
			}
		}
	}
	epochOf := map[string]int{}
	for _, e := range epochs {
		epochOf[e.SessionID] = e.ID
		if err := files["epochs.jsonl"].write(e); err != nil {
			return err
		}
	}
	if heavy != nil {
		row := heavyRow{Bytes: heavy.load.bytes, Messages: heavy.load.messages, SessionID: heavy.session, Topics: heavy.topics}
		if id, ok := epochOf[heavy.session]; ok {
			row.Epoch = &id
		}
		if err := files["heavy.jsonl"].write(row); err != nil {
			return err
		}
	}
	versions, err := unsubscribedVersions(run, epochs, epochOf)
	if err != nil {
		return err
	}
	versionCarriers := map[int32][]int{}
	for i, v := range versions {
		for _, filter := range classedFilters(run, v.SessionID, v.Topics, laneTopics(v.SessionID, v.Topics)) {
			if fid, ok := filters.add(filter.subject); ok {
				versionCarriers[fid] = append(versionCarriers[fid], i)
			}
		}
	}

	matched := 0
	stamps := make([]int, len(epochs))
	classes := make([]filterClass, len(epochs))
	versionStamps := make([]int, len(versions))
	var touched []int
	for i, subject := range slices.Sorted(maps.Keys(subjects)) {
		if err := files["subjects.jsonl"].write(subjectRow{Family: eventline.SubjectFamily(subject), Subject: subject}); err != nil {
			return err
		}
		touched = touched[:0]
		filters.list.Match(subject, func(fid int32) {
			for _, c := range filters.carriers[fid] {
				if stamps[c.epoch] != i+1 {
					stamps[c.epoch], classes[c.epoch] = i+1, 0
					touched = append(touched, c.epoch)
				}
				classes[c.epoch] |= c.class
			}
			for _, v := range versionCarriers[fid] {
				if versionStamps[v] != i+1 {
					versionStamps[v] = i + 1
					versions[v].Subjects = append(versions[v].Subjects, subject)
				}
			}
		})
		slices.Sort(touched)
		for _, id := range touched {
			class := classes[id]
			row := matchRow{
				Epoch: id, Lane: class&byLane != 0, Own: class&byOwnAgent != 0, SessionID: epochs[id].SessionID,
				Subject: subject, Topic: class&byTopic != 0,
			}
			if err := files["matches.jsonl"].write(row); err != nil {
				return err
			}
		}
		matched += len(touched)
	}
	for _, v := range versions {
		if err := files["versions.jsonl"].write(v); err != nil {
			return err
		}
	}
	for _, name := range preparedFiles {
		if err := files[name].commit(); err != nil {
			return err
		}
	}
	bound := "a minute of the day has no S"
	if bounded {
		bound = "the least S of the day is " + least.Format(time.RFC3339Nano)
	}
	fmt.Fprintf(stderr, "fanout-pastday prepare: %d session lines, %d sessions (%d unreaped), %d epochs (%d refusal only), %d subjects, %d matches; %s\n",
		read, len(sessions), unreaped, len(epochs), len(refusalOnly), len(subjects), matched, bound)
	return nil
}

func unsubscribedVersions(run prepareRun, epochs []*epoch, epochOf map[string]int) ([]*versionRow, error) {
	type unsubscribeLine struct {
		at     time.Time
		topics []string
	}
	lines := map[string][]unsubscribeLine{}
	err := eachRow(filepath.Join(run.logs, "unsubscribe-*.jsonl"), func(data []byte) error {
		var row struct {
			Timestamp time.Time `json:"timestamp"`
			SessionID string    `json:"session_id"`
			Topics    []string  `json:"topics"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		if id, ok := epochOf[row.SessionID]; ok && !epochs[id].RefusalOnly && row.Timestamp.Before(run.to) {
			lines[row.SessionID] = append(lines[row.SessionID], unsubscribeLine{at: row.Timestamp, topics: row.Topics})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var versions []*versionRow
	for _, e := range epochs {
		session := lines[e.SessionID]
		slices.SortStableFunc(session, func(a, b unsubscribeLine) int { return a.at.Compare(b.at) })
		topics := e.Topics
		var open *versionRow
		for _, line := range session {
			left := store.Remove(store.Interest{Topics: topics}, line.topics).Topics
			if len(left) == len(topics) {
				continue
			}
			topics = left
			if open != nil {
				open.Until = &line.at
			}
			open = &versionRow{Epoch: e.ID, SessionID: e.SessionID, Since: line.at, Topics: append([]string{}, left...), Subjects: []string{}}
			versions = append(versions, open)
		}
	}
	return slices.DeleteFunc(versions, func(v *versionRow) bool { return v.Until != nil && !v.Until.After(run.from) }), nil
}

func leastBound(run prepareRun, firstMarks map[string]time.Time) (least time.Time, bounded bool, err error) {
	starts := map[string]int64{}
	err = eachRow(filepath.Join(run.logs, "lifetime-*.jsonl"), func(data []byte) error {
		var row struct {
			Timestamp time.Time `json:"timestamp"`
			Pod       string    `json:"pod"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		if started, ok := starts[row.Pod]; !ok || row.Timestamp.UnixMicro() < started {
			starts[row.Pod] = row.Timestamp.UnixMicro()
		}
		return nil
	})
	if err != nil {
		return time.Time{}, false, err
	}
	ran := map[int64]map[string]bool{}
	ranIn := func(minute time.Time, pod string) {
		if minute.IsZero() {
			return
		}
		if ran[minute.UnixMicro()] == nil {
			ran[minute.UnixMicro()] = map[string]bool{}
		}
		ran[minute.UnixMicro()][pod] = true
	}
	err = eachRow(filepath.Join(run.gauge, "gauge-*.jsonl"), func(data []byte) error {
		var row struct {
			Time time.Time `json:"time"`
			Pod  string    `json:"pod"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		ranIn(row.Time.Truncate(time.Minute), row.Pod)
		return nil
	})
	if err != nil {
		return time.Time{}, false, err
	}
	err = eachRow(filepath.Join(run.gauge, "entries-*.jsonl"), func(data []byte) error {
		var row struct {
			Minute time.Time `json:"minute"`
			Pod    string    `json:"pod"`
			Lines  float64   `json:"lines"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		if row.Lines > 0 {
			ranIn(row.Minute, row.Pod)
		}
		return nil
	})
	if err != nil {
		return time.Time{}, false, err
	}
	minutes := slices.Sorted(maps.Keys(ran))
	lowest := int64(math.MaxInt64)
	for m := run.from.Truncate(time.Minute); m.Before(run.to); m = m.Add(time.Minute) {
		k, found := slices.BinarySearch(minutes, m.UnixMicro())
		if !found {
			k--
		}
		if k < 0 {
			return time.Time{}, false, nil
		}
		end := m.Add(time.Minute)
		since, counted := int64(math.MaxInt64), false
		for _, minute := range minutes[max(0, k-60) : k+1] {
			for pod := range ran[minute] {
				if first, ok := firstMarks[pod]; !ok || !first.Before(end) {
					continue
				}
				started, ok := starts[pod]
				if !ok {
					return time.Time{}, false, nil
				}
				since, counted = min(since, started), true
			}
		}
		if !counted {
			return time.Time{}, false, nil
		}
		lowest = min(lowest, since)
	}
	return time.UnixMicro(lowest).UTC(), true, nil
}

func newEpoch(id int, session string, topics []string, refusalOnly bool) *epoch {
	if topics == nil {
		topics = []string{}
	}
	e := &epoch{ID: id, SessionID: session, Topics: topics, LaneTopics: laneTopics(session, topics), Filters: []string{}, LeftOut: []string{}, RefusalOnly: refusalOnly}
	_, leftOut := bus.SessionTopicFilter(session, e.Topics)
	for _, left := range leftOut {
		e.LeftOut = append(e.LeftOut, left.Topic)
	}
	return e
}

func laneTopics(session string, topics []string) []string {
	lanes := []string{}
	for _, topic := range topics {
		// Read with no role claims, the private rule (store.LaneHolders.Keeps) holds each
		// controller notice lane the session named as private to its holder.
		if bus.ReachesPrivateStreamSubject(session, topic, nil) {
			lanes = append(lanes, topic)
		}
	}
	return lanes
}

type classedFilter struct {
	subject string
	class   filterClass
}

func classedFilters(run prepareRun, session string, topics, lanes []string) []classedFilter {
	own := contracts.LegacyAgentSubject(session)
	reduction := bus.SessionConsumerReduction(run.filterOf(session, topics))
	filters := make([]classedFilter, len(reduction))
	for i, reduced := range reduction {
		filters[i].subject = reduced.Subject
		for _, fed := range reduced.Fed {
			switch {
			case fed == own:
				filters[i].class |= byOwnAgent
			case slices.Contains(lanes, fed):
				filters[i].class |= byLane
			default:
				filters[i].class |= byTopic
			}
		}
	}
	return filters
}

type filterSet struct {
	list     *gsl.GenericSublist[int32]
	ids      map[string]int32
	carriers map[int32][]carrier
}

type carrier struct {
	epoch int
	class filterClass
}

func newFilterSet() *filterSet {
	return &filterSet{list: gsl.NewSublist[int32](), ids: map[string]int32{}, carriers: map[int32][]carrier{}}
}

func (f *filterSet) add(subject string) (int32, bool) {
	if id, ok := f.ids[subject]; ok {
		return id, id >= 0
	}
	id := int32(len(f.ids))
	if f.list.Insert(subject, id) != nil {
		id = -1
	}
	f.ids[subject] = id
	return id, id >= 0
}

func (f *filterSet) carry(id int32, e *epoch, filter classedFilter) {
	e.Filters = append(e.Filters, filter.subject)
	f.carriers[id] = append(f.carriers[id], carrier{epoch: e.ID, class: filter.class})
}

type topicSet struct {
	topics  []string
	session string
	filters []int32
}

type heavySet struct {
	topics  []string
	session string
	load    subjectLoad
}

// heaviest is the topic set of the unreaped sessions whose filters, leaving out the session's own
// agent subject, match the most of the day's messages, then the most bytes, with the first session
// in order that holds it and its load; nil where none matches one. Topic sets whose filters are the
// same match the same subjects, so each such group is matched once.
func heaviest(filters *filterSet, sets map[string]*topicSet, subjects map[string]subjectLoad) *heavySet {
	type group struct {
		key     string
		set     *topicSet
		load    subjectLoad
		matched bool
	}
	var groups []*group
	bySignature := map[string]*group{}
	carriers := map[int32][]int{}
	for key, set := range sets {
		slices.Sort(set.filters)
		set.filters = slices.Compact(set.filters)
		signature := fmt.Sprint(set.filters)
		if g := bySignature[signature]; g != nil {
			if key < g.key {
				g.key, g.set = key, set
			}
			continue
		}
		bySignature[signature] = &group{key: key, set: set}
		for _, id := range set.filters {
			carriers[id] = append(carriers[id], len(groups))
		}
		groups = append(groups, bySignature[signature])
	}
	stamps := make([]int, len(groups))
	stamp := 0
	for subject, load := range subjects {
		stamp++
		filters.list.Match(subject, func(id int32) {
			for _, g := range carriers[id] {
				if stamps[g] == stamp {
					continue
				}
				stamps[g] = stamp
				groups[g].load.messages += load.messages
				groups[g].load.bytes += load.bytes
				groups[g].matched = true
			}
		})
	}
	var best *group
	for _, g := range groups {
		if !g.matched {
			continue
		}
		if best == nil || g.load.messages > best.load.messages ||
			(g.load.messages == best.load.messages && (g.load.bytes > best.load.bytes || (g.load.bytes == best.load.bytes && g.key < best.key))) {
			best = g
		}
	}
	if best == nil {
		return nil
	}
	return &heavySet{topics: best.set.topics, session: best.set.session, load: best.load}
}

type rowFile struct {
	path    string
	file    *os.File
	buffer  *bufio.Writer
	encoder *json.Encoder
}

func createRows(path string) (*rowFile, error) {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return nil, err
	}
	buffer := bufio.NewWriterSize(file, 1<<20)
	encoder := json.NewEncoder(buffer)
	encoder.SetEscapeHTML(false)
	return &rowFile{path: path, file: file, buffer: buffer, encoder: encoder}, nil
}

func (f *rowFile) write(row any) error {
	return f.encoder.Encode(row)
}

func (f *rowFile) commit() error {
	if err := f.buffer.Flush(); err != nil {
		return err
	}
	if err := f.file.Sync(); err != nil {
		return err
	}
	if err := f.file.Close(); err != nil {
		return err
	}
	return os.Rename(f.file.Name(), f.path)
}

func (f *rowFile) discard() {
	_ = f.file.Close()
	_ = os.Remove(f.file.Name())
}

// eachRow calls each with every line of every file the pattern names, in name order.
func eachRow(pattern string, each func(line []byte) error) error {
	files, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}
	slices.Sort(files)
	for _, path := range files {
		if err := eachLine(path, each); err != nil {
			return err
		}
	}
	return nil
}

func eachLine(path string, each func(line []byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<26)
	for scanner.Scan() {
		if err := each(scanner.Bytes()); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

type spanLine struct {
	kind int
	sum  [sha256.Size]byte
}

// eachSpan hands each subscribe, refusal, kept and reaper line of the log read to each as it reads
// it, span by span in name order and a span's files in name order, each line once however often
// the read repeated it in its span. The reads can be made with different -split, so one span of a
// read can hold lines of many spans of another, and the spans are in no order of time with each
// other.
func eachSpan(logs string, each func(sessionLine) error) error {
	files := map[string]map[string]int{}
	for name, kind := range kindReads {
		paths, err := filepath.Glob(filepath.Join(logs, name+"-*.jsonl"))
		if err != nil {
			return err
		}
		for _, path := range paths {
			span := strings.TrimPrefix(filepath.Base(path), name+"-")
			if files[span] == nil {
				files[span] = map[string]int{}
			}
			files[span][path] = kind
		}
	}
	for _, span := range slices.Sorted(maps.Keys(files)) {
		seen := map[spanLine]bool{}
		for _, path := range slices.Sorted(maps.Keys(files[span])) {
			kind := files[span][path]
			err := eachLine(path, func(data []byte) error {
				var row struct {
					Timestamp time.Time `json:"timestamp"`
					Pod       string    `json:"pod"`
					SessionID string    `json:"session_id"`
					Topics    []string  `json:"topics"`
				}
				if err := json.Unmarshal(data, &row); err != nil {
					return err
				}
				key := spanLine{kind: kind, sum: sha256.Sum256(data)}
				if seen[key] {
					return nil
				}
				seen[key] = true
				return each(sessionLine{at: row.Timestamp, kind: kind, session: row.SessionID, pod: row.Pod, topics: row.Topics})
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// subjectLoad is the messages and data bytes the day's stream copy holds on one subject.
type subjectLoad struct{ messages, bytes int }

// daySubjects is each subject of the stream copy's messages stored in [from, to), with its load.
func daySubjects(stream string, from, to time.Time) (map[string]subjectLoad, error) {
	subjects := map[string]subjectLoad{}
	seqs := map[uint64]bool{}
	err := eachRow(filepath.Join(stream, "stream-*.jsonl"), func(data []byte) error {
		var row struct {
			Seq       uint64    `json:"seq"`
			Time      time.Time `json:"time"`
			Subject   string    `json:"subject"`
			DataBytes int       `json:"data_bytes"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		if row.Time.Before(from) || !row.Time.Before(to) || seqs[row.Seq] {
			return nil
		}
		seqs[row.Seq] = true
		load := subjects[row.Subject]
		load.messages++
		load.bytes += row.DataBytes
		subjects[row.Subject] = load
		return nil
	})
	return subjects, err
}
