package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	windowApp  = "5341305"
	foreignApp = "5341306"
)

func windowRun(id uint64, conclusion, observedAt, app string) contracts.CIObservation {
	run := recordRunsCheck("merge-window", id, "completed", conclusion, observedAt)
	run.AppID = app
	return run
}

type windowHead struct {
	conn    *natsgo.Conn
	s       *Store
	writer  *Writer
	z       *summarizer
	pub     *recPub
	fake    *clocktest.Fake
	logs    *logtest.Buffer
	ciOK    contracts.CIObservation
	window  contracts.CIObservation
	claimed State
	request uint64
}

func claimWindowHead(t *testing.T, listenerApp string, options ...Option) *windowHead {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	logs := &logtest.Buffer{}
	listener := append([]Option{WithTTL(time.Hour), WithVerify(true), WithClock(stampsOn(t, fake)), WithMergeWindowApp(listenerApp)}, options...)
	h := &windowHead{
		conn:   conn,
		s:      openStoreLogging(t, conn, logging.NewWithWriter("listener", logs), listener...),
		writer: dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake))),
		pub:    &recPub{},
		fake:   fake,
		logs:   logs,
		ciOK:   recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"),
		window: windowRun(2, "failure", "2026-11-22T00:06:00Z", windowApp),
	}
	for _, run := range []contracts.CIObservation{h.ciOK, h.window} {
		if _, err := h.s.Record(context.Background(), run); err != nil {
			t.Fatalf("record %s: %v", run.CheckName, err)
		}
	}
	waitCacheChecks(t, h.s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
	h.z = testSummarizer(h.s, 0)
	h.pass()
	h.request = asked(t, h.z)
	h.claimed, _ = recordRunsStored(t, h.s)
	if h.claimed.Claim == nil || h.claimed.Claim.Generation != h.claimed.Generation {
		t.Fatalf("the first pass left the record %+v, want a claim of its generation", h.claimed)
	}
	if h.pub.count() != 0 {
		t.Fatalf("published %d settlements before any answer", h.pub.count())
	}
	return h
}

func (h *windowHead) pass() {
	h.z.pass(context.Background(), h.pub, logging.New("test"), h.fake.Now().UnixMilli())
}

func (h *windowHead) observe(t *testing.T, run contracts.CIObservation) {
	t.Helper()
	if _, err := h.s.Record(context.Background(), run); err != nil {
		t.Fatalf("record %s run %d: %v", run.CheckName, run.CheckRunID, err)
	}
	waitHeadCached(t, func(st State) bool { return uint64(st.Checks[run.CheckName].CheckRunID) == run.CheckRunID }, h.s)
}

func (h *windowHead) answer(t *testing.T, request uint64, runs ...contracts.CIObservation) {
	t.Helper()
	changed, err := h.writer.RecordRuns(context.Background(), runs)
	if err != nil {
		t.Fatalf("write Dispatch's read of the head: %v", err)
	}
	if changed {
		stored, _ := recordRunsStored(t, h.s)
		t.Fatalf("Dispatch's read of the runs the record holds changed it: %+v", stored.Checks)
	}
	answer(t, h.writer, request, h.s)
}

func (h *windowHead) settlement(t *testing.T) Summary {
	t.Helper()
	var sum Summary
	if err := json.Unmarshal([]byte(h.pub.last().Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	return sum
}

func heldRequest(t *testing.T, s *Store) (uint64, bool) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyKeyPrefix+"."+verifyRecordKey)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the head's verify request: %v", err)
	}
	return entry.Revision(), true
}

