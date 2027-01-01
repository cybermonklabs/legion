package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	natsAccessStartWait   = 5 * time.Second
	natsAccessFollowEvery = 10 * time.Second
	natsAccessLineEvery   = time.Minute
	natsAccessCheckEvery  = 30 * time.Second

	roleServiceReplies     = "role_service_replies"
	roleServiceConnection  = "dispatch-role-service"
	sessionEndpointReplies = "session_endpoint_replies"
	sessionPresence        = "session_presence"
	sessionsConnection     = "dispatch-sessions"
	sessionSendsConnection = "dispatch-session-sends"
	fanoutReplies          = "fanout_replies"
	fanoutConnection       = "dispatch-fanout"
)

type natsAccess struct {
	name  string
	right interface {
		AwaitReplies(ctx context.Context) error
		ReplyState() (envoybus.ReplyState, string)
		WasConfirmed() bool
	}
	check func(ctx context.Context) error
}

type presenceRight struct {
	sessions interface {
		CheckPresence(ctx context.Context) error
		PresenceState() (envoybus.ReplyState, string)
		PresenceWasConfirmed() bool
	}
}

func (p presenceRight) AwaitReplies(ctx context.Context) error { return p.sessions.CheckPresence(ctx) }
func (p presenceRight) WasConfirmed() bool                     { return p.sessions.PresenceWasConfirmed() }
func (p presenceRight) ReplyState() (envoybus.ReplyState, string) {
	state, words := p.sessions.PresenceState()
	if state == envoybus.RepliesPending {
		state = envoybus.RepliesNotConnected
	}
	return state, words
}

type natsAccesses []natsAccess

func (a natsAccesses) awaitStart(ctx context.Context, clk clock.Clock) {
	waiting, cancel := clk.WithTimeout(ctx, natsAccessStartWait)
	defer cancel()
	for _, access := range a {
		_ = access.right.AwaitReplies(waiting)
	}
}

func (a natsAccesses) missing() []string {
	var names []string
	for _, access := range a {
		state, _ := access.right.ReplyState()
		if (state == envoybus.RepliesPending || state == envoybus.RepliesRefused) && !access.right.WasConfirmed() {
			names = append(names, access.name)
		}
	}
	return names
}

func (a natsAccesses) refused() []string {
	names := []string{}
	for _, access := range a {
		if state, _ := access.right.ReplyState(); state == envoybus.RepliesRefused {
			names = append(names, access.name)
		}
	}
	return names
}

func (a natsAccesses) stateOf(name string) *envoybus.ReplyState {
	for _, access := range a {
		if access.name == name {
			state, _ := access.right.ReplyState()
			return &state
		}
	}
	return nil
}

func (a natsAccesses) follow(ctx context.Context, clk clock.Clock, log *slog.Logger) {
	told := make(map[string]time.Time, len(a))
	checkAt := clk.Now().Add(natsAccessCheckEvery)
	for {
		now := clk.Now()
		due := !now.Before(checkAt)
		if due {
			checkAt = now.Add(natsAccessCheckEvery)
		}
		for _, access := range a {
			state, words := access.right.ReplyState()
			if due && access.check != nil && state != envoybus.RepliesConfirmed {
				_ = access.check(ctx)
				state, words = access.right.ReplyState()
			}
			last, before := told[access.name]
			if state != envoybus.RepliesRefused || before && now.Sub(last) < natsAccessLineEvery {
				continue
			}
			told[access.name] = now
			log.Error("dispatch: NATS access is missing", "access", access.name, "error", words)
		}
		if clk.Sleep(ctx, natsAccessFollowEvery) != nil {
			return
		}
	}
}

func connectRoleService(caller dispatchenvoy.RoleCaller, urls []string, lookup func(string) (string, bool), credential natscred.Credential) (*envoybus.RoleService, error) {
	return envoybus.ConnectRoleService(roleServiceConnection, urls, lookup, caller.ReplyPrefix, caller.Subject, envoybus.WithRoleServiceCredential(credential))
}

func connectSessions(machineID string, urls []string, lookup func(string) (string, bool), credential natscred.Credential, logger bus.DialOption) (*envoybus.DispatchSessions, *envoybus.Publisher, error) {
	handed, err := bus.WithProcessCredential(credential)
	if err != nil {
		return nil, nil, err
	}
	sessions, err := envoybus.ConnectDispatchSessions(sessionsConnection, urls, lookup, natsgrant.DispatchEndpointsReplyPrefix(machineID), bus.ListenerSpelling(machineID), handed, logger)
	if err != nil {
		return nil, nil, err
	}
	sends, err := envoybus.ConnectPublisher(sessionSendsConnection, urls, lookup, natsgrant.DispatchPublisherReplyPrefix(machineID), envoybus.PublisherClocks{}, handed, logger)
	if err != nil {
		sessions.Close()
		return nil, nil, err
	}
	return sessions, sends, nil
}

func connectFanout(urls []string, lookup func(string) (string, bool), credential natscred.Credential, logger bus.DialOption) (*envoybus.DispatchFanout, error) {
	handed, err := bus.WithProcessCredential(credential)
	if err != nil {
		return nil, err
	}
	return envoybus.ConnectDispatchFanout(fanoutConnection, urls, lookup, handed, logger)
}
