package admit

import (
	"context"
	"errors"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// wantUnread fails the test unless line, a RankUnreadLine, names unread, the state the record
// holds, word for word: its reason and the moment its wait began.
func wantUnread(t *testing.T, line testlog.JSONLine, unread *record.RankUnread) {
	t.Helper()
	if unread == nil {
		t.Fatal("the record holds no unread state")
	}
	line.WantValues(t, map[string]any{"reason": unread.Reason})
	line.WantTime(t, "since", unread.Since)
}

// jsonBands is bands as the JSON of a decision's bands decodes, each band's parts [] where nil.
func jsonBands(bands []record.RankBand) []any {
	list := make([]any, len(bands))
	for i, band := range bands {
		list[i] = map[string]any{"band": band.Band, "returned": testlog.JSONStrings(band.Returned), "starting": testlog.JSONStrings(band.Starting)}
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
	line := testlog.RenderedLine(t, RankTakenLine, rankTakenAttrs("LEGION", 7, takenAt, record.RankDecision{Project: "LEGION",
		Setting: record.PriorityFirst, Bands: []record.RankBand{{Band: "P1"}}, ReadAt: rankLineTime, RequestedAt: requestedAt}))
	line.WantKeys(t, "time", "level", "msg", "project", "askId", "takenAt", "decision")
	line.WantValues(t, map[string]any{"level": "INFO", "msg": RankTakenLine, "project": "LEGION", "askId": float64(7), "takenAt": testlog.JSONTime(takenAt)})
	decision := line.Object(t, "decision")
	decision.WantKeys(t, "project", "rank_order", "bands", "holders", "read_set", "hidden_inputs", "read_at", "requested_at", "waiting", "returned")
	decision.WantValues(t, map[string]any{"project": "LEGION", "rank_order": "priority_first",
		"bands": []any{map[string]any{"band": "P1", "returned": []any{}, "starting": []any{}}}, "holders": []any{},
		"read_set": map[string]any{"issues": map[string]any{}, "projects": map[string]any{}}, "hidden_inputs": false,
		"read_at": testlog.JSONTime(rankLineTime), "requested_at": testlog.JSONTime(requestedAt), "waiting": []any{}, "returned": []any{}})
}

// A decision taken with hidden inputs names its deadline, the moment it was requested plus
// record.HiddenRankTTL, and writes each value of the decision as stored: its first, each band's
// parts, each holder with below_first, false included, the read set's sequences, and the waiting
// and returned issues of the ask it answered.
func TestARankTakenLineNamesTheDecisionAsStoredAndItsDeadline(t *testing.T) {
	t.Parallel()
	requestedAt, takenAt := rankLineTime.Add(-time.Second), rankLineTime.Add(time.Second)
	line := testlog.RenderedLine(t, RankTakenLine, rankTakenAttrs("LEGION", 12, takenAt, record.RankDecision{Project: "LEGION",
		Setting: record.BoardRankAlone, Bands: []record.RankBand{{Band: record.BandAll, Returned: []string{"LEGION-4"}, Starting: []string{"LEGION-2", "LEGION-1"}}},
		First: "LEGION-2", Holders: []record.RankHolder{{Issue: "LEGION-3"}, {Issue: "LEGION-5", BelowFirst: true}},
		ReadSet:      record.RankReadSet{Issues: map[string]int64{"LEGION-1": 4, "LEGION-2": 9}, Projects: map[string]int64{"LEGION": 2}},
		HiddenInputs: true, ReadAt: rankLineTime, RequestedAt: requestedAt, Waiting: []string{"LEGION-1", "LEGION-2"}, Returned: []string{"LEGION-4"}}))
	line.WantKeys(t, "time", "level", "msg", "project", "askId", "takenAt", "decision", "deadline")
	line.WantValues(t, map[string]any{"askId": float64(12), "takenAt": testlog.JSONTime(takenAt), "deadline": testlog.JSONTime(requestedAt.Add(record.HiddenRankTTL))})
	decision := line.Object(t, "decision")
	decision.WantKeys(t, "project", "rank_order", "bands", "first", "holders", "read_set", "hidden_inputs", "read_at", "requested_at", "waiting", "returned")
	decision.WantValues(t, map[string]any{"project": "LEGION", "rank_order": "board_rank_alone",
		"bands":   []any{map[string]any{"band": "all", "returned": []any{"LEGION-4"}, "starting": []any{"LEGION-2", "LEGION-1"}}},
		"first":   "LEGION-2",
		"holders": []any{map[string]any{"issue": "LEGION-3", "below_first": false}, map[string]any{"issue": "LEGION-5", "below_first": true}},
		"read_set": map[string]any{"issues": map[string]any{"LEGION-1": float64(4), "LEGION-2": float64(9)},
			"projects": map[string]any{"LEGION": float64(2)}},
		"hidden_inputs": true, "read_at": testlog.JSONTime(rankLineTime), "requested_at": testlog.JSONTime(requestedAt),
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
	}{
		{name: "a write that concerns no ask", written: true,
			keys: []string{"time", "level", "msg", "project", "at", "reason", "since", "setAside", "written"}},
		{name: "an answer set aside whose reason stood", askID: 5, setAside: true,
			keys: []string{"time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := testlog.RenderedLine(t, RankUnreadLine, rankUnreadAttrs("LEGION", tc.askID, at, unread, tc.setAside, tc.written))
			line.WantKeys(t, tc.keys...)
			line.WantValues(t, map[string]any{"msg": RankUnreadLine, "project": "LEGION", "at": testlog.JSONTime(at), "reason": unread.Reason,
				"since": testlog.JSONTime(unread.Since), "setAside": tc.setAside, "written": tc.written})
			if tc.askID != 0 {
				line.WantValues(t, map[string]any{"askId": float64(tc.askID)})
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
		name  string
		state record.RankState
		want  string
		keys  []string
	}{
		{name: "none", want: "none", keys: []string{"time", "level", "msg", "project", "at", "state"}},
		{name: "a decision", state: record.RankState{Decision: &plain}, want: "decision",
			keys: []string{"time", "level", "msg", "project", "at", "state", "decision"}},
		{name: "an unread state keeping a decision", state: record.RankState{Decision: &hidden, Unread: &unread}, want: "unread",
			keys: []string{"time", "level", "msg", "project", "at", "state", "decision", "deadline", "unread"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := testlog.RenderedLine(t, RankStartLine, rankStartAttrs("LEGION", at, tc.state))
			line.WantKeys(t, tc.keys...)
			line.WantValues(t, map[string]any{"msg": RankStartLine, "project": "LEGION", "at": testlog.JSONTime(at), "state": tc.want})
			if tc.state.Decision != nil {
				decision := line.Object(t, "decision")
				decision.WantMissing(t, "first")
				decision.WantValues(t, map[string]any{"bands": []any{}, "holders": []any{}, "waiting": []any{}, "returned": []any{},
					"hidden_inputs": tc.state.Decision.HiddenInputs})
			}
			if tc.state.Decision != nil && tc.state.Decision.HiddenInputs {
				line.WantValues(t, map[string]any{"deadline": testlog.JSONTime(rankLineTime.Add(record.HiddenRankTTL))})
			}
			if tc.state.Unread != nil {
				stored := line.Object(t, "unread")
				stored.WantKeys(t, "reason", "since")
				stored.WantValues(t, map[string]any{"reason": unread.Reason, "since": testlog.JSONTime(unread.Since)})
			}
		})
	}
}

// The unread state's reason is free text, which the production handler's options do not reach
// inside an object: the start line writes it with a URL's credentials redacted as
// redact.URLCredentials redacts a top-level string, and the moment its wait began as the record
// holds it. The record's unread state is left as it was.
func TestARankStartLineRedactsTheCredentialsInTheUnreadReason(t *testing.T) {
	t.Parallel()
	const reason = `Dispatch could not read the decision: Get "https://user:secret@example.com/x": EOF`
	unread := record.RankUnread{Reason: reason, Since: rankLineTime}
	line := testlog.RenderedLine(t, RankStartLine, rankStartAttrs("LEGION", rankLineTime.Add(time.Hour), record.RankState{Unread: &unread}))
	if written := string(line.Values["unread"]); strings.Contains(written, "secret") {
		t.Errorf("the start line writes the unread state %s, which holds the URL's credential", written)
	}
	stored := line.Object(t, "unread")
	stored.WantKeys(t, "reason", "since")
	stored.WantValues(t, map[string]any{"reason": redact.URLCredentials(reason), "since": testlog.JSONTime(rankLineTime)})
	if unread.Reason != reason {
		t.Errorf("after the start line the record's unread reason is %q, want %q as it was", unread.Reason, reason)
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
	pool, a := migratedPool(t), newAdmission(t, 1, testlog.ProductionLogger(logs))
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	old := buildTestRank(t, pool, a, intake.RankAsk{Project: testProject, Starting: []string{rankFirst, rankSecond}}, record.PriorityFirst)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := a.store.PutRankState(t.Context(), tx, testProject, record.RankState{Decision: &old}); err != nil {
			t.Fatal(err)
		}
	})
	rankBoot(t, pool, a)

	starts := testlog.LoggedLines(t, logs.String(), RankStartLine)
	if len(starts) != 1 {
		t.Fatalf("the boot logged %d start lines, want 1:\n%s", len(starts), logs.String())
	}
	starts[0].WantKeys(t, "time", "level", "msg", "project", "at", "state", "decision")
	starts[0].WantValues(t, map[string]any{"project": testProject, "at": testlog.JSONTime(fixedNow), "state": "decision"})
	kept := starts[0].Object(t, "decision")
	kept.WantMissing(t, "first")
	kept.WantValues(t, map[string]any{"project": testProject, "rank_order": string(old.Setting), "bands": jsonBands(old.Bands),
		"holders": []any{}, "hidden_inputs": false, "waiting": []any{}, "returned": []any{}})

	unread := func(want int) testlog.JSONLine {
		t.Helper()
		lines := testlog.LoggedLines(t, logs.String(), RankUnreadLine)
		if len(lines) != want {
			t.Fatalf("%d unread lines, want %d:\n%s", len(lines), want, logs.String())
		}
		return lines[want-1]
	}
	boot := unread(1)
	boot.WantKeys(t, "time", "level", "msg", "project", "at", "reason", "since", "setAside", "written")
	boot.WantValues(t, map[string]any{"project": testProject, "at": testlog.JSONTime(fixedNow), "reason": record.RankReasonBoot, "setAside": false, "written": true})
	wantUnread(t, boot, readTestRank(t, pool, a).Unread)

	const refusal = "Dispatch could not read the decision: TEST: test refusal"
	ask := rankAsk(t, a)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Unread: refusal})
	refused := unread(2)
	refused.WantKeys(t, "time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written")
	refused.WantValues(t, map[string]any{"askId": float64(ask.ID), "reason": refusal, "setAside": true, "written": true})
	wantUnread(t, refused, readTestRank(t, pool, a).Unread)

	retry := rankAsk(t, a)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: retry, Unread: refusal})
	again := unread(3)
	again.WantValues(t, map[string]any{"askId": float64(retry.ID), "reason": refusal, "setAside": true, "written": false})
	wantUnread(t, again, readTestRank(t, pool, a).Unread)

	next := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, next, record.PriorityFirst)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: next, Answer: &answer})
	taken := testlog.LoggedLines(t, logs.String(), RankTakenLine)
	if len(taken) != 1 {
		t.Fatalf("%d taken lines, want 1:\n%s", len(taken), logs.String())
	}
	taken[0].WantKeys(t, "time", "level", "msg", "project", "askId", "takenAt", "decision")
	taken[0].WantValues(t, map[string]any{"project": testProject, "askId": float64(next.ID), "takenAt": testlog.JSONTime(fixedNow)})
	decision := taken[0].Object(t, "decision")
	decision.WantValues(t, map[string]any{"first": answer.First, "bands": jsonBands(answer.Bands), "waiting": testlog.JSONStrings(next.Waiting),
		"returned": testlog.JSONStrings(next.Returned), "hidden_inputs": false})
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
	pool, a := migratedPool(t), newAdmission(t, 4, testlog.ProductionLogger(logs))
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
	lines := testlog.LoggedLines(t, logs.String(), RankUnreadLine)
	if len(lines) == 0 {
		t.Fatalf("no unread line:\n%s", logs.String())
	}
	closed := lines[len(lines)-1]
	closed.WantKeys(t, "time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written")
	closed.WantValues(t, map[string]any{"askId": float64(ask.ID), "reason": record.RankReasonHoldersChanged, "setAside": false, "written": true})
	wantUnread(t, closed, readTestRank(t, pool, a).Unread)
	if ask.ID == before {
		t.Fatalf("the ask taken is the one taken before it, %d: the case cannot tell them apart", before)
	}
}

