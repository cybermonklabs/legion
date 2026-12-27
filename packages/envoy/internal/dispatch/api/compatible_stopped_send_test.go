package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASendThatAStopCutsShortHasAnUnknownResult(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	comment := markedComment(t, rig, "steer", target)
	intents := intentsOf(t, rig.database, comment)
	if len(intents) != 1 {
		t.Fatalf("the comment has the intents %v, want one", intents)
	}
	sending, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	rig.listened.answerWith(func(path string, _ []byte) (int, any) {
		if path != "/v1/messages/send" {
			return 0, nil
		}
		sending <- struct{}{}
		<-release
		return http.StatusServiceUnavailable, nil
	})
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	relayed := make(chan error, 1)
	go func() {
		_, err := rig.served.background().RelayIntent(ctx, intents[0], nil, model.Fence{})
		relayed <- err
	}()
	testwait.Receive(t, "the send at the listener", sending)
	stop()
	if err := testwait.Receive(t, "the stopped relay", relayed); err == nil {
		t.Error("the relay settled a send that its stop cut short, want an error that leaves the intent pending")
	}
	if got, want := sendFacts(t, rig.database, comment, target, 1), "version none, retry false, unknown true"; got != want {
		t.Errorf("after the stop the attempt stores %q, want %q", got, want)
	}
}
