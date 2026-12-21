package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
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
			if tc.state != "" && (!row.lastSeen.Equal(time.UnixMilli(1797119845654)) || !slices.Equal(row.roles, []string{"legion-demo-demo-1-implementer"}) || !slices.Contains(row.topics, "notifications.role.legion-demo-demo-1-implementer")) {
				t.Fatalf("session identity or last-seen was lost: %+v", row)
			}
		})
	}
	if row, err := w4SessionRow(w4Fixture(t, "sessions-live.json"), "another-session"); err != nil || row.state != "" {
		t.Fatalf("unrelated session matched: %+v, %v", row, err)
	}
	if _, err := w4SessionRow([]byte(`{"sessions":[]}`), "session-one"); err == nil {
		t.Fatal("accepted a body that is not the listener's session list")
	}
}

func TestW4FindsTheSessionsConnectionByTheFirstWordOfItsName(t *testing.T) {
	t.Parallel()
	raw := w4Fixture(t, "connz.json")
	rows, err := w4SessionConnections(raw, "session-one")
	if err != nil || len(rows) != 1 || rows[0].CID != 51 || rows[0].Start != "2026-12-12T23:49:55.506494929Z" {
		t.Fatalf("session connections = %+v, %v; want cid 51 only", rows, err)
	}
	rows, err = w4SessionConnections(raw, "session")
	if err != nil || len(rows) != 0 {
		t.Fatalf("session-name prefix matched: %+v, %v", rows, err)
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
	if len(cards) != 2 || cards[0].eventID != "event-one" || cards[1].eventID != "event-two" || cards[0].index >= cards[1].index || !cards[1].at.After(cards[0].at) || !strings.Contains(cards[0].text, "W4-fixture-01:") || !strings.Contains(cards[1].text, "W4-fixture-02:") {
		t.Fatalf("cards = %+v", cards)
	}
	since := entries[0].Timestamp
	calls := w4ToolCalls(entries, since)
	if len(calls) < 3 || calls[0].name != "bash" || calls[0].id != "bash-one" {
		t.Fatalf("tool calls = %+v", calls)
	}
	for i, call := range calls {
		if call.resultIndex <= call.index || !call.resultAt.After(call.at) || entries[call.resultIndex].Message.ToolCallID != call.id || entries[call.resultIndex].Message.ToolName != call.name {
			t.Fatalf("tool result did not retain its call's identity and order: %+v", call)
		}
		if i > 0 && (call.name != "wait" || calls[i-1].resultIndex >= call.index || !call.at.After(calls[i-1].resultAt)) {
			t.Fatalf("wait did not follow the previous tool result: %+v", calls)
		}
	}
	firstWait, endedWait := calls[1], calls[len(calls)-1]
	if firstWait.id != "wait-one" || firstWait.interrupted || endedWait.id != "wait-ended" || !endedWait.interrupted || endedWait.resultIndex >= cards[0].index || !cards[0].at.After(endedWait.at) || endedWait.resultAt.Before(cards[0].at) {
		t.Fatalf("the first numbered message did not interrupt the open wait: calls=%+v cards=%+v", calls, cards)
	}
	if open, waits := w4OpenWait(entries[:firstWait.index+1], since); !open || waits != 1 {
		t.Fatalf("at the first wait: open=%v waits=%d", open, waits)
	}
	if open, _ := w4OpenWait(entries[:endedWait.resultIndex], since); !open {
		t.Fatal("the wait was not open before its interrupted result")
	}
	if open, _ := w4OpenWait(entries, since); open {
		t.Fatal("the wait remained open after the first numbered message")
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
	ended := slices.IndexFunc(calls, func(call w4ToolCall) bool { return call.name == "wait" && call.interrupted })
	if ended < 0 {
		t.Fatal("the transcript contains no interrupted wait")
	}
	calls[ended].resultIndex = -1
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
	raw := w4Fixture(t, "transcript-wait.jsonl")
	before, err := w4Entries(raw)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := w4Entries(append(slices.Clone(raw), []byte(`{"type":`)...))
	if err != nil || !reflect.DeepEqual(entries, before) {
		t.Fatalf("a concurrent final write changed completed entries: got %+v, %v; want %+v", entries, err, before)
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
	if err != nil || pid != 4242 {
		t.Fatalf("spawned child pid = %d, %v; want 4242", pid, err)
	}
	lines := w4ShimLines(raw)
	if len(lines) != 5 {
		t.Fatalf("shim and renewer lines = %q; want key, spawn, enrollment, renewer and timeout without shutdown output", lines)
	}
	remaining := raw
	for _, line := range lines {
		_, after, ok := bytes.Cut(remaining, []byte(line+"\n"))
		if !ok {
			t.Fatalf("shim or renewer line was changed or reordered: %q", line)
		}
		remaining = after
	}
	var key, keyDir string
	if n, err := fmt.Sscanf(lines[0], "[worker-shim] agent-secrets: key %s generated in %s", &key, &keyDir); err != nil || n != 2 || key != "key-one" || keyDir != "/var/lib/agent-secrets/keys" {
		t.Fatalf("key identity or directory was lost: %q (%d fields, %v)", lines[0], n, err)
	}
	selectedPID, err := w4SpawnedPid([]byte(lines[1]))
	if err != nil || selectedPID != pid {
		t.Fatalf("selected spawn pid = %d, %v; want captured child %d", selectedPID, err, pid)
	}
	var enrollment string
	if n, err := fmt.Sscanf(lines[2], "[worker-shim] agent-secrets: enrolled as %s", &enrollment); err != nil || n != 1 || enrollment != "enrollment-one" {
		t.Fatalf("enrollment identity was lost: %q (%d fields, %v)", lines[2], n, err)
	}
	var renewerPID int
	if n, err := fmt.Sscanf(lines[3], "[worker-shim] agent-secrets: renewer started (pid %d)", &renewerPID); err != nil || n != 1 || renewerPID != 4343 {
		t.Fatalf("renewer pid was lost: %q (%d fields, %v)", lines[3], n, err)
	}
	if !strings.HasPrefix(lines[4], "agent-secrets renew: ") || !strings.Contains(lines[4], "/v1/enrollments/"+enrollment+"/renew ") || !strings.Contains(lines[4], "context deadline exceeded") || !strings.HasSuffix(lines[4], "; retrying in 2s") {
		t.Fatalf("the renewer's timeout lost its enrollment or retry: %q", lines[4])
	}
	if _, err := w4SpawnedPid([]byte("[worker-shim] spawned omp (pid unknown)\n")); err == nil {
		t.Fatal("accepted a pane log with no numeric spawned pid")
	}
}

func TestW4ReadsTheWatchdogsTransitionsFromPluginStderr(t *testing.T) {
	t.Parallel()
	raw := w4Fixture(t, "pane-watchdog.txt")
	pid, err := w4SpawnedPid(raw)
	if err != nil || pid != 4242 {
		t.Fatalf("spawned child pid = %d, %v; want 4242", pid, err)
	}
	lines := w4WatchdogLines(raw)
	if len(lines) != 3 {
		t.Fatalf("watchdog transitions = %q; want restart, recovery and terminal stop without shim output", lines)
	}
	remaining := raw
	for _, line := range lines {
		_, after, ok := bytes.Cut(remaining, []byte(line+"\n"))
		if !ok {
			t.Fatalf("watchdog line was changed or reordered: %q", line)
		}
		remaining = after
	}

	var session, generation string
	var childPID int
	var sinceTick, sinceRegistration, window int64
	n, err := fmt.Sscanf(lines[0], "envoy-watchdog: restarted session=%s pid=%d generation=%s since_tick_ms=%d since_registration_ms=%d window_ms=%d", &session, &childPID, &generation, &sinceTick, &sinceRegistration, &window)
	if err != nil || n != 6 || session != "session-one" || childPID != pid || generation != "2" || sinceTick != 1028 || sinceRegistration != 1029 || window != 1000 {
		t.Fatalf("restart lost the captured launch identity or inactivity window: %q (%d fields, %v)", lines[0], n, err)
	}
	for i, tc := range []struct {
		action              string
		restarts, episodeMs int64
	}{{"recovered", 1, 17}, {"stopped", 0, 0}} {
		var action, lineSession, lineGeneration string
		var linePID int
		var restarts, episodeMs int64
		n, err := fmt.Sscanf(lines[i+1], "envoy-watchdog: %s session=%s pid=%d generation=%s restarts=%d episode_ms=%d", &action, &lineSession, &linePID, &lineGeneration, &restarts, &episodeMs)
		if err != nil || n != 6 || action != tc.action || lineSession != session || linePID != pid || lineGeneration != generation || restarts != tc.restarts || episodeMs != tc.episodeMs {
			t.Fatalf("transition %d lost its order, launch identity or episode: %q (%d fields, %v)", i+1, lines[i+1], n, err)
		}
	}
	if got := w4WatchdogLines(bytes.TrimSuffix(raw, []byte("\n"))); !slices.Equal(got, lines) {
		t.Fatalf("terminal stop without a final newline = %q; want %q", got, lines)
	}

	for _, tc := range []struct{ name, prefix string }{
		{"indented", " envoy-watchdog: "},
		{"missing-colon", "envoy-watchdog "},
		{"missing-separator", "envoy-watchdog:"},
		{"longer-prefix", "envoy-watchdogs: "},
		{"shim-message", "[worker-shim] envoy-watchdog: "},
		{"profile-message", "[WARN] envoy-watchdog: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nonmatching := bytes.ReplaceAll(raw, []byte("\nenvoy-watchdog: "), []byte("\n"+tc.prefix))
			if got := w4WatchdogLines(nonmatching); len(got) != 0 {
				t.Fatalf("non-RPC prefix produced watchdog transitions: %q", got)
			}
		})
	}
	t.Run("malformed-fields-remain-for-the-parser", func(t *testing.T) {
		malformed := bytes.Replace(raw, []byte("since_tick_ms=1028"), []byte("since_tick_ms=unknown"), 1)
		got := w4WatchdogLines(malformed)
		if len(got) != len(lines) || got[0] != strings.Replace(lines[0], "since_tick_ms=1028", "since_tick_ms=unknown", 1) || !slices.Equal(got[1:], lines[1:]) {
			t.Fatalf("extraction changed or discarded a malformed RPC record: %q", got)
		}
	})
}

func TestW4ReadsTheStoppedWatchdogsCanonicalFields(t *testing.T) {
	t.Parallel()
	lines := w4WatchdogLines(w4Fixture(t, "pane-watchdog.txt"))
	if len(lines) != 3 {
		t.Fatalf("captured watchdog transitions = %q; want restart, recovery and stop", lines)
	}
	stopped := lines[2]
	for _, tc := range []struct {
		name, line string
		want       w4StoppedTransition
	}{
		{"captured-ordinary-stop", stopped, w4StoppedTransition{"session-one", 4242, "2", 0, 0}},
		{"episode-fields-not-zeroed", strings.Replace(lines[1], "envoy-watchdog: recovered ", "envoy-watchdog: stopped ", 1), w4StoppedTransition{"session-one", 4242, "2", 1, 17}},
		{"generation-unset", strings.Replace(stopped, "generation=2", "generation=-", 1), w4StoppedTransition{"session-one", 4242, "-", 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := w4ReadStoppedWatchdog(tc.line)
			if err != nil || got != tc.want {
				t.Fatalf("stopped transition = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, line string }{
		{"wrong-action", lines[1]},
		{"extra-field", stopped + " unexpected=1"},
		{"missing-field", strings.TrimSuffix(stopped, " episode_ms=0")},
		{"reordered-fields", strings.Replace(stopped, "pid=4242 generation=2", "generation=2 pid=4242", 1)},
		{"padded-field", strings.Replace(stopped, " pid=4242", "  pid=4242", 1)},
		{"leading-space", " " + stopped},
		{"trailing-space", stopped + " "},
		{"malformed-count", strings.Replace(stopped, "restarts=0", "restarts=unknown", 1)},
		{"malformed-field", strings.Replace(stopped, "episode_ms=", "duration_ms=", 1)},
		{"zero-pid", strings.Replace(stopped, "pid=4242", "pid=0", 1)},
		{"negative-pid", strings.Replace(stopped, "pid=4242", "pid=-1", 1)},
		{"nonnumeric-pid", strings.Replace(stopped, "pid=4242", "pid=unknown", 1)},
		{"negative-restarts", strings.Replace(stopped, "restarts=0", "restarts=-1", 1)},
		{"negative-duration", strings.Replace(stopped, "episode_ms=0", "episode_ms=-1", 1)},
		{"overflow-count", strings.Replace(stopped, "restarts=0", "restarts=9223372036854775808", 1)},
		{"noncanonical-count", strings.Replace(stopped, "restarts=0", "restarts=00", 1)},
		{"missing-prefix", strings.TrimPrefix(stopped, "envoy-watchdog: ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := w4ReadStoppedWatchdog(tc.line); err == nil {
				t.Fatalf("accepted noncanonical stopped transition %q as %+v", tc.line, got)
			}
		})
	}
}

func w4WatchdogLines(raw []byte) []string {
	var lines []string
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("envoy-watchdog: ")) {
			lines = append(lines, string(line))
		}
	}
	return lines
}

type w4StoppedTransition struct {
	session             string
	pid                 int
	generation          string
	restarts, episodeMs int64
}

func w4ReadStoppedWatchdog(line string) (w4StoppedTransition, error) {
	const format = "envoy-watchdog: stopped session=%s pid=%d generation=%s restarts=%d episode_ms=%d"
	var stopped w4StoppedTransition
	n, err := fmt.Sscanf(line, format, &stopped.session, &stopped.pid, &stopped.generation, &stopped.restarts, &stopped.episodeMs)
	if err != nil || n != 5 || stopped.pid <= 0 || stopped.restarts < 0 || stopped.episodeMs < 0 || fmt.Sprintf(format, stopped.session, stopped.pid, stopped.generation, stopped.restarts, stopped.episodeMs) != line {
		return w4StoppedTransition{}, fmt.Errorf("invalid stopped watchdog transition %q", line)
	}
	return stopped, nil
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
