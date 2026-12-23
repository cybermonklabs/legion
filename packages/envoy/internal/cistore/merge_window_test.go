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

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// windowApp is the merge window's App given only to the listener (WithMergeWindowApp).
// foreignApp posts a run of the same name from another App.
const (
	windowApp  = "5341305"
	foreignApp = "5341306"
)

// windowRun is a finished run of recordRunsHead named merge-window, posted by app.
func windowRun(id uint64, conclusion, observedAt, app string) contracts.CIObservation {
	run := recordRunsCheck("merge-window", id, "completed", conclusion, observedAt)
	run.AppID = app
	return run
}

// windowHead is a head of recordRunsHead with a listener's store; ciOK is its succeeded ci-ok run
// 1. Only the listener's store may be given the merge window's App (WithMergeWindowApp). The store
// stamps on fake, each pass runs at a moment of it (stampFake), and the store logs into logs.
type windowHead struct {
	s       *Store
	z       *summarizer
	pub     *recPub
	fake    *clocktest.Fake
	logs    *logtest.Buffer
	ciOK    contracts.CIObservation
	window  contracts.CIObservation
	claimed State
}

// claimHead claims recordRunsHead's record through s at fake's moment, as the summary loop does
// before it publishes a settlement (ClaimSettlement), and answers the record as the bucket then
// holds it.
func claimHead(t *testing.T, s *Store, fake *clocktest.Fake) State {
	t.Helper()
	recorded, _ := recordRunsStored(t, s)
	if _, ok, err := s.ClaimSettlement(recordRunsKey, recorded.Hash(), recorded.Generation, fake.Now().UnixMilli(), 0); err != nil || !ok {
		t.Fatalf("claim the head at generation %d: claimed %v, %v", recorded.Generation, ok, err)
	}
	claimed, _ := recordRunsStored(t, s)
	return claimed
}