// If this test fails because it is brittle, delete it.
func TestAMergeWindowRunLeavesTheClaimInPlace(t *testing.T) {
	t.Parallel()
	t.Run("pending", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
		h.observe(t, newer)
		if st, _ := recordRunsStored(t, h.s); st.Claim == nil || st.Claim.Generation != h.claimed.Generation || st.Generation != h.claimed.Generation || st.Hash() != h.claimed.Hash() {
			t.Fatalf("after the window's run the record holds generation %d, claim %+v and snapshot %s; want the claim of generation %d and its snapshot %s",
				st.Generation, st.Claim, st.Hash(), h.claimed.Generation, h.claimed.Hash())
		}
		for timeouts := 1; timeouts <= 2; timeouts++ {
			h.fake.Advance(verifyTimeout)
			h.pass()
			wait, held := waiting(h.z)
			stored, inBucket := heldRequest(t, h.s)
			if !held || wait.generation != h.claimed.Generation || wait.requested != h.request || !inBucket || stored != h.request {
				t.Fatalf("%v after the claim's request the loop holds wait %+v (held %v) and the bucket the request at %d (held %v); want the claim of generation %d and its one request at %d",
					time.Duration(timeouts)*verifyTimeout, wait, held, stored, inBucket, h.claimed.Generation, h.request)
			}
			if h.pub.count() != 0 {
				t.Fatalf("published %d settlements at verifyTimeout %d, before any answer", h.pub.count(), timeouts)
			}
		}

		h.answer(t, h.request, h.ciOK, newer)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("Dispatch's answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
		}
		sum := h.settlement(t)
		if want := []CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success", AppID: 5341305}}; !slices.Equal(sum.CheckRuns, want) {
			t.Fatalf("the settlement names the check runs %+v, want %+v: the window's newest run", sum.CheckRuns, want)
		}
		if sum.Failed.Count != 0 {
			t.Fatalf("the settlement's failed group is %+v, want none: the window's newest run succeeded", sum.Failed)
		}
	})

	t.Run("CI-run", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		lint := recordRunsCheck("lint", 3, "completed", "success", "2026-11-22T00:08:00Z")
		h.observe(t, lint)
		if st, _ := recordRunsStored(t, h.s); st.Generation == h.claimed.Generation {
			t.Fatalf("after the lint run the record holds generation %d, the claim's: the run left the claim in place", st.Generation)
		}

		h.answer(t, h.request, h.ciOK, h.window, lint)
		h.pass()
		h.pass()
		if h.pub.count() != 0 {
			t.Fatalf("the answer to the request %d of a claim the lint run took away published %d settlements", h.request, h.pub.count())
		}
		if renewed := asked(t, h.z); renewed <= h.request {
			t.Fatalf("the record's next claim asked at %d, not past the old request at %d", renewed, h.request)
		}
	})

	t.Run("settled", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.answer(t, h.request, h.ciOK, h.window)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
		}
		first := h.settlement(t)
		if first.Failed.Count != 1 || !slices.Equal(first.Failed.Checks, []string{"merge-window"}) {
			t.Fatalf("the first settlement's failed group is %+v, want the window's failed run", first.Failed)
		}
		if revision, held := heldRequest(t, h.s); held {
			t.Fatalf("the bucket still holds a verify request at %d after the head settled", revision)
		}

		newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
		h.observe(t, newer)
		h.pass()
		if h.pub.count() != 2 {
			t.Fatalf("the window's new run on the settled head published %d settlements in all, want 2", h.pub.count())
		}
		again := h.settlement(t)
		if want := []CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success", AppID: 5341305}}; !slices.Equal(again.CheckRuns, want) {
			t.Fatalf("the second settlement names the check runs %+v, want %+v: the window's new run", again.CheckRuns, want)
		}
		if again.Failed.Count != 0 || again.Generation <= first.Generation {
			t.Fatalf("the second settlement is of generation %d with failed group %+v; want a generation past the first's %d and none failed", again.Generation, again.Failed, first.Generation)
		}
		if revision, held := heldRequest(t, h.s); held {
			t.Fatalf("the second settlement wrote a verify request at %d, want none", revision)
		}
		if wait, held := waiting(h.z); held {
			t.Fatalf("the loop waits on a verify request at %d after the second settlement, want no wait", wait.requested)
		}
	})

	t.Run("foreign-App", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		foreign := windowRun(3, "success", "2026-11-22T00:08:00Z", foreignApp)
		h.observe(t, foreign)
		if st, _ := recordRunsStored(t, h.s); st.Generation == h.claimed.Generation || st.Checks["merge-window"].MergeWindow {
			t.Fatalf("after App %s's merge-window run the record holds generation %d (the claim's %d) and the run %+v; want the claim taken away and the run not the window's",
				foreignApp, st.Generation, h.claimed.Generation, st.Checks["merge-window"])
		}

		h.answer(t, h.request, h.ciOK, foreign)
		h.pass()
		h.pass()
		if h.pub.count() != 0 {
			t.Fatalf("the answer to the request %d of a claim App %s's merge-window run took away published %d settlements", h.request, foreignApp, h.pub.count())
		}
	})
}

