package main

// Scratch only (INFRA-9487 proof of PR #17809 at 539b5339), never for merge.
//
// For each case it sets up the rig the transcript row sets up (same route, same holder or keep state,
// same calibration message, the row's own input name and labels), finds by binary search through the
// real route the largest message body that passes the size check that the case names, and compares
// that edge with what the rows did: the body size each labelled input sent (recorded by
// proofRecordSend as the row tests run earlier in this binary), the stored size and the answer that
// testdata/delivery-transcript.golden holds for it, and the real route's answer to that size now.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

type proofSend struct {
	n, status int
	err, test string
}

var proofSent = struct {
	sync.Mutex
	m map[string]proofSend
}{m: map[string]proofSend{}}

// proofRecordSend is called by transcriptRoute.send for every send. It logs the body size and the
// unredacted answer, and keeps the row tests' "the input" sends so the probe can read them later.
func proofRecordSend(t *testing.T, route transcriptRoute, fields map[string]any, answer limitedAnswer) {
	t.Helper()
	message, _ := fields["message"].(string)
	key, _ := fields["idempotency_key"].(string)
	label := "other"
	switch key {
	case transcriptUUID(route.in.id("the input key")):
		label = "the input"
	case transcriptUUID(route.in.id("the calibration key")):
		label = "the calibration"
	}
	t.Logf("PROOF-SEND test=%s row=%s input=%q label=%s len=%d status=%d error=%q", t.Name(), route.in.tr.row, route.in.name, label, len(message), answer.status, answer.Error)
	if label != "the input" || strings.HasPrefix(t.Name(), "TestProof17809") {
		return
	}
	proofSent.Lock()
	defer proofSent.Unlock()
	proofSent.m[route.in.tr.row+"\x00"+route.in.name] = proofSend{n: len(message), status: answer.status, err: answer.Error, test: t.Name()}
}

type proofAnswer struct {
	n             int
	status        int
	outcome, err  string
	failed        float64
	line, summary string
}

type proofGolden struct {
	found   bool
	answer  string
	payload int
	limit   string
}

var proofPayload = regexp.MustCompile(`event=<the input>.* payload=\{(\d+) x\}`)

func proofGoldenInput(t *testing.T, row, name string) proofGolden {
	t.Helper()
	data, err := os.ReadFile(transcriptGoldenPath)
	if err != nil {
		t.Fatalf("read the golden: %v", err)
	}
	golden := proofGolden{payload: -1}
	inRow := false
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "== row ") {
			inRow = line == "== row "+row
			continue
		}
		if !inRow || line != "input "+name {
			continue
		}
		golden.found = true
		for _, next := range lines[i+1:] {
			if strings.HasPrefix(next, "input ") || strings.HasPrefix(next, "== ") {
				break
			}
			if answer, ok := strings.CutPrefix(next, "the input: "); ok {
				golden.answer = answer
			}
			if limit, ok := strings.CutPrefix(next, "the path's limit: "); ok {
				golden.limit = limit
			}
			if match := proofPayload.FindStringSubmatch(next); match != nil {
				golden.payload, _ = strconv.Atoi(match[1])
			}
		}
		break
	}
	return golden
}

func proofFailedCount(route transcriptRoute) float64 {
	recorder := httptest.NewRecorder()
	route.rig.harness.metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var sum float64
	for line := range strings.SplitSeq(recorder.Body.String(), "\n") {
		if !strings.HasPrefix(line, "test_messages_delivered{") || !strings.Contains(line, `delivery_status="failed"`) {
			continue
		}
		fields := strings.Fields(line)
		value, _ := strconv.ParseFloat(fields[len(fields)-1], 64)
		sum += value
	}
	return sum
}

func proofSummary(raw string) string {
	var fields map[string]any
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return strings.TrimSpace(raw)
	}
	var shown []string
	for _, key := range []string{"holder", "kept", "kept_reason", "recipient", "duplicate", "error", "reason"} {
		if value, ok := fields[key]; ok {
			shown = append(shown, fmt.Sprintf("%s=%v", key, value))
		}
	}
	return strings.Join(shown, " ")
}

