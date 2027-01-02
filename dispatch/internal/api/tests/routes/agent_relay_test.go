//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/acprelay"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestTheServerDialsASessionOverTheRelayOnlyWhenItAnswersACP(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		capability string
		dialed     []string
	}{
		"an agent of the launcher": {"acp", []string{"s1"}},
		"a terminal":               {"steer", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var dialed []string
			deps, err := api.NewDeps(testserver.WithDocumentService(t, api.DepsInput{
				EnvoyURL:        apitest.ItemRowSessionListener(t, row.capability).URL,
				AgentsDepsInput: access.AgentsDepsInput{AgentStream: agentstream.NewMemory()},
				AgentRelay: func(_ context.Context, sessionID string) (io.ReadWriteCloser, error) {
					mu.Lock()
					defer mu.Unlock()
					dialed = append(dialed, sessionID)
					return nil, acprelay.ErrNobody
				},
			}))
			if err != nil {
				t.Fatalf("new API dependencies: %v", err)
			}
			stop, err := deps.AgentStream.Subscribe("s1", func(agentstream.Frame) {})
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			if _, err := deps.AgentStream.Replay(t.Context(), "s1"); !errors.Is(err, agentstream.ErrNoResponder) {
				t.Errorf("the view answered %v, want %v", err, agentstream.ErrNoResponder)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(dialed, row.dialed) {
				t.Errorf("the server dialed %q, want %q", dialed, row.dialed)
			}
		})
	}
}

func TestAViewHearsThatNobodyAnswersWhileTheListenerHangs(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{}, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(listener.Close)
	fake := clocktest.New(time.Now())
	deps, err := api.NewDeps(testserver.WithDocumentService(t, api.DepsInput{
		EnvoyURL:        listener.URL,
		Clock:           fake,
		AgentsDepsInput: access.AgentsDepsInput{AgentStream: agentstream.NewMemory()},
		AgentRelay: func(context.Context, string) (io.ReadWriteCloser, error) {
			t.Error("the server dialed a session whose registration it did not read")
			return nil, acprelay.ErrNobody
		},
	}))
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	stop, err := deps.AgentStream.Subscribe("s1", func(agentstream.Frame) {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	before, pageGivesUp := fake.Armed(), fake.Now().Add(access.AgentStreamReplayTimeoutForTest)
	answered := make(chan error, 1)
	go func() {
		_, err := deps.AgentStream.Replay(t.Context(), "s1")
		answered <- err
	}()
	testwait.Receive(t, "the server to ask the listener", asked)
	waits := clocktest.ArmedSince(before, fake.Armed())
	if !slices.ContainsFunc(waits, pageGivesUp.After) {
		t.Fatalf("while the listener hangs the server waits until %v, want a wait that ends before the page takes the session for a busy one at %v", waits, pageGivesUp)
	}
	fake.Advance(access.AgentStreamReplayTimeoutForTest - time.Millisecond)
	if err := testwait.Receive(t, "the view to answer", answered); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("the view answered %v, want %v", err, agentstream.ErrNoResponder)
	}
}