// Dispatch's read of a head brings back the window's and the bot's older runs with no mark, since
// its writer is told no App (OpenWriter), and the record changes nothing: the displaced run it keeps
// among the name's other runs keeps its mark (Check.MergeWindow, Check.MergeBot), so the replay
// reaches neither ChecksByApp nor the snapshot, whether the name's run is the same App's newer run
// or another App's. Where Dispatch wrote the window's or the bot's run first, beside another App's
// newer run, the listener's delivery of its completion takes it out of ChecksByApp and re-arms the
// head's settlement, whose snapshot is again the one before Dispatch wrote the run.
func TestReconcileDoesNotRetainAnOlderRunOfTheMarkedApp(t *testing.T) {
	t.Parallel()
	t.Run("under the App's newer run", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		before, revision := recordRunsStored(t, h.s)
		changed, err := h.writer.RecordRuns(t.Context(), []contracts.CIObservation{h.window})
		if err != nil {
			t.Fatal(err)
		}
		after, gotRevision := recordRunsStored(t, h.s)
		if changed || gotRevision != revision || len(after.ChecksByApp) != 0 {
			t.Errorf("Dispatch reread the older run: changed=%t, revision=%d (was %d), secondary App runs=%+v",
				changed, gotRevision, revision, after.ChecksByApp)
		}
		h.observe(t, windowRun(4, "success", "2026-11-22T00:09:00Z", windowApp))
		after, _ = recordRunsStored(t, h.s)
		if after.SettledHash != before.SettledHash {
			t.Errorf("new own run changed settled hash from %q to %q", before.SettledHash, after.SettledHash)
		}
		h.requireClaimStands(t, before, h.request, "the older reread and the next own run")
	})
	for _, row := range []struct {
		name         string
		older, newer contracts.CIObservation
	}{
		{"the window's run under another App's newer run",
			windowRun(2, "failure", "2026-11-22T00:06:00Z", windowApp), windowRun(3, "success", "2026-11-22T00:08:00Z", foreignApp)},
		{"the bot's run under another App's newer run",
			botRun(3, "success", "2026-11-22T00:07:00Z", botApp), botRun(4, "success", "2026-11-22T00:08:00Z", foreignApp)},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
			h.observe(t, row.older)
			h.observe(t, row.newer)
			before, revision := recordRunsStored(t, h.s)
			changed, err := h.writer.RecordRuns(t.Context(), []contracts.CIObservation{row.older})
			if err != nil {
				t.Fatal(err)
			}
			after, gotRevision := recordRunsStored(t, h.s)
			if changed || gotRevision != revision || len(after.ChecksByApp) != 0 || after.Hash() != before.Hash() {
				t.Errorf("Dispatch reread App %s's older run %d under App %s's run %d: changed=%t, revision=%d (was %d), secondary App runs=%+v, snapshot %s (was %s)",
					row.older.AppID, row.older.CheckRunID, row.newer.AppID, row.newer.CheckRunID, changed, gotRevision, revision, after.ChecksByApp, after.Hash(), before.Hash())
			}
		})
	}
	for _, row := range []struct {
		name, app           string
		foreign, own, final contracts.CIObservation
	}{
		{checknames.MergeWindowCheck, windowApp,
			windowRun(6, "success", "2026-11-22T00:08:00Z", foreignApp),
			windowRun(5, "", "2026-11-22T00:07:00Z", windowApp),
			windowRun(5, "success", "2026-11-22T00:09:00Z", windowApp)},
		{checknames.MergeBotCheck, botApp,
			botRun(4, "success", "2026-11-22T00:08:00Z", foreignApp),
			botRun(3, "", "2026-11-22T00:07:00Z", botApp),
			botRun(3, "success", "2026-11-22T00:09:00Z", botApp)},
	} {
		row.own.Status = "in_progress"
		t.Run("the "+row.name+" App's run Dispatch wrote first under another App's newer run", func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := standingFake()
			s := openStore(t, conn, WithClock(stampsOn(t, fake)), WithMergeWindowApp(windowApp), WithMergeBotApp(botApp))
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			write := func(run contracts.CIObservation) {
				t.Helper()
				if _, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil {
					t.Fatalf("write Dispatch's read of run %d: %v", run.CheckRunID, err)
				}
			}
			write(recordRunsCheck("build", 50, "completed", "success", "2026-11-22T00:05:00Z"))
			write(row.foreign)
			alone, _ := recordRunsStored(t, s)
			write(row.own)
			written, _ := recordRunsStored(t, s)
			if got := written.ChecksByApp[row.name][row.app]; got.CheckRunID != checkRunID(row.own.CheckRunID) {
				t.Fatalf("Dispatch's write left App %s's run of %s as %+v, want run %d among the per-App runs", row.app, row.name, got, row.own.CheckRunID)
			}
			settled, revision := settleRecordRunsHead(t, s, fake)
			fake.Advance(time.Second)
			if _, err := s.Record(t.Context(), row.final); err != nil {
				t.Fatalf("record run %d's completion: %v", row.final.CheckRunID, err)
			}
			st, again := recordRunsStored(t, s)
			if run, held := st.ChecksByApp[row.name][row.app]; held || st.Hash() != alone.Hash() {
				t.Fatalf("after the listener's completion of run %d, App %s's run of %s among the per-App runs is %+v (held %t) and the snapshot %s; want none and the snapshot %s of the record before Dispatch wrote the run",
					row.final.CheckRunID, row.app, row.name, run, held, st.Hash(), alone.Hash())
			}
			if again <= revision || st.SettledEmitted || st.SettledHash != "" || st.Generation != settled.Generation+1 || st.LastEventAt != fake.Now().UnixMilli() {
				t.Fatalf("the listener's completion of run %d did not re-arm the settled head: before %+v, after %+v", row.final.CheckRunID, settled, st)
			}
		})
	}
}

const botApp = "5341240"

func botRun(id uint64, conclusion, observedAt, app string) contracts.CIObservation {
	run := recordRunsCheck(checknames.MergeBotCheck, id, "completed", conclusion, observedAt)
	run.AppID = app
	return run
}

func (h *windowHead) botMarkLines(t *testing.T) []map[string]any {
	t.Helper()
	var marked []map[string]any
	for _, line := range logtest.JSONLines(t, h.logs.String()) {
		if line["msg"] == mergeBotRunMarked {
			marked = append(marked, line)
		}
	}
	return marked
}

func storedChecksWire(t *testing.T, s *Store) map[string]map[string]any {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyRecordKey)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var record struct {
		Checks map[string]map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	return record.Checks
}

