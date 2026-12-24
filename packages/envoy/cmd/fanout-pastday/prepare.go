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
	var err error
	if run.from, err = time.Parse(time.RFC3339, from); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday prepare: -from: %v\n", err)
		return 2
	}
	if run.to, err = time.Parse(time.RFC3339, to); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday prepare: -to: %v\n", err)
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

// The kinds of session line, in the order lines of one instant are applied.
const (
	subscribeKind = iota
	unsubscribeKind
	reapedKind
)

var kindNames = []string{"subscribe", "unsubscribe", "reaped"}

// sessionLine is one session line of the log read.
type sessionLine struct {
	at      time.Time
	kind    int
	session string
	pod     string
	topics  []string
}

// epoch is one session's one topic set.
type epoch struct {
	ID         int      `json:"epoch"`
	SessionID  string   `json:"session_id"`
	Topics     []string `json:"topics"`
	LaneTopics []string `json:"lane_topics"`
	Filters    []string `json:"filters"`
	LeftOut    []string `json:"left_out"`
	InEffect   bool     `json:"in_effect"`
}

// candidacy is a span in which a session is a candidate with one topic set: from since, and
// until the line that changed its topics or ended it, nil while neither came.
type candidacy struct {
	SessionID string     `json:"session_id"`
	Since     time.Time  `json:"since"`
	Until     *time.Time `json:"until"`
	Epoch     int        `json:"epoch"`
}

// candidates turns a session's lines, in time order, into its candidacies. A session becomes a
// candidate at a subscribe line; its topics are the union of the topics of its subscribe lines
// since then (store.Merge, as the stored row only grows), less the topics later unsubscribe lines
// name (store.Remove, every form of each); an unsubscribe that leaves no topic, and a reaper line,
// end the candidacy. A change of topics takes effect from its own line.
type candidates struct {
	open   map[string]*candidacy
	topics map[string][]string
	epochs []*epoch
	ids    map[[2]string]int
	spans  []candidacy
}

func newCandidates() *candidates {
	return &candidates{open: map[string]*candidacy{}, topics: map[string][]string{}, ids: map[[2]string]int{}}
}

func (c *candidates) epochOf(session string, topics []string) int {
	key := [2]string{session, strings.Join(topics, "\n")}
	if id, ok := c.ids[key]; ok {
		return id
	}
	e := &epoch{ID: len(c.epochs), SessionID: session, Topics: topics, LaneTopics: []string{}, Filters: []string{}, LeftOut: []string{}}
	for _, topic := range topics {
		// Read with no role claims, the private rule (store.LaneHolders.Keeps) holds each
		// controller notice lane the session named as private to its holder.
		if bus.ReachesPrivateStreamSubject(session, topic, nil) {
			e.LaneTopics = append(e.LaneTopics, topic)
		}
	}
	c.ids[key] = e.ID
	c.epochs = append(c.epochs, e)
	return e.ID
}

func (c *candidates) close(session string, at time.Time) {
	span := c.open[session]
	until := at
	span.Until = &until
	c.spans = append(c.spans, *span)
	delete(c.open, session)
}

func (c *candidates) start(session string, at time.Time, topics []string) {
	c.topics[session] = topics
	c.open[session] = &candidacy{SessionID: session, Since: at, Epoch: c.epochOf(session, topics)}
}