// A rank line is written only once its transaction commits: a take whose COMMIT was cut writes no
// line, and the same answer applied again writes one.
func TestRankLinesAreWrittenOnlyOnceTheirTransactionCommits(t *testing.T) {
	t.Parallel()
	logs := &testlog.Buffer{}
	pool, a := migratedPool(t), newAdmission(t, 1, testlog.ProductionLogger(logs))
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
	if taken := testlog.LoggedLines(t, logs.String(), RankTakenLine); len(taken) != 0 {
		t.Fatalf("%d taken lines after the rolled-back take, want none:\n%s", len(taken), logs.String())
	}
	applyTestRank(t, pool, a, fact)
	if taken := testlog.LoggedLines(t, logs.String(), RankTakenLine); len(taken) != 1 {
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
	pool, a := migratedPool(t), newAdmission(t, 1, testlog.ProductionLogger(logs))
	seedSlotted(t, pool, "LEGION-9", "A")
	seedWaiting(t, pool, rankFirst, "B")
	rankBoot(t, pool, a)
	starts := testlog.LoggedLines(t, logs.String(), RankStartLine)
	if len(starts) != 1 {
		t.Fatalf("the boot logged %d start lines, want 1:\n%s", len(starts), logs.String())
	}
	starts[0].WantKeys(t, "time", "level", "msg", "project", "at", "state")
	starts[0].WantValues(t, map[string]any{"state": "none"})

	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	answer.HiddenInputs, answer.RequestedAt = true, fixedNow
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if readTestRank(t, pool, a).Unread != nil {
		t.Fatal("the hidden-input decision should stand without a free slot")
	}
	taken := testlog.LoggedLines(t, logs.String(), RankTakenLine)
	if len(taken) != 1 {
		t.Fatalf("%d taken lines, want 1:\n%s", len(taken), logs.String())
	}
	taken[0].WantValues(t, map[string]any{"askId": float64(ask.ID), "deadline": testlog.JSONTime(fixedNow.Add(record.HiddenRankTTL))})
	taken[0].Object(t, "decision").WantValues(t, map[string]any{"hidden_inputs": true, "holders": []any{map[string]any{"issue": "LEGION-9",
		"below_first": answer.Holders[0].BelowFirst}}, "waiting": testlog.JSONStrings(ask.Waiting)})

	deadline := fixedNow.Add(record.HiddenRankTTL)
	a.UseClock(func() time.Time { return deadline })
	rankFact(t, pool, a, "expired", intake.RankExpired{At: deadline})
	lines := testlog.LoggedLines(t, logs.String(), RankUnreadLine)
	if len(lines) != 2 {
		t.Fatalf("%d unread lines, want the boot's and the expiry's:\n%s", len(lines), logs.String())
	}
	expired := lines[1]
	expired.WantKeys(t, "time", "level", "msg", "project", "askId", "at", "reason", "since", "setAside", "written")
	expired.WantValues(t, map[string]any{"askId": float64(ask.ID), "at": testlog.JSONTime(deadline), "reason": record.RankReasonExpired,
		"setAside": false, "written": true})
	wantUnread(t, expired, readTestRank(t, pool, a).Unread)
}

// onCommitFirst is a handler that registers its function on the transaction's commit hooks ahead
// of every handler after it, so the function runs once the transaction has committed and before
// those handlers' own hooks.
type onCommitFirst func()

func (f onCommitFirst) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	store.OnCommit(ctx, f)
	return intake.Result{}, nil
}

