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
// lane the session named is kept (laneTopics counts what that keeps).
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

// subscribeLine is one kept subscribe line: its time, its session and its epoch, the session's
// topic set it registered.
type subscribeLine struct {
	at      time.Time
	session string
	epoch   int
}

// epoch is one session's one topic set, sorted and without repeats as the interest row stores a
// registration's topics (store.MergedTopics).
type epoch struct {
	ID         int      `json:"epoch"`
	SessionID  string   `json:"session_id"`
	Topics     []string `json:"topics"`
	LaneTopics []string `json:"lane_topics"`
	Filters    []string `json:"filters"`
	LeftOut    []string `json:"left_out"`
	InEffect   bool     `json:"in_effect"`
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
//   - lines.jsonl: every subscribe line from 72 hours before the day on, and each session's newest
//     line before that, with its epoch: the queries need no older line, since a session's topics at
//     a time in the day are its newest line's and S72 reads 72 hours back;
//   - epochs.jsonl: each epoch with the filter the listener builds for it;
//   - subjects.jsonl: each subject the day's stream copy holds, with its family;
//   - matches.jsonl: for each such subject, each epoch in effect in the day whose filter matches
//     it, matched by nats-server's own subject list (gsl), and the classes of the filters that do.
func prepare(run prepareRun, stderr io.Writer) error {
	if err := os.MkdirAll(run.out, 0o755); err != nil {
		return err
	}
	cutoff := run.from.Add(-72 * time.Hour)
	lines, epochs, err := readSubscribeLines(run.logs, cutoff)
	if err != nil {
		return err
	}
	markInEffect(lines, epochs, run.from, run.to)
	subjects, err := daySubjects(run.stream, run.from, run.to)
	if err != nil {
		return err
	}

	list := gsl.NewSublist[match]()
	for _, e := range epochs {
		if !e.InEffect {
			continue
		}
		filter := run.filterOf(e.SessionID, e.Topics)
		_, leftOut := bus.SessionTopicFilter(e.SessionID, e.Topics)
		for _, left := range leftOut {
			e.LeftOut = append(e.LeftOut, left.Topic)
		}
		own := contracts.LegacyAgentSubject(e.SessionID)
		for _, reduced := range bus.SessionConsumerReduction(filter) {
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
		for _, id := range slices.Sorted(func(yield func(int) bool) {
			for id := range classes {
				if !yield(id) {
					return
				}
			}
		}) {
			class := classes[id]
			matchRows = append(matchRows, map[string]any{
				"subject": subject, "epoch": id, "session_id": epochs[id].SessionID,
				"own": class&byOwnAgent != 0, "lane": class&byLane != 0, "topic": class&byTopic != 0,
			})
		}
	}
	lineRows := make([]any, len(lines))
	for i, line := range lines {
		lineRows[i] = map[string]any{"timestamp": line.at.UTC().Format(time.RFC3339Nano), "session_id": line.session, "epoch": line.epoch}
	}
	epochRows := make([]any, len(epochs))
	for i, e := range epochs {
		epochRows[i] = e
	}
	for name, rows := range map[string][]any{"lines.jsonl": lineRows, "epochs.jsonl": epochRows, "subjects.jsonl": subjectRows, "matches.jsonl": matchRows} {
		if err := writeRows(filepath.Join(run.out, name), rows); err != nil {
			return err
		}
	}
	fmt.Fprintf(stderr, "fanout-pastday prepare: %d subscribe lines kept, %d epochs, %d subjects, %d matches\n",
		len(lines), len(epochs), len(subjects), len(matchRows))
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
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 0, 1<<16), 1<<26)
		for scanner.Scan() {
			if err := each(scanner.Bytes()); err != nil {
				file.Close()
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		err = scanner.Err()
		file.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

// readSubscribeLines reads the subscribe lines of the log read and keeps those at or after cutoff
// and each session's newest one before it, each line once however often a read repeated it, in
// order of session and time, with their epochs.
func readSubscribeLines(logs string, cutoff time.Time) ([]subscribeLine, []*epoch, error) {
	type read struct {
		at     time.Time
		topics string
	}
	newestBefore := map[string]read{}
	type key struct {
		session string
		at      time.Time
		topics  string
	}
	seen := map[key]bool{}
	var kept []key
	err := eachRow(filepath.Join(logs, "subscribe-*.jsonl"), func(data []byte) error {
		var row struct {
			Timestamp time.Time `json:"timestamp"`
			SessionID string    `json:"session_id"`
			Topics    []string  `json:"topics"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		topics := slices.Compact(slices.Sorted(slices.Values(row.Topics)))
		joined := strings.Join(topics, "\n")
		if row.Timestamp.Before(cutoff) {
			if newest, ok := newestBefore[row.SessionID]; !ok || row.Timestamp.After(newest.at) {
				newestBefore[row.SessionID] = read{row.Timestamp, joined}
			}
			return nil
		}
		k := key{row.SessionID, row.Timestamp, joined}
		if !seen[k] {
			seen[k] = true
			kept = append(kept, k)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for session, newest := range newestBefore {
		kept = append(kept, key{session, newest.at, newest.topics})
	}
	slices.SortFunc(kept, func(a, b key) int {
		return cmp.Or(strings.Compare(a.session, b.session), a.at.Compare(b.at), strings.Compare(a.topics, b.topics))
	})
	ids := map[[2]string]int{}
	var epochs []*epoch
	lines := make([]subscribeLine, len(kept))
	for i, k := range kept {
		id, ok := ids[[2]string{k.session, k.topics}]
		if !ok {
			id = len(epochs)
			ids[[2]string{k.session, k.topics}] = id
			e := &epoch{ID: id, SessionID: k.session, Topics: []string{}, LaneTopics: []string{}, Filters: []string{}, LeftOut: []string{}}
			if k.topics != "" {
				e.Topics = strings.Split(k.topics, "\n")
			}
			for _, topic := range e.Topics {
				// The step storedRowFilter takes before the filter (store.LaneHolders.Keeps) drops a
				// topic reaching a private stream subject the session's role claims do not give it;
				// read with no claims, that is each controller notice lane it named.
				if bus.ReachesPrivateStreamSubject(k.session, topic, nil) {
					e.LaneTopics = append(e.LaneTopics, topic)
				}
			}
			epochs = append(epochs, e)
		}
		lines[i] = subscribeLine{at: k.at, session: k.session, epoch: id}
	}
	return lines, epochs, nil
}

// markInEffect marks each epoch some line of which is a session's newest line at a time in
// [from, to), the epochs whose filters a message of the day can meet.
func markInEffect(lines []subscribeLine, epochs []*epoch, from, to time.Time) {
	for i, line := range lines {
		if !line.at.Before(to) {
			continue
		}
		if i+1 < len(lines) && lines[i+1].session == line.session && !lines[i+1].at.After(from) {
			continue
		}
		epochs[line.epoch].InEffect = true
	}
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