func (c *candidates) apply(line sessionLine) {
	_, open := c.open[line.session]
	switch line.kind {
	case subscribeKind:
		var current []string
		if open {
			current = c.topics[line.session]
		}
		merged := store.Merge(store.Interest{Topics: current}, line.topics).Topics
		slices.Sort(merged)
		if open && slices.Equal(merged, current) {
			return
		}
		if open {
			c.close(line.session, line.at)
		}
		c.start(line.session, line.at, merged)
	case unsubscribeKind:
		if !open {
			return
		}
		current := c.topics[line.session]
		left := store.Remove(store.Interest{Topics: slices.Clone(current)}, line.topics).Topics
		if slices.Equal(left, current) {
			return
		}
		c.close(line.session, line.at)
		if len(left) > 0 {
			c.start(line.session, line.at, left)
		}
	case reapedKind:
		if open {
			c.close(line.session, line.at)
		}
	}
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

// prepare writes, from the copies:
//
//   - candidacies.jsonl: each session's candidacies over the log read (candidates);
//   - epochs.jsonl: each topic set a candidacy held, with the filter the listener builds for it;
//   - lines.jsonl: each session line from 72 hours before the day on, with its kind;
//   - pods.jsonl: each pod's first and last session line in the log read;
//   - subjects.jsonl: each subject the day's stream copy holds, with its family;
//   - matches.jsonl: for each such subject, each epoch a candidacy in the day holds whose filter
//     matches it, matched by nats-server's own subject list (gsl), and the classes of the filters
//     that do.
func prepare(run prepareRun, stderr io.Writer) error {
	if err := os.MkdirAll(run.out, 0o755); err != nil {
		return err
	}
	cutoff := run.from.Add(-72 * time.Hour)
	c := newCandidates()
	var recent []any
	pods := map[string][2]time.Time{}
	read := 0
	err := eachSpan(run.logs, func(lines []sessionLine) {
		for _, line := range lines {
			read++
			c.apply(line)
			if !line.at.Before(cutoff) {
				recent = append(recent, map[string]any{"timestamp": line.at, "session_id": line.session, "kind": kindNames[line.kind]})
			}
			if line.pod != "" {
				span, seen := pods[line.pod]
				if !seen || line.at.Before(span[0]) {
					span[0] = line.at
				}
				if line.at.After(span[1]) {
					span[1] = line.at
				}
				pods[line.pod] = span
			}
		}
	})
	if err != nil {
		return err
	}
	spans := slices.Clone(c.spans)
	for _, span := range c.open {
		spans = append(spans, *span)
	}
	slices.SortFunc(spans, func(a, b candidacy) int {
		return cmp.Or(strings.Compare(a.SessionID, b.SessionID), a.Since.Compare(b.Since))
	})
	for _, span := range spans {
		if span.Since.Before(run.to) && (span.Until == nil || span.Until.After(run.from)) {
			c.epochs[span.Epoch].InEffect = true
		}
	}

	subjects, err := daySubjects(run.stream, run.from, run.to)
	if err != nil {
		return err
	}
	list := gsl.NewSublist[match]()
	for _, e := range c.epochs {
		if !e.InEffect {
			continue
		}
		_, leftOut := bus.SessionTopicFilter(e.SessionID, e.Topics)
		for _, left := range leftOut {
			e.LeftOut = append(e.LeftOut, left.Topic)
		}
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
			if err := list.Insert(reduced.Subject, match{epoch: e.ID, class: class}); err != nil {
				return fmt.Errorf("epoch %d's filter %q: %w", e.ID, reduced.Subject, err)
			}
			e.Filters = append(e.Filters, reduced.Subject)
		}
	}

	var subjectRows, matchRows []any
	for _, subject := range subjects {
		subjectRows = append(subjectRows, map[string]any{"subject": subject, "family": eventline.SubjectFamily(subject)})
		classes := map[int]filterClass{}
		list.Match(subject, func(m match) { classes[m.epoch] |= m.class })
		ids := make([]int, 0, len(classes))
		for id := range classes {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			class := classes[id]
			matchRows = append(matchRows, map[string]any{
				"subject": subject, "epoch": id, "session_id": c.epochs[id].SessionID,
				"own": class&byOwnAgent != 0, "lane": class&byLane != 0, "topic": class&byTopic != 0,
			})
		}
	}
	podRows := make([]any, 0, len(pods))
	for _, pod := range slices.Sorted(func(yield func(string) bool) {
		for pod := range pods {
			if !yield(pod) {
				return
			}
		}
	}) {
		podRows = append(podRows, map[string]any{"pod": pod, "first_line": pods[pod][0], "last_line": pods[pod][1]})
	}
	spanRows := make([]any, len(spans))
	for i, span := range spans {
		spanRows[i] = span
	}
	epochRows := make([]any, len(c.epochs))
	for i, e := range c.epochs {
		epochRows[i] = e
	}
	for name, rows := range map[string][]any{
		"candidacies.jsonl": spanRows, "epochs.jsonl": epochRows, "lines.jsonl": recent, "pods.jsonl": podRows,
		"subjects.jsonl": subjectRows, "matches.jsonl": matchRows,
	} {
		if err := writeRows(filepath.Join(run.out, name), rows); err != nil {
			return err
		}
	}
	fmt.Fprintf(stderr, "fanout-pastday prepare: %d session lines, %d candidacies, %d epochs, %d subjects, %d matches\n",
		read, len(spans), len(c.epochs), len(subjects), len(matchRows))
	return nil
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

// eachSpan hands each span of the log read to each, in time order: the span's subscribe,
// unsubscribe and reaper lines in order of time and kind, each line once however often the read
// repeated it. The three reads share their spans (`fanout-pastday logs`), so the lines of one span
// all lie in it.
func eachSpan(logs string, each func([]sessionLine)) error {
	files := map[string][]string{}
	for kind, name := range kindNames {
		paths, err := filepath.Glob(filepath.Join(logs, name+"-*.jsonl"))
		if err != nil {
			return err
		}
		for _, path := range paths {
			span := strings.TrimPrefix(filepath.Base(path), name+"-")
			for len(files[span]) <= kind {
				files[span] = append(files[span], "")
			}
			files[span][kind] = path
		}
	}
	spans := slices.Sorted(func(yield func(string) bool) {
		for span := range files {
			if !yield(span) {
				return
			}
		}
	})
	for _, span := range spans {
		seen := map[string]bool{}
		var lines []sessionLine
		for kind, path := range files[span] {
			if path == "" {
				continue
			}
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
				if seen[string(data)] {
					return nil
				}
				seen[string(data)] = true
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

// daySubjects is each subject of the stream copy's messages stored in [from, to), sorted.
func daySubjects(stream string, from, to time.Time) ([]string, error) {
	subjects := map[string]bool{}
	err := eachRow(filepath.Join(stream, "stream-*.jsonl"), func(data []byte) error {
		var row struct {
			Time    time.Time `json:"time"`
			Subject string    `json:"subject"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		if !row.Time.Before(from) && row.Time.Before(to) {
			subjects[row.Subject] = true
		}
		return nil
	})
	return slices.Sorted(func(yield func(string) bool) {
		for subject := range subjects {
			if !yield(subject) {
				return
			}
		}
	}), err
}