// If this test fails because it is brittle, delete it.
func TestCIStoreMarksTheMergeBotRun(t *testing.T) {
	t.Parallel()
	t.Run("pending", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		bot := botRun(4, "failure", "2026-11-22T00:08:00Z", botApp)
		h.observe(t, bot)
		h.requireClaimStands(t, h.claimed, h.request, "the merge bot's run")
		st, _ := recordRunsStored(t, h.s)
		if check := st.Checks[checknames.MergeBotCheck]; !check.MergeBot || check.MergeWindow || st.Hash() != h.claimed.Hash() {
			t.Fatalf("the merge bot's run is held as %+v under snapshot %s; want it marked the bot's and out of the claim's snapshot %s", check, st.Hash(), h.claimed.Hash())
		}
		if wire := storedChecksWire(t, h.s)[checknames.MergeBotCheck]; wire["merge_bot"] != true || wire["merge_window"] != nil {
			t.Fatalf("the bucket holds the merge bot's run as %v; want merge_bot true and no merge_window", wire)
		}
		marked := h.botMarkLines(t)
		if len(marked) != 1 || marked[0]["owner"] != recordRunsOwner || marked[0]["repo"] != recordRunsRepo || marked[0]["number"] != recordRunsNumber ||
			marked[0]["sha"] != recordRunsSHA || marked[0]["check_run_id"] != float64(bot.CheckRunID) {
			t.Fatalf("the listener logged %v; want one %q line naming the head %s and run %d", marked, mergeBotRunMarked, recordRunsSHA, bot.CheckRunID)
		}

		h.answer(t, h.request, h.ciOK, h.window, bot)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("Dispatch's answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
		}
		if st, _ := recordRunsStored(t, h.s); !st.Checks[checknames.MergeBotCheck].MergeBot {
			t.Fatalf("after Dispatch wrote the run back the record holds %+v; want the bot's mark kept", st.Checks[checknames.MergeBotCheck])
		}
		if marked := h.botMarkLines(t); len(marked) != 1 {
			t.Fatalf("the listener logged %d %q lines in all, want 1: the run was marked once", len(marked), mergeBotRunMarked)
		}
	})

	t.Run("settled", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		h.answer(t, h.request, h.ciOK, h.window)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
		}
		settled, _ := recordRunsStored(t, h.s)
		h.observe(t, botRun(4, "success", "2026-11-22T00:08:00Z", botApp))
		h.pass()
		h.fake.Advance(verifyTimeout)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the merge bot's run on the settled head published %d settlements in all, want 1", h.pub.count())
		}
		if st, _ := recordRunsStored(t, h.s); !st.SettledEmitted || st.Generation != settled.Generation || st.SettledHash != settled.SettledHash || st.SettledHash == "" {
			t.Fatalf("after the merge bot's run the record is settled %v at generation %d with verified snapshot %q; want it settled at %d with %q", st.SettledEmitted, st.Generation, st.SettledHash, settled.Generation, settled.SettledHash)
		}
		if revision, held := heldRequest(t, h.s); held {
			t.Fatalf("the merge bot's run wrote a verify request at %d, want none", revision)
		}
	})

	t.Run("second-run", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		h.observe(t, botRun(4, "failure", "2026-11-22T00:08:00Z", botApp))
		running := recordRunsCheck(checknames.MergeBotCheck, 5, "in_progress", "", "2026-11-22T00:09:00Z")
		running.AppID = botApp
		h.observe(t, running)
		h.requireClaimStands(t, h.claimed, h.request, "the merge bot's second run")
		st, _ := recordRunsStored(t, h.s)
		if check := st.Checks[checknames.MergeBotCheck]; uint64(check.CheckRunID) != running.CheckRunID || !check.MergeBot || st.Hash() != h.claimed.Hash() {
			t.Fatalf("after the bot's second run the record holds %+v under snapshot %s; want run %d marked and the claim's snapshot %s", check, st.Hash(), running.CheckRunID, h.claimed.Hash())
		}
		if marked := h.botMarkLines(t); len(marked) != 2 {
			t.Fatalf("the listener logged %d %q lines after two runs, want 2: %v", len(marked), mergeBotRunMarked, marked)
		}
		finished := botRun(5, "success", "2026-11-22T00:10:00Z", botApp)
		if _, err := h.s.Record(context.Background(), finished); err != nil {
			t.Fatalf("record run %d again: %v", finished.CheckRunID, err)
		}
		waitHeadCached(t, func(st State) bool { return st.Checks[checknames.MergeBotCheck].Status == "completed" }, h.s)
		h.requireClaimStands(t, h.claimed, h.request, "the bot's second run observed again")
		st, _ = recordRunsStored(t, h.s)
		if check := st.Checks[checknames.MergeBotCheck]; !check.MergeBot || check.Conclusion != "success" {
			t.Fatalf("after run %d finished the record holds %+v; want it finished and still marked", finished.CheckRunID, check)
		}
		if marked := h.botMarkLines(t); len(marked) != 2 {
			t.Fatalf("the listener logged %d %q lines after run %d was observed again, want 2: %v", len(marked), mergeBotRunMarked, finished.CheckRunID, marked)
		}
	})

	t.Run("in-place-of-unmarked", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		foreign := botRun(4, "success", "2026-11-22T00:07:00Z", foreignApp)
		h.observe(t, foreign)
		h.answer(t, h.request, h.ciOK, h.window, foreign)
		h.pass()
		h.pass()
		renewed := asked(t, h.z)
		h.answer(t, renewed, h.ciOK, h.window, foreign)
		h.pass()
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the head holding App %s's merge-bot run published %d settlements, want 1", foreignApp, h.pub.count())
		}
		settled, _ := recordRunsStored(t, h.s)
		if !settled.SettledEmitted || settled.SettledHash == "" || settled.Checks[checknames.MergeBotCheck].MergeBot {
			t.Fatalf("the record before the bot's run is %+v; want it settled and verified with App %s's merge-bot run unmarked", settled, foreignApp)
		}
		own := botRun(5, "success", "2026-11-22T00:09:00Z", botApp)
		h.observe(t, own)
		st, _ := recordRunsStored(t, h.s)
		if !st.Checks[checknames.MergeBotCheck].MergeBot || st.Hash() == settled.Hash() {
			t.Fatalf("the bot's run is held as %+v under snapshot %s (settled %s); want it marked and the snapshot moved", st.Checks[checknames.MergeBotCheck], st.Hash(), settled.Hash())
		}
		if st.SettledEmitted || st.SettledHash != "" {
			t.Fatalf("after the snapshot moved the record is settled %v with verified snapshot %q; want it re-armed, with no verified snapshot", st.SettledEmitted, st.SettledHash)
		}
	})

	t.Run("foreign-App", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		h.observe(t, botRun(4, "success", "2026-11-22T00:08:00Z", foreignApp))
		if st, _ := recordRunsStored(t, h.s); st.Generation == h.claimed.Generation || st.Checks[checknames.MergeBotCheck].MergeBot {
			t.Fatalf("after App %s's merge-bot run the record holds generation %d (the claim's %d) and the run %+v; want the claim taken away and the run not the bot's",
				foreignApp, st.Generation, h.claimed.Generation, st.Checks[checknames.MergeBotCheck])
		}
		if marked := h.botMarkLines(t); len(marked) != 0 {
			t.Fatalf("the listener logged %v for App %s's run, want no %q line", marked, foreignApp, mergeBotRunMarked)
		}
	})

	t.Run("unset", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.observe(t, botRun(4, "success", "2026-11-22T00:08:00Z", botApp))
		if st, _ := recordRunsStored(t, h.s); st.Generation == h.claimed.Generation || st.Checks[checknames.MergeBotCheck].MergeBot {
			t.Fatalf("with no bot App the record holds generation %d (the claim's %d) and the run %+v; want the claim taken away and the run not the bot's",
				st.Generation, h.claimed.Generation, st.Checks[checknames.MergeBotCheck])
		}
	})
}

