package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	readerUser   = "capture-read"
	readerInbox  = "_INBOX_envoy._capture_read"
	secretMarker = "SECRET-BODY"
)

// grantConfig is a server whose reader, presenting token, may publish only the two requests the
// copy sends and subscribe only under its inbox prefix, so any other request the copy made would
// be refused, and whose admin, presenting admin, sets the stream up.
func grantConfig(admin, token string) string {
	return fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: "admin", password: %q },
    { user: %q, password: %q, permissions: {
        publish: { allow: ["$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"] },
        subscribe: { allow: [%q] } } }
  ]
}
`, admin, readerUser, token, readerInbox+".>")
}

// secret is a password made for one test.
func secret(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

// published is one message the test stored, as the copy must keep it.
type published struct {
	row  streamRow
	data []byte
}

type streamRig struct {
	server    *testnats.Server
	url       string
	js        nats.JetStreamContext
	admin     string
	tokenFile string
	out       string
}

func newStreamRig(t *testing.T) *streamRig {
	t.Helper()
	admin, token := secret(t), secret(t)
	server, url := testnats.StartConfig(t, grantConfig(admin, token), []string{"-DV", "-js"}, false)
	conn := testnats.Connect(t, url, nats.UserInfo("admin", admin))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, AllowDirect: true}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	dir := t.TempDir()
	rig := &streamRig{server: server, url: url, js: js, admin: admin, tokenFile: filepath.Join(dir, "token"), out: filepath.Join(dir, "copy")}
	rig.writeToken(t, token)
	return rig
}

func (r *streamRig) writeToken(t *testing.T, token string) {
	t.Helper()
	if err := os.WriteFile(r.tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *streamRig) publish(t *testing.T, subject string, data []byte, header nats.Header) published {
	t.Helper()
	msg := &nats.Msg{Subject: subject, Data: data, Header: header}
	ack, err := r.js.PublishMsg(msg)
	if err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
	names := []string{}
	for name := range header {
		names = append(names, name)
	}
	slices.Sort(names)
	return published{row: streamRow{Seq: ack.Sequence, Subject: subject, DataBytes: len(data), HeaderNames: names}, data: data}
}

func envelope(t *testing.T, source, topic, dedupeKey string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"event_id": "e-" + dedupeKey, "source": source, "topic": topic, "dedupe_key": dedupeKey,
		"payload": secretMarker + " of " + dedupeKey, "payload_summary": secretMarker + " summary",
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (r *streamRig) config(from, to time.Time) streamCopy {
	return streamCopy{
		natsURL: r.url, user: readerUser, tokenFile: r.tokenFile, inboxPrefix: readerInbox,
		stream: "ENVOY_NOTIFICATIONS", out: r.out, from: from, to: to,
		ceiling: 2000, inFlight: 4, timeout: 5 * time.Second, chunk: 3,
		tokenCheck: 20 * time.Millisecond, tokenRefresh: time.Hour,
		baselineFor: time.Minute, judgeEvery: 10 * time.Second,
	}
}

// day stores a message before the day, the day's messages and one after it, and deletes some of
// the day's: its first, a run of three and its last. It returns the day's bounds, the sequence of
// the message after the day and the rows the copy must keep.
func (r *streamRig) day(t *testing.T, fillers int) (from, to time.Time, after uint64, want []streamRow) {
	t.Helper()
	r.publish(t, "notifications.github.acme.widgets.pr.1", envelope(t, "github", "notifications.github.acme.widgets.pr.1", "github.before"), nil)
	from = time.Now()
	var day []published
	add := func(p published, source string, deadLetter bool, roleForward string) {
		p.row.Source, p.row.DeadLetter, p.row.RoleForward = source, deadLetter, roleForward
		day = append(day, p)
	}
	add(r.publish(t, "notifications.team.first", envelope(t, "envoy", "notifications.team.first", "first"), nil), "envoy", false, "")
	add(r.publish(t, "notifications.agent.ses_a", envelope(t, "legion", "notifications.agent.ses_a", "agent.ses_a.1"),
		nats.Header{"Nats-Msg-Id": []string{"m-1"}, "X-Trace": []string{secretMarker}}), "legion", false, "")
	add(r.publish(t, "notifications.agent.ses_holder", envelope(t, "dispatch", "notifications.role.reviewer", "envoy.role.forward.dispatch-9"),
		nats.Header{"Nats-Msg-Id": []string{"m-2"}}), "dispatch", false, "role")
	add(r.publish(t, "notifications.agent.ses_b", envelope(t, "envoy", "notifications.agent.ses_b", "envoy.dead-letter.reviewer.7"), nil), "envoy", true, "")
	add(r.publish(t, "notifications.agent.PROJ.ses_c", envelope(t, "envoy", "notifications.agent.ses_c", "agent.ses_c.2"), nil), "envoy", false, "other")
	add(r.publish(t, "notifications.team.raw", []byte("not an envelope: "+secretMarker), nil), "", false, "")
	for i := range fillers {
		subject := fmt.Sprintf("notifications.github.acme.widgets.pr.%d.checks", i)
		add(r.publish(t, subject, envelope(t, "github", subject, fmt.Sprintf("github.%d", i)), nil), "github", false, "")
	}
	to = time.Now()
	after = r.publish(t, "notifications.github.acme.widgets.pr.2", envelope(t, "github", "notifications.github.acme.widgets.pr.2", "github.after"), nil).row.Seq

	deleted := map[uint64]bool{day[0].row.Seq: true, day[7].row.Seq: true, day[8].row.Seq: true, day[9].row.Seq: true, day[len(day)-1].row.Seq: true}
	for seq := range deleted {
		if err := r.js.DeleteMsg("ENVOY_NOTIFICATIONS", seq); err != nil {
			t.Fatalf("delete %d: %v", seq, err)
		}
	}
	for _, p := range day {
		if !deleted[p.row.Seq] {
			want = append(want, p.row)
		}
	}
	return from, to, after, want
}

func readCopy(t *testing.T, out string) (rows []streamRow, chunks []string) {
	t.Helper()
	chunks, err := filepath.Glob(filepath.Join(out, "stream-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range chunks {
		file, err := os.Open(chunk)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(scanner.Bytes(), &keys); err != nil {
				t.Fatalf("%s holds a line that is no JSON object: %v", chunk, err)
			}
			got := slices.Sorted(func(yield func(string) bool) {
				for key := range keys {
					if !yield(key) {
						return
					}
				}
			})
			want := []string{"data_bytes", "dead_letter", "header_names", "role_forward", "seq", "source", "subject", "time"}
			if !slices.Equal(got, want) {
				t.Errorf("a row of %s holds the keys %v, want exactly %v", chunk, got, want)
			}
			var row streamRow
			if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		file.Close()
	}
	return rows, chunks
}

func progressEvents(t *testing.T, out, kind string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(out, "progress.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for line := range strings.Lines(string(data)) {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("progress line %q: %v", line, err)
		}
		if event["event"] == kind {
			events = append(events, event)
		}
	}
	return events
}

// requireNoBody fails the test if any file the copy wrote holds a byte of a message body or of a
// header's value.
func requireNoBody(t *testing.T, out string) {
	t.Helper()
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(out, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{secretMarker, "payload", "event_id", "dedupe_key", "m-1"} {
			if strings.Contains(string(data), word) {
				t.Errorf("%s holds %q, a part of a body or a header value", entry.Name(), word)
			}
		}
	}
}

func requireRows(t *testing.T, got, want []streamRow, from, to time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("the copy holds %d rows, want %d:\ngot  %+v\nwant %+v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i].Time.Before(from) || !got[i].Time.Before(to) {
			t.Errorf("row %d was stored at %s, outside [%s, %s)", got[i].Seq, got[i].Time, from, to)
		}
		got[i].Time = time.Time{}
		if fmt.Sprint(got[i]) != fmt.Sprint(want[i]) {
			t.Errorf("row %d:\ngot  %+v\nwant %+v", i, got[i], want[i])
		}
	}
}

func requireNoRefusal(t *testing.T, server *testnats.Server) {
	t.Helper()
	if log := server.Log(); strings.Contains(log, "Permissions Violation") {
		t.Errorf("the server refused a request of the copy:\n%s", log)
	}
}

func requireFields(t *testing.T, event map[string]any, want map[string]float64) {
	t.Helper()
	for key, value := range want {
		if got, ok := event[key].(float64); !ok || got != value {
			t.Errorf("the %s event's %s is %v, want %v: %v", event["event"], key, event[key], value, event)
		}
	}
}

func copyUntil(t *testing.T, cfg streamCopy, next uint64) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cfg.inFlight = 1
	cfg.afterChunk = func(written uint64) {
		if written == next {
			cancel()
		}
	}
	if err := copyStream(ctx, cfg, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("the copy stopped at %d returned %v, want context.Canceled", next, err)
	}
}

func streamArgs(cfg streamCopy) []string {
	return []string{
		"-nats-url", cfg.natsURL, "-nats-user", cfg.user, "-token-file", cfg.tokenFile, "-inbox-prefix", cfg.inboxPrefix,
		"-out", cfg.out, "-from", cfg.from.UTC().Format(time.RFC3339Nano), "-to", cfg.to.UTC().Format(time.RFC3339Nano),
		"-chunk", fmt.Sprint(cfg.chunk), "-rate", fmt.Sprint(cfg.ceiling),
	}
}

// The copy finds the day by two stored-message gets by start time, copies the day's sequences
// with gets that skip each deleted one, keeps the agreed fields of each message and no part of a
// body, and resumes after an interruption from the first sequence no written chunk holds. Its user
// may send only the stream's information request and stored-message gets and read only its own
// inbox, so any other request would be refused.
//
// Its done line counts the whole range however many runs copied it: the day's 11 sequences from
// its first kept message to the message after it are 7 kept, one of them the body that is no
// envelope, and 4 deleted, which a copy stopped after its first chunk and again after its third,
// whose last run copies 1 kept and 1 deleted, still logs, and logs again when run once whole. The
// second stop runs one get at a time, so no answer moves the frontier past two chunks' ends.
func TestTheStreamCopyKeepsTheDaysMessagesWithoutTheirBodies(t *testing.T) {
	rig := newStreamRig(t)
	from, to, after, want := rig.day(t, 6)
	cfg := rig.config(from, to)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	interrupted := 0
	cfg.afterChunk = func(uint64) {
		interrupted++
		cancel()
	}
	if err := copyStream(ctx, cfg, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("the interrupted copy returned %v, want context.Canceled", err)
	}
	if interrupted != 1 {
		t.Fatalf("the interrupted copy wrote %d chunks, want 1", interrupted)
	}
	ranges := progressEvents(t, rig.out, "range")
	if len(ranges) != 1 {
		t.Fatalf("the progress file holds %d range events, want 1", len(ranges))
	}
	first, end := uint64(ranges[0]["first_seq"].(float64)), uint64(ranges[0]["end_seq"].(float64))
	// The day's first message is deleted, so the start-time get answers the next one.
	if first != want[0].Seq || end != after || ranges[0]["sequences"].(float64) != float64(end-first) {
		t.Fatalf("range %v, want first %d (the day's first kept message) and end %d (the message after the day)", ranges[0], want[0].Seq, after)
	}
	_, chunks := readCopy(t, rig.out)
	if len(chunks) != 1 {
		t.Fatalf("after the interruption the copy holds %d chunks, want 1", len(chunks))
	}
	var state copyState
	data, err := os.ReadFile(filepath.Join(rig.out, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &state); err != nil || state.NextSeq != first+cfg.chunk {
		t.Fatalf("state %s (%v), want next_seq %d, the end of the written chunk", data, err, first+cfg.chunk)
	}
	firstChunk, err := os.Stat(chunks[0])
	if err != nil {
		t.Fatal(err)
	}

	cfg.afterChunk = nil
	copyUntil(t, cfg, first+3*cfg.chunk)
	if err := copyStream(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	rows, chunks := readCopy(t, rig.out)
	requireRows(t, rows, want, from, to)
	if again, err := os.Stat(chunks[0]); err != nil || !again.ModTime().Equal(firstChunk.ModTime()) {
		t.Errorf("the resumed copy wrote the first chunk again (%v)", err)
	}
	if resumes, done := progressEvents(t, rig.out, "resume"), progressEvents(t, rig.out, "done"); len(resumes) != 2 || len(done) != 1 {
		t.Fatalf("the progress file shows %d resumes and %d done, want 2 and 1", len(resumes), len(done))
	}
	wantDone := map[string]float64{
		"first_seq": float64(first), "end_seq": float64(end), "kept": 7, "deleted": 4, "undecoded": 1,
		"process_timeouts": 0, "process_errors": 0,
	}
	requireFields(t, progressEvents(t, rig.out, "done")[0], wantDone)
	if err := copyStream(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the copy run again once whole: %v", err)
	}
	done := progressEvents(t, rig.out, "done")
	if len(done) != 2 {
		t.Fatalf("the copy run again once whole left %d done events, want 2", len(done))
	}
	requireFields(t, done[1], wantDone)
	requireNoBody(t, rig.out)
	requireNoRefusal(t, rig.server)
}

// A copy whose chunk files no longer hold what it wrote logs the first thing wrong with them and
// no done, and the command exits 1. A chunk removed before the copy ends leaves sequences no chunk
// holds, found when the resumed copy reaches its end. A whole copy's first chunk cut by its last
// line reads as 6 kept and 5 deleted sequences against the 7 and 4 the state counted as the chunks
// were written, found when the copy is run again.
func TestTheStreamCopyLogsNoDoneOverChunksThatLostSequences(t *testing.T) {
	cases := []struct {
		name    string
		damage  func(t *testing.T, cfg streamCopy, first uint64)
		failure func(first uint64) []string
	}{
		{
			name: "a chunk removed before the end",
			damage: func(t *testing.T, cfg streamCopy, first uint64) {
				copyUntil(t, cfg, first+cfg.chunk)
				_, chunks := readCopy(t, cfg.out)
				if err := os.Remove(chunks[0]); err != nil {
					t.Fatal(err)
				}
			},
			failure: func(first uint64) []string {
				return []string{fmt.Sprintf("no chunk holds sequences %d to %d", first, first+2)}
			},
		},
		{
			name: "a chunk cut at a line's end after the end",
			damage: func(t *testing.T, cfg streamCopy, _ uint64) {
				if err := copyStream(testwait.Context(t), cfg, io.Discard); err != nil {
					t.Fatalf("the whole copy: %v", err)
				}
				_, chunks := readCopy(t, cfg.out)
				data, err := os.ReadFile(chunks[0])
				if err != nil {
					t.Fatal(err)
				}
				lines := slices.Collect(strings.Lines(string(data)))
				if err := os.WriteFile(chunks[0], []byte(strings.Join(lines[:len(lines)-1], "")), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			failure: func(uint64) []string { return []string{"6 kept and 5 deleted", "7 kept and 4 deleted"} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newStreamRig(t)
			from, to, _, want := rig.day(t, 6)
			cfg := rig.config(from, to)
			first := want[0].Seq
			tc.damage(t, cfg, first)
			doneBefore := len(progressEvents(t, rig.out, "done"))

			var stderr strings.Builder
			if code := runStream(testwait.Context(t), streamArgs(cfg), &stderr); code != 1 {
				t.Errorf("the copy over the damaged chunks exited %d, want 1:\n%s", code, stderr.String())
			}
			if done := len(progressEvents(t, rig.out, "done")); done != doneBefore {
				t.Errorf("the copy over the damaged chunks logged %d done events, want none", done-doneBefore)
			}
			failed := progressEvents(t, rig.out, "check_failed")
			if len(failed) != 1 {
				t.Fatalf("the progress file holds %d check_failed events, want 1:\n%s", len(failed), stderr.String())
			}
			for _, part := range tc.failure(first) {
				if failure, _ := failed[0]["failure"].(string); !strings.Contains(failure, part) {
					t.Errorf("the check_failed event names %q, want it to name %q", failure, part)
				}
			}
		})
	}
}

// A state that holds no totals, as one an earlier copier wrote, leaves the chunk files' counts
// nothing to agree with: the copy still holds its chunks to the range and each line to its chunk,
// logs done with the 7 kept and 4 deleted sequences the files hold, not the 1 and 1 its resumed
// run after the third chunk copied, and names the deleted and undecoded counts unverified, with
// no undecoded count, through that resume and once the copy is whole.
func TestTheStreamCopyNamesItsCountsUnverifiedForAStateWithoutTotals(t *testing.T) {
	rig := newStreamRig(t)
	from, to, after, want := rig.day(t, 6)
	cfg := rig.config(from, to)
	first := want[0].Seq
	copyUntil(t, cfg, first+3*cfg.chunk)

	path := filepath.Join(rig.out, "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	for key := range state {
		if !slices.Contains([]string{"stream", "from", "to", "chunk", "first_seq", "end_seq", "next_seq"}, key) {
			delete(state, key)
		}
	}
	if data, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	for run := range 2 {
		if err := copyStream(testwait.Context(t), cfg, io.Discard); err != nil {
			t.Fatalf("run %d over the state without totals: %v", run+1, err)
		}
	}
	done := progressEvents(t, rig.out, "done")
	if len(done) != 2 {
		t.Fatalf("the progress file holds %d done events, want 2", len(done))
	}
	for _, event := range done {
		requireFields(t, event, map[string]float64{"first_seq": float64(first), "end_seq": float64(after), "kept": 7, "deleted": 4})
		if undecoded, ok := event["undecoded"]; ok || fmt.Sprint(event["unverified"]) != "[deleted undecoded]" {
			t.Errorf("done %v holds undecoded %v and unverified %v, want no undecoded and unverified [deleted undecoded]", event, undecoded, event["unverified"])
		}
	}
}

// A token that changes while the copy runs is the one the connection is made again with, and a
// server that no longer takes the old token keeps answering the copy.
func TestTheStreamCopyReconnectsWithTheNewestToken(t *testing.T) {
	rig := newStreamRig(t)
	from, to, _, want := rig.day(t, 40)
	cfg := rig.config(from, to)
	cfg.ceiling = 40
	cfg.afterChunk = func(next uint64) {
		if next != want[0].Seq+cfg.chunk {
			return
		}
		token := secret(t)
		rig.writeToken(t, token)
		if err := rig.server.Reload(t, grantConfig(rig.admin, token)); err != nil {
			t.Errorf("reload the server with the new token: %v", err)
		}
	}
	if err := copyStream(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the copy: %v", err)
	}
	rows, _ := readCopy(t, rig.out)
	requireRows(t, rows, want, from, to)
	if len(progressEvents(t, rig.out, "reconnected"))+len(progressEvents(t, rig.out, "connection_restored")) == 0 {
		t.Fatal("the copy never made its connection again after the token changed")
	}
	requireNoRefusal(t, rig.server)
}

// A connection older than the refresh is made again however unchanged the token.
func TestTheStreamCopyReconnectsAtLeastEveryRefresh(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := os.WriteFile(path, []byte("same\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &copier{cfg: streamCopy{tokenRefresh: time.Hour}, tokens: &tokenFile{path: path}}
	c.tokens.forConnect()
	connected := time.Now()
	c.connectedAt.Store(connected.UnixNano())
	if cause := c.tokenDue(connected.Add(59 * time.Minute)); cause != "" {
		t.Fatalf("a 59-minute connection with an unchanged token is due for %q, want nothing", cause)
	}
	if cause := c.tokenDue(connected.Add(time.Hour)); cause != "token_refresh" {
		t.Fatalf("an hour-old connection is due for %q, want token_refresh", cause)
	}
	if err := os.WriteFile(path, []byte("newer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cause := c.tokenDue(connected.Add(time.Minute)); cause != "token_changed" {
		t.Fatalf("a changed token is due for %q, want token_changed", cause)
	}
}

// The rate halves whenever a window's p99 is past twice the first minute's, never climbs back past
// the rate it halved from, steps back up while the p99 settles, and each change is logged with the
// p99s that caused it.
func TestTheRateHalvesOnLatencyAndClimbsNoHigherThanItHalvedFrom(t *testing.T) {
	dir := t.TempDir()
	file, err := os.Create(filepath.Join(dir, "progress.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	r := newRateControl(200, time.Minute, 10*time.Second, &progressLog{file: file, stderr: io.Discard}, start)
	at := start
	window := func(latency time.Duration) {
		for range 50 {
			r.observe(latency)
		}
		at = at.Add(10 * time.Second)
		r.judge(at)
	}
	for range 6 {
		window(200 * time.Millisecond)
	}
	if r.baseline != 200*time.Millisecond || r.current != 200 {
		t.Fatalf("after the first minute: baseline %s rate %v, want 200ms at 200", r.baseline, r.current)
	}
	window(500 * time.Millisecond)
	if r.current != 100 || r.ceiling != 200 {
		t.Fatalf("after a window at 2.5 times the baseline: rate %v ceiling %v, want 100 under 200", r.current, r.ceiling)
	}
	window(500 * time.Millisecond)
	if r.current != 50 || r.ceiling != 100 {
		t.Fatalf("after a second slow window: rate %v ceiling %v, want 50 under 100", r.current, r.ceiling)
	}
	for range 10 {
		window(200 * time.Millisecond)
	}
	if r.current != 100 {
		t.Fatalf("after the p99 settled: rate %v, want back at the 100 it last halved from and no higher", r.current)
	}
	pause := r.timedOut(at.Add(time.Minute))
	if r.current != 50 || pause < time.Second || pause >= 2*time.Second {
		t.Fatalf("after a timeout: rate %v pause %s, want 50 and a pause in [1s, 2s)", r.current, pause)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	var changes []map[string]any
	for line := range strings.Lines(string(data)) {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["event"] == "rate" {
			changes = append(changes, event)
		}
	}
	if len(changes) < 4 {
		t.Fatalf("logged %d rate changes, want each halving and step", len(changes))
	}
	first := changes[0]
	if first["cause"] != "latency" || first["old_rate"] != 200.0 || first["new_rate"] != 100.0 ||
		first["baseline_p99_ms"] != 200.0 || first["window_p99_ms"] != 500.0 || first["time"] == nil {
		t.Fatalf("the first change is logged as %v, want the time, 200 to 100, a 200 ms baseline and a 500 ms window p99", first)
	}
	for _, change := range changes {
		if change["new_rate"].(float64) > 200 {
			t.Fatalf("a change set the rate above the ceiling: %v", change)
		}
	}
}

// A pod's own scheduling noise moves a window's p99 by tens of milliseconds while the leader answers
// in one, so the rate halves on latency only past latencyFloor, and only for a window of enough gets.
func TestTheRateIgnoresLatencyUnderTheFloorAndThinWindows(t *testing.T) {
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	r := newRateControl(200, time.Minute, 10*time.Second, &progressLog{file: nil, stderr: io.Discard}, start)
	at := start
	window := func(gets int, latency time.Duration) {
		for range gets {
			r.observe(latency)
		}
		at = at.Add(10 * time.Second)
		r.judge(at)
	}
	for range 6 {
		window(50, 5*time.Millisecond)
	}
	window(50, 200*time.Millisecond)
	if r.current != 200 {
		t.Fatalf("after a window 40 times the baseline but under %s: rate %v, want 200", latencyFloor, r.current)
	}
	window(49, 5*time.Second)
	if r.current != 200 {
		t.Fatalf("after a slow window of 49 gets: rate %v, want 200", r.current)
	}
	window(1, 5*time.Second)
	if r.current != 100 {
		t.Fatalf("once the window holds 50 slow gets: rate %v, want 100", r.current)
	}
}