type proofCase struct {
	name, row, kind string
	route           string
	dispatch        bool
	calibrates      bool
	lo, hi          int
	check           string
	labelSets       []bool
	prepare         func(t *testing.T, route transcriptRoute)
	fields          func(in *transcriptInput, label string) map[string]any
	past, refused   func(a proofAnswer) bool
}

func (c proofCase) inputName(size transcriptSize) string {
	return fmt.Sprintf("a copy of a %s sender at %s", c.kind, size.name)
}

func proofLabels(path bool) []transcriptSize {
	var labels []transcriptSize
	for _, size := range transcriptSizes {
		if size.path == path {
			labels = append(labels, size)
		}
	}
	return labels
}

func (c proofCase) probe(t *testing.T, n int, seq *int) proofAnswer {
	t.Helper()
	*seq++
	out := proofAnswer{n: n}
	t.Run(fmt.Sprintf("probe_%03d_text_%d", *seq, n), func(t *testing.T) {
		tr := newDeliveryTranscript(c.row)
		in := tr.input(0, c.inputName(proofLabels(c.labelSets[0])[1]))
		route := newTranscriptRoute(t, in, c.route, c.dispatch)
		c.prepare(t, route)
		calibration := c.fields(in, "the calibration")
		if stored := route.calibrate(t, calibration, c.dispatch); stored != c.calibrates {
			t.Fatalf("UNKNOWN: the calibration stored=%v, want %v: the rig differs from the row's", stored, c.calibrates)
		}
		input := c.fields(in, "the input")
		input["message"] = strings.Repeat("x", n)
		before := proofFailedCount(route)
		answer := route.send(t, input, c.dispatch)
		out.failed = proofFailedCount(route) - before
		out.status, out.err, out.outcome = answer.status, answer.Error, fmt.Sprint(answer.line["outcome"])
		out.summary = proofSummary(answer.raw)
		route.answer("the input", answer)
		lines := tr.lines()
		out.line = strings.TrimPrefix(lines[len(lines)-1], "the input: ")
	})
	return out
}

func (c proofCase) class(a proofAnswer) string {
	switch {
	case c.past(a):
		return "past"
	case c.refused(a):
		return "refused"
	}
	return "other"
}

func (c proofCase) run(t *testing.T) {
	seq := 0
	answers := map[int]proofAnswer{}
	at := func(n int) proofAnswer {
		if a, ok := answers[n]; ok {
			return a
		}
		a := c.probe(t, n, &seq)
		answers[n] = a
		return a
	}
	lo, hi := c.lo, c.hi
	if a := at(lo); c.class(a) != "past" {
		t.Fatalf("UNKNOWN %s: the low bound %d is not past the check: status %d failed+%v %s", c.name, lo, a.status, a.failed, a.summary)
	}
	if a := at(hi); c.class(a) != "refused" {
		t.Fatalf("UNKNOWN %s: the high bound %d is not refused by the check: status %d failed+%v %s", c.name, hi, a.status, a.failed, a.summary)
	}
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		switch a := at(mid); c.class(a) {
		case "past":
			lo = mid
		case "refused":
			hi = mid
		default:
			t.Fatalf("UNKNOWN %s: text %d is neither past nor refused by the check: status %d outcome %s failed+%v %s", c.name, mid, a.status, a.outcome, a.failed, a.summary)
		}
	}
	edge := lo
	for n := edge - 2; n <= edge+2; n++ {
		a := at(n)
		t.Logf("PROOF-EDGE %s: text %d: %s: status %d outcome %s failed+%v: %s", c.name, n, c.class(a), a.status, a.outcome, a.failed, a.summary)
		if (n <= edge) != (c.class(a) == "past") {
			t.Errorf("%s: text %d around the edge %d is %s: the route's answers are not monotone here", c.name, n, edge, c.class(a))
		}
	}
	t.Logf("PROOF-RESULT %s: check %q: the edge is %d bytes of text (%d probes); at %d: %s; at %d: %s",
		c.name, c.check, edge, seq, edge, answers[edge].line, edge+1, answers[edge+1].line)
	for _, path := range c.labelSets {
		for i, size := range proofLabels(path) {
			name := c.inputName(size)
			golden := proofGoldenInput(t, c.row, name)
			if !golden.found {
				t.Errorf("UNKNOWN %s: the golden holds no input %q in row %s", c.name, name, c.row)
				continue
			}
			proofSent.Lock()
			sent, ok := proofSent.m[c.row+"\x00"+name]
			proofSent.Unlock()
			if !ok {
				t.Errorf("UNKNOWN %s: no row test sent %q in this run", c.name, name)
				continue
			}
			got := at(sent.n)
			off := i - 1
			side := "RIGHT"
			if (off <= 0) != (c.class(got) == "past") {
				side = "WRONG"
			}
			exact := "byte-exact"
			if sent.n-edge != off {
				exact = fmt.Sprintf("OFF by %+d bytes", sent.n-edge-off)
			}
			goldenMatch := "matches"
			if golden.answer != got.line {
				goldenMatch = "DIFFERS"
			}
			payload := "not printed"
			if golden.payload >= 0 {
				payload = strconv.Itoa(golden.payload)
				if golden.payload != sent.n {
					payload += fmt.Sprintf(" (DIFFERS from the %d bytes the row sent)", sent.n)
				}
			}
			t.Logf("PROOF-LABEL %s | %s | row sent %d bytes (edge%+d, label wants edge%+d: %s) | %s side of the check: real route %s status %d failed+%v | golden payload %s | golden answer %q | real answer %q: %s | row's own answer %d %q",
				c.name, size.name, sent.n, sent.n-edge, off, exact, side, c.class(got), got.status, got.failed, payload, golden.answer, got.line, goldenMatch, sent.status, sent.err)
		}
	}
}