// claimWindowHead records the head's two runs through a listener's store given listenerApp as the
// merge window's App, none where it is empty, and options after it, and claims the head as the
// summary loop does (claimHead). The claim stands until the test publishes it (publishClaim).
func claimWindowHead(t *testing.T, listenerApp string, options ...Option) *windowHead {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := stampFake()
	logs := &logtest.Buffer{}
	listener := append([]Option{WithTTL(time.Hour), WithClock(stampsOn(t, fake)), WithMergeWindowApp(listenerApp)}, options...)
	h := &windowHead{
		s:      openStoreLogging(t, conn, logging.NewWithWriter("listener", logs), listener...),
		pub:    &recPub{},
		fake:   fake,
		logs:   logs,
		ciOK:   recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"),
		window: windowRun(2, "failure", "2026-11-22T00:06:00Z", windowApp),
	}
	for _, run := range []contracts.CIObservation{h.ciOK, h.window} {
		if err := h.s.Record(context.Background(), run); err != nil {
			t.Fatalf("record %s: %v", run.CheckName, err)
		}
	}
	waitCacheChecks(t, h.s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
	h.z = testSummarizer(h.s, 0)
	h.claimed = claimHead(t, h.s, h.fake)
	if h.claimed.Claim == nil || h.claimed.Claim.Generation != h.claimed.Generation {
		t.Fatalf("the claim left the record %+v, want a claim of its generation", h.claimed)
	}
	if h.pub.count() != 0 {
		t.Fatalf("published %d settlements before the claim's publication", h.pub.count())
	}
	return h
}

// pass runs one summary pass at the fake's moment.
func (h *windowHead) pass() {
	h.z.pass(h.pub, logging.New("test"), h.fake.Now().UnixMilli())
}

// observe records run through the listener's store, as its webhook does, and waits until the
// store's cache holds the record with it.
func (h *windowHead) observe(t *testing.T, run contracts.CIObservation) {
	t.Helper()
	if err := h.s.Record(context.Background(), run); err != nil {
		t.Fatalf("record %s run %d: %v", run.CheckName, run.CheckRunID, err)
	}
	waitHeadCached(t, func(st State) bool { return uint64(st.Checks[run.CheckName].CheckRunID) == run.CheckRunID }, h.s)
}

// publishClaim writes runs, each a run the record holds, into the head's record again
// (recordRuns), so a row shows such a write changes nothing, its marks included, and then publishes
// the settlement of claimed's claim as the summary loop does once it holds the claim (publish). It
// fails t where the runs changed the record, which here holds every run GitHub has.
func (h *windowHead) publishClaim(t *testing.T, claimed State, runs ...contracts.CIObservation) {
	t.Helper()
	changed, err := h.s.recordRuns(context.Background(), runs)
	if err != nil {
		t.Fatalf("write the runs the record holds: %v", err)
	}
	if changed {
		stored, _ := recordRunsStored(t, h.s)
		t.Fatalf("writing the runs the record holds changed it: %+v", stored.Checks)
	}
	h.z.publish(h.pub, logging.New("test"), recordRunsKey, recordRunsSHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ClaimedAt)
}

// settlement is the summary of the settlement pub published last.
func (h *windowHead) settlement(t *testing.T) Summary {
	t.Helper()
	var sum Summary
	if err := json.Unmarshal([]byte(h.pub.last().Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	return sum
}

// The merge window posts a `merge-window` check run on a head whenever its verdict on the head
// changes, and the run its App posts is written into the head's record as the window's own. A
// claimed head keeps its claim when such a run lands (pending), and the claim's publication names
// the window's newest run. Any other run takes the claim away, so the claim publishes nothing: a
// CI run of another name (CI-run), and a run named merge-window from another App (foreign-App),
// which the name alone does not make the window's. On a head already settled, the window's new
// run settles it again, naming the run (settled).
func TestAMergeWindowRunLeavesTheClaimInPlace(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
		h.observe(t, newer)
		if st, _ := recordRunsStored(t, h.s); st.Claim == nil || st.Claim.Generation != h.claimed.Generation || st.Generation != h.claimed.Generation || st.Hash() != h.claimed.Hash() {
			t.Fatalf("after the window's run the record holds generation %d, claim %+v and snapshot %s; want the claim of generation %d and its snapshot %s",
				st.Generation, st.Claim, st.Hash(), h.claimed.Generation, h.claimed.Hash())
		}

		h.publishClaim(t, h.claimed, h.ciOK, newer)
		if h.pub.count() != 1 {
			t.Fatalf("the claim's publication published %d settlements, want 1", h.pub.count())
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

		h.publishClaim(t, h.claimed, h.ciOK, h.window, lint)
		if h.pub.count() != 0 {
			t.Fatalf("the publication of a claim the lint run took away published %d settlements", h.pub.count())
		}
	})

	t.Run("settled", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.publishClaim(t, h.claimed, h.ciOK, h.window)
		if h.pub.count() != 1 {
			t.Fatalf("the claim's publication published %d settlements, want 1", h.pub.count())
		}
		first := h.settlement(t)
		if first.Failed.Count != 1 || !slices.Equal(first.Failed.Checks, []string{"merge-window"}) {
			t.Fatalf("the first settlement's failed group is %+v, want the window's failed run", first.Failed)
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
	})

	t.Run("foreign-App", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		foreign := windowRun(3, "success", "2026-11-22T00:08:00Z", foreignApp)
		h.observe(t, foreign)
		if st, _ := recordRunsStored(t, h.s); st.Generation == h.claimed.Generation || st.Checks["merge-window"].MergeWindow {
			t.Fatalf("after App %s's merge-window run the record holds generation %d (the claim's %d) and the run %+v; want the claim taken away and the run not the window's",
				foreignApp, st.Generation, h.claimed.Generation, st.Checks["merge-window"])
		}

		h.publishClaim(t, h.claimed, h.ciOK, foreign)
		if h.pub.count() != 0 {
			t.Fatalf("the publication of a claim App %s's merge-window run took away published %d settlements", foreignApp, h.pub.count())
		}
	})
}

// An older run of the merge window's App, written again after a newer run of that App, is neither
// kept beside the name's own run (State.ChecksByApp) nor a change of the record, and the App's next
// run takes no claim away.
func TestAnOlderRunOfTheMarkedAppIsNotRetained(t *testing.T) {
	h := claimWindowHead(t, windowApp)
	h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
	before, revision := recordRunsStored(t, h.s)
	changed, err := h.s.recordRuns(t.Context(), []contracts.CIObservation{h.window})
	if err != nil {
		t.Fatal(err)
	}
	after, gotRevision := recordRunsStored(t, h.s)
	if changed || gotRevision != revision || len(after.ChecksByApp) != 0 {
		t.Errorf("the older run written again: changed=%t, revision=%d (was %d), secondary App runs=%+v",
			changed, gotRevision, revision, after.ChecksByApp)
	}
	h.observe(t, windowRun(4, "success", "2026-11-22T00:09:00Z", windowApp))
	h.requireClaimStands(t, before, "the older run written again and the next own run")
}

// botApp is the merge bot's App given only to the listener (WithMergeBotApp).
const botApp = "5341240"

// botRun is a finished run of recordRunsHead named merge-bot, posted by app.
func botRun(id uint64, conclusion, observedAt, app string) contracts.CIObservation {
	run := recordRunsCheck(checknames.MergeBotCheck, id, "completed", conclusion, observedAt)
	run.AppID = app
	return run
}

// botMarkLines is every mergeBotRunMarked line the listener's store logged.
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

// storedChecksWire is each check of recordRunsHead's record as the bucket holds its JSON, by name.
func storedChecksWire(t *testing.T, s *Store) map[string]map[string]any {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), recordRunsKey)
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

