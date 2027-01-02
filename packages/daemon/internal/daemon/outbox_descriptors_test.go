package daemon

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEveryEffectKindHasOneDescriptor(t *testing.T) {
	t.Parallel()
	kinds := outboxKinds()
	entries := (&outbox{}).descriptors()
	if _, err := outboxkit.NewRegistry(kinds, entries...); err != nil {
		t.Fatalf("the registry of the outbox's descriptors: %v", err)
	}
	if len(entries) != len(kinds) {
		t.Fatalf("the outbox has %d descriptors for %d kinds, want one for each", len(entries), len(kinds))
	}
	corePoint := slices.IndexFunc(entries, func(entry outboxkit.Entry) bool { return entry.Kind() == record.OutboxKindCorePoint })
	notice := slices.IndexFunc(entries, func(entry outboxkit.Entry) bool { return entry.Kind() == record.OutboxKindNotice })
	if corePoint < 0 || notice < 0 {
		t.Fatal("the production list must contain the core_point and notice descriptors")
	}
	for _, tc := range []struct {
		name    string
		entries []outboxkit.Entry
		kind    record.OutboxKind
		want    error
	}{
		{"missing core_point", slices.Delete(slices.Clone(entries), corePoint, corePoint+1), record.OutboxKindCorePoint, outboxkit.ErrNoDescriptor},
		{"duplicate notice", append(slices.Clone(entries), entries[notice]), record.OutboxKindNotice, outboxkit.ErrTwoDescriptors},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry, err := outboxkit.NewRegistry(kinds, tc.entries...)
			if registry != nil || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), string(tc.kind)) {
				t.Fatalf("NewRegistry = %v, %v; want no registry and %v naming %s", registry, err, tc.want, tc.kind)
			}
		})
	}
}

