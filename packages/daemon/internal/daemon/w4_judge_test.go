package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/sessiontiming"
)

func w4Fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/rig/w4/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestW4ReadsTheSessionsStateLastSeenAndRoleFromTheListenersList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, state string }{{"sessions-live.json", "live"}, {"sessions-unresponsive.json", "unresponsive"}, {"sessions-absent.json", ""}} {
		t.Run(tc.state, func(t *testing.T) {
			row, err := w4SessionRow(w4Fixture(t, tc.file), "session-one")
			if err != nil || row.state != tc.state {
				t.Fatalf("session row = %+v, %v; want state %q", row, err, tc.state)
			}
			if tc.state != "" && (!row.lastSeen.Equal(time.UnixMilli(1794441600123)) || !slices.Equal(row.roles, []string{"DEMO-1/implementer"}) || !slices.Contains(row.topics, "notifications.role.DEMO-1/implementer")) {
				t.Fatalf("session identity or last-seen was lost: %+v", row)
			}
		})
	}
	if _, err := w4SessionRow([]byte(`{"sessions":[]}`), "session-one"); err == nil {
		t.Fatal("accepted a body that is not the listener's session list")
	}
}

func TestW4FindsTheSessionsConnectionByTheFirstWordOfItsName(t *testing.T) {
	t.Parallel()
	rows, err := w4SessionConnections(w4Fixture(t, "connz.json"), "session-one")
	if err != nil || len(rows) != 1 || rows[0].CID != 42 || rows[0].Start != "2026-11-12T00:00:00Z" {
		t.Fatalf("session connections = %+v, %v; want cid 42 only", rows, err)
	}
	if _, err := w4SessionConnections([]byte(`{"connections":`), "session-one"); err == nil {
		t.Fatal("accepted malformed connz")
	}
}

func TestW4ReadsTheCardsAndTheWaitThatTheFirstMessageEnded(t *testing.T) {
	t.Parallel()
	raw := w4Fixture(t, "transcript-wait.jsonl")
	entries, err := w4Entries(raw)
	if err != nil {
		t.Fatal(err)
	}
	cards := w4Cards(entries)
	if len(cards) != 2 || cards[0].eventID != "event-one" || cards[0].index != 4 || cards[0].text != "W4-fixture-01: message one" || cards[1].eventID != "event-two" {
		t.Fatalf("cards = %+v", cards)
	}
	since := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	calls := w4ToolCalls(entries, since)
	if len(calls) != 2 || calls[0].name != "bash" || calls[1].name != "wait" || calls[1].id != "wait-one" || calls[1].resultIndex != 5 || !calls[1].interrupted || calls[1].resultText != "Interrupted by message" {
		t.Fatalf("tool calls = %+v", calls)
	}
	if open, waits := w4OpenWait(entries[:4], since); !open || waits != 1 {
		t.Fatalf("before delivery: open=%v waits=%d", open, waits)
	}
	if open, waits := w4OpenWait(entries, since); open || waits != 1 {
		t.Fatalf("after delivery: open=%v waits=%d", open, waits)
	}
	if _, err := w4Entries([]byte("not JSON\n")); err == nil {
		t.Fatal("accepted a malformed complete transcript entry")
	}
}

func TestW4JudgesDeliveryIdentityAndLivenessWithoutIgnoringAnEmptyWindow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	pubs := []w4Publication{{n: 1, tag: "W4-one", at: at, status: 200, eventID: "event-one"}}
	cards := []w4Card{{text: "W4-one: delivered", eventID: "event-one", at: at.Add(time.Second)}}
	reads := []w4SessionRead{{at: at, status: 200, state: "live", roles: []string{"DEMO-1/implementer"}}}
	judge := func(p []w4Publication, c []w4Card, s []w4SessionRead) []w4Violation {
		return w4JudgeDelivery(at, p, c, s, "DEMO-1/implementer")
	}
	if got := judge(pubs, cards, reads); len(got) != 0 {
		t.Fatalf("valid delivery: %+v", got)
	}
	for _, tc := range []struct {
		name      string
		pubs      []w4Publication
		cards     []w4Card
		reads     []w4SessionRead
		assertion string
	}{
		{"no publications", nil, cards, reads, "delivery"},
		{"no delivery", pubs, nil, reads, "delivery"},
		{"duplicate", pubs, append(slices.Clone(cards), cards[0]), reads, "delivery"},
		{"wrong event", pubs, []w4Card{{text: "W4-one: delivered", eventID: "another-event"}}, reads, "same-session-and-role"},
		{"no readings", pubs, cards, nil, "live"},
		{"not live", pubs, cards, []w4SessionRead{{at: at, state: "unresponsive"}}, "live"},
		{"no role", pubs, cards, []w4SessionRead{{at: at, state: "live"}}, "live"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := judge(tc.pubs, tc.cards, tc.reads); !slices.ContainsFunc(got, func(v w4Violation) bool { return v.assertion == tc.assertion }) {
				t.Fatalf("violations = %+v; want %s", got, tc.assertion)
			}
		})
	}
}

