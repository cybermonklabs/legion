package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type ownerRig struct {
	db      *store.Pool
	fault   *testdb.CommitFault
	run     func(t *testing.T) error
	changed func(t *testing.T) bool
	work    func(t *testing.T) map[string]int
}

type ownerFamily struct {
	name    string
	match   string
	retried bool
	open    func(t *testing.T) *ownerRig
	unknown func(t *testing.T)
}

func ownerFamilies() []ownerFamily {
	return []ownerFamily{
		{name: "backfill fill", match: "update issues set repo =", retried: true, open: backfillOwner("fill")},
		{name: "backfill name", match: "update issues set github_repo =", retried: true, open: backfillOwner("name")},
		{name: "refresher backfill", match: "update issues set repo =", retried: true, open: backfillLaterOwner, unknown: backfillLaterUnknown},
		{name: "rename write", match: renameDeleteMatch, retried: true, open: renameWriteOwner, unknown: renameWriteUnknown},
		{name: "boot holds", match: "insert into claim_sessions", retried: true, open: bootHoldsOwner},
		{name: "unowned release", match: "insert into issue_releases", retried: true, open: unownedReleaseOwner, unknown: unownedReleaseUnknown},
		{name: "release cancel", match: "delete from issue_releases", open: releaseCancelOwner, unknown: releaseCancelUnknown},
		{name: "left pod close", match: "insert into outbox", open: leftPodCloseOwner, unknown: leftPodCloseUnknown},
		{name: "news settle", match: newsSettleMatch, retried: true, open: newsSettleOwner, unknown: newsSettleUnknown},
	}
}

func TestAnOwnerWhoseCommitReplyIsLostKeepsItsSuccessWork(t *testing.T) {
	t.Parallel()
	for _, family := range ownerFamilies() {
		t.Run(family.name, func(t *testing.T) {
			t.Run("reply_lost", func(t *testing.T) {
				rig := family.open(t)
				replyLost(t, rig, family.match)
			})
			t.Run("rollback", func(t *testing.T) {
				rig := family.open(t)
				fired := rig.fault.Cut(family.match, testdb.CutBeforeCommit)
				err := rig.run(t)
				testdb.Met(t, fired)
				if err == nil {
					t.Errorf("the owner whose commit never landed = nil, want its failure")
				}
				if rig.changed(t) {
					t.Fatalf("the change of a commit that never landed is there")
				}
				wantWork(t, rig, 0, "after a commit that never landed")
				if err := rig.run(t); err != nil {
					t.Fatalf("the retry with no fault = %v, want nil", err)
				}
				if !rig.changed(t) {
					t.Fatalf("the retry with no fault made no change")
				}
				wantWork(t, rig, 1, "after the retry that made the change")
			})
			if family.retried {
				t.Run("duplicate_retry", func(t *testing.T) {
					rig := family.open(t)
					replyLost(t, rig, family.match)
					if err := rig.run(t); err != nil {
						t.Errorf("the retry after a committed write = %v, want nil", err)
					}
					if !rig.changed(t) {
						t.Fatalf("the change is gone after the retry")
					}
					wantWork(t, rig, 1, "committed and its retry succeeded, but")
				})
			}
			if family.unknown != nil {
				t.Run("unknown", family.unknown)
			}
		})
	}
}

func replyLost(t *testing.T, rig *ownerRig, match string) {
	t.Helper()
	fired := rig.fault.Cut(match, testdb.CutAfterCommit)
	err := rig.run(t)
	testdb.Met(t, fired)
	if err != nil {
		t.Errorf("the owner whose commit landed and whose reply was lost = %v, want nil", err)
	}
	if !rig.changed(t) {
		t.Fatalf("the commit whose reply was lost made no change: the cut came before the commit")
	}
	wantWork(t, rig, 1, "committed with its reply lost, but")
}

func wantWork(t *testing.T, rig *ownerRig, want int, when string) {
	t.Helper()
	counts := rig.work(t)
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		if counts[name] != want {
			t.Errorf("%s %s = %d, want %d", when, name, counts[name], want)
		}
	}
}

