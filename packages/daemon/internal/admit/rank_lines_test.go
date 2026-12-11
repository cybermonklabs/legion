package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// rankLog is one JSON object of the rank's lines as the daemon writes it, a whole line or a
// nested value of one: its keys in the order written, and the JSON of each value as written.
type rankLog struct {
	keys   []string
	values map[string]json.RawMessage
}

// decodeRankLog decodes raw, which must be a JSON object, into its keys in order and the JSON of
// each value. A value written as a quoted string fails the test, never passing for the object it
// spells.
func decodeRankLog(t *testing.T, raw []byte) rankLog {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("%s opens with %v (%v), want a JSON object", raw, open, err)
	}
	decoded := rankLog{values: map[string]json.RawMessage{}}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			t.Fatalf("read a key of %s: %v", raw, err)
		}
		key, _ := token.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatalf("read the value of %s in %s: %v", key, raw, err)
		}
		decoded.keys = append(decoded.keys, key)
		decoded.values[key] = value
	}
	return decoded
}

// rankLogger is a logger that writes to w as the daemon's does: slog's JSON handler with the
// daemon's handler options (redact.HandlerOptions, cmd/legion's logger).
func rankLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, redact.HandlerOptions(nil)))
}

// renderedRankLine is msg with attrs as production writes it (rankLogger), decoded.
func renderedRankLine(t *testing.T, msg string, attrs []any) rankLog {
	t.Helper()
	var buf bytes.Buffer
	rankLogger(&buf).Info(msg, attrs...)
	return decodeRankLog(t, bytes.TrimSpace(buf.Bytes()))
}

// loggedRankLines is each line of logs whose message is msg, decoded, in the order written.
func loggedRankLines(t *testing.T, logs, msg string) []rankLog {
	t.Helper()
	var lines []rankLog
	for text := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		if text == "" {
			continue
		}
		line := decodeRankLog(t, []byte(text))
		if got, _ := line.value(t, "msg"); got == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// value is the value of key in l as encoding/json decodes it into an any (an object a map, a list
// a slice, a number a float64), and whether l has the key at all.
func (l rankLog) value(t *testing.T, key string) (any, bool) {
	t.Helper()
	raw, ok := l.values[key]
	if !ok {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s = %s: %v", key, raw, err)
	}
	return v, true
}

// object is the value of key in l, which must be a JSON object, decoded with its keys in order.
func (l rankLog) object(t *testing.T, key string) rankLog {
	t.Helper()
	raw, ok := l.values[key]
	if !ok {
		t.Fatalf("the line has no %s, want an object", key)
	}
	return decodeRankLog(t, raw)
}

// wantKeys fails the test unless l's keys are exactly want, in that order, and no value is null:
// an absent value is a missing key.
func (l rankLog) wantKeys(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(l.keys, want) {
		t.Errorf("the keys are %v, want %v", l.keys, want)
	}
	for key, raw := range l.values {
		if string(raw) == "null" {
			t.Errorf("%s is written null, want it left out", key)
		}
	}
}

// wantValues fails the test unless l holds each key of want with that value, compared as decoded
// JSON.
func (l rankLog) wantValues(t *testing.T, want map[string]any) {
	t.Helper()
	for key, w := range want {
		got, ok := l.value(t, key)
		if !ok {
			t.Errorf("the line has no %s, want %v", key, w)
			continue
		}
		if !reflect.DeepEqual(got, w) {
			t.Errorf("%s = %s, want %#v", key, l.values[key], w)
		}
	}
}

// wantMissing fails the test for each of keys that l holds.
func (l rankLog) wantMissing(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if raw, ok := l.values[key]; ok {
			t.Errorf("the line names %s %s, want it left out", key, raw)
		}
	}
}

// wantTime fails the test unless l writes key as the moment want, whatever its zone: a time the
// record read back may carry another location than the one written.
func (l rankLog) wantTime(t *testing.T, key string, want time.Time) {
	t.Helper()
	got, ok := l.value(t, key)
	text, isText := got.(string)
	if !ok || !isText {
		t.Errorf("%s = %s, want the time %s", key, l.values[key], want)
		return
	}
	if at, err := time.Parse(time.RFC3339Nano, text); err != nil || !at.Equal(want) {
		t.Errorf("%s = %s (%v), want the time %s", key, text, err, want)
	}
}

