//go:build testhooks

package acpview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type registration struct {
	words []string
	err   error
}

func (r registration) Session(context.Context, string) (envoy.Session, error) {
	return envoy.Session{Capabilities: r.words}, r.err
}

func over(conn *nats.Conn) Dial {
	return func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		return acprelay.Dial(ctx, conn, sessionID)
	}
}

func overNATS(t *testing.T, conn *nats.Conn, r registration) *Source {
	t.Helper()
	clock := clocktest.Held()
	source := New(OverRelay(over(conn), r, clock), agentstream.NewNATS(conn), clock)
	t.Cleanup(source.Close)
	return source
}

func TestAnAgentBehindTheRelay(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	l := startLauncher(t)
	l.say(programSession, claudeTurn...)
	beside, dispatch := testnats.Connect(t, url), testnats.Connect(t, url)
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	before := beside.NumSubscriptions()
	go func() {
		ended <- acprelay.Serve(ctx, beside, dispatchSession, func(ctx context.Context) (io.ReadWriteCloser, error) {
			return l.dial(ctx, dispatchSession)
		}, slog.New(slog.DiscardHandler))
	}()
	testwait.Eventually(t, "the program beside the agent listens", func() bool { return beside.NumSubscriptions() > before })
	if err := beside.Flush(); err != nil {
		t.Fatal(err)
	}

	source := overNATS(t, dispatch, registration{words: []string{"steer", "acp"}})
	v := watch(t, source)
	page := newScreen(t).apply(v.replay().Frames)
	page.want(claudeShown)
	l.say(programSession, person("d2", "Go on."))
	v.waitFor("a line that comes live", page, func() bool { return strings.Contains(page.text(), "Go on.") })

	source.clock.(*clocktest.Fake).Advance(joinTimeout)
	stop()
	<-ended
	testwait.Eventually(t, "the view ends with the program beside the agent", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.ended == 1
	})
	v.stop()
	again := watch(t, source)
	if _, err := source.Replay(t.Context(), dispatchSession); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("with nobody beside the agent the replay answered %v, want %v", err, agentstream.ErrNoResponder)
	}
	again.stop()
}

func TestAnAgentPastTheRelaysLimitOfViews(t *testing.T) {
	t.Parallel()
	full := func(context.Context, string) (io.ReadWriteCloser, error) { return nil, acprelay.ErrTooManyViewers }
	source := New(OverRelay(full, registration{words: []string{"acp"}}, clocktest.Held()), agentstream.NewMemory(), clocktest.Held())
	t.Cleanup(source.Close)
	watch(t, source)
	ctx := t.Context()
	_, view := source.Replay(ctx, dispatchSession)
	_, stop := source.Interrupt(ctx, ctx, dispatchSession, "t1", ana)
	_, earlier := source.History(ctx, dispatchSession, contracts.AgentStreamHistoryProbe)
	for name, err := range map[string]error{
		"a view": view, "a stop": stop, "earlier rows": earlier, "a setting": source.Set(ctx, dispatchSession, "model", "opus", ana),
	} {
		if !errors.Is(err, agentstream.ErrTooManyViews) || errors.Is(err, agentstream.ErrNoResponder) {
			t.Errorf("%s answered %v, want only %v", name, err, agentstream.ErrTooManyViews)
		}
	}
}

func TestAPageThatAsksDuringTheDialHearsThatItGoesOn(t *testing.T) {
	t.Parallel()
	silent := func(ctx context.Context, _ string) (io.ReadWriteCloser, error) {
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}
	source := New(OverRelay(silent, registration{words: []string{"acp"}}, clocktest.Held()), agentstream.NewMemory(), clocktest.Held())
	t.Cleanup(source.Close)
	watch(t, source)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := source.Replay(ctx, dispatchSession); !errors.Is(err, agentstream.ErrConnecting) {
		t.Errorf("the page got the error %v, want %v", err, agentstream.ErrConnecting)
	}
}