func count(logs *syncBuffer, phrase string) int {
	return strings.Count(logs.String(), phrase)
}

func debugLog() (*syncBuffer, *slog.Logger) {
	logs := &syncBuffer{}
	return logs, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func recordLaneWakes(w *workflowRuntime, issue string) func() int {
	return recordWakes(w, record.LaneKey{Issue: issue, Lane: record.LaneOf(record.OutboxKindSupervise)})[0]
}

func recordWakes(w *workflowRuntime, keys ...record.LaneKey) []func() int {
	lanes := make(map[record.LaneKey]*outboxLane, len(keys))
	landed := make([]func() int, len(keys))
	for i, key := range keys {
		lane := &outboxLane{key: key, wake: make(chan struct{}, 16)}
		lanes[key] = lane
		landed[i] = func() int { return len(lane.wake) }
	}
	w.outboxWake.Store(&outbox{running: true, lanes: lanes, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now})
	return landed
}

func backfillOwner(kind string) func(t *testing.T) *ownerRig {
	return func(t *testing.T) *ownerRig {
		direct, faulted, fault := faultedPools(t)
		ctx := context.Background()
		repo, branch := "", ""
		if kind == "name" {
			repo, branch = "acme/widgets", "main"
		}
		if _, err := direct.Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, default_branch)
			values ('LEGION-REVIEW', 'LEGION-REVIEW', 'LEGION', 'review', 'admitted', 1, 'in_progress', 'A', 1, $1, $2)`, repo, branch); err != nil {
			t.Fatalf("seed the record: %v", err)
		}
		github := newRepositoryGitHub(t, "main")
		github.fullName = "Acme/Widgets"
		named := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
		client := &listingDispatch{summaries: []dispatch.IssueSummary{{Key: "LEGION-REVIEW", ResolvedRepo: "acme/widgets"}}}
		logs, log := watchedLog()
		records := record.NewStore()
		state := t.TempDir()
		phrase := "legion workflow backfill filled"
		if kind == "name" {
			phrase = "legion workflow backfill named"
		}
		return &ownerRig{
			db:    direct,
			fault: fault,
			run: func(*testing.T) error {
				var err error
				if kind == "fill" {
					_, err = fillRepositories(ctx, repositoryBackfill{
						pool: faulted, records: records, client: client, project: "LEGION", stateDir: state, acts: ownActs{}, named: named, reads: productionRepositoryReads(), log: log,
					})
				} else {
					_, err = nameRepositories(ctx, faulted, records, "LEGION", named, ghrepo.Renames{}, productionRepositoryReads(), log)
				}
				return err
			},
			changed: func(t *testing.T) bool {
				var spelled string
				if err := direct.QueryRow(ctx, "select github_repo from issues where key = 'LEGION-REVIEW'").Scan(&spelled); err != nil {
					t.Fatalf("read the record: %v", err)
				}
				return spelled == "Acme/Widgets"
			},
			work: func(*testing.T) map[string]int { return map[string]int{"journal lines": count(logs, phrase)} },
		}
	}
}

func bootHoldsOwner(t *testing.T) *ownerRig {
	rig := newIdleRig(t)
	ctx := context.Background()
	if _, err := rig.pool.Exec(ctx, "delete from claim_sessions"); err != nil {
		t.Fatalf("stand for a boot before session-name holds: %v", err)
	}
	faulted, fault := faultedStoreOf(t, rig.st)
	logs, log := watchedLog()
	s := &supervision{supervisor: &supervisor{store: faulted}, plan: plan{project: "legion"}, log: log}
	held := func(t *testing.T) int {
		var names int
		if err := rig.pool.QueryRow(ctx, "select count(*) from claim_sessions").Scan(&names); err != nil {
			t.Fatalf("count the held names: %v", err)
		}
		return names
	}
	return &ownerRig{
		fault:   fault,
		run:     func(*testing.T) error { return s.holdRecordedSessions(ctx) },
		changed: func(t *testing.T) bool { return held(t) > 0 },
		work: func(t *testing.T) map[string]int {
			lines := 0
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, "held session names claims recorded") && strings.Contains(line, fmt.Sprintf("names=%d", held(t))) {
					lines++
				}
			}
			return map[string]int{"journal lines naming the names the insert added": lines}
		},
	}
}

func unownedReleaseOwner(t *testing.T) *ownerRig {
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	faulted, fault := faultedStoreOf(t, rig.st)
	rig.w.idleStore = faulted
	logs, log := debugLog()
	rig.w.log = log
	wakes := recordLaneWakes(rig.w, rig.issue.Key)
	return &ownerRig{
		db:    rig.pool,
		fault: fault,
		run: func(*testing.T) error {
			before := count(logs, "unowned release: could not decide an issue's pod")
			rig.w.releaseUnownedPods(context.Background())
			if count(logs, "unowned release: could not decide an issue's pod") > before {
				return errors.New("the unowned pass could not decide the pod")
			}
			return nil
		},
		changed: func(t *testing.T) bool { return rig.marked(t) },
		work: func(*testing.T) map[string]int {
			return map[string]int{
				"release journal lines":                    count(logs, "unowned release: releasing an issue's pod"),
				"lifecycle lane wakes":                     wakes(),
				"pass summaries with decided=1 released=1": count(logs, "decided=1 released=1"),
			}
		},
	}
}

type cancelRig struct {
	*idleRig
	fault *testdb.CommitFault
	logs  *syncBuffer
	runs  int
}

func newCancelRig(t *testing.T) *cancelRig {
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	rig.w.releaseUnownedPods(context.Background())
	if !rig.marked(t) {
		t.Fatal("the pass marked no release of the pod no claim owns")
	}
	if _, err := rig.pool.Exec(context.Background(), `update claims set last_turn_start = now() where issue = $1`,
		rig.issue.Key); err != nil {
		t.Fatalf("record a turn after the mark: %v", err)
	}
	return faultedRig(t, rig)
}

func faultedRig(t *testing.T, rig *idleRig) *cancelRig {
	t.Helper()
	faulted, fault := faultedStoreOf(t, rig.st)
	rig.runner.trees, rig.runner.pool, rig.runner.supervisor.store = faulted, faulted.Pool(), faulted
	logs, log := watchedLog()
	rig.runner.log = log
	return &cancelRig{idleRig: rig, fault: fault, logs: logs}
}

func (r *cancelRig) later() {
	r.runs++
	offset := time.Duration(r.runs) * 5 * time.Minute
	r.runner.now = func() time.Time { return time.Now().Add(offset) }
}

func (r *cancelRig) holdRows(t *testing.T) int {
	var holds int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from pod_holds where issue = $1 and reason = $2`,
		r.issue.Key, workflow.IdleHoldOvertaken.String()).Scan(&holds); err != nil {
		t.Fatalf("count the hold records: %v", err)
	}
	return holds
}