// wantUnread fails the test unless l, a RankUnreadLine, names unread, the state the record holds,
// word for word: its reason and the moment its wait began.
func (l rankLog) wantUnread(t *testing.T, unread *record.RankUnread) {
	t.Helper()
	if unread == nil {
		t.Fatal("the record holds no unread state")
	}
	l.wantValues(t, map[string]any{"reason": unread.Reason})
	l.wantTime(t, "since", unread.Since)
}

// jsonTime is the RFC 3339 text the JSON handler and time.Time's own JSON write for t.
func jsonTime(t time.Time) string { return t.Format(time.RFC3339Nano) }

// jsonStrings is keys as the JSON of a list decodes: [] where keys is nil.
func jsonStrings(keys []string) []any {
	list := make([]any, len(keys))
	for i, key := range keys {
		list[i] = key
	}
	return list
}

// jsonBands is bands as the JSON of a decision's bands decodes, each band's parts [] where nil.
func jsonBands(bands []record.RankBand) []any {
	list := make([]any, len(bands))
	for i, band := range bands {
		list[i] = map[string]any{"band": band.Band, "returned": jsonStrings(band.Returned), "starting": jsonStrings(band.Starting)}
	}
	return list
}

// rankLineTime is the moment the pure rank line tests read the decision at.
var rankLineTime = time.Date(2026, 12, 11, 9, 30, 0, 123456789, time.UTC)

// A decision taken that holds no list, no map, no waiting issue and no hidden inputs writes each
// list [] (the band's parts, the holders, the waiting and the returned issues) and each map of its
// read set {}, writes hidden_inputs false, and leaves out first and the line's deadline. The
// decision is a JSON object under the keys the record stores it by.
func TestARankTakenLineWritesEachListOfAnEmptyDecision(t *testing.T) {
	t.Parallel()
	requestedAt, takenAt := rankLineTime.Add(-time.Second), rankLineTime.Add(time.Second)
	line := renderedRankLine(t, RankTakenLine, rankTakenAttrs("LEGION", 7, takenAt, record.RankDecision{Project: "LEGION",
		Setting: record.PriorityFirst, Bands: []record.RankBand{{Band: "P1"}}, ReadAt: rankLineTime, RequestedAt: requestedAt}))
	line.wantKeys(t, "time", "level", "msg", "project", "askId", "takenAt", "decision")
	line.wantValues(t, map[string]any{"level": "INFO", "msg": RankTakenLine, "project": "LEGION", "askId": float64(7), "takenAt": jsonTime(takenAt)})
	decision := line.object(t, "decision")
	decision.wantKeys(t, "project", "rank_order", "bands", "holders", "read_set", "hidden_inputs", "read_at", "requested_at", "waiting", "returned")
	decision.wantValues(t, map[string]any{"project": "LEGION", "rank_order": "priority_first",
		"bands": []any{map[string]any{"band": "P1", "returned": []any{}, "starting": []any{}}}, "holders": []any{},
		"read_set": map[string]any{"issues": map[string]any{}, "projects": map[string]any{}}, "hidden_inputs": false,
		"read_at": jsonTime(rankLineTime), "requested_at": jsonTime(requestedAt), "waiting": []any{}, "returned": []any{}})
}

