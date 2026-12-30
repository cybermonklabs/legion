package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const transcriptGoldenPath = "testdata/delivery-transcript.golden"

var transcriptRows = []string{"1", "2", "2b", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "12b", "13", "14", "15", "16", "17", "18"}

var transcriptGolden struct {
	mu       sync.Mutex
	loaded   bool
	sections map[string][]string
	err      error
}

func readTranscriptGolden() (map[string][]string, error) {
	data, err := os.ReadFile(transcriptGoldenPath)
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<22)
	sections := map[string][]string{}
	var row string
	for scanner.Scan() {
		line := scanner.Text()
		if name, ok := strings.CutPrefix(line, "== row "); ok {
			row = name
			sections[row] = []string{}
			continue
		}
		if row == "" {
			return nil, fmt.Errorf("%s holds the line %q before any row", transcriptGoldenPath, line)
		}
		sections[row] = append(sections[row], line)
	}
	return sections, scanner.Err()
}

func writeTranscriptGolden(t *testing.T, row string, lines []string) {
	t.Helper()
	if !slices.Contains(transcriptRows, row) {
		t.Fatalf("row %s is not in transcriptRows, so %s would not hold it", row, transcriptGoldenPath)
	}
	transcriptGolden.mu.Lock()
	defer transcriptGolden.mu.Unlock()
	sections, err := readTranscriptGolden()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		sections = map[string][]string{}
	case err != nil:
		t.Fatalf("read %s: %v", transcriptGoldenPath, err)
	}
	sections[row] = lines
	var out strings.Builder
	for _, name := range transcriptRows {
		held, ok := sections[name]
		if !ok {
			continue
		}
		out.WriteString("== row " + name + "\n")
		for _, line := range held {
			out.WriteString(line + "\n")
		}
	}
	if err := os.WriteFile(transcriptGoldenPath, []byte(out.String()), 0o644); err != nil {
		t.Fatalf("write %s: %v", transcriptGoldenPath, err)
	}
}

func transcriptGoldenRow(t *testing.T, row string) []string {
	t.Helper()
	transcriptGolden.mu.Lock()
	defer transcriptGolden.mu.Unlock()
	if !transcriptGolden.loaded {
		transcriptGolden.sections, transcriptGolden.err = readTranscriptGolden()
		transcriptGolden.loaded = true
	}
	if transcriptGolden.err != nil {
		t.Fatalf("read %s: %v", transcriptGoldenPath, transcriptGolden.err)
	}
	lines, ok := transcriptGolden.sections[row]
	if !ok {
		t.Fatalf("%s holds nothing for row %s; write it with -update", transcriptGoldenPath, row)
	}
	return lines
}

type transcriptOp struct {
	kind byte
	line string
}