func proofVerdict(off, n, edge int) string {
	if (off <= 0) == (n <= edge) {
		return "RIGHT"
	}
	return "WRONG"
}

func TestProof17809Edges(t *testing.T) {
	proofSent.Lock()
	recorded := len(proofSent.m)
	proofSent.Unlock()
	t.Logf("PROOF-CONTROL the row tests recorded %d inputs before this test", recorded)
	if recorded == 0 {
		t.Fatal("UNKNOWN: no row test ran before this one, so no label can be compared")
	}
	// Control: the parser reads a stored input's size and a refused input's answer. Row 12b's session
	// inputs with the path's bytes are the same in main's golden and the PR's, so this holds in both runs.
	if got := proofGoldenInput(t, "12b", "a copy of a session sender at the max with the path's bytes"); got.payload != 7249 {
		t.Fatalf("control: the golden parser read payload %d for a stored input, want 7249 as the file shows", got.payload)
	}
	if got := proofGoldenInput(t, "12b", "a copy of a session sender at the max plus 1 with the path's bytes"); got.payload != -1 || got.answer == "" {
		t.Fatalf("control: the golden parser read payload %d answer %q for a refused input", got.payload, got.answer)
	}
	// Control: main's (66fab84f) golden sized row 11's live-holder Dispatch publish "at the max plus 1
	// with the path's bytes" to 7386 bytes and recorded 200. Against an edge of 7573 the verdict must
	// say WRONG, or this probe could not see a mislabelled input.
	if v := proofVerdict(1, 7386, 7573); v != "WRONG" {
		t.Fatalf("control: the verdict calls main's plus-1 input %s", v)
	}
	if v := proofVerdict(0, 7574, 7573); v != "WRONG" {
		t.Fatalf("control: the verdict calls an input one past the edge at the max %s", v)
	}
	const role11, role12, target = "corpus-route", "corpus-send-role", "ses_corpus_target"
	topic11 := contracts.RoleTopicPrefix + role11
	publish := func(kind string) func(in *transcriptInput, label string) map[string]any {
		return func(in *transcriptInput, label string) map[string]any {
			fields, _ := transcriptPublishFields(in, kind, topic11, label)
			return fields
		}
	}
	row11 := func(live bool) func(t *testing.T, route transcriptRoute) {
		return func(t *testing.T, route transcriptRoute) {
			route.holdDrain(t, role11)
			if live {
				claimRole(t, route.rig.deps, transcriptHolder, role11)
			}
		}
	}
	row12 := func(live bool) func(t *testing.T, route transcriptRoute) {
		return func(t *testing.T, route transcriptRoute) {
			route.holdDrain(t, role12)
			route.rig.live(t, target, nil)
			if live {
				claimRole(t, route.rig.deps, transcriptHolder, role12)
			}
		}
	}
	sendFields := func(in *transcriptInput, label string) map[string]any {
		// The same fields as row 12's fieldsOf with no keep_for (main's inline copy, the PR's transcriptSendFields).
		return map[string]any{"target_session": target, "source": "dispatch", "role": role12, "idempotency_key": transcriptUUID(in.id(label + " key"))}
	}
	direct := func(dispatch bool) func(in *transcriptInput, label string) map[string]any {
		return func(in *transcriptInput, label string) map[string]any {
			fields := map[string]any{"target_session": target, "source": "agent", "source_session": transcriptSender, "idempotency_key": transcriptUUID(in.id(label + " key"))}
			if dispatch {
				fields["source"] = "dispatch"
				delete(fields, "source_session")
			}
			return fields
		}
	}
	liveTarget := func(t *testing.T, route transcriptRoute) { route.rig.live(t, target, nil) }
	is413 := func(a proofAnswer) bool { return a.status == http.StatusRequestEntityTooLarge }
	room := func(a proofAnswer) bool {
		return is413(a) && a.failed == 0 && strings.Contains(a.err, "of which a copy for a session leaves") && !strings.HasPrefix(a.err, "keep the role")
	}
	frame := func(a proofAnswer) bool {
		return is413(a) && strings.Contains(a.err, "which reaches a session in a relay frame")
	}
	envelope := func(a proofAnswer) bool {
		return is413(a) && a.failed == 0 && strings.HasPrefix(a.err, "too large to publish whole: a message of") &&
			strings.Contains(a.err, "its headers included") && !strings.Contains(a.err, "leaves")
	}
	keepLane := func(a proofAnswer) bool { return is413(a) && strings.HasPrefix(a.err, "keep the role") }
	status := func(code int) func(a proofAnswer) bool { return func(a proofAnswer) bool { return a.status == code } }
	laterFailure := func(a proofAnswer) bool { return is413(a) && a.failed > 0 }
	or := func(fs ...func(proofAnswer) bool) func(proofAnswer) bool {
		return func(a proofAnswer) bool {
			for _, f := range fs {
				if f(a) {
					return true
				}
			}
			return false
		}
	}
	cases := []proofCase{
		{
			name: "C1 row 11 session publish, live holder: relay frame", row: "11", kind: "session with a live holder",
			route: "/v1/messages/publish", calibrates: true, lo: 6000, hi: 9000, labelSets: []bool{true},
			check:   "accepted (200) vs refused 413 by any check",
			prepare: row11(true), fields: publish("session"),
			past: status(http.StatusOK), refused: is413,
		},
		{
			name: "C2 row 11 session publish, live holder: Core NATS admission", row: "11", kind: "session with a live holder",
			route: "/v1/messages/publish", calibrates: true, lo: 6000, hi: 9000, labelSets: []bool{false},
			check:   "past the publish route's admission (200, or 413 counted as a failed delivery later) vs refused at admission (413, no failed delivery)",
			prepare: row11(true), fields: publish("session"),
			past: or(status(http.StatusOK), laterFailure), refused: envelope,
		},
		{
			name: "C3 row 11 dispatch publish, no holder: admission of a copy for a session", row: "11", kind: "dispatch with no holder",
			route: "/v1/messages/publish", dispatch: true, calibrates: true, lo: 6000, hi: 17000, labelSets: []bool{false, true},
			check:   "past admission (202 kept, or a later keep failure) vs refused at admission leaving 8 KiB room",
			prepare: row11(false), fields: publish("dispatch"),
			past: or(status(http.StatusAccepted), keepLane), refused: room,
		},
		{
			name: "C4 row 11 dispatch publish, live holder: path labels at the 16384-byte max payload", row: "11", kind: "dispatch with a live holder",
			route: "/v1/messages/publish", dispatch: true, calibrates: true, lo: 6000, hi: 17000, labelSets: []bool{true, false},
			check:   "accepted (200) vs refused (413) by whatever check binds first",
			prepare: row11(true), fields: publish("dispatch"),
			past: status(http.StatusOK), refused: is413,
		},
		{
			name: "C5 row 11 unanswered publish, live holder: the route's own bound", row: "11", kind: "unanswered with a live holder",
			route: "/v1/messages/publish", dispatch: true, calibrates: false, lo: 1000, hi: 5 << 20, labelSets: []bool{true, false},
			check:   "answered 400 source refused vs refused 413 by any size check",
			prepare: row11(true), fields: publish("unanswered"),
			past: status(http.StatusBadRequest), refused: is413,
		},
		{
			name: "C6 row 12 dispatch role send, no holder, no keep", row: "12", kind: "dispatch with no holder",
			route: "/v1/messages/send", dispatch: true, calibrates: false, lo: 6000, hi: 17000, labelSets: []bool{true, false},
			check:   "past admission (404 role_no_source_session) vs refused 413 at admission",
			prepare: row12(false), fields: sendFields,
			past: func(a proofAnswer) bool {
				return a.status == http.StatusNotFound && a.outcome == "role_no_source_session"
			}, refused: is413,
		},
		{
			name: "C7a row 12b direct send, session", row: "12b", kind: "session",
			route: "/v1/messages/send", calibrates: true, lo: 6000, hi: 9000, labelSets: []bool{true, false},
			check:   "accepted (200) vs refused 413",
			prepare: liveTarget, fields: direct(false),
			past: status(http.StatusOK), refused: is413,
		},
		{
			name: "C7b row 12b direct send, dispatch", row: "12b", kind: "dispatch",
			route: "/v1/messages/send", dispatch: true, calibrates: true, lo: 6000, hi: 17000, labelSets: []bool{true, false},
			check:   "accepted (200) vs refused 413",
			prepare: liveTarget, fields: direct(true),
			past: status(http.StatusOK), refused: is413,
		},
		{
			name: "E1 row 11 session publish, no holder: kept lane", row: "11", kind: "session with no holder",
			route: "/v1/messages/publish", calibrates: true, lo: 6000, hi: 9000, labelSets: []bool{true},
			check:   "kept (202) vs refused 413 by any check",
			prepare: row11(false), fields: publish("session"),
			past: status(http.StatusAccepted), refused: is413,
		},
		{
			name: "E2 row 11 session publish, no holder: Core NATS admission", row: "11", kind: "session with no holder",
			route: "/v1/messages/publish", calibrates: true, lo: 6000, hi: 9000, labelSets: []bool{false},
			check:   "past admission (202, or 413 counted as a failed delivery later) vs refused at admission",
			prepare: row11(false), fields: publish("session"),
			past: or(status(http.StatusAccepted), laterFailure), refused: envelope,
		},
		{
			name: "E3 row 12 dispatch role send, live holder", row: "12", kind: "dispatch with a live holder",
			route: "/v1/messages/send", dispatch: true, calibrates: true, lo: 6000, hi: 17000, labelSets: []bool{false, true},
			check:   "accepted (202) vs refused 413",
			prepare: row12(true), fields: sendFields,
			past: status(http.StatusAccepted), refused: is413,
		},
		{
			name: "E7 row 12b direct send, session: the stored-bytes check its no-path labels name", row: "12b", kind: "session",
			route: "/v1/messages/send", calibrates: true, lo: 6000, hi: 9000, labelSets: []bool{false},
			check:   "not refused for its stored bytes (200, or 413 for its relay frame) vs refused 413 for its stored bytes with headers",
			prepare: liveTarget, fields: direct(false),
			past: or(status(http.StatusOK), frame),
			refused: func(a proofAnswer) bool {
				return is413(a) && !frame(a) && strings.Contains(a.err, "its headers included")
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(t)
		})
	}
}