// A decision taken with hidden inputs names its deadline, the moment it was requested plus
// record.HiddenRankTTL, and writes each value of the decision as stored: its first, each band's
// parts, each holder with below_first, false included, the read set's sequences, and the waiting
// and returned issues of the ask it answered.
func TestARankTakenLineNamesTheDecisionAsStoredAndItsDeadline(t *testing.T) {
	t.Parallel()
	requestedAt, takenAt := rankLineTime.Add(-time.Second), rankLineTime.Add(time.Second)
	line := renderedRankLine(t, RankTakenLine, rankTakenAttrs("LEGION", 12, takenAt, record.RankDecision{Project: "LEGION",
		Setting: record.BoardRankAlone, Bands: []record.RankBand{{Band: record.BandAll, Returned: []string{"LEGION-4"}, Starting: []string{"LEGION-2", "LEGION-1"}}},
		First: "LEGION-2", Holders: []record.RankHolder{{Issue: "LEGION-3"}, {Issue: "LEGION-5", BelowFirst: true}},
		ReadSet:      record.RankReadSet{Issues: map[string]int64{"LEGION-1": 4, "LEGION-2": 9}, Projects: map[string]int64{"LEGION": 2}},
		HiddenInputs: true, ReadAt: rankLineTime, RequestedAt: requestedAt, Waiting: []string{"LEGION-1", "LEGION-2"}, Returned: []string{"LEGION-4"}}))
	line.wantKeys(t, "time", "level", "msg", "project", "askId", "takenAt", "decision", "deadline")
	line.wantValues(t, map[string]any{"askId": float64(12), "takenAt": jsonTime(takenAt), "deadline": jsonTime(requestedAt.Add(record.HiddenRankTTL))})
	decision := line.object(t, "decision")
	decision.wantKeys(t, "project", "rank_order", "bands", "first", "holders", "read_set", "hidden_inputs", "read_at", "requested_at", "waiting", "returned")
	decision.wantValues(t, map[string]any{"project": "LEGION", "rank_order": "board_rank_alone",
		"bands":   []any{map[string]any{"band": "all", "returned": []any{"LEGION-4"}, "starting": []any{"LEGION-2", "LEGION-1"}}},
		"first":   "LEGION-2",
		"holders": []any{map[string]any{"issue": "LEGION-3", "below_first": false}, map[string]any{"issue": "LEGION-5", "below_first": true}},
		"read_set": map[string]any{"issues": map[string]any{"LEGION-1": float64(4), "LEGION-2": float64(9)},
			"projects": map[string]any{"LEGION": float64(2)}},
		"hidden_inputs": true, "read_at": jsonTime(rankLineTime), "requested_at": jsonTime(requestedAt),
		"waiting": []any{"LEGION-1", "LEGION-2"}, "returned": []any{"LEGION-4"}})
}

// The unread line names the unread state word for word as given, its reason and the moment its
// wait began, and the moment of the write. It names the ask only where one concerns the line, and
// writes setAside and written whether false or true.
func TestARankUnreadLineNamesTheUnreadStateAsGiven(t *testing.T) {
	t.Parallel()
	at := rankLineTime.Add(time.Minute)
	unread := record.RankUnread{Reason: "Dispatch could not read the decision: TEST: the test's board hides an input", Since: rankLineTime}
	for _, tc := range []struct {
		name              string
		askID             uint64
		setAside, written bool
		keys              []string
		absent            []string
	}{
		{name: "a write that concerns no ask", written: true,
			keys: []string{"time", "level", "msg", "project", "at", "reason", "since", "setAside", "written"}, absent: []string{"askId"}},
		{name: "an answer set aside whose reason stood", askID: 5, setAside: true,
			keys: []string{"time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := renderedRankLine(t, RankUnreadLine, rankUnreadAttrs("LEGION", tc.askID, at, unread, tc.setAside, tc.written))
			line.wantKeys(t, tc.keys...)
			line.wantMissing(t, tc.absent...)
			line.wantValues(t, map[string]any{"msg": RankUnreadLine, "project": "LEGION", "at": jsonTime(at), "reason": unread.Reason,
				"since": jsonTime(unread.Since), "setAside": tc.setAside, "written": tc.written})
			if tc.askID != 0 {
				line.wantValues(t, map[string]any{"askId": float64(tc.askID)})
			}
		})
	}
}