func transcriptDiff(want, got []string) []string {
	lcs := make([][]int, len(want)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(got)+1)
	}
	for i := len(want) - 1; i >= 0; i-- {
		for j := len(got) - 1; j >= 0; j-- {
			if want[i] == got[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []transcriptOp
	i, j := 0, 0
	for i < len(want) || j < len(got) {
		switch {
		case i < len(want) && j < len(got) && want[i] == got[j]:
			ops = append(ops, transcriptOp{' ', want[i]})
			i, j = i+1, j+1
		case j < len(got) && (i == len(want) || lcs[i][j+1] >= lcs[i+1][j]):
			ops = append(ops, transcriptOp{'+', got[j]})
			j++
		default:
			ops = append(ops, transcriptOp{'-', want[i]})
			i++
		}
	}
	var out []string
	context := ""
	for _, op := range ops {
		if op.kind == ' ' && strings.HasPrefix(op.line, "input ") {
			context = op.line
		}
		if op.kind != '-' && op.kind != '+' {
			continue
		}
		if context != "" {
			out = append(out, "  "+context)
			context = ""
		}
		out = append(out, string(op.kind)+" "+op.line)
	}
	return out
}

type deliveryTranscript struct {
	row    string
	mu     sync.Mutex
	inputs map[int][]string
	labels map[string]string
}

func newDeliveryTranscript(row string) *deliveryTranscript {
	return &deliveryTranscript{row: row, inputs: map[int][]string{}, labels: map[string]string{}}
}

func (tr *deliveryTranscript) lines() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var lines []string
	for _, at := range slices.Sorted(maps.Keys(tr.inputs)) {
		lines = append(lines, tr.inputs[at]...)
	}
	return lines
}

func (tr *deliveryTranscript) check(t *testing.T) {
	t.Helper()
	got := tr.lines()
	if t.Failed() {
		t.Logf("row %s's transcript so far:\n%s", tr.row, strings.Join(got, "\n"))
		return
	}
	if *update {
		writeTranscriptGolden(t, tr.row, got)
		return
	}
	if diff := transcriptDiff(transcriptGoldenRow(t, tr.row), got); len(diff) > 0 {
		t.Errorf("row %s's transcript differs from the one %s holds (- the golden's, + this tree's); -update writes this tree's:\n%s",
			tr.row, transcriptGoldenPath, strings.Join(diff, "\n"))
	}
}

type transcriptInput struct {
	tr   *deliveryTranscript
	at   int
	name string
}

func (tr *deliveryTranscript) input(at int, name string) *transcriptInput {
	in := &transcriptInput{tr: tr, at: at, name: name}
	in.add("input %s", name)
	return in
}

func (in *transcriptInput) add(format string, args ...any) {
	line := strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", `\n`)
	in.tr.mu.Lock()
	defer in.tr.mu.Unlock()
	in.tr.inputs[in.at] = append(in.tr.inputs[in.at], line)
}

func transcriptID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:16])
}

func (in *transcriptInput) id(label string) string {
	id := transcriptID(in.tr.row + "\x00" + in.name + "\x00" + label)
	in.tr.mu.Lock()
	defer in.tr.mu.Unlock()
	in.tr.labels[id] = label
	return id
}

func (in *transcriptInput) label(id, label string) {
	in.tr.mu.Lock()
	defer in.tr.mu.Unlock()
	in.tr.labels[id] = label
}

var (
	transcriptTimes  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
	transcriptMillis = regexp.MustCompile(`\b1\d{12}\b`)
	transcriptCounts = regexp.MustCompile(`\d+ bytes`)
	transcriptHexIDs = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	transcriptUUIDs  = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	transcriptNUIDs  = regexp.MustCompile(`\b[0-9A-Za-z]{22}\b`)
)

func (in *transcriptInput) text(s string) string {
	in.tr.mu.Lock()
	labels := maps.Clone(in.tr.labels)
	in.tr.mu.Unlock()
	s = transcriptTimes.ReplaceAllString(s, "<time>")
	s = transcriptMillis.ReplaceAllString(s, "<ms>")
	s = transcriptCounts.ReplaceAllString(s, "<n> bytes")
	s = transcriptHexIDs.ReplaceAllStringFunc(s, func(id string) string {
		if label, ok := labels[id]; ok {
			return "<" + label + ">"
		}
		return "<id>"
	})
	s = transcriptUUIDs.ReplaceAllString(s, "<uuid>")
	return transcriptNUIDs.ReplaceAllString(s, "<nuid>")
}

func (in *transcriptInput) ref(id string) string {
	if id == "" {
		return "-"
	}
	return in.text(id)
}

func transcriptPadding(payload string) bool {
	return len(payload) > 0 && strings.Trim(payload, "x") == ""
}

func (in *transcriptInput) payload(payload string) string {
	var notice relayTooLargePayload
	if strings.HasPrefix(payload, "{") && json.Unmarshal([]byte(payload), &notice) == nil && notice.Reason != "" {
		return fmt.Sprintf("notice{reason=%s event=%s topic=%s}", notice.Reason, in.ref(notice.EventID), notice.OriginalTopic)
	}
	if transcriptPadding(payload) {
		return fmt.Sprintf("{%d x}", len(payload))
	}
	return strconv.Quote(in.text(payload))
}