// The daemon's facts run one after another under the fact lock, which the take's transaction
// releases at its commit, before that transaction's commit hooks have run. A fact that writes the
// rank unread right after the take's commit, while the take's hooks have yet to run, closes the
// decision the store holds, the one taken for the ask, and its unread line names that ask. Here the
// expiry of the hidden-input decision runs between the take's commit and its hooks.
func TestTheUnreadLineThatClosesADecisionNamesItsAskBeforeTheTakesHooksRun(t *testing.T) {
	t.Parallel()
	logs := &testlog.Buffer{}
	pool, a := migratedPool(t), newAdmission(t, 1, testlog.ProductionLogger(logs))
	seedSlotted(t, pool, "LEGION-9", "A")
	seedWaiting(t, pool, rankFirst, "B")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	answer.HiddenInputs, answer.RequestedAt = true, fixedNow
	deadline := fixedNow.Add(record.HiddenRankTTL)
	var expired error
	expire := onCommitFirst(func() {
		a.UseClock(func() time.Time { return deadline })
		_, expired = intake.ApplyFact(context.Background(), pool, "rank-test", "expired-before-the-takes-hooks", intake.RankExpired{At: deadline}, a)
	})
	if _, err := intake.ApplyFact(context.Background(), pool, "test-rank", "take-whose-hooks-wait", intake.RankDecisionRead{Ask: ask, Answer: &answer},
		expire, a); err != nil {
		t.Fatalf("apply the take: %v", err)
	}
	if expired != nil {
		t.Fatalf("apply the expiry: %v", expired)
	}
	stored := readTestRank(t, pool, a)
	if stored.Unread == nil || stored.Unread.Reason != record.RankReasonExpired {
		t.Fatalf("the rank state is %+v, want the expiry's unread state: the case's premise", stored)
	}
	lines := testlog.LoggedLines(t, logs.String(), RankUnreadLine)
	if len(lines) != 2 {
		t.Fatalf("%d unread lines, want the boot's and the expiry's:\n%s", len(lines), logs.String())
	}
	lines[1].WantValues(t, map[string]any{"askId": float64(ask.ID), "reason": record.RankReasonExpired, "setAside": false, "written": true})
}