// The start line names the state the record held: none, with neither a decision nor an unread
// state; a decision with no unread state, which names no deadline where it has no hidden inputs;
// and an unread state, with the decision it keeps and that decision's deadline, under the keys the
// record stores the unread state by. A decision with no bands writes them [].
func TestARankStartLineNamesTheStateTheRecordHeld(t *testing.T) {
	t.Parallel()
	at := rankLineTime.Add(time.Hour)
	plain := record.RankDecision{Project: "LEGION", Setting: record.PriorityFirst, ReadAt: rankLineTime, RequestedAt: rankLineTime}
	hidden := plain
	hidden.HiddenInputs = true
	unread := record.RankUnread{Reason: record.RankReasonExpired, Since: rankLineTime.Add(record.HiddenRankTTL)}
	for _, tc := range []struct {
		name   string
		state  record.RankState
		want   string
		keys   []string
		absent []string
	}{
		{name: "none", want: "none", keys: []string{"time", "level", "msg", "project", "at", "state"}, absent: []string{"decision", "deadline", "unread"}},
		{name: "a decision", state: record.RankState{Decision: &plain}, want: "decision",
			keys: []string{"time", "level", "msg", "project", "at", "state", "decision"}, absent: []string{"deadline", "unread"}},
		{name: "an unread state keeping a decision", state: record.RankState{Decision: &hidden, Unread: &unread}, want: "unread",
			keys: []string{"time", "level", "msg", "project", "at", "state", "decision", "deadline", "unread"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := renderedRankLine(t, RankStartLine, rankStartAttrs("LEGION", at, tc.state))
			line.wantKeys(t, tc.keys...)
			line.wantMissing(t, tc.absent...)
			line.wantValues(t, map[string]any{"msg": RankStartLine, "project": "LEGION", "at": jsonTime(at), "state": tc.want})
			if tc.state.Decision != nil {
				decision := line.object(t, "decision")
				decision.wantMissing(t, "first")
				decision.wantValues(t, map[string]any{"bands": []any{}, "holders": []any{}, "waiting": []any{}, "returned": []any{},
					"hidden_inputs": tc.state.Decision.HiddenInputs})
			}
			if tc.state.Decision != nil && tc.state.Decision.HiddenInputs {
				line.wantValues(t, map[string]any{"deadline": jsonTime(rankLineTime.Add(record.HiddenRankTTL))})
			}
			if tc.state.Unread != nil {
				stored := line.object(t, "unread")
				stored.wantKeys(t, "reason", "since")
				stored.wantValues(t, map[string]any{"reason": unread.Reason, "since": jsonTime(unread.Since)})
			}
		})
	}
}

// The boot logs the rank state an earlier daemon left, a decision read for no issue waiting for a
// slot alone, so it names no first and writes its waiting and returned issues [], and then its
// unread write, which concerns no ask. Each answer set aside after it logs its ask: a refusal,
// which writes its reason and keeps the moment the wait began, and the same refusal again, which
// writes nothing. The answer then taken logs its ask, the moment the daemon took it and the
// decision with the waiting issues of the ask. Each unread line names the reason and the moment
// the wait began as the record holds them.
func TestRankLinesNameTheBootEachAnswerSetAsideAndTheDecisionTaken(t *testing.T) {
	t.Parallel()
	logs := &testlog.Buffer{}
	pool, a := migratedPool(t), newAdmission(t, 1, rankLogger(logs))
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	old := buildTestRank(t, pool, a, intake.RankAsk{Project: testProject, Starting: []string{rankFirst, rankSecond}}, record.PriorityFirst)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := a.store.PutRankState(t.Context(), tx, testProject, record.RankState{Decision: &old}); err != nil {
			t.Fatal(err)
		}
	})
	rankBoot(t, pool, a)

	starts := loggedRankLines(t, logs.String(), RankStartLine)
	if len(starts) != 1 {
		t.Fatalf("the boot logged %d start lines, want 1:\n%s", len(starts), logs.String())
	}
	starts[0].wantKeys(t, "time", "level", "msg", "project", "at", "state", "decision")
	starts[0].wantValues(t, map[string]any{"project": testProject, "at": jsonTime(fixedNow), "state": "decision"})
	kept := starts[0].object(t, "decision")
	kept.wantMissing(t, "first")
	kept.wantValues(t, map[string]any{"project": testProject, "rank_order": string(old.Setting), "bands": jsonBands(old.Bands),
		"holders": []any{}, "hidden_inputs": false, "waiting": []any{}, "returned": []any{}})

	unread := func(want int) rankLog {
		t.Helper()
		lines := loggedRankLines(t, logs.String(), RankUnreadLine)
		if len(lines) != want {
			t.Fatalf("%d unread lines, want %d:\n%s", len(lines), want, logs.String())
		}
		return lines[want-1]
	}
	boot := unread(1)
	boot.wantKeys(t, "time", "level", "msg", "project", "at", "reason", "since", "setAside", "written")
	boot.wantValues(t, map[string]any{"project": testProject, "at": jsonTime(fixedNow), "reason": record.RankReasonBoot, "setAside": false, "written": true})
	boot.wantUnread(t, readTestRank(t, pool, a).Unread)

	const refusal = "Dispatch could not read the decision: TEST: test refusal"
	ask := rankAsk(t, a)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Unread: refusal})
	refused := unread(2)
	refused.wantKeys(t, "time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written")
	refused.wantValues(t, map[string]any{"askId": float64(ask.ID), "reason": refusal, "setAside": true, "written": true})
	refused.wantUnread(t, readTestRank(t, pool, a).Unread)

	retry := rankAsk(t, a)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: retry, Unread: refusal})
	again := unread(3)
	again.wantValues(t, map[string]any{"askId": float64(retry.ID), "reason": refusal, "setAside": true, "written": false})
	again.wantUnread(t, readTestRank(t, pool, a).Unread)

	next := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, next, record.PriorityFirst)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: next, Answer: &answer})
	taken := loggedRankLines(t, logs.String(), RankTakenLine)
	if len(taken) != 1 {
		t.Fatalf("%d taken lines, want 1:\n%s", len(taken), logs.String())
	}
	taken[0].wantKeys(t, "time", "level", "msg", "project", "askId", "takenAt", "decision")
	taken[0].wantValues(t, map[string]any{"project": testProject, "askId": float64(next.ID), "takenAt": jsonTime(fixedNow)})
	decision := taken[0].object(t, "decision")
	decision.wantValues(t, map[string]any{"first": answer.First, "bands": jsonBands(answer.Bands), "waiting": jsonStrings(next.Waiting),
		"returned": jsonStrings(next.Returned), "hidden_inputs": false})
	if len(next.Waiting) == 0 || answer.First == "" {
		t.Fatalf("ask %+v names no issue waiting for a slot alone, want the line's two", next)
	}
}

