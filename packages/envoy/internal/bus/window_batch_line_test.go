package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestABatchGateThatFindsNoStreamWritesOneLineForItsRead(t *testing.T) {
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, answered(t, WithKeepClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if err := client.JS().DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream before the gate reads it: %v", err)
	}

	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	w := client.WindowUntil(nil).(BatchSender)
	for _, batch := range []string{"the batch that reads the stream", "the next batch of the window, which reads nothing"} {
		if outcome := testwait.Receive(t, batch, w.PublishBatchAsync(t.Context(), internalBatchItems()).Outcome); outcome.Err == nil || outcome.Sent != 0 {
			t.Fatalf("%s: %+v, want it stopped with nothing sent", batch, outcome)
		}
	}
	want := []eventlinetest.APIError{{Family: "STREAM.INFO", Caller: "window.batchGate", Code: 10059}}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Errorf("two batches of one window wrote the API error lines %+v, want %+v", got, want)
	}
}