// A take whose COMMIT lands while the store cannot say so hands the fact turn on with every one of
// its commit hooks waiting for the store's answer, those it asked to run before the next fact among
// them (intake.ApplyFact, store.OnCommitOutcomeUnknown). The next fact then reads the decision the
// take stored and writes it unread: here the decision's expiry. That unread line closes the take's
// decision, so it names the take's ask.
func TestTheUnreadLineThatClosesADecisionWhoseTakeHasAnUnknownOutcomeNamesItsAsk(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	a := r.admission
	seedSlotted(t, r.direct, "LEGION-9", "B")
	rankBoot(t, r.direct, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, r.direct, a, ask, record.PriorityFirst)
	answer.HiddenInputs, answer.RequestedAt = true, fixedNow

	fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
	take := applying(r.faulted, "test-rank", "take-outcome-unknown", intake.RankDecisionRead{Ask: ask, Answer: &answer}, a)
	testdb.Met(t, fired)
	if err := testwait.Receive(t, "the take to return", take); !errors.Is(err, store.ErrCommitOutcomeUnknown) {
		t.Fatalf("the take whose commit landed while the store refused = %v, want store.ErrCommitOutcomeUnknown", err)
	}
	deadline := fixedNow.Add(record.HiddenRankTTL)
	r.clock.Set(deadline)
	applyUnsettled(t, r.shared, "rank-test", "expired-while-the-take-waits", intake.RankExpired{At: deadline}, a)
	stored := readTestRank(t, r.direct, a)
	if stored.Unread == nil || stored.Unread.Reason != record.RankReasonExpired || stored.Decision == nil {
		t.Fatalf("the rank state is %+v, want the take's decision written unread by its expiry: the case's premise", stored)
	}
	lines := testlog.LoggedLines(t, r.logs.String(), RankUnreadLine)
	if len(lines) != 2 {
		t.Fatalf("%d unread lines, want the boot's and the expiry's:\n%s", len(lines), r.logs.String())
	}
	lines[1].WantValues(t, map[string]any{"askId": float64(ask.ID), "reason": record.RankReasonExpired, "setAside": false, "written": true})
	r.fault.Refuse(false)
}

