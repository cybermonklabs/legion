package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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

// prepareRun is the prepare command's inputs: the stream copy, the log read and the measured day.
type prepareRun struct {
	stream   string
	logs     string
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
	if run.stream == "" || run.logs == "" || run.out == "" || !run.from.Before(run.to) {
		fmt.Fprintln(stderr, "fanout-pastday prepare: -stream, -logs and -out are required, and -from must be before -to")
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

// match is one epoch's filters matching one subject, by the classes of the filters that match.
type match struct {
	epoch int
	class filterClass
}

// sessionRead is what prepare keeps of one session while it reads the log: its topics' union, its
// newest subscribe or refusal line and newest reaper line before the cutoff, and what decides
// whether it can be a candidate in the day.
type sessionRead struct {
	topics        []string
	subscribed    bool
	newestBefore  *sessionLine
	keptBefore    *sessionLine
	reapedBefore  *sessionLine
	lastBeforeDay time.Time
	reapBeforeDay time.Time
	lineInDay     bool
}

// prepare writes, from the copies:
//
//   - lines.jsonl: each subscribe, refusal, kept and reaper line from 72 hours before the day on,
//     with its pod, and, for each session, its newest subscribe or refusal line, kept line and
//     reaper line before then, which are all a candidacy from 72 hours before the day on reads;
//   - pods.jsonl: each pod's first subscribe or refusal line in the log read, which shows from when
//     it took registrations;
//   - epochs.jsonl: each session that can be a candidate in the day, its topics and the filter the
//     listener builds for them;
//   - subjects.jsonl: each subject the day's stream copy holds, with its family;
//   - matches.jsonl: for each such subject, each epoch whose filter matches it, matched by
//     nats-server's own subject list (gsl), and the classes of the filters that do.
func prepare(run prepareRun, stderr io.Writer) error {
	if err := os.MkdirAll(run.out, 0o755); err != nil {
		return err
	}
	cutoff := run.from.Add(-72 * time.Hour)
	sessions := map[string]*sessionRead{}
	var lines []any
	firstMarks := map[string]time.Time{}
	read := 0
	keep := func(line sessionLine) {
		lines = append(lines, map[string]any{"timestamp": line.at, "session_id": line.session, "pod": line.pod, "kind": kindNames[line.kind]})
	}
	err := eachSpan(run.logs, func(span []sessionLine) {
		for _, line := range span {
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
				s.lineInDay = s.lineInDay || marks
			case line.at.Before(run.from) && line.kind == reapedKind && line.at.After(s.reapBeforeDay):
				s.reapBeforeDay = line.at
			case line.at.Before(run.from) && marks && line.at.After(s.lastBeforeDay):
				s.lastBeforeDay = line.at
			}
			if !line.at.Before(cutoff) {
				keep(line)
				continue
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
				*newest = &copied
			}
		}
	})
	if err != nil {
		return err
	}
	ids := slices.Sorted(func(yield func(string) bool) {
		for id := range sessions {
			if !yield(id) {
				return
			}
		}
	})
	for _, id := range ids {
		s := sessions[id]
		for _, line := range []*sessionLine{s.newestBefore, s.keptBefore, s.reapedBefore} {
			if line != nil {
				keep(*line)
			}
		}
	}

	subjects, err := daySubjects(run.stream, run.from, run.to)
	if err != nil {
		return err
	}
	var epochs []*epoch
	var refusalOnly []string
	for _, id := range ids {
		s := sessions[id]
		inDay := s.lineInDay || (!s.lastBeforeDay.IsZero() && !s.reapBeforeDay.After(s.lastBeforeDay))
		switch {
		case !inDay:
		case s.subscribed:
			topics := slices.Clone(s.topics)
			slices.Sort(topics)
			epochs = append(epochs, newEpoch(len(epochs), id, topics, false))
		default:
			refusalOnly = append(refusalOnly, id)
		}
	}
	classes := matchEpochs(run, epochs, subjects)
	heavy := heaviest(epochs, classes, subjects)
	for _, e := range epochs {
		e.Heavy = heavy != nil && slices.Equal(e.Topics, heavy)
	}
	first := len(epochs)
	for _, id := range refusalOnly {
		e := newEpoch(len(epochs), id, slices.Clone(heavy), true)
		e.Heavy = heavy != nil
		epochs = append(epochs, e)
	}
	for subject, more := range matchEpochs(run, epochs[first:], subjects) {
		maps := classes[subject]
		if maps == nil {
			maps = map[int]filterClass{}
			classes[subject] = maps
		}
		for id, class := range more {
			maps[id] = class
		}
	}

	var subjectRows, matchRows []any
	for _, subject := range slices.Sorted(func(yield func(string) bool) {
		for subject := range subjects {
			if !yield(subject) {
				return
			}
		}
	}) {
		subjectRows = append(subjectRows, map[string]any{"subject": subject, "family": eventline.SubjectFamily(subject)})
		matched := classes[subject]
		for _, id := range slices.Sorted(func(yield func(int) bool) {
			for id := range matched {
				if !yield(id) {
					return
				}
			}
		}) {
			class := matched[id]
			matchRows = append(matchRows, map[string]any{
				"subject": subject, "epoch": id, "session_id": epochs[id].SessionID,
				"own": class&byOwnAgent != 0, "lane": class&byLane != 0, "topic": class&byTopic != 0,
			})
		}
	}
	epochRows := make([]any, len(epochs))
	for i, e := range epochs {
		epochRows[i] = e
	}
	var podRows []any
	for _, pod := range slices.Sorted(func(yield func(string) bool) {
		for pod := range firstMarks {
			if !yield(pod) {
				return
			}
		}
	}) {
		podRows = append(podRows, map[string]any{"pod": pod, "first_mark": firstMarks[pod]})
	}
	for name, rows := range map[string][]any{
		"lines.jsonl": lines, "pods.jsonl": podRows, "epochs.jsonl": epochRows, "subjects.jsonl": subjectRows, "matches.jsonl": matchRows,
	} {
		if err := writeRows(filepath.Join(run.out, name), rows); err != nil {
			return err
		}
	}
	fmt.Fprintf(stderr, "fanout-pastday prepare: %d session lines, %d sessions, %d epochs (%d refusal only), %d subjects, %d matches\n",
		read, len(sessions), len(epochs), len(refusalOnly), len(subjects), len(matchRows))
	return nil
}

func newEpoch(id int, session string, topics []string, refusalOnly bool) *epoch {
	e := &epoch{ID: id, SessionID: session, Topics: topics, LaneTopics: []string{}, Filters: []string{}, LeftOut: []string{}, RefusalOnly: refusalOnly}
	if e.Topics == nil {
		e.Topics = []string{}
	}
	for _, topic := range e.Topics {
		// Read with no role claims, the private rule (store.LaneHolders.Keeps) holds each
		// controller notice lane the session named as private to its holder.
		if bus.ReachesPrivateStreamSubject(session, topic, nil) {
			e.LaneTopics = append(e.LaneTopics, topic)
		}
	}
	_, leftOut := bus.SessionTopicFilter(session, e.Topics)
	for _, left := range leftOut {
		e.LeftOut = append(e.LeftOut, left.Topic)
	}
	return e
}

// matchEpochs matches each subject to each of epochs' filters and returns, by subject and epoch,
// the classes of the filters that match.
func matchEpochs(run prepareRun, epochs []*epoch, subjects map[string]subjectLoad) map[string]map[int]filterClass {
	list := gsl.NewSublist[match]()
	for _, e := range epochs {
		own := contracts.LegacyAgentSubject(e.SessionID)
		for _, reduced := range bus.SessionConsumerReduction(run.filterOf(e.SessionID, e.Topics)) {
			var class filterClass
			for _, fed := range reduced.Fed {
				switch {
				case fed == own:
					class |= byOwnAgent
				case slices.Contains(e.LaneTopics, fed):
					class |= byLane
				default:
					class |= byTopic
				}
			}
			if list.Insert(reduced.Subject, match{epoch: e.ID, class: class}) == nil {
				e.Filters = append(e.Filters, reduced.Subject)
			}
		}
	}
	classes := map[string]map[int]filterClass{}
	for subject := range subjects {
		list.Match(subject, func(m match) {
			if classes[subject] == nil {
				classes[subject] = map[int]filterClass{}
			}
			classes[subject][m.epoch] |= m.class
		})
	}
	return classes
}

// heaviest is the topic set of epochs whose filters, leaving out the session's own agent subject,
// match the most of the day's messages, then the most bytes; nil where no epoch matches one.
func heaviest(epochs []*epoch, classes map[string]map[int]filterClass, subjects map[string]subjectLoad) []string {
	loads := map[string]subjectLoad{}
	sets := map[string][]string{}
	for subject, matched := range classes {
		seen := map[string]bool{}
		for id, class := range matched {
			if class&(byTopic|byLane) == 0 {
				continue
			}
			key := strings.Join(epochs[id].Topics, " ")
			if seen[key] {
				continue
			}
			seen[key] = true
			sets[key] = epochs[id].Topics
			load := loads[key]
			load.messages += subjects[subject].messages
			load.bytes += subjects[subject].bytes
			loads[key] = load
		}
	}
	var best string
	found := false
	for key, load := range loads {
		top := loads[best]
		if !found || load.messages > top.messages || (load.messages == top.messages && (load.bytes > top.bytes || (load.bytes == top.bytes && key < best))) {
			best, found = key, true
		}
	}
	if !found {
		return nil
	}
	return sets[best]
}

func writeRows(path string, rows []any) error {
	var data bytes.Buffer
	for _, row := range rows {
		if err := appendLine(&data, row); err != nil {
			return err
		}
	}
	return writeAtomic(path, data.Bytes())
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

// eachSpan hands each span of the log read to each, in name order: the span's subscribe, refusal
// and reaper lines in order of time and kind, each line once however often the read repeated it.
// The reads can be made with different -split, so one span of a read can hold lines of many spans
// of another, and the spans are in no order of time with each other.
func eachSpan(logs string, each func([]sessionLine)) error {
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
	for _, span := range slices.Sorted(func(yield func(string) bool) {
		for span := range files {
			if !yield(span) {
				return
			}
		}
	}) {
		seen := map[string]bool{}
		var lines []sessionLine
		for _, path := range slices.Sorted(func(yield func(string) bool) {
			for path := range files[span] {
				if !yield(path) {
					return
				}
			}
		}) {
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
				key := fmt.Sprint(kind) + string(data)
				if seen[key] {
					return nil
				}
				seen[key] = true
				lines = append(lines, sessionLine{at: row.Timestamp, kind: kind, session: row.SessionID, pod: row.Pod, topics: row.Topics})
				return nil
			})
			if err != nil {
				return err
			}
		}
		slices.SortStableFunc(lines, func(a, b sessionLine) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.kind, b.kind)) })
		each(lines)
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
