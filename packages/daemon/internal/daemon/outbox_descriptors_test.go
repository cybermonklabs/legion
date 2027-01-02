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
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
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
}

var testEffects = sync.OnceValue(func() *outboxkit.Registry { return (&outbox{}).effects() })

func permanentRefusal(row record.OutboxRow, err error) bool {
	return testEffects().Permanent(row, err)
}

func (r *outbox) notice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	read, verdict, err := r.validateOrdinaryNotice(ctx, row, payload)
	if err != nil || verdict.Drop != "" {
		return err
	}
	return r.executeNotice(ctx, row, payload, read)
}