// The pass that follows a take in its transaction can write the line unread at once: here its
// grant gives a slot back to an issue whose wait ended, which reads the line again, and the slot
// changed the holders the decision was read for. That unread line names the ask of the decision it
// closes, the one taken in its own transaction, which the admission's rank reads take only once
// the transaction commits, and not the ask of the decision taken before it.
func TestRankLinesNameTheAskTakenInTheTransactionThatClosesIt(t *testing.T) {
	t.Parallel()
	const key, blocker = "LEGION-40", "LEGION-49"
	logs := &testlog.Buffer{}
	pool, a := migratedPool(t), newAdmission(t, 4, rankLogger(logs))
	seedMirror(t, pool, blocker, "in_progress")
	seedStarted(t, pool, key, phase.Reviewing, nil)
	seedMirror(t, pool, key, "in_progress", blocker)
	tick(t, pool, a, "release-for-the-wait")
	if released := issue(t, pool, key); released.ReleasedForWaitAt == nil || holdsSlot(t, pool, key) {
		t.Fatalf("%s = %+v, want it released for its wait: the case's premise", key, released)
	}
	before, _ := a.RankDecision()
	if before == 0 {
		t.Fatal("the tick's read took no decision: the case's premise")
	}
	// An observation with no sequence of an issue the decision read writes the line unread, and
	// the blocker's end then ends the wait while the line waits for a read.
	rankFact(t, pool, a, "unsequenced", intake.ControllerTick{Observed: []intake.IssueStatus{{Key: key, Status: "in_progress"}}}, engineStub{})
	rankFact(t, pool, a, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "done", Title: blocker, Rank: "Z"}, blockers.NewMirror(record.NewStore(), testProject), a.engine)
	if holdsSlot(t, pool, key) {
		t.Fatalf("%s took a slot with no current decision: the case's premise", key)
	}
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if !holdsSlot(t, pool, key) {
		t.Fatalf("slots = %v, want %s given its slot back by the take's pass:\n%s", slots(t, pool), key, logs.String())
	}
	lines := loggedRankLines(t, logs.String(), RankUnreadLine)
	if len(lines) == 0 {
		t.Fatalf("no unread line:\n%s", logs.String())
	}
	closed := lines[len(lines)-1]
	closed.wantKeys(t, "time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written")
	closed.wantValues(t, map[string]any{"askId": float64(ask.ID), "reason": record.RankReasonHoldersChanged, "setAside": false, "written": true})
	closed.wantUnread(t, readTestRank(t, pool, a).Unread)
	if ask.ID == before {
		t.Fatalf("the ask taken is the one taken before it, %d: the case cannot tell them apart", before)
	}
}