// The merge bot posts a `merge-bot` check run on a head only after the head's group passed, and a
// group takes only approved heads, so the run waits on the review it would gate. The run the App
// named by WithMergeBotApp posts is written into the head's record marked the bot's (merge_bot),
// and the listener logs mergeBotRunMarked with the head and the run's id. The snapshot leaves the
// run out and the run re-arms nothing: a claimed head keeps its claim, a write of the same run
// keeps its mark, and the claim's publication publishes one settlement (pending); a settled head
// publishes no settlement again (settled). A later bot run in place of a marked one, as the bot
// posts one for each staging, is marked and leaves the claim in place too, and each run is logged
// once however often it is observed (second-run). The bot's run in place of an unmarked run of its
// name, which the snapshot held, moves the snapshot, so it re-arms a settled head as any such
// change does (in-place-of-unmarked). A run of that name from another App (foreign-App), and every
// run where the listener names no bot App (unset), is a CI run of the head: it takes the claim
// away and carries no mark.
func TestCIStoreMarksTheMergeBotRun(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		bot := botRun(4, "failure", "2026-11-22T00:08:00Z", botApp)
		h.observe(t, bot)
		h.requireClaimStands(t, h.claimed, "the merge bot's run")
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

		h.publishClaim(t, h.claimed, h.ciOK, h.window, bot)
		if h.pub.count() != 1 {
			t.Fatalf("the claim's publication published %d settlements, want 1", h.pub.count())
		}
		if st, _ := recordRunsStored(t, h.s); !st.Checks[checknames.MergeBotCheck].MergeBot {
			t.Fatalf("after the run was written again the record holds %+v; want the bot's mark kept", st.Checks[checknames.MergeBotCheck])
		}
		if marked := h.botMarkLines(t); len(marked) != 1 {
			t.Fatalf("the listener logged %d %q lines in all, want 1: the run was marked once", len(marked), mergeBotRunMarked)
		}
	})

	t.Run("settled", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		h.publishClaim(t, h.claimed, h.ciOK, h.window)
		if h.pub.count() != 1 {
			t.Fatalf("the claim's publication published %d settlements, want 1", h.pub.count())
		}
		settled, _ := recordRunsStored(t, h.s)
		h.observe(t, botRun(4, "success", "2026-11-22T00:08:00Z", botApp))
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the merge bot's run on the settled head published %d settlements in all, want 1", h.pub.count())
		}
		if st, _ := recordRunsStored(t, h.s); !st.SettledEmitted || st.Generation != settled.Generation {
			t.Fatalf("after the merge bot's run the record is settled %v at generation %d; want it settled at %d", st.SettledEmitted, st.Generation, settled.Generation)
		}
	})

	t.Run("second-run", func(t *testing.T) {
		h := claimWindowHead(t, windowApp, WithMergeBotApp(botApp))
		h.observe(t, botRun(4, "failure", "2026-11-22T00:08:00Z", botApp))
		running := recordRunsCheck(checknames.MergeBotCheck, 5, "in_progress", "", "2026-11-22T00:09:00Z")
		running.AppID = botApp
		h.observe(t, running)
		h.requireClaimStands(t, h.claimed, "the merge bot's second run")
		st, _ := recordRunsStored(t, h.s)
		if check := st.Checks[checknames.MergeBotCheck]; uint64(check.CheckRunID) != running.CheckRunID || !check.MergeBot || st.Hash() != h.claimed.Hash() {
			t.Fatalf("after the bot's second run the record holds %+v under snapshot %s; want run %d marked and the claim's snapshot %s", check, st.Hash(), running.CheckRunID, h.claimed.Hash())
		}
		if marked := h.botMarkLines(t); len(marked) != 2 {
			t.Fatalf("the listener logged %d %q lines after two runs, want 2: %v", len(marked), mergeBotRunMarked, marked)
		}
		finished := botRun(5, "success", "2026-11-22T00:10:00Z", botApp)
		if err := h.s.Record(context.Background(), finished); err != nil {
			t.Fatalf("record run %d again: %v", finished.CheckRunID, err)
		}
		waitHeadCached(t, func(st State) bool { return st.Checks[checknames.MergeBotCheck].Status == "completed" }, h.s)
		h.requireClaimStands(t, h.claimed, "the bot's second run observed again")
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
		h.publishClaim(t, h.claimed, h.ciOK, h.window, foreign)
		// The foreign App's run took the claim away: the first pass lets that claim go, and the
		// second claims the record again and publishes it.
		h.pass()
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the head holding App %s's merge-bot run published %d settlements, want 1", foreignApp, h.pub.count())
		}
		settled, _ := recordRunsStored(t, h.s)
		if !settled.SettledEmitted || settled.Checks[checknames.MergeBotCheck].MergeBot {
			t.Fatalf("the record before the bot's run is %+v; want it settled with App %s's merge-bot run unmarked", settled, foreignApp)
		}
		own := botRun(5, "success", "2026-11-22T00:09:00Z", botApp)
		h.observe(t, own)
		st, _ := recordRunsStored(t, h.s)
		if !st.Checks[checknames.MergeBotCheck].MergeBot || st.Hash() == settled.Hash() {
			t.Fatalf("the bot's run is held as %+v under snapshot %s (settled %s); want it marked and the snapshot moved", st.Checks[checknames.MergeBotCheck], st.Hash(), settled.Hash())
		}
		if st.SettledEmitted {
			t.Fatalf("after the snapshot moved the record is settled %v; want it re-armed", st.SettledEmitted)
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

// A record written before the record kept each run's App holds the head's run with none. A write
// of the same run naming its App, while the head is claimed, gives the record the App and leaves
// the claim and its generation in place, so the claim's publication publishes the head.
func TestARunNamingItsAppAgainLeavesTheClaimInPlace(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := stampFake()
	s := openStampingStore(t, conn, fake)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	claimed := claimHead(t, s, fake)

	read := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	read.AppID = "15368"
	if changed, err := s.recordRuns(context.Background(), []contracts.CIObservation{read}); err != nil || !changed {
		t.Fatalf("the write naming the run's App = changed %v, %v; want the App written", changed, err)
	}
	if st, _ := recordRunsStored(t, s); st.Checks["ci-ok"].AppID != read.AppID || st.Generation != claimed.Generation || st.Claim == nil || st.Claim.Generation != claimed.Generation {
		t.Fatalf("after the write the record holds generation %d, claim %+v and run %+v; want the claim of generation %d and the run's App %s",
			st.Generation, st.Claim, st.Checks["ci-ok"], claimed.Generation, read.AppID)
	}
	z.publish(pub, logging.New("test"), recordRunsKey, recordRunsSHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ClaimedAt)
	if pub.count() != 1 {
		t.Fatalf("the claim's publication published %d settlements, want 1", pub.count())
	}
}

// requireClaimStands fails t unless the record still carries claimed's claim, at claimed's
// generation: the write just made, named by after, took nothing away.
func (h *windowHead) requireClaimStands(t *testing.T, claimed State, after string) {
	t.Helper()
	st, _ := recordRunsStored(t, h.s)
	if st.Generation != claimed.Generation || st.Claim == nil || *st.Claim != *claimed.Claim {
		t.Fatalf("after %s the record holds generation %d and claim %+v; want generation %d and claim %+v",
			after, st.Generation, st.Claim, claimed.Generation, *claimed.Claim)
	}
}

// dropMarks rewrites recordRunsHead's record as a writer of an earlier release leaves it, which
// knows neither a run's App nor the merge window's mark: each check loses its app_id and
// merge_window, and nothing else of the record changes, its Generation and claim included. It
// writes through the bucket's jetstream handle at the revision it read, and waits until s's cache
// holds the record with no run of the window's.
func dropMarks(t *testing.T, s *Store) {
	t.Helper()
	bucket, ctx := s.watcher.KV().WatchHandle(), testnats.Context(t)
	entry, err := bucket.Get(ctx, recordRunsKey)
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
	if _, err := bucket.Update(ctx, recordRunsKey, raw, entry.Revision()); err != nil {
		t.Fatalf("write the record as a writer of an earlier release leaves it: %v", err)
	}
	waitHeadCached(t, func(st State) bool { return !st.Checks["merge-window"].MergeWindow }, s)
}

// Every write of the same CheckRunID keeps the stored merge-window mark, even when it is absent.
// A write of the runs keeps an unmarked run first written by an unconfigured listener (unmarked).
// If an earlier-release writer drops a mark, the snapshot moves under the held claim.
// Once the pass lets the run-out claim go, the next claim is on that changed snapshot.
// A write restores the run's App without restoring its mark, and the claim's publication settles (dropped).
func TestAHeldRunKeepsItsMark(t *testing.T) {
	t.Run("unmarked", func(t *testing.T) {
		h := claimWindowHead(t, "")
		if st, _ := recordRunsStored(t, h.s); st.Checks["merge-window"].MergeWindow {
			t.Fatalf("a listener given no merge window App marked the window's run: %+v", st.Checks["merge-window"])
		}
		changed, err := h.s.recordRuns(context.Background(), []contracts.CIObservation{h.ciOK, h.window})
		if err != nil {
			t.Fatalf("write the runs the record holds: %v", err)
		}
		h.requireClaimStands(t, h.claimed, "the write of the unmarked run")
		if changed {
			st, _ := recordRunsStored(t, h.s)
			t.Fatalf("writing the runs the record holds changed the record: %+v", st.Checks)
		}
		h.publishClaim(t, h.claimed)
		if h.pub.count() != 1 {
			t.Fatalf("the claim's publication published %d settlements, want 1", h.pub.count())
		}
	})

	t.Run("dropped", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		dropMarks(t, h.s)
		h.fake.Set(time.UnixMilli(h.claimed.Claim.ClaimedAt).Add(claimWindow(0) + time.Minute))
		// The pass lets the run-out claim go, whose snapshot is gone; the claim after it is on the
		// record's moved snapshot.
		h.pass()
		retaken := claimHead(t, h.s, h.fake)
		if retaken.Claim == nil || retaken.Generation <= h.claimed.Generation ||
			retaken.Claim.Generation != retaken.Generation || retaken.Claim.Hash != retaken.Hash() || retaken.Hash() == h.claimed.Hash() {
			t.Fatalf("after the mark was dropped the record holds generation %d, claim %+v and snapshot %s; want a claim of a generation past %d on a snapshot other than %s",
				retaken.Generation, retaken.Claim, retaken.Hash(), h.claimed.Generation, h.claimed.Hash())
		}

		if changed, err := h.s.recordRuns(context.Background(), []contracts.CIObservation{h.ciOK, h.window}); err != nil || !changed {
			t.Fatalf("the write naming the window run's App = changed %v, %v; want the App written", changed, err)
		}
		h.requireClaimStands(t, retaken, "the write of the run that lost its mark")
		if st, _ := recordRunsStored(t, h.s); st.Checks["merge-window"].MergeWindow || st.Checks["merge-window"].AppID != windowApp {
			t.Fatalf("after the write the record holds the window's run %+v; want its App %s and no mark", st.Checks["merge-window"], windowApp)
		}
		h.publishClaim(t, retaken)
		if h.pub.count() != 1 {
			t.Fatalf("the publication of the claim on the moved snapshot published %d settlements, want 1", h.pub.count())
		}
	})
}

// A head settled again, after a run of the merge window's own re-armed it, is published only where
// ClaimStillHeld finds the record ready (SettlementReady), as every publication is: an overflow or
// an in-progress merge-window run after the claim refuses publication rather than announcing an
// incomplete or unconcluded head. Neither moves the snapshot or the generation, so the claim alone
// would still authorize it.
func TestASettlementAfterAWindowRunRefusesAnUnreadyRecord(t *testing.T) {
	t.Run("overflowed", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.publishClaim(t, h.claimed, h.ciOK, h.window)
		if h.pub.count() != 1 {
			t.Fatalf("the initial publication published %d settlements, want 1", h.pub.count())
		}

		h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		st, _ := recordRunsStored(t, h.s)
		now := h.fake.Now().UnixMilli()
		claimed, ok, err := h.s.ClaimSettlement(recordRunsKey, st.Hash(), st.Generation, now, 0)
		if err != nil || !ok || claimed.Claim == nil {
			t.Fatalf("ClaimSettlement = ok=%v claim=%+v err=%v; want a claim of the re-armed head", ok, claimed.Claim, err)
		}

		runs := make([]contracts.CIObservation, 0, 200)
		for i := range 200 {
			name := fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i)
			runs = append(runs, recordRunsCheck(name, uint64(1000+i), "completed", "success", "2026-11-22T00:09:00Z"))
		}
		if _, err := h.s.recordRuns(context.Background(), runs); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("over-bound recordRuns = %v, want bus.ErrTooLarge", err)
		}
		if overflowed, _ := recordRunsStored(t, h.s); !overflowed.Overflowed {
			t.Fatalf("the record is not marked Overflowed: %+v", overflowed)
		}

		h.z.publish(h.pub, logging.New("test"), recordRunsKey, claimed.SHA, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt)
		if h.pub.count() != 1 {
			t.Fatalf("the resettlement published an Overflowed record: %d settlements in all, want 1", h.pub.count())
		}
	})

	t.Run("in-progress-window-run", func(t *testing.T) {
		h := claimWindowHead(t, windowApp)
		h.publishClaim(t, h.claimed, h.ciOK, h.window)
		if h.pub.count() != 1 {
			t.Fatalf("the initial publication published %d settlements, want 1", h.pub.count())
		}

		h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		st, _ := recordRunsStored(t, h.s)
		now := h.fake.Now().UnixMilli()
		claimed, ok, err := h.s.ClaimSettlement(recordRunsKey, st.Hash(), st.Generation, now, 0)
		if err != nil || !ok || claimed.Claim == nil {
			t.Fatalf("ClaimSettlement = ok=%v claim=%+v err=%v; want a claim of the re-armed head", ok, claimed.Claim, err)
		}

		inProg := recordRunsCheck("merge-window", 4, "in_progress", "", "2026-11-22T00:09:00Z")
		inProg.AppID = windowApp
		h.observe(t, inProg)

		h.z.publish(h.pub, logging.New("test"), recordRunsKey, claimed.SHA, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt)
		if h.pub.count() != 1 {
			t.Fatalf("the resettlement published a head with an in_progress merge-window run: %d settlements in all, want 1", h.pub.count())
		}
	})
}