func (in *transcriptInput) envelopeText(item contracts.Envelope) string {
	fields := []string{"event=" + in.ref(item.EventID), "source=" + item.Source}
	if item.SourceEventID != "" {
		fields = append(fields, "source_event="+in.ref(item.SourceEventID))
	}
	if item.SourceSession != "" {
		fields = append(fields, "source_session="+item.SourceSession)
	}
	fields = append(fields, "topic="+item.Topic)
	if item.Role != "" {
		fields = append(fields, "role="+item.Role)
	}
	fields = append(fields, "key="+in.text(item.DedupeKey), "summary="+in.summary(item.PayloadSummary), "payload="+in.payload(item.Payload))
	return strings.Join(fields, " ")
}

func (in *transcriptInput) summary(summary string) string {
	if cut := strings.TrimSuffix(summary, "…"); transcriptPadding(cut) {
		return fmt.Sprintf("{%d x}%s", len(cut), summary[len(cut):])
	}
	return strconv.Quote(in.text(summary))
}

func (in *transcriptInput) envelope(what, subject string, data []byte) {
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		in.add("%s %s: no envelope (%d bytes)", what, subject, len(data))
		return
	}
	in.add("%s %s: %s", what, subject, in.envelopeText(item))
}

func transcriptBookkeeping(subject string) bool {
	return strings.HasPrefix(subject, bus.TakeoverSubjectPrefix) || strings.HasPrefix(subject, bus.SessionResumeSubjectPrefix) ||
		(strings.HasPrefix(subject, bus.KeptTopicPrefix) && strings.Contains(subject, "cursor."))
}

func (in *transcriptInput) stream(t *testing.T, client *bus.Client, from uint64) {
	t.Helper()
	stored, err := readStoredFrom(testwait.Context(t), client, ">", from)
	if err != nil {
		t.Fatalf("read the stream from %d: %v", from, err)
	}
	var wakes []string
	for _, message := range stored {
		subject := message.Subject
		switch {
		case transcriptBookkeeping(subject):
		case subject == bus.LegionWakeTopic:
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				wakes = append(wakes, "stored "+subject+": no envelope")
				continue
			}
			wakes = append(wakes, "stored "+subject+": "+in.envelopeText(item))
		case strings.HasPrefix(subject, bus.KeptExpiredSubjectPrefix):
			in.add("expiry notice %s: %s", subject, in.text(string(message.Data)))
		case strings.HasPrefix(subject, bus.KeptTopicPrefix):
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				in.add("kept %s: no envelope", subject)
				continue
			}
			in.add("kept %s: event=%s source_event=%s payload=%s", subject, in.ref(item.EventID), in.ref(item.SourceEventID), in.payload(item.Payload))
		case strings.HasPrefix(subject, "notifications.legion.") && strings.Contains(subject, ".agents."):
			in.handoff(subject, message.Data)
		default:
			in.envelope("stored", subject, message.Data)
		}
	}
	slices.Sort(wakes)
	for _, wake := range wakes {
		in.add("%s", wake)
	}
}

func (in *transcriptInput) handoff(subject string, data []byte) {
	var handoff struct {
		OriginalTopic string          `json:"original_topic"`
		TargetSession string          `json:"target_session"`
		RoleToken     string          `json:"role_token"`
		Project       string          `json:"project"`
		Envelope      json.RawMessage `json:"envelope"`
	}
	var item contracts.Envelope
	if json.Unmarshal(data, &handoff) != nil || json.Unmarshal(handoff.Envelope, &item) != nil {
		in.add("hand-off %s: undecodable (%d bytes)", subject, len(data))
		return
	}
	in.add("hand-off %s: target=%s role=%s project=%s original_topic=%s %s", subject, handoff.TargetSession, handoff.RoleToken,
		handoff.Project, handoff.OriginalTopic, in.envelopeText(item))
}

func (in *transcriptInput) errorLines(logs string) {
	for line := range strings.SplitSeq(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["level"] != "ERROR" {
			continue
		}
		var fields []string
		for _, key := range slices.Sorted(maps.Keys(record)) {
			switch key {
			case "time", "level", "msg", "reason", "kind", "trace_id":
				continue
			}
			fields = append(fields, key+"="+in.text(fmt.Sprint(record[key])))
		}
		in.add("ERROR %q %s", record["msg"], strings.Join(fields, " "))
	}
}

var transcriptSeries = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{(.*)\})? (\S+)$`)

var transcriptLabel = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"`)

