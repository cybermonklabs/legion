package secrets

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASharedSlackRefreshIsFinishedForItsOtherSessions(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	arrived, answer := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	defer release()
	f.serveRefresh = func(_ int, w http.ResponseWriter) { close(arrived); <-answer; writeSlackPair(w, 1) }
	ended := func(context.Context) error { return serviceends.ErrEnded }
	ctx, closed := context.WithCancelCause(serviceends.WithJudge(t.Context(), ended))
	defer closed(nil)
	done := make(chan struct{})
	go func() { defer close(done); _, _ = f.minter.Mint(ctx, f.req) }()
	testwait.Receive(t, "the refresh to reach Slack", arrived)
	closed(serviceends.ErrEnded)
	release()
	testwait.Receive(t, "the ended session's mint to finish", done)
	f.expectForms("xoxe-1-test")
	if row := f.row(); row.digest != fixtureSlackDigest(slackRefresh1) || row.count != 1 || row.marker {
		t.Fatalf("after the end during its refresh the chain has %d refreshes, a mark of one under way: %t, want Slack's pair stored once", row.count, row.marker)
	}
	other, err := f.replica().Mint(t.Context(), f.req)
	if err != nil || other.Value != slackAccess1 {
		t.Fatalf("the other session got no token of the refreshed login: %v", err)
	}
	f.expectForms("xoxe-1-test")
}