// A rank line is written only once its transaction commits: a take whose COMMIT was cut writes no
// line, and the same answer applied again writes one.
func TestRankLinesAreWrittenOnlyOnceTheirTransactionCommits(t *testing.T) {
	t.Parallel()
	logs := &testlog.Buffer{}
	pool, a := migratedPool(t), newAdmission(t, 1, rankLogger(logs))
	seedWaiting(t, pool, rankFirst, "A")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	fact := intake.RankDecisionRead{Ask: ask, Answer: &answer}
	if err := cutBeforeCommit(t, pool, func(faulted *pgxpool.Pool) error {
		_, err := intake.ApplyFact(context.Background(), faulted, "test-rank", "rolled-back-take", fact, a)
		return err
	}); err == nil {
		t.Fatal("the take whose COMMIT was cut before it reached the server = nil, want its failure")
	}
	if taken := loggedRankLines(t, logs.String(), RankTakenLine); len(taken) != 0 {
		t.Fatalf("%d taken lines after the rolled-back take, want none:\n%s", len(taken), logs.String())
	}
	applyTestRank(t, pool, a, fact)
	if taken := loggedRankLines(t, logs.String(), RankTakenLine); len(taken) != 1 {
		t.Fatalf("%d taken lines after the committed take, want 1:\n%s", len(taken), logs.String())
	}
}

// An unread write that closes a decision this daemon took names that decision's ask: a decision
// with hidden inputs, taken while the one slot is held so that it stands, names its deadline, and
// its expiry writes the line unread under the ask it answered. The boot found no rank state, so its
// start line names neither a decision nor an unread state.
func TestRankLinesNameTheDecisionAnUnreadWriteCloses(t *testing.T) {
	t.Parallel()
	logs := &testlog.Buffer{}
	pool, a := migratedPool(t), newAdmission(t, 1, rankLogger(logs))
	seedSlotted(t, pool, "LEGION-9", "A")
	seedWaiting(t, pool, rankFirst, "B")
	rankBoot(t, pool, a)
	starts := loggedRankLines(t, logs.String(), RankStartLine)
	if len(starts) != 1 {
		t.Fatalf("the boot logged %d start lines, want 1:\n%s", len(starts), logs.String())
	}
	starts[0].wantKeys(t, "time", "level", "msg", "project", "at", "state")
	starts[0].wantValues(t, map[string]any{"state": "none"})

	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	answer.HiddenInputs, answer.RequestedAt = true, fixedNow
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if readTestRank(t, pool, a).Unread != nil {
		t.Fatal("the hidden-input decision should stand without a free slot")
	}
	taken := loggedRankLines(t, logs.String(), RankTakenLine)
	if len(taken) != 1 {
		t.Fatalf("%d taken lines, want 1:\n%s", len(taken), logs.String())
	}
	taken[0].wantValues(t, map[string]any{"askId": float64(ask.ID), "deadline": jsonTime(fixedNow.Add(record.HiddenRankTTL))})
	taken[0].object(t, "decision").wantValues(t, map[string]any{"hidden_inputs": true, "holders": []any{map[string]any{"issue": "LEGION-9",
		"below_first": answer.Holders[0].BelowFirst}}, "waiting": jsonStrings(ask.Waiting)})

	deadline := fixedNow.Add(record.HiddenRankTTL)
	a.UseClock(func() time.Time { return deadline })
	rankFact(t, pool, a, "expired", intake.RankExpired{At: deadline})
	lines := loggedRankLines(t, logs.String(), RankUnreadLine)
	if len(lines) != 2 {
		t.Fatalf("%d unread lines, want the boot's and the expiry's:\n%s", len(lines), logs.String())
	}
	expired := lines[1]
	expired.wantKeys(t, "time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written")
	expired.wantValues(t, map[string]any{"askId": float64(ask.ID), "at": jsonTime(deadline), "reason": record.RankReasonExpired,
		"setAside": false, "written": true})
	expired.wantUnread(t, readTestRank(t, pool, a).Unread)
}