func TestARunNamingItsAppAgainLeavesTheClaimInPlace(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
	request := asked(t, z)
	claimed, _ := recordRunsStored(t, s)

	read := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	read.AppID = "15368"
	if changed, err := writer.RecordRuns(context.Background(), []contracts.CIObservation{read}); err != nil || !changed {
		t.Fatalf("Dispatch's read naming the run's App = changed %v, %v; want the App written", changed, err)
	}
	if st, _ := recordRunsStored(t, s); st.Checks["ci-ok"].AppID != read.AppID || st.Generation != claimed.Generation || st.Claim == nil || st.Claim.Generation != claimed.Generation {
		t.Fatalf("after the read the record holds generation %d, claim %+v and run %+v; want the claim of generation %d and the run's App %s",
			st.Generation, st.Claim, st.Checks["ci-ok"], claimed.Generation, read.AppID)
	}
	answer(t, writer, request, s)
	z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
	if pub.count() != 1 {
		t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", request, pub.count())
	}
}

func (h *windowHead) requireClaimStands(t *testing.T, claimed State, request uint64, after string) {
	t.Helper()
	st, _ := recordRunsStored(t, h.s)
	wait, waits := waiting(h.z)
	stored, inBucket := heldRequest(t, h.s)
	if st.Generation != claimed.Generation || st.Claim == nil || *st.Claim != *claimed.Claim ||
		!waits || wait.generation != claimed.Generation || wait.requested != request || !inBucket || stored != request {
		t.Fatalf("after %s the record holds generation %d and claim %+v, the loop wait %+v (held %v) and the bucket the request at %d (held %v); want generation %d, claim %+v and its one request at %d",
			after, st.Generation, st.Claim, wait, waits, stored, inBucket, claimed.Generation, *claimed.Claim, request)
	}
}