const cancelLine = "outbox: the release of an issue's pod that no role can use did not finish"

func releaseCancelOwner(t *testing.T) *ownerRig {
	rig := newCancelRig(t)
	return &ownerRig{
		db:    rig.pool,
		fault: rig.fault,
		run: func(*testing.T) error {
			return rig.runner.cancelRelease(context.Background(), rig.issue.Key,
				workflow.IdleHoldOvertaken, "the pod was given work after its release was marked")
		},
		changed: func(t *testing.T) bool { return !rig.marked(t) },
		work: func(t *testing.T) map[string]int {
			return map[string]int{"cancel journal lines": count(rig.logs, cancelLine), "hold records": rig.holdRows(t)}
		},
	}
}

func unownedReleaseUnknown(t *testing.T) {
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	faulted, fault := faultedStoreOf(t, rig.st)
	rig.w.idleStore = faulted
	logs, log := debugLog()
	rig.w.log = log
	wakes := recordLaneWakes(rig.w, rig.issue.Key)
	fired := fault.Cut("insert into issue_releases", testdb.CutAfterCommitRefusing)
	rig.w.releaseUnownedPods(context.Background())
	testdb.Met(t, fired)
	if !strings.Contains(logs.String(), pg.ErrCommitOutcomeUnknown.Error()) {
		t.Errorf("the pass's log names no unknown outcome: %q", logs.String())
	}
	if got := count(logs, "decided=1 released=0"); got != 1 {
		t.Errorf("pass summaries with released=0 = %d, want 1: the pass counts only a release its transaction answered", got)
	}
	if got, woken := count(logs, "unowned release: releasing an issue's pod"), wakes(); got != 0 || woken != 0 {
		t.Fatalf("before the store answers: release lines = %d, wakes = %d; want none", got, woken)
	}
	fault.Refuse(false)
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"the release's line and wake once the store says it committed", func() bool {
			return count(logs, "unowned release: releasing an issue's pod") == 1 && wakes() == 1
		})
	if got := count(logs, "unowned release: decided every pod of the project no claim owns"); got != 1 {
		t.Errorf("pass summaries = %d, want the one the pass wrote", got)
	}
	if got := count(logs, "decided=1 released=1"); got != 0 {
		t.Errorf("summaries with released=1 = %d, want none: no line changes what the pass counted", got)
	}
}

