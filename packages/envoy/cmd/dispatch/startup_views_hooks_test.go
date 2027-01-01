//go:build testhooks

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

type answersOverACP struct{}

func (answersOverACP) Session(context.Context, string) (envoy.Session, error) {
	return envoy.Session{Capabilities: []string{"acp"}}, nil
}

func TestALoginWithoutTheRightsOfTheRelayFindsNobody(t *testing.T) {
	t.Parallel()
	const agent = "3b1f8b52-5a7e-4f0e-8f4f-0b6c5d1f2a90"
	seed, public := testnats.User(t)
	rights := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	others := func(subjects []string) []string {
		return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool { return strings.HasPrefix(subject, "envoy.acp.") })
	}
	before := rights
	before.Publish, before.Subscribe = others(rights.Publish), others(rights.Subscribe)
	if taken := len(rights.Publish) + len(rights.Subscribe) - len(before.Publish) - len(before.Subscribe); taken != 3 {
		t.Fatalf("the login lacks %d rights of the relay, want 3", taken)
	}
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(before)})
	env := bootEnvironment(map[string]string{"NATS_NKEY_SEED": seed})
	boot, err := resolveBootConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	said := &cmdtest.LockedBuffer{}
	views, err := dispatchViews("dispatch-views", boot, []string{server.URL()}, env, slog.New(slog.NewTextHandler(said, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(views.Close)
	source := acpview.New(acpview.OverRelay(views.Dial, answersOverACP{}), agentstream.NewMemory(), clock.Real())
	t.Cleanup(source.Close)
	stop, err := source.Subscribe(agent, func(agentstream.Frame) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	for range 3 {
		ctx := testnats.Context(t)
		_, view := source.Replay(ctx, agent)
		_, earlier := source.History(ctx, agent, contracts.AgentStreamHistoryProbe)
		_, interrupt := source.Interrupt(ctx, ctx, agent, "t1", "person:ana@example.com")
		setting := source.Set(ctx, agent, agentstream.Model, "opus", "person:ana@example.com")
		for name, err := range map[string]error{"the view": view, "earlier rows": earlier, "a stop": interrupt, "a setting": setting} {
			if !errors.Is(err, agentstream.ErrNoResponder) {
				t.Errorf("%s answered %v, want %v", name, err, agentstream.ErrNoResponder)
			}
		}
	}

	beside := testnats.Connect(t, server.AdminURL)
	go func() {
		_ = acprelay.Serve(t.Context(), beside, agent, func(context.Context) (io.ReadWriteCloser, error) {
			ours, _ := net.Pipe()
			return ours, nil
		}, slog.New(slog.DiscardHandler))
	}()
	server.Regrant(t, testnats.GrantedUser{Public: public, Grant: grantOf(rights)})
	testwait.Eventually(t, "a view opens once the login has the rights", func() bool {
		viewer, err := views.Dial(testnats.Context(t), agent)
		if err != nil {
			return false
		}
		return viewer.Close() == nil
	})
	if log := said.String(); strings.Count(log, "level=WARN") != 1 || strings.Contains(log, "level=ERROR") {
		t.Errorf("the log must say it one time, and as no error:\n%s", log)
	}
}

// TestAViewReachesAnAgentOnEitherSetOfServers: beside the first set of NATS servers, Dispatch has the set that
// native agents connect to. A view reaches an agent that serves its relay on either set, and one on the set
// that is up while the other is down. An agent that neither set serves is one that nobody serves; while one
// set is down, the view says so at once, as the plugins' stream does, and does not wait for that set.
func TestAViewReachesAnAgentOnEitherSetOfServers(t *testing.T) {
	t.Parallel()
	const onFirst, onNative, nowhere = "3b1f8b52-5a7e-4f0e-8f4f-0b6c5d1f2a91", "3b1f8b52-5a7e-4f0e-8f4f-0b6c5d1f2a92", "3b1f8b52-5a7e-4f0e-8f4f-0b6c5d1f2a93"
	seed, public := testnats.User(t)
	user := testnats.GrantedUser{Public: public, Grant: grantOf(natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords()))}
	first, native := testnats.StartGranted(t, user), testnats.StartGranted(t, user)
	env := bootEnvironment(map[string]string{"NATS_NKEY_SEED": seed, config.NativeNATSURLsVariable: native.URL()})
	boot, err := resolveBootConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(boot.NativeNATSURLs, []string{native.URL()}) {
		t.Fatalf("the set of native agents is %q, want %q", boot.NativeNATSURLs, native.URL())
	}
	plugins := agentstream.NewPair(clock.Real(), agentstream.NewNATS(testnats.Connect(t, first.AdminURL)), agentstream.NewNATS(testnats.Connect(t, native.AdminURL)))
	testwait.Eventually(t, "the plugins' stream reaches both sets", func() bool { return plugins.Up(0) && plugins.Up(1) })
	dial, closeViews, err := agentViews(boot, []string{first.URL()}, []func() bool{func() bool { return plugins.Up(0) }, func() bool { return plugins.Up(1) }}, env, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeViews)
	views := acpview.OverRelay(dial, answersOverACP{})
	for server, session := range map[*testnats.Granted]string{first: onFirst, native: onNative} {
		beside := testnats.Connect(t, server.AdminURL)
		go func() {
			_ = acprelay.Serve(t.Context(), beside, session, func(context.Context) (io.ReadWriteCloser, error) {
				ours, _ := net.Pipe()
				return ours, nil
			}, slog.New(slog.DiscardHandler))
		}()
	}
	opens := func(what, session string) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			viewer, err := views(testnats.Context(t), session)
			if err != nil {
				return false
			}
			return viewer.Close() == nil
		})
	}
	opens("a view of the agent on the first set opens", onFirst)
	opens("a view of the agent on the set of native agents opens", onNative)
	if _, err := views(testnats.Context(t), nowhere); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("a view of an agent that neither set serves answered %v, want %v", err, agentstream.ErrNoResponder)
	}
	first.Stop(t)
	testwait.Eventually(t, "the plugins' stream loses the first set", func() bool { return !plugins.Up(0) })
	opens("a view of the agent on the set of native agents opens while the first set is down", onNative)
	if _, err := views(testnats.Context(t), nowhere); !errors.Is(err, natsgo.ErrDisconnected) {
		t.Errorf("a view of an agent that the set of native agents does not serve, while the first set is down, answered %v, want %v", err, natsgo.ErrDisconnected)
	}
}