// A take whose COMMIT lands while the store cannot say so still writes its taken line, naming its
// ask, once the store says it committed: the decision is the daemon's current one, and the reader
// opens its span from that line.
func TestATakeWhoseCommitOutcomeIsUnknownWritesItsTakenLineOnceTheStoreSaysItCommitted(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	a := r.admission
	seedSlotted(t, r.direct, "LEGION-9", "B")
	rankBoot(t, r.direct, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, r.direct, a, ask, record.PriorityFirst)
	answer.HiddenInputs, answer.RequestedAt = true, fixedNow

	fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
	take := applying(r.faulted, "test-rank", "take-outcome-unknown", intake.RankDecisionRead{Ask: ask, Answer: &answer}, a)
	testdb.Met(t, fired)
	if err := testwait.Receive(t, "the take to return", take); !errors.Is(err, store.ErrCommitOutcomeUnknown) {
		t.Fatalf("the take whose commit landed while the store refused = %v, want store.ErrCommitOutcomeUnknown", err)
	}
	stored := readTestRank(t, r.direct, a)
	if stored.Decision == nil || stored.Unread != nil {
		t.Fatalf("the rank state is %+v, want the take's decision: the case's premise", stored)
	}
	// The store answers well after the take: the line names the take's own time, not the answer's.
	r.clock.Set(second(30))
	r.fault.Refuse(false)
	taken := testlog.LoggedLines(t, testwait.Until(t, "the take's taken line once the store says it committed", func() (string, bool) {
		logs := r.logs.String()
		return logs, len(testlog.LoggedLines(t, logs, RankTakenLine)) > 0
	}), RankTakenLine)
	if len(taken) != 1 {
		t.Fatalf("%d taken lines, want the take's one:\n%s", len(taken), r.logs.String())
	}
	taken[0].WantKeys(t, "time", "level", "msg", "project", "askId", "takenAt", "decision", "deadline")
	taken[0].WantValues(t, map[string]any{"project": testProject, "askId": float64(ask.ID), "takenAt": testlog.JSONTime(fixedNow),
		"deadline": testlog.JSONTime(fixedNow.Add(record.HiddenRankTTL))})
	// The expected decision is built from the answer the test served and the ask it answered, never
	// from the line's own serializer, so a fault there cannot move the written and the expected
	// decision together.
	keys := []string{"project", "rank_order", "bands"}
	want := map[string]any{"project": answer.Project, "rank_order": string(answer.Setting), "bands": jsonBands(answer.Bands),
		"hidden_inputs": true, "read_at": testlog.JSONTime(answer.ReadAt), "requested_at": testlog.JSONTime(fixedNow),
		"waiting": testlog.JSONStrings(ask.Waiting), "returned": testlog.JSONStrings(ask.Returned)}
	if answer.First != "" {
		keys, want["first"] = append(keys, "first"), answer.First
	}
	holders := make([]any, len(answer.Holders))
	for i, holder := range answer.Holders {
		holders[i] = map[string]any{"issue": holder.Issue, "below_first": holder.BelowFirst}
	}
	issues, projects := map[string]any{}, map[string]any{}
	for key, seq := range answer.ReadSet.Issues {
		issues[key] = float64(seq)
	}
	for key, seq := range answer.ReadSet.Projects {
		projects[key] = float64(seq)
	}
	want["holders"], want["read_set"] = holders, map[string]any{"issues": issues, "projects": projects}
	decision := taken[0].Object(t, "decision")
	decision.WantKeys(t, append(keys, "holders", "read_set", "hidden_inputs", "read_at", "requested_at", "waiting", "returned")...)
	decision.WantValues(t, want)
}
