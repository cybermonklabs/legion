package intake

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestFixedNamesAreTodaysNamesAndReadNoSelectionRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	if _, err := pool.Exec(context.Background(), `drop table intake_consumers`); err != nil {
		t.Fatalf("drop the selection table: %v", err)
	}
	js, stream := testJetStream(t)
	calls := watchConsumerCalls(t, js.Conn())
	spec := consumerSpec(&lockedBuffer{})
	fixed := []string{"legion-go-CAPTURE-dispatch", "legion-go-CAPTURE-wake", "legion-go-CAPTURE-kept", "legion-go-CAPTURE-private-wake", "legion-go-CAPTURE-wake-project"}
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