func TestW4JudgesTheFirstMessageEndingTheWait(t *testing.T) {
	t.Parallel()
	entries, err := w4Entries(w4Fixture(t, "transcript-wait.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	pubs := []w4Publication{{tag: "W4-fixture-01"}, {tag: "W4-fixture-02"}}
	calls := w4ToolCalls(entries, time.Time{})
	cards := w4Cards(entries)
	if got := w4JudgeWait(cards, calls, pubs, time.Time{}); len(got) != 0 {
		t.Fatalf("interrupted wait: %+v", got)
	}
	calls[1].resultIndex = -1
	if got := w4JudgeWait(cards, calls, pubs, time.Time{}); len(got) == 0 {
		t.Fatal("an unended wait passed")
	}
}

func TestW4GroupsHTTPAttemptsButDoesNotCapTheBasesExistingRetries(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	arrivals := []w4Registration{{at: at}, {at: at.Add(5250 * time.Millisecond)}, {at: at.Add(70 * time.Second)}, {at: at.Add(75 * time.Second)}}
	calls := w4RegistrationCalls(arrivals, at, at.Add(80*time.Second))
	if len(calls) != 2 || len(calls[0]) != 2 || len(calls[1]) != 2 {
		t.Fatalf("calls = %+v; want two calls, each with its HTTP retry", calls)
	}
	if got := w4JudgeRegistrationCadence(calls, at, at.Add(80*time.Second), false); len(got) != 0 {
		t.Fatalf("base armRetry cadence was made a new defect: %+v", got)
	}
	if got := w4JudgeRegistrationCadence(calls, at, at.Add(80*time.Second), true); !slices.ContainsFunc(got, func(v w4Violation) bool { return v.assertion == "registration-cap" }) {
		t.Fatalf("new retries escaped the 60-second cap: %+v", got)
	}
	tooMany := [][]w4Registration{{{at: at}}, {{at: at.Add(30 * time.Second)}}, {{at: at.Add(60 * time.Second)}}}
	if got := w4JudgeRegistrationCadence(tooMany, at, at.Add(80*time.Second), false); !slices.ContainsFunc(got, func(v w4Violation) bool { return v.assertion == "registration-cadence" }) {
		t.Fatalf("three calls in a heartbeat interval passed: %+v", got)
	}
	if got := w4JudgeConnections([]w4Connection{{CID: 42}}, []w4ConnzRead{{at: at, session: []w4Connection{{CID: 43}}}}); len(got) == 0 {
		t.Fatal("a replacement NATS connection passed")
	}
}

func TestW4IgnoresOnlyAnIncompleteFinalTranscriptWrite(t *testing.T) {
	t.Parallel()
	raw := append(slices.Clone(w4Fixture(t, "transcript-wait.jsonl")), []byte(`{"type":`)...)
	entries, err := w4Entries(raw)
	if err != nil || len(entries) != 7 {
		t.Fatalf("a concurrent final write hid completed entries: %d, %v", len(entries), err)
	}
	if _, err := w4Entries([]byte(strings.TrimSpace("broken\n") + "\n")); err == nil {
		t.Fatal("a complete malformed entry was ignored")
	}
}

type w4Violation struct{ assertion, detail string }

type w4SessionRead struct {
	at            time.Time
	status        int
	state         string
	lastSeen      time.Time
	roles, topics []string
	failure       string
}

func (s w4SessionRead) describe() string {
	if s.failure != "" {
		return "unreadable (" + s.failure + ")"
	}
	if s.state == "" {
		return "absent"
	}
	return fmt.Sprintf("%s, last seen %s, roles %v", s.state, s.lastSeen.UTC().Format(time.RFC3339Nano), s.roles)
}

func w4SessionRow(raw []byte, session string) (w4SessionRead, error) {
	var rows []struct {
		SessionID string   `json:"session_id"`
		State     string   `json:"state"`
		LastSeen  int64    `json:"last_seen"`
		Roles     []string `json:"roles"`
		Topics    []string `json:"topics"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return w4SessionRead{}, err
	}
	for _, row := range rows {
		if row.SessionID == session {
			return w4SessionRead{state: row.State, lastSeen: time.UnixMilli(row.LastSeen), roles: row.Roles, topics: row.Topics}, nil
		}
	}
	return w4SessionRead{}, nil
}

type w4Connection struct {
	CID   uint64 `json:"cid"`
	Name  string `json:"name"`
	Start string `json:"start"`
}

type w4ConnzRead struct {
	at      time.Time
	session []w4Connection
}

func w4SessionConnections(raw []byte, session string) ([]w4Connection, error) {
	var body struct {
		Connections []w4Connection `json:"connections"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	rows := body.Connections[:0]
	for _, row := range body.Connections {
		name, _, _ := strings.Cut(row.Name, " ")
		if name == "omp-"+session {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

type w4Entry struct {
	Type       string          `json:"type"`
	CustomType string          `json:"customType"`
	Content    json.RawMessage `json:"content"`
	Details    json.RawMessage `json:"details"`
	Timestamp  time.Time       `json:"timestamp"`
	Message    *struct {
		Role       string          `json:"role"`
		ToolName   string          `json:"toolName"`
		ToolCallID string          `json:"toolCallId"`
		Content    json.RawMessage `json:"content"`
		Details    json.RawMessage `json:"details"`
	} `json:"message"`
}

func w4Entries(raw []byte) ([]w4Entry, error) {
	var entries []w4Entry
	for len(raw) > 0 {
		line, rest, complete := bytes.Cut(raw, []byte{'\n'})
		raw = rest
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var entry w4Entry
		if err := json.Unmarshal(line, &entry); err != nil {
			// The writer may still be appending the last entry while a live observation reads it.
			if !complete {
				break
			}
			return nil, fmt.Errorf("transcript entry %d: %w", len(entries), err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

type w4Card struct {
	index         int
	at            time.Time
	text, eventID string
}

func w4Cards(entries []w4Entry) []w4Card {
	var cards []w4Card
	for i, e := range entries {
		if e.Type != "custom_message" || e.CustomType != "envoy-message" {
			continue
		}
		var details struct {
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(e.Details, &details)
		cards = append(cards, w4Card{index: i, at: e.Timestamp, text: w4Text(e.Content), eventID: details.EventID})
	}
	return cards
}

func w4Text(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct{ Type, Text string }
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

type w4ToolCall struct {
	index, resultIndex int
	name, id           string
	at, resultAt       time.Time
	interrupted        bool
	resultText         string
}

func w4ToolCalls(entries []w4Entry, since time.Time) []w4ToolCall {
	var calls []w4ToolCall
	byID := make(map[string]int)
	for i, e := range entries {
		if e.Type != "message" || e.Message == nil || e.Timestamp.Before(since) {
			continue
		}
		switch e.Message.Role {
		case "assistant":
			var blocks []struct{ Type, ID, Name string }
			_ = json.Unmarshal(e.Message.Content, &blocks)
			for _, b := range blocks {
				if b.Type != "toolCall" {
					continue
				}
				byID[b.ID] = len(calls)
				calls = append(calls, w4ToolCall{index: i, resultIndex: -1, name: b.Name, id: b.ID, at: e.Timestamp})
			}
		case "toolResult":
			n, ok := byID[e.Message.ToolCallID]
			if !ok {
				continue
			}
			var details struct {
				Interrupted bool `json:"interrupted"`
			}
			_ = json.Unmarshal(e.Message.Details, &details)
			calls[n].resultIndex, calls[n].resultAt, calls[n].interrupted = i, e.Timestamp, details.Interrupted
			calls[n].resultText = w4Text(e.Message.Content)
		}
	}
	return calls
}

func w4OpenWait(entries []w4Entry, since time.Time) (bool, int) {
	calls := w4ToolCalls(entries, since)
	waits := 0
	for _, c := range calls {
		if c.name == "wait" {
			waits++
		}
	}
	if len(calls) == 0 {
		return false, 0
	}
	last := calls[len(calls)-1]
	return last.name == "wait" && last.resultIndex < 0, waits
}

type w4Publication struct {
	n               int
	tag             string
	scheduled, at   time.Time
	status          int
	eventID, answer string
	took            time.Duration
}

func w4JudgeDelivery(boundary time.Time, pubs []w4Publication, cards []w4Card, reads []w4SessionRead, role string) []w4Violation {
	var violations []w4Violation
	counted := 0
	for _, p := range pubs {
		if p.at.Before(boundary) {
			continue
		}
		counted++
		count := 0
		event := ""
		for _, c := range cards {
			if strings.Contains(c.text, p.tag+":") {
				count++
				event = c.eventID
			}
		}
		if p.status/100 != 2 || p.eventID == "" || count != 1 {
			violations = append(violations, w4Violation{"delivery", fmt.Sprintf("message %02d: status %d, event %q, delivered %d times", p.n, p.status, p.eventID, count)})
		} else if event != p.eventID {
			violations = append(violations, w4Violation{"same-session-and-role", fmt.Sprintf("message %02d: delivered event %q, published event %q", p.n, event, p.eventID)})
		}
	}
	if counted == 0 {
		violations = append(violations, w4Violation{"delivery", "no publication at or after the recovery boundary"})
	}
	counted = 0
	for _, read := range reads {
		if read.at.Before(boundary) {
			continue
		}
		counted++
		if read.failure != "" || read.status != 200 || read.state != "live" || (!slices.Contains(read.roles, role) && !slices.Contains(read.topics, "notifications.role."+role)) {
			violations = append(violations, w4Violation{"live", fmt.Sprintf("at %s: %s", read.at.UTC().Format(time.RFC3339Nano), read.describe())})
		}
	}
	if counted == 0 {
		violations = append(violations, w4Violation{"live", "no session-list read at or after the recovery boundary"})
	}
	return violations
}

func w4JudgeWait(cards []w4Card, calls []w4ToolCall, pubs []w4Publication, since time.Time) []w4Violation {
	for i, card := range cards {
		if card.at.Before(since) || !slices.ContainsFunc(pubs, func(p w4Publication) bool { return strings.Contains(card.text, p.tag+":") }) {
			continue
		}
		var before *w4ToolCall
		for n := range calls {
			call := &calls[n]
			if call.index < card.index {
				before = call
				continue
			}
			if call.name == "wait" && (i+1 == len(cards) || call.index < cards[i+1].index) {
				return []w4Violation{{"wait-ended", "the session called wait again after its first numbered message"}}
			}
		}
		if before == nil || before.name != "wait" {
			return []w4Violation{{"wait-ended", "the first numbered message found no preceding wait"}}
		}
		if before.resultIndex < 0 || (before.resultIndex < card.index && !before.interrupted) {
			return []w4Violation{{"wait-ended", "the preceding wait did not end on the first numbered message"}}
		}
		return nil
	}
	return []w4Violation{{"wait-ended", "no numbered message reached the waiting session"}}
}

type w4Registration struct {
	at, ended time.Time
	status    int
}

func w4RegistrationCalls(arrivals []w4Registration, from, to time.Time) [][]w4Registration {
	// Only the contract's HTTP attempts belong to one call; a chain of later calls must not collapse into it.
	const spread = (sessiontiming.CallAttempts-1)*(sessiontiming.CallTimeout+sessiontiming.CallRetryDelay) + 2*time.Second
	var calls [][]w4Registration
	for _, a := range arrivals {
		if a.at.Before(from) || a.at.After(to) {
			continue
		}
		if n := len(calls); n > 0 && len(calls[n-1]) < sessiontiming.CallAttempts && a.at.Sub(calls[n-1][0].at) <= spread {
			calls[n-1] = append(calls[n-1], a)
		} else {
			calls = append(calls, []w4Registration{a})
		}
	}
	return calls
}

func w4JudgeRegistrationCadence(calls [][]w4Registration, phase, to time.Time, newRetries bool) []w4Violation {
	if len(calls) == 0 {
		return []w4Violation{{"registration-cadence", "no registration call reached the listener during the observed outage"}}
	}
	var violations []w4Violation
	counts := make(map[int]int)
	// The kernel can run a tick late; placing the boundary just before it keeps that tick in its interval.
	phase = phase.Add(-5 * time.Second)
	for i, call := range calls {
		k := int(call[0].at.Sub(phase) / sessiontiming.Heartbeat)
		counts[k]++
		if counts[k] == 3 {
			violations = append(violations, w4Violation{"registration-cadence", fmt.Sprintf("heartbeat interval %d held more than two registration calls", k)})
		}
		if newRetries && i > 0 && call[0].at.Sub(calls[i-1][0].at) > time.Minute {
			violations = append(violations, w4Violation{"registration-cap", fmt.Sprintf("fix-added retries left a gap of %s", call[0].at.Sub(calls[i-1][0].at))})
		}
	}
	if newRetries && to.Sub(calls[len(calls)-1][0].at) > time.Minute {
		violations = append(violations, w4Violation{"registration-cap", "no fix-added retry reached the listener in the outage's final 60 seconds"})
	}
	return violations
}

func w4JudgeConnections(before []w4Connection, reads []w4ConnzRead) []w4Violation {
	if len(before) != 1 {
		return []w4Violation{{"nats-connection-kept", fmt.Sprintf("before the outage: %d session connections, want one", len(before))}}
	}
	if len(reads) == 0 {
		return []w4Violation{{"nats-connection-kept", "no connection reading during the outage"}}
	}
	var violations []w4Violation
	for _, read := range reads {
		if len(read.session) != 1 || read.session[0].CID != before[0].CID || read.session[0].Start != before[0].Start {
			violations = append(violations, w4Violation{"nats-connection-kept", fmt.Sprintf("at %s: connection changed from %+v to %+v", read.at.UTC().Format(time.RFC3339Nano), before, read.session)})
		}
	}
	return violations
}

func TestW4ReadsTheShimsPidAndRenewalsFromAPaneLog(t *testing.T) {
	t.Parallel()
	raw := w4Fixture(t, "pane-renewal.txt")
	pid, err := w4SpawnedPid(raw)
	if err != nil || pid != 303 {
		t.Fatalf("last spawned pid = %d, %v; want 303", pid, err)
	}
	lines := w4ShimLines(raw)
	if len(lines) != 4 || !strings.Contains(lines[1], "agent-secrets") {
		t.Fatalf("shim lines = %v", lines)
	}
	if _, err := w4SpawnedPid([]byte("[worker-shim] spawned omp (pid unknown)\n")); err == nil {
		t.Fatal("accepted a pane log with no numeric spawned pid")
	}
}

func w4ShimLines(raw []byte) []string {
	var lines []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.Contains(line, "agent-secrets") || strings.Contains(line, "[worker-shim] spawned ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func w4SpawnedPid(raw []byte) (int, error) {
	pid := 0
	for line := range strings.SplitSeq(string(raw), "\n") {
		if !strings.Contains(line, "[worker-shim] spawned ") {
			continue
		}
		_, value, ok := strings.Cut(line, " (pid ")
		if !ok {
			continue
		}
		value, ok = strings.CutSuffix(value, ")")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(value)
		if err == nil && n > 0 {
			pid = n
		}
	}
	if pid == 0 {
		return 0, fmt.Errorf("pane log has no worker-shim spawned pid")
	}
	return pid, nil
}

func TestW4RequiresAnAnsweredRenewalOfTheSameEnrollmentAfterTheTimeout(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	held := w4Renewal{at: at, ended: at.Add(30 * time.Second), held: true, enrollment: "enrollment-one"}
	next := w4Renewal{at: at.Add(32 * time.Second), answered: true, enrollment: "enrollment-one"}
	if got := w4JudgeRenewal([]w4Renewal{held, next}, 30*time.Second); len(got) != 0 {
		t.Fatalf("answered renewal after the timeout: %+v", got)
	}
	for _, rows := range [][]w4Renewal{nil, {held}, {held, {at: at.Add(time.Second), answered: true, enrollment: "enrollment-one"}}, {held, {at: next.at, enrollment: "enrollment-one"}}, {held, {at: next.at, answered: true, enrollment: "enrollment-two"}}} {
		if got := w4JudgeRenewal(rows, 30*time.Second); len(got) == 0 {
			t.Fatalf("accepted renewals %+v", rows)
		}
	}
}

type w4Renewal struct {
	at         time.Time
	enrollment string
	held       bool
	ended      time.Time
	answered   bool
}

func w4JudgeRenewal(renewals []w4Renewal, timeout time.Duration) []w4Violation {
	var held, next *w4Renewal
	for i := range renewals {
		row := &renewals[i]
		if row.held {
			held = row
		} else if held != nil && next == nil {
			next = row
		}
	}
	detail := ""
	switch {
	case held == nil:
		detail = "no renewal was held unanswered"
	case next == nil:
		detail = "the shim never renewed after the unanswered request"
	case next.at.Sub(held.at) < timeout-time.Second:
		detail = "the next renewal preceded the first one's timeout"
	case !next.answered:
		detail = "the later renewal was not answered"
	case next.enrollment != held.enrollment:
		detail = "the later renewal used a different enrollment"
	}
	if detail != "" {
		return []w4Violation{{"renewed-again", detail}}
	}
	return nil
}