func releaseCancelUnknown(t *testing.T) {
	rig := newCancelRig(t)
	fired := rig.fault.Cut("delete from issue_releases", testdb.CutAfterCommitRefusing)
	rig.later()
	if err := rig.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	testdb.Met(t, fired)
	if !strings.Contains(rig.logs.String(), pg.ErrCommitOutcomeUnknown.Error()) {
		t.Errorf("the row's failure names no unknown outcome: %q", rig.logs.String())
	}
	if got := rig.holdRows(t); got != 1 {
		t.Errorf("hold records before the store answers = %d, want the 1 that committed with the cancel", got)
	}
	if got := count(rig.logs, cancelLine); got != 0 {
		t.Errorf("cancel lines before the store answers = %d, want none", got)
	}
	rig.fault.Refuse(false)
	rig.later()
	rig.drain(t)
	if got := count(rig.logs, "outbox release teardown finished without acting: the pod's release is over"); got != 1 {
		t.Errorf("teardown retries that found the release over = %d, want 1", got)
	}
	if rig.marked(t) || len(rig.rows(t)) != 0 || len(rig.rt.teardownsAsked()) != 0 {
		t.Errorf("after cancellation retry: marked = %t, rows = %v, teardowns = %v; want none",
			rig.marked(t), rig.rows(t), rig.rt.teardownsAsked())
	}
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"the cancel's line once the store says it committed", func() bool { return count(rig.logs, cancelLine) == 1 })
	if got := rig.holdRows(t); got != 1 {
		t.Errorf("hold records after the store answered = %d, want 1", got)
	}
}

type leftCloseRig struct {
	*idleRig
	fault *testdb.CommitFault
	logs  *syncBuffer
	wakes func() int
}

func newLeftCloseRig(t *testing.T) *leftCloseRig {
	t.Helper()
	rig := newLeftPodRig(t, true)
	resumeLeftPlannerInPod(t, rig, "left-close-pod")
	faulted, fault := faultedStoreOf(t, rig.st)
	logs, log := watchedLog()
	rig.w.idleStore, rig.w.log = faulted, log
	wakes := recordWakes(rig.w, record.LaneKey{Issue: rig.issue.Key, Lane: record.LaneOf(record.OutboxKindIssueSuspend)})[0]
	return &leftCloseRig{idleRig: rig, fault: fault, logs: logs, wakes: wakes}
}

const leftCloseLine = "left pod close: queued cleanup for a quiet pod of an issue that left the workflow"

