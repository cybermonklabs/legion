package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

const (
	natsAccessStartWait   = 5 * time.Second
	natsAccessFollowEvery = 10 * time.Second
	natsAccessLineEvery   = time.Minute

	roleServiceReplies    = "role_service_replies"
	roleServiceConnection = "dispatch-role-service"
)

type natsAccess struct {
	name  string
	right interface {
		AwaitReplies(ctx context.Context) error
		ReplyState() (envoybus.ReplyState, string)
		WasConfirmed() bool
	}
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
	for {
		now := clk.Now()
		for _, access := range a {
			state, words := access.right.ReplyState()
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