func TestAPageHearsThatTheLastOpeningFailedWhileTheNextGoesOn(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), said("a", "I am here."))
	answers := make(chan error)
	dial := func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		if err := <-answers; err != nil {
			return nil, err
		}
		return l.dial(ctx, sessionID)
	}
	source := New(OverRelay(dial, registration{words: []string{"acp"}}, clocktest.Held()), agentstream.NewMemory(), clocktest.Held())
	t.Cleanup(source.Close)
	watch(t, source)
	joins := func(what string, want bool) {
		t.Helper()
		testwait.Eventually(t, what, func() bool { return source.Connecting(dispatchSession) == want })
	}
	hears := func(when string, want error) {
		t.Helper()
		late, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := source.Replay(late, dispatchSession); !errors.Is(err, want) {
			t.Errorf("a page that asks %s got the error %v, want %v", when, err, want)
		}
	}
	hears("during the first opening", agentstream.ErrConnecting)
	answers <- io.ErrUnexpectedEOF
	joins("the first opening fails", false)
	hears("during the second", agentstream.ErrNoResponder)
	answers <- nil
	if replay, err := source.Replay(t.Context(), dispatchSession); err != nil || !strings.Contains(string(replay), "I am here.") {
		t.Fatalf("after the second opening the page got %.200s and the error %v", replay, err)
	}
	l.dropClients()
	joins("the view joins again after the loss", true)
	hears("after a connection that stood was lost", agentstream.ErrConnecting)
}

func TestADialThatHearsNothingIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, each := range map[string]struct {
		silent, dials int
		answer        error
		want          error
	}{
		"the fourth dial opens":      {silent: 3, dials: 4},
		"none opens":                 {silent: 4, dials: 4, want: agentstream.ErrNoResponder},
		"nobody is there":            {silent: 1, dials: 2, answer: acprelay.ErrNobody, want: agentstream.ErrNoResponder},
		"there are too many viewers": {silent: 0, dials: 1, answer: acprelay.ErrTooManyViewers, want: agentstream.ErrTooManyViews},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := startLauncher(t)
			l.say(programSession, turnStarted("t1"), said("a", "I am here."))
			clock := clocktest.Held()
			var dials atomic.Int32
			dial := func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
				if int(dials.Add(1)) <= each.silent {
					go clock.Advance(5 * time.Second)
					<-ctx.Done()
					return nil, fmt.Errorf("no answer: %w", context.Cause(ctx))
				}
				if each.answer != nil {
					return nil, each.answer
				}
				return l.dial(ctx, sessionID)
			}
			source := New(OverRelay(dial, registration{words: []string{"acp"}}, clock), agentstream.NewMemory(), clock)
			t.Cleanup(source.Close)
			watch(t, source)
			replay, err := source.Replay(t.Context(), dispatchSession)
			if !errors.Is(err, each.want) || (err == nil) != strings.Contains(string(replay), "I am here.") {
				t.Errorf("the page got %.200s and the error %v, want the error %v", replay, err, each.want)
			}
			if got := int(dials.Load()); got != each.dials {
				t.Errorf("the agent was dialed %d times, want %d", got, each.dials)
			}
		})
	}
}

func TestASessionWithoutTheMarkIsNeverDialed(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	dispatch, all := testnats.Connect(t, url), testnats.Connect(t, url)
	heard, err := all.SubscribeSync("envoy.acp.>")
	if err != nil {
		t.Fatal(err)
	}
	if err := all.Flush(); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]registration{
		"a terminal":                       {words: []string{"aside", "btw", "steer"}},
		"a session that is gone":           {err: envoy.ErrNotFound},
		"a listener that does not answer":  {err: envoy.ErrUnavailable},
		"a mark beside a failed directory": {words: []string{"acp"}, err: envoy.ErrUnavailable},
	} {
		source := overNATS(t, dispatch, r)
		watch(t, source)
		if _, err := source.Replay(t.Context(), dispatchSession); !errors.Is(err, agentstream.ErrNoResponder) {
			t.Errorf("%s: the replay answered %v, want %v", name, err, agentstream.ErrNoResponder)
		}
		if err := source.Set(t.Context(), dispatchSession, "model", "opus", ana); !errors.Is(err, agentstream.ErrNoResponder) {
			t.Errorf("%s: the change of a setting answered %v, want %v", name, err, agentstream.ErrNoResponder)
		}
	}
	if err := dispatch.Flush(); err != nil {
		t.Fatal(err)
	}
	if asked, err := heard.NextMsg(50 * time.Millisecond); err == nil {
		t.Errorf("Dispatch dialed on %s", asked.Subject)
	}

	marked := overNATS(t, dispatch, registration{words: []string{"acp"}})
	watch(t, marked)
	go func() { _, _ = marked.Replay(t.Context(), dispatchSession) }()
	if _, err := heard.NextMsg(5 * time.Second); err != nil {
		t.Errorf("a session with the mark is not dialed: %v", err)
	}
}