func (in *transcriptInput) counters(t *testing.T, met *metrics.Registry, prefixes []string, drop ...string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	sums := map[string]float64{}
	for line := range strings.SplitSeq(recorder.Body.String(), "\n") {
		match := transcriptSeries.FindStringSubmatch(line)
		if match == nil || !slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(match[1], prefix) }) {
			continue
		}
		name := match[1]
		if strings.HasSuffix(name, "_bucket") || strings.HasSuffix(name, "_sum") || strings.HasSuffix(name, "_count") || strings.Contains(name, "duration") || strings.HasSuffix(name, "_seconds") {
			continue
		}
		var labels []string
		for _, label := range transcriptLabel.FindAllStringSubmatch(match[3], -1) {
			if !slices.Contains(drop, label[1]) {
				labels = append(labels, label[1]+"="+strconv.Quote(label[2]))
			}
		}
		slices.Sort(labels)
		value, err := strconv.ParseFloat(match[4], 64)
		if err != nil {
			t.Fatalf("the metrics line %q carries no value: %v", line, err)
		}
		sums[name+"{"+strings.Join(labels, ",")+"}"] += value
	}
	for _, series := range slices.Sorted(maps.Keys(sums)) {
		if sums[series] != 0 {
			in.add("counter %s %v", series, sums[series])
		}
	}
}

const transcriptCap = 8 << 10

const (
	transcriptSender = "ses_corpus_sender"
	transcriptHolder = "ses_corpus_holder"
)

type transcriptSize struct {
	name string
	path bool
	off  int
}

var transcriptSizes = []transcriptSize{
	{"the max minus 1", false, -1},
	{"the max", false, 0},
	{"the max plus 1", false, 1},
	{"the max minus 1 with the path's bytes", true, -1},
	{"the max with the path's bytes", true, 0},
	{"the max plus 1 with the path's bytes", true, 1},
}

var transcriptKinds = []string{"session", "daemon", "dispatch", "unanswered"}

func (in *transcriptInput) copyOf(kind, topic, label string) contracts.Envelope {
	item := contracts.Envelope{
		EventID:        in.id(label),
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      bus.PublishDedupePrefix + in.id(label+" key"),
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: label,
		TraceID:        in.id(label + " trace"),
	}
	switch kind {
	case "session":
		item.SourceSession = transcriptSender
	case "daemon":
		item.SourceSession = receiptDaemon
	case "dispatch":
		item.Source, item.DedupeKey = "dispatch", "dispatch-"+in.id(label+" key")
	case "unanswered":
		item.Source = "dispatch"
	}
	if item.Source == "dispatch" {
		// Dispatch gives every copy it sends a session a class; the bus stores a deliberate one in its broker form.
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
		item = item.ForBroker()
	}
	return item
}

func transcriptKeep(kind string) bus.Keep {
	return bus.Keep{Receipts: kind == "daemon"}
}

func transcriptHeader(kind, msgID string) natsgo.Header {
	header := natsgo.Header{}
	if msgID != "" {
		header.Set(natsgo.MsgIdHdr, msgID)
	}
	if kind == "daemon" {
		header.Set(bus.KeptReceiptsHeader, "true")
	}
	return header
}

func storedBytes(header natsgo.Header, data []byte) int {
	return bus.MessageBytes(&natsgo.Msg{Header: header, Data: data})
}

func sized(t *testing.T, item contracts.Envelope, target int, bytesOf func(contracts.Envelope) int) contracts.Envelope {
	t.Helper()
	item.Payload = "x"
	fixed := bytesOf(item) - 1
	if target <= fixed {
		t.Fatalf("UNKNOWN: an input of %d bytes is no larger than its fixed fields, %d bytes", target, fixed)
	}
	item.Payload = strings.Repeat("x", target-fixed)
	if got := bytesOf(item); got != target {
		t.Fatalf("UNKNOWN: the padded input takes %d bytes, want %d", got, target)
	}
	return item
}

func (size transcriptSize) target(limit int) int { return limit + size.off }

func transcriptMarshal(t *testing.T, item contracts.Envelope) []byte {
	t.Helper()
	return marshalListenerEnvelope(t, item)
}