func TestAMarkAloneTakesNoClaimAndSettlesOnce(t *testing.T) {
	t.Parallel()
	key := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	mine := windowRun(301, "success", "2026-11-22T00:03:00Z", windowApp)
	for _, when := range []string{"while the claim waits on its answer", "during the publication", "after the settlement"} {
		t.Run(when, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			fake := verifyFake()
			h := &windowHead{
				s:      openStore(t, conn, WithTTL(time.Hour), WithVerify(true), WithClock(stampsOn(t, fake)), WithMergeWindowApp(windowApp)),
				writer: dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)), WithWriterMergeApps(windowApp, "")),
				pub:    &recPub{},
				fake:   fake,
				ciOK:   recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"),
			}
			listing := HeadListing{Runs: []contracts.CIObservation{h.ciOK, mine, windowRun(400, "success", "2026-11-22T00:04:00Z", foreignApp)}}
			if _, err := h.s.Record(t.Context(), h.ciOK); err != nil {
				t.Fatal(err)
			}
			if _, err := h.writer.RecordHeadRuns(t.Context(), contracts.CIHead{Owner: key.owner, Repo: key.repo, Number: key.number, SHA: key.sha}, listing); err != nil {
				t.Fatal(err)
			}
			awaitRowAtStored(t, h.s, key)
			h.z = testSummarizer(h.s, 0)
			h.pass()
			h.request = asked(t, h.z)
			h.claimed, _ = recordRunsStored(t, h.s)
			mark := func() {
				if _, err := h.s.Record(t.Context(), mine); err != nil {
					t.Fatal(err)
				}
				awaitRowAtStored(t, h.s, key)
				if st, _ := recordRunsStored(t, h.s); len(st.Runs["merge-window"]) != 1 || !st.Runs["merge-window"][0].MergeWindow {
					t.Fatalf("the window's archived runs are %+v, want run 301 marked, or this case tests nothing", st.Runs["merge-window"])
				}
			}
			switch when {
			case "while the claim waits on its answer":
				mark()
				h.pass()
				h.requireClaimStands(t, h.claimed, h.request, "a mark alone")
			case "during the publication":
				h.pub.beforePublish = mark
			}
			answer(t, h.writer, h.request, h.s)
			awaitRowAtStored(t, h.s, key)
			h.pass()
			h.pass()
			if when == "after the settlement" {
				mark()
				h.pass()
			}
			awaitRowAtStored(t, h.s, key)
			h.pass()
			st, _ := recordRunsStored(t, h.s)
			if wait, waits := waiting(h.z); h.pub.count() != 1 || waits || !st.VerifiedSettlementStands() {
				t.Fatalf("a mark alone %s left %d settlements, a wait %+v (held %v) and a verified settlement that stands %t; want the one verified settlement and no wait", when, h.pub.count(), wait, waits, st.VerifiedSettlementStands())
			}
		})
	}
}

func dropMarks(t *testing.T, s *Store) {
	t.Helper()
	bucket, ctx := s.watcher.KV().WatchHandle(), testnats.Context(t)
	entry, err := bucket.Get(ctx, verifyRecordKey)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	var checks map[string]map[string]json.RawMessage
	if err := json.Unmarshal(record["checks"], &checks); err != nil {
		t.Fatalf("decode the record's checks: %v", err)
	}
	for _, check := range checks {
		delete(check, "app_id")
		delete(check, "merge_window")
	}
	if record["checks"], err = json.Marshal(checks); err != nil {
		t.Fatalf("encode the record's checks: %v", err)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	if _, err := bucket.Update(ctx, verifyRecordKey, raw, entry.Revision()); err != nil {
		t.Fatalf("write the record as a writer of an earlier release leaves it: %v", err)
	}
	waitHeadCached(t, func(st State) bool { return !st.Checks["merge-window"].MergeWindow }, s)
}

// If this test fails because it is brittle, delete it.
func TestAHeldRunKeepsItsMark(t *testing.T) {
	t.Parallel()
	t.Run("unmarked", func(t *testing.T) {
		h := claimWindowHead(t, "")
		if st, _ := recordRunsStored(t, h.s); st.Checks["merge-window"].MergeWindow {
			t.Fatalf("a listener given no merge window App marked the window's run: %+v", st.Checks["merge-window"])
		}
		changed, err := h.writer.RecordRuns(context.Background(), []contracts.CIObservation{h.ciOK, h.window})
		if err != nil {
			t.Fatalf("Dispatch's read of the runs the record holds: %v", err)
		}
		h.requireClaimStands(t, h.claimed, h.request, "Dispatch's read of the unmarked run")
		if changed {
			st, _ := recordRunsStored(t, h.s)
			t.Fatalf("Dispatch's read of the runs the record holds changed the record: %+v", st.Checks)
		}
		answer(t, h.writer, h.request, h.s)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
		}
	})

	t.Run("dropped", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		dropMarks(t, h.s)
		h.fake.Set(time.UnixMilli(h.claimed.Claim.ClaimedAt).Add(verifyClaimWindow + time.Minute))
		h.pass()
		h.pass()
		renewed := asked(t, h.z)
		retaken, _ := recordRunsStored(t, h.s)
		if renewed <= h.request || retaken.Claim == nil || retaken.Generation <= h.claimed.Generation ||
			retaken.Claim.Generation != retaken.Generation || retaken.Claim.Hash != retaken.Hash() || retaken.Hash() == h.claimed.Hash() {
			t.Fatalf("after the mark was dropped the loop asks at %d and the record holds generation %d, claim %+v and snapshot %s; want a claim of a generation past %d on a snapshot other than %s, asking past the old request at %d",
				renewed, retaken.Generation, retaken.Claim, retaken.Hash(), h.claimed.Generation, h.claimed.Hash(), h.request)
		}

		if changed, err := h.writer.RecordRuns(context.Background(), []contracts.CIObservation{h.ciOK, h.window}); err != nil || !changed {
			t.Fatalf("Dispatch's read naming the window run's App = changed %v, %v; want the App written", changed, err)
		}
		h.requireClaimStands(t, retaken, renewed, "Dispatch's read of the run that lost its mark")
		if st, _ := recordRunsStored(t, h.s); st.Checks["merge-window"].MergeWindow || st.Checks["merge-window"].AppID != windowApp {
			t.Fatalf("after Dispatch's read the record holds the window's run %+v; want its App %s and no mark", st.Checks["merge-window"], windowApp)
		}
		answer(t, h.writer, renewed, h.s)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the answer to the request %d of the claim on the moved snapshot published %d settlements, want 1", renewed, h.pub.count())
		}
	})
}