func leftPodCloseOwner(t *testing.T) *ownerRig {
	rig := newLeftCloseRig(t)
	return &ownerRig{
		db:    rig.pool,
		fault: rig.fault,
		run: func(*testing.T) error {
			const refusal = "left pod close: could not decide an issue's pod"
			before := count(rig.logs, refusal)
			rig.w.closeLeftPods(context.Background())
			if count(rig.logs, refusal) > before {
				return errors.New("the sweep could not queue the left pod's close")
			}
			return nil
		},
		changed: func(t *testing.T) bool {
			rows := rig.rows(t)
			var cleanup []string
			for _, row := range rows {
				if row == "supervise:end_session" || row == "issue_suspend" {
					cleanup = append(cleanup, row)
				}
			}
			if len(cleanup) > 0 && !slices.Equal(cleanup, []string{"supervise:end_session", "issue_suspend"}) {
				t.Fatalf("close rows = %v, want one stop and one suspension in the same transaction", cleanup)
			}
			return len(cleanup) != 0
		},
		work: func(*testing.T) map[string]int {
			return map[string]int{"close journal lines": count(rig.logs, leftCloseLine), "lifecycle lane wakes": rig.wakes()}
		},
	}
}

func leftPodCloseUnknown(t *testing.T) {
	rig := newLeftCloseRig(t)
	fired := rig.fault.Cut("insert into outbox", testdb.CutAfterCommitRefusing)
	rig.w.closeLeftPods(t.Context())
	testdb.Met(t, fired)
	if !strings.Contains(rig.logs.String(), pg.ErrCommitOutcomeUnknown.Error()) {
		t.Errorf("the sweep's failure names no unknown outcome: %q", rig.logs.String())
	}
	if rows := rig.rows(t); !slices.Equal(rows, []string{"supervise:end_session", "issue_suspend"}) {
		t.Fatalf("rows before the store answers = %v, want the committed stop and suspension", rows)
	}
	if lines, wakes := count(rig.logs, leftCloseLine), rig.wakes(); lines != 0 || wakes != 0 {
		t.Fatalf("before the store answers: %d close lines, %d lane wakes; want none", lines, wakes)
	}
	rig.fault.Refuse(false)
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"one close line and wake after the store reports the commit", func() bool {
			return count(rig.logs, leftCloseLine) == 1 && rig.wakes() == 1
		})
	rig.drain(t)
	if rows := rig.rows(t); len(rows) != 0 {
		t.Errorf("rows after the drain = %v, want the stop and suspension finished", rows)
	}
	if got := rig.storedClaim(t, rig.token); got.State != supervise.StateQueued || got.Locator != nil {
		t.Errorf("the stored planner = %s with locator %+v, want it queued without a process", got.State, got.Locator)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) || rig.rt.authorizedTeardowns() != 1 {
		t.Errorf("teardowns = %v, authorized = %d; want one close", asked, rig.rt.authorizedTeardowns())
	}
}

type podHoldRow struct {
	reason  string
	ended   bool
	passes  int
	firstAt time.Time
	at      time.Time
}

func TestALateCancelHookLeavesANewerHoldStreak(t *testing.T) {
	t.Parallel()
	rig := newCancelRig(t)
	ctx := context.Background()
	fired := rig.fault.Cut("delete from issue_releases", testdb.CutAfterCommitRefusing)
	rig.later()
	if err := rig.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	testdb.Met(t, fired)
	atB := time.Now().UTC()
	recordIdleHold(ctx, rig.st, "legion", rig.issue.Key, workflow.IdleHoldDelivery, "", atB, quietLogger())
	rig.fault.Refuse(false)
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"the cancel's hook once the store says it committed", func() bool { return count(rig.logs, cancelLine) == 1 })

	want := func(when string) {
		t.Helper()
		rows, err := rig.pool.Query(ctx, `select reason, ended, passes, first_at, at from pod_holds where issue = $1 order by id`, rig.issue.Key)
		if err != nil {
			t.Fatalf("read the hold records: %v", err)
		}
		var got []podHoldRow
		for rows.Next() {
			var row podHoldRow
			if err := rows.Scan(&row.reason, &row.ended, &row.passes, &row.firstAt, &row.at); err != nil {
				t.Fatalf("read a hold record: %v", err)
			}
			got = append(got, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the hold records: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("%s: hold records = %+v, want two: the cancel's, ended, and the newer pass's", when, got)
		}
		if first := got[0]; first.reason != workflow.IdleHoldOvertaken.String() || !first.ended || first.passes != 1 {
			t.Errorf("%s: the first record = %+v, want %s, ended, with one pass", when, first, workflow.IdleHoldOvertaken)
		}
		second := got[1]
		if second.reason != workflow.IdleHoldDelivery.String() || second.ended || second.passes != 1 {
			t.Errorf("%s: the second record = %+v, want %s, running, with one pass", when, second, workflow.IdleHoldDelivery)
		}
		if !second.firstAt.Equal(atB.Truncate(time.Microsecond)) || !second.at.Equal(atB.Truncate(time.Microsecond)) {
			t.Errorf("%s: the newer streak runs from %s to %s, want both %s", when, second.firstAt, second.at, atB)
		}
	}
	want("once the late hook ran")
	rig.later()
	rig.drain(t)
	want("after the teardown row ran again")
}

