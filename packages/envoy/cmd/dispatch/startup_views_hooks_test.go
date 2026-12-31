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

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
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
	views, err := dispatchViews(boot, []string{server.URL()}, env, slog.New(slog.NewTextHandler(said, nil)))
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