func TestAWindowRunFirstReadByDispatchRemainsOrdinary(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp)
	newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
	if changed, err := h.writer.RecordRuns(context.Background(), []contracts.CIObservation{h.ciOK, newer}); err != nil || !changed {
		t.Fatalf("Dispatch's read of an unseen window run = changed %v, %v; want the run written", changed, err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks["merge-window"].CheckRunID == 3 }, h.s)
	discovered, _ := recordRunsStored(t, h.s)
	if discovered.Checks["merge-window"].MergeWindow || discovered.Generation <= h.claimed.Generation || discovered.Hash() == h.claimed.Hash() {
		t.Fatalf("Dispatch's unseen run left generation %d, snapshot %s and run %+v; want an ordinary run on a changed generation and snapshot",
			discovered.Generation, discovered.Hash(), discovered.Checks["merge-window"])
	}
	h.observe(t, newer)
	repeated, _ := recordRunsStored(t, h.s)
	if repeated.Checks["merge-window"].MergeWindow || repeated.Generation != discovered.Generation || repeated.Hash() != discovered.Hash() {
		t.Fatalf("the same run's webhook changed its mark, generation or snapshot: before %+v, after %+v", discovered, repeated)
	}

	h.answer(t, h.request, h.ciOK, newer)
	h.pass()
	h.pass()
	renewed := asked(t, h.z)
	if renewed <= h.request || h.pub.count() != 0 {
		t.Fatalf("the old answer left request %d and %d settlements; want a request past %d and no settlement", renewed, h.pub.count(), h.request)
	}
	h.answer(t, renewed, h.ciOK, newer)
	h.pass()
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("the fresh answer published %d settlements, want 1", h.pub.count())
	}
	if got, want := h.settlement(t).CheckRuns, []CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success", AppID: 5341305}}; !slices.Equal(got, want) {
		t.Fatalf("the settlement names runs %+v, want %+v", got, want)
	}
}

func TestAnUnverifiedSettlementNeedsAVerifyRequestBeforeResettling(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	h := &windowHead{
		s:      openStore(t, conn, WithTTL(time.Hour), WithClock(stampsOn(t, fake)), WithMergeWindowApp(windowApp)),
		writer: dispatchWriter(t, conn),
		pub:    &recPub{},
		fake:   fake,
		ciOK:   recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"),
	}
	readyHead(t, h.s)
	h.z = testSummarizer(h.s, 0)
	h.pass()
	first, _ := recordRunsStored(t, h.s)
	if h.pub.count() != 1 || !first.SettledEmitted || first.SettledHash != "" {
		t.Fatalf("verify-off publication left %d settlements and record %+v; want one settlement with no verified snapshot", h.pub.count(), first)
	}
	if revision, held := heldRequest(t, h.s); held {
		t.Fatalf("verify-off publication wrote request %d, want none", revision)
	}

	h.s = openStore(t, conn, WithTTL(time.Hour), WithVerify(true), WithClock(stampsOn(t, fake)), WithMergeWindowApp(windowApp))
	waitHeadCached(t, func(st State) bool { return st.SettledEmitted }, h.s)
	h.z = testSummarizer(h.s, 0)
	h.window = windowRun(2, "success", "2026-11-22T00:08:00Z", windowApp)
	h.observe(t, h.window)
	rearmed, _ := recordRunsStored(t, h.s)
	if !rearmed.Checks["merge-window"].MergeWindow || rearmed.Hash() != first.Hash() || rearmed.SettledEmitted {
		t.Fatalf("the listener's window run left record %+v; want a marked run re-arming the same snapshot", rearmed)
	}
	h.pass()
	request := asked(t, h.z)
	claimed, _ := recordRunsStored(t, h.s)
	if claimed.Claim == nil || !claimed.Claim.Verify || claimed.SettledHash != "" || h.pub.count() != 1 {
		t.Fatalf("the verifying listener left claim %+v, snapshot %q and %d settlements; want a verify claim and no new settlement",
			claimed.Claim, claimed.SettledHash, h.pub.count())
	}
	h.fake.Advance(verifyTimeout)
	h.pass()
	if h.pub.count() != 1 || asked(t, h.z) != request || storedRequest(t, h.s) != request {
		t.Fatalf("an unanswered verify request published again or changed request %d: %d settlements", request, h.pub.count())
	}
	h.answer(t, request, h.ciOK, h.window)
	h.pass()
	h.pass()
	settled, _ := recordRunsStored(t, h.s)
	if h.pub.count() != 2 || !settled.SettledEmitted || settled.Claim != nil ||
		settled.SettledHash != first.Hash() || settled.EmittedCount != 2 {
		t.Fatalf("Dispatch's answer left %d settlements and record %+v; want the second settlement marked with its verified snapshot", h.pub.count(), settled)
	}
	if got, want := h.settlement(t).CheckRuns, []CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 2, Conclusion: "success", AppID: 5341305}}; !slices.Equal(got, want) {
		t.Fatalf("the verified settlement names runs %+v, want %+v", got, want)
	}
}

