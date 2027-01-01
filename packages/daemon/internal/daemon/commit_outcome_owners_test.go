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

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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

const leftCloseLine = "left pod close: queued cleanup for the pod of an issue that left the workflow"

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