func seedStoppedIssue(t *testing.T, rig *idleRig, key string) {
	t.Helper()
	ctx := context.Background()
	issue := rig.issue
	issue.Key, issue.Tree = key, key
	rig.rt.ScriptIssuePod(key, "second-pod")
	putOutboxIssue(t, rig.pool, rig.issues, issue)
	token := mustClaimToken(t, key, claim.RoleImplementer)
	if _, err := rig.st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateFailed,
		Session: "ses-" + key, SessionFile: "/tmp/" + key + ".jsonl", PluginContract: rig.machine.Claim().PluginContract}); err != nil {
		t.Fatalf("seed the failed implementer of %s: %v", key, err)
	}
	if _, err := rig.pool.Exec(ctx, `update claims set launch_failures = $2, updated_at = now() - interval '30 minutes' where token = $1`,
		string(token), stoppedImplementerFailures); err != nil {
		t.Fatalf("backdate the failed implementer of %s: %v", key, err)
	}
}

func TestAnUnownedPassCountsOnlyTheReleasesItsTransactionsAnswered(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	seedStoppedIssue(t, rig, "LEGION-209")
	faulted, fault := faultedStoreOf(t, rig.st)
	rig.w.idleStore = faulted
	logs, log := debugLog()
	rig.w.log = log
	gate := make(chan struct{})
	reached := make(chan string, 4)
	rig.rt.mu.Lock()
	rig.rt.sandboxGate = map[string]chan struct{}{"LEGION-209": gate}
	rig.rt.sandboxReached = reached
	rig.rt.mu.Unlock()

	fired := fault.Cut("insert into issue_releases", testdb.CutAfterCommitRefusing)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.w.releaseUnownedPods(context.Background())
	}()
	testdb.Met(t, fired)
	bound := time.After(testwait.Bounded(t, 30*time.Second, time.Second))
	for waiting := true; waiting; {
		select {
		case issue := <-reached:
			waiting = issue != "LEGION-209"
		case <-bound:
			close(gate)
			t.Fatal("the pass never reached LEGION-209")
		}
	}
	fault.Refuse(false)
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"LEGION-208's release line while the pass is live", func() bool {
			return strings.Contains(logs.String(), `msg="unowned release: releasing an issue's pod, which no claim of it can use" issue=LEGION-208`)
		})
	close(gate)
	select {
	case <-done:
	case <-time.After(testwait.Bounded(t, 30*time.Second, time.Second)):
		t.Fatal("the pass did not return once its gate opened")
	}
	if got := count(logs, "unowned release: decided every pod of the project no claim owns"); got != 1 {
		t.Errorf("pass summaries = %d, want 1", got)
	}
	if got := count(logs, "decided=2 released=1"); got != 1 {
		t.Errorf("summaries with decided=2 released=1 = %d, want 1: the pass counts only the release its transaction answered; log=%q", got, logs.String())
	}
	if got := count(logs, "unowned release: releasing an issue's pod"); got != 2 {
		t.Errorf("release lines = %d, want one per issue", got)
	}
	var marks int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from issue_releases where kind = 'unowned'`).Scan(&marks); err != nil {
		t.Fatalf("count the marks: %v", err)
	}
	if marks != 2 {
		t.Errorf("unowned marks = %d, want 2", marks)
	}
}