func TestAVerifiedSnapshotSurvivesRepeatedNoRequestResettlements(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp)
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	previous, _ := recordRunsStored(t, h.s)
	if h.pub.count() != 1 || previous.SettledHash != previous.Hash() {
		t.Fatalf("the first answer left %d settlements and verified snapshot %q; want one settlement of %s",
			h.pub.count(), previous.SettledHash, previous.Hash())
	}
	verified := previous.SettledHash
	for i, conclusion := range []string{"success", "failure", "success"} {
		run := windowRun(uint64(i+3), conclusion, fmt.Sprintf("2026-11-22T00:%02d:00Z", i+8), windowApp)
		h.observe(t, run)
		rearmed, _ := recordRunsStored(t, h.s)
		if rearmed.SettledEmitted || rearmed.SettledHash != verified || rearmed.Hash() != verified {
			t.Fatalf("window run %d lost the verified snapshot or failed to re-arm: %+v", run.CheckRunID, rearmed)
		}
		h.pass()
		h.pass()
		settled, _ := recordRunsStored(t, h.s)
		if h.pub.count() != i+2 || !settled.SettledEmitted || settled.Claim != nil ||
			settled.SettledHash != verified || settled.Generation <= previous.Generation || settled.EmittedCount != uint64(i+2) {
			t.Fatalf("window run %d left %d settlements and record %+v; want one new settlement retaining snapshot %s",
				run.CheckRunID, h.pub.count(), settled, verified)
		}
		if revision, held := heldRequest(t, h.s); held {
			t.Fatalf("window run %d wrote verify request %d, want none", run.CheckRunID, revision)
		}
		if wait, held := waiting(h.z); held {
			t.Fatalf("window run %d left verify wait %+v, want none", run.CheckRunID, wait)
		}
		if got, want := h.settlement(t).CheckRuns, []CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: run.CheckRunID, Conclusion: conclusion, AppID: 5341305}}; !slices.Equal(got, want) {
			t.Fatalf("window run %d's settlement names runs %+v, want %+v", run.CheckRunID, got, want)
		}
		previous = settled
	}
}

// If this test fails because it is brittle, delete it.
func TestNoRequestResettlementRefusesUnreadyRecords(t *testing.T) {
	t.Parallel()
	t.Run("overflowed", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.answer(t, h.request, h.ciOK, h.window)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the initial answer published %d settlements, want 1", h.pub.count())
		}

		h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		st, _ := recordRunsStored(t, h.s)
		now := h.fake.Now().UnixMilli()
		claimed, ok, err := h.s.ClaimSettlement(verifyRecordKey, st.Hash(), st.Generation, now, 0)
		if err != nil || !ok || claimed.Claim == nil || claimed.Claim.Verify {
			t.Fatalf("ClaimSettlement = ok=%v verify=%v err=%v; want a no-request resettlement claim", ok, claimed.Claim != nil && claimed.Claim.Verify, err)
		}

		runs := make([]contracts.CIObservation, 0, 200)
		for i := range 200 {
			name := fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i)
			runs = append(runs, recordRunsCheck(name, uint64(1000+i), "completed", "success", "2026-11-22T00:09:00Z"))
		}
		if _, err := h.writer.RecordRuns(context.Background(), runs); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("over-bound RecordRuns = %v, want bus.ErrTooLarge", err)
		}
		if overflowed, _ := recordRunsStored(t, h.s); !overflowed.Overflowed {
			t.Fatalf("the record is not marked Overflowed: %+v", overflowed)
		}

		h.z.publish(h.pub, logging.New("test"), verifyRecordKey, claimed.SHA, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, now)
		if h.pub.count() != 1 {
			t.Fatalf("no-request resettlement published an Overflowed record: %d settlements in all, want 1", h.pub.count())
		}
	})

	t.Run("in-progress-window-run", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.answer(t, h.request, h.ciOK, h.window)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the initial answer published %d settlements, want 1", h.pub.count())
		}

		h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		st, _ := recordRunsStored(t, h.s)
		now := h.fake.Now().UnixMilli()
		claimed, ok, err := h.s.ClaimSettlement(verifyRecordKey, st.Hash(), st.Generation, now, 0)
		if err != nil || !ok || claimed.Claim == nil || claimed.Claim.Verify {
			t.Fatalf("ClaimSettlement = ok=%v verify=%v err=%v; want a no-request resettlement claim", ok, claimed.Claim != nil && claimed.Claim.Verify, err)
		}

		inProg := recordRunsCheck("merge-window", 4, "in_progress", "", "2026-11-22T00:09:00Z")
		inProg.AppID = windowApp
		h.observe(t, inProg)

		h.z.publish(h.pub, logging.New("test"), verifyRecordKey, claimed.SHA, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, now)
		if h.pub.count() != 1 {
			t.Fatalf("no-request resettlement published a head with an in_progress merge-window run: %d settlements in all, want 1", h.pub.count())
		}
	})
}
