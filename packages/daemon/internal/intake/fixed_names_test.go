package intake

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestFixedNamesAreTodaysNamesAndReadNoSelectionRecord(t *testing.T) {
	t.Parallel()
	for _, noTable := range []bool{false, true} {
		name := "with the selection table"
		if noTable {
			name = "without the selection table"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			if noTable {
				if _, err := pool.Exec(context.Background(), `drop table intake_consumers`); err != nil {
					t.Fatalf("drop the selection table: %v", err)
				}
			}
			js, stream := testJetStream(t)
			calls := watchConsumerCalls(t, js.Conn())
			spec := consumerSpec(&lockedBuffer{})
			fixed := []string{"legion-go-CAPTURE-dispatch", "legion-go-CAPTURE-wake", "legion-go-CAPTURE-kept"}
			openIntake(t, js, pool, spec)
			if created := calls.created(t); !slices.Equal(created, fixed) {
				t.Fatalf("the first boot created %v, want the fixed names %v", created, fixed)
			}
			openIntake(t, js, pool, spec)
			if created := calls.created(t); !slices.Equal(created, fixed) {
				t.Fatalf("after the second boot the creates are %v, want the first boot's alone, %v", created, fixed)
			}
			want := slices.Sorted(slices.Values(fixed))
			if names := consumerNames(t, stream); !slices.Equal(names, want) {
				t.Fatalf("the stream holds %v, want %v", names, want)
			}
			if !noTable {
				var rows int
				if err := pool.QueryRow(context.Background(), `select count(*) from intake_consumers`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				if rows != 0 {
					t.Fatalf("intake_consumers holds %d rows after two boots on fixed names, want none", rows)
				}
			}
		})
	}
}

func TestAFailedRankFilterChangeKeepsTheConsumerRunReads(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openIntake(t, js, pool, spec)
	stop := runConsumers(t, consumers, writeHandler("dispatch", nil))
	defer stop()
	name := dispatchConsumerName(spec.Project)
	want := slices.Clone(consumers.dispatchTopics)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := consumers.SetRankProjects(canceled, []string{"ACME"}); err == nil {
		t.Fatal("SetRankProjects on a cancelled context reported no failure")
	}
	if got := consumers.dispatchTopics; !slices.Equal(got, want) {
		t.Fatalf("the dispatch filters after a failed change = %v, want %v", got, want)
	}
	event := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, name, event)
	if got := writeHandlers(t, pool); !slices.Equal(got, []string{"dispatch"}) {
		t.Fatalf("handlers after the failed filter change = %v, want one from the original consumer", got)
	}
}

func TestTheHandoffConsumerUsesItsFixedName(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	handoffs, err := OpenHandoffs(context.Background(), js, testpg.ForProject(pool), consumerSpec(&lockedBuffer{}))
	if err != nil {
		t.Fatalf("OpenHandoffs: %v", err)
	}
	if got := handoffs.consumer.CachedInfo().Name; got != "legion-go-capture-answers" {
		t.Fatalf("the hand-off consumer is %s, want legion-go-capture-answers", got)
	}
	if names := consumerNames(t, stream); !slices.Equal(names, []string{"legion-go-capture-answers"}) {
		t.Fatalf("the stream holds %v, want the hand-off consumer alone", names)
	}
}