func TestAStaleRowIsDroppedByItsValidator(t *testing.T) {
	t.Parallel()
	for _, stale := range []bool{true, false} {
		name := "fresh notice"
		if stale {
			name = "notice deleted under its lease"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, issue.Key, supervise.StateWorking)
			publisher := &holderPublisher{}
			logs, log := watchedLog()
			payload := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "The pull request is missing."}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, payload, time.Now()))
			var executed []int64
			runner := &outbox{pool: pool, records: records, supervisor: sup, project: "legion", dispatchProject: "LEGION",
				now: time.Now, notices: publisher, log: log,
				beforeExecute: func(row record.OutboxRow) {
					if stale {
						t.Fatalf("the executor ran for stale notice row %d", row.ID)
					}
					executed = append(executed, row.ID)
				},
			}
			if stale {
				if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil {
					t.Fatalf("delete the notice's row under its lease: %v", err)
				}
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("execute notice row %d: %v", row.ID, err)
			}
			runner.settle(ctx, row, nil)
			var left int
			if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", row.ID).Scan(&left); err != nil || left != 0 {
				t.Fatalf("notice row %d left %d times (read error %v)", row.ID, left, err)
			}
			attempts, sent := publisher.snapshot()
			if stale {
				if attempts != 0 || !strings.Contains(logs.String(), "the attempt no longer holds its row's lease") ||
					!strings.Contains(logs.String(), "outbox row dropped by its validator") {
					t.Fatalf("stale notice made %d publish attempts with log %s", attempts, logs.String())
				}
				return
			}
			if !slices.Equal(executed, []int64{row.ID}) || attempts != 1 || len(sent) != 1 {
				t.Fatalf("fresh notice executions = %v, publish attempts = %d, delivered = %v", executed, attempts, sent)
			}
			got, ok := sent[0].payload.(record.Notice)
			wantKey := record.OutboxPublishKey(row.ID, row.CreatedAt)
			if !ok || !reflect.DeepEqual(got, payload) || sent[0].topic != architectTopic(t, issue.Key) || sent[0].key != wantKey {
				t.Fatalf("fresh notice delivery = %+v, want %+v on the issue's architect topic under %s", sent[0], payload, wantKey)
			}
		})
	}
	const verificationResult = "10ff3a91-a4d5-4d09-bf5b-df7d2d4f3e3d"
	for _, tc := range []struct {
		name    string
		payload record.OutboxPayload
		state   dispatch.CloseState
		check   *record.TaskCheckFailure
		saved   bool
		posted  bool
	}{
		{name: "pending basis no longer awaited", payload: basisSeedPending(1)},
		{name: "unchanged gate with no basis", payload: record.GateSeed{ArtifactID: "artifact-1", Version: 5, Generation: 1}},
		{
			name:    "verification read for a closed issue",
			payload: record.OutstandingDeliveryCheckRead{Result: verificationResult},
			state:   dispatch.CloseState{Issue: "LEGION-1", State: "closed"},
		},
		{
			name:    "verification read answered for another issue",
			payload: record.OutstandingDeliveryCheckRead{Result: verificationResult},
			state:   dispatch.CloseState{Issue: "LEGION-2", State: "open"},
		},
		{
			name:    "verification read for a delivery Dispatch no longer reports",
			payload: record.OutstandingDeliveryCheckRead{Repository: "acme/widgets", PullRequest: 42, MergeCommit: "1234", OnlyWithResult: true},
			state:   dispatch.CloseState{Issue: "LEGION-1", State: "open"},
		},
		{
			name:    "verification read whose deliveries no longer need checks",
			payload: record.OutstandingDeliveryCheckRead{Result: verificationResult},
			state: dispatch.CloseState{Issue: "LEGION-1", State: "open", Verification: &dispatch.CloseVerification{
				Deliveries: []dispatch.CloseVerificationDelivery{{Repository: "acme/widgets", PullRequest: 42, MergeCommit: "1234"}},
			}},
		},
		{
			name:    "verification read for a delivery its result does not cover",
			payload: record.OutstandingDeliveryCheckRead{Repository: "acme/widgets", PullRequest: 42, MergeCommit: "1234", OnlyWithResult: true},
			state: dispatch.CloseState{Issue: "LEGION-1", State: "open", Verification: &dispatch.CloseVerification{
				Deliveries: []dispatch.CloseVerificationDelivery{{
					Repository: "acme/widgets", PullRequest: 42, MergeCommit: "1234", HasResult: new(false),
					Checks: []dispatch.CloseOutstandingCheck{{Check: "merge-storage"}},
				}},
			}},
		},
		{name: "design news with no standing obligation", payload: record.DesignNewsReconcile{}},
		{name: "claim release with no held claim", payload: record.ClaimRelease{}},
		{name: "Dispatch already has the comment", payload: record.MessagePost{Body: "The branch is ready."}, posted: true},
		{
			name:    "role message for a superseded pull request head",
			payload: record.RoleMessage{Role: "legion-legion-1-architect", Body: "A required check failed."},
			check:   &record.TaskCheckFailure{Repository: "acme/widgets", Pull: 42, Head: "1234", Check: "ci"},
		},
		{
			name:    "saved role message without an attempt for a superseded head",
			payload: record.RoleMessage{Role: "legion-legion-1-architect", Body: "A required check failed."},
			check:   &record.TaskCheckFailure{Repository: "acme/widgets", Pull: 42, Head: "1234", Check: "ci"},
			saved:   true,
		},
		{
			name:    "saved role message with an attempt for a superseded head",
			payload: record.RoleMessage{Role: "legion-legion-1-architect", Body: "A required check failed."},
			check: &record.TaskCheckFailure{Repository: "acme/widgets", Pull: 42, Head: "1234", Check: "ci",
				Task: "review", Attempt: "67d383a7-2a85-41d5-8a41-bdfccd52a8a8"},
			saved: true,
		},
		{
			name:    "person deadline no longer awaited",
			payload: record.WaitDue{ID: "person-wait-1", DeclarationEvent: 42},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := noticeTree(t, pool, records, false)
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, tc.payload, time.Now()))
			row.TaskCheckFailure = tc.check
			if tc.saved {
				target := record.TaskNoticeTarget{Session: "previous-architect", Role: "legion-legion-1-architect"}
				if tc.check.Attempt != "" {
					target.TaskLaunch = claim.TaskLaunch{Issue: issue.Key, Task: tc.check.Task, Attempt: tc.check.Attempt, Launch: 1}
					target.BindingID = "c2ebc616-69da-4202-8541-89dcbc6c4911"
				}
				row.FirstPublish = &record.FirstPublish{
					DedupeKey:        record.OutboxPublishKey(row.ID, row.CreatedAt),
					Message:          "A required check failed.",
					Payload:          `"A required check failed."`,
					TaskNoticeTarget: target,
				}
			}
			client := staleEffectDispatch{close: tc.state}
			if tc.posted {
				client.post = &dispatch.NoticeBody{ByWriter: true, Body: "The branch is ready.\n" + record.MessageMarker(row.ID)}
			}
			runner := &outbox{
				pool: pool, records: records, project: "legion", dispatchProject: "LEGION",
				now: time.Now, log: quietLogger(), dispatch: client, notices: &holderPublisher{},
				beforeExecute: func(row record.OutboxRow) {
					t.Errorf("the executor ran for stale %s row %d", row.Kind, row.ID)
				},
			}
			err := runner.execute(ctx, row)
			var finished *finishedWith
			if err != nil && !errors.As(err, &finished) {
				t.Fatalf("execute stale %s row: %v", row.Kind, err)
			}
			runner.settle(ctx, row, err)
			if _, kept := outboxRowOf(t, pool, row.ID); kept {
				t.Fatalf("stale %s row %d did not settle", row.Kind, row.ID)
			}
		})
	}
}

func TestSuperviseDropsStaleRowsAmongCurrentRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := noticeTree(t, pool, records, false)
	issue.Generation = 2
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	logs, log := watchedLog()
	var executed []int64
	runner := &outbox{
		pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree),
		project: "legion", now: time.Now, log: log,
		beforeExecute: func(row record.OutboxRow) { executed = append(executed, row.ID) },
	}
	for _, tc := range []struct {
		op         record.SuperviseOp
		generation uint64
		phase      phase.Phase
		drop       string
	}{
		{op: "step_stop", generation: 1, drop: "earlier generation"},
		{op: "step_stop", generation: 2},
		{op: "start", generation: 2, phase: phase.Reviewing, drop: "phase the issue has left"},
		{op: "step_stop", generation: 2},
	} {
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
			Op: tc.op, Tree: issue.Tree, Role: claim.RoleReviewer, Phase: tc.phase, Generation: tc.generation,
		}, time.Now()))
		beforeRuns, beforeLog := len(executed), len(logs.String())
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("run row %d (%s, generation %d, phase %s): %v", row.ID, tc.op, tc.generation, tc.phase, err)
		}
		runner.settle(ctx, row, nil)
		if _, kept := outboxRowOf(t, pool, row.ID); kept {
			t.Fatalf("supervise row %d did not settle", row.ID)
		}
		if tc.drop == "" {
			if !slices.Equal(executed[beforeRuns:], []int64{row.ID}) {
				t.Fatalf("current supervise row %d did not execute: %v", row.ID, executed[beforeRuns:])
			}
		} else if marks := logs.String()[beforeLog:]; len(executed) != beforeRuns ||
			!strings.Contains(marks, "outbox row dropped by its validator") || !strings.Contains(marks, tc.drop) {
			t.Fatalf("stale supervise row %d (%s) reached execution or lacked a validator drop: %s", row.ID, tc.drop, marks)
		}
	}
}

type staleEffectDispatch struct {
	dispatch.Client
	close dispatch.CloseState
	post  *dispatch.NoticeBody
}

func (staleEffectDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key, Status: "in_progress"}, nil
}

func (staleEffectDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{LatestVersion: 5}, nil
}

func (d staleEffectDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	if d.post == nil {
		return nil, nil
	}
	return []dispatch.NoticeBody{*d.post}, nil
}

func (d staleEffectDispatch) ReadVerificationCloseState(context.Context, string, string) (dispatch.CloseState, error) {
	return d.close, nil
}

func (staleEffectDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{Issue: issue, Open: true, Status: "in_progress",
		PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 42, Head: "5678", State: "open"}}}, nil
}

var testEffects = sync.OnceValue(func() *outboxkit.Registry { return (&outbox{}).effects() })

func permanentRefusal(row record.OutboxRow, err error) bool {
	return testEffects().Permanent(row, err)
}
