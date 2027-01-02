package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/answerreply"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
)

type messageTurnFlags struct {
	relayActor, roleOwner, dispatchURL string
}

func (f *messageTurnFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.relayActor, "relay-actor", "", "the service that relays Dispatch and Envoy messages into sessions (service:<name>): "+
		"only its messages carry a reply grant; with --role-owner, it turns on migrated Legion roles' message turns")
	cmd.Flags().StringVar(&f.roleOwner, "role-owner", "", "the service that owns the migrated role sessions and alone gives their assigned work "+
		"(service:<name>), never the relay")
	if cmd.Name() != "gateway" {
		cmd.Flags().StringVar(&f.dispatchURL, "reply-dispatch-url", "", "the Dispatch that message turns reply to, each with its session's own broker "+
			"token traded through the AGENT_SECRETS_* environment; empty refuses every reply")
	}
}

type messageTurnActors struct {
	relay, owner event.Actor
}

func (f messageTurnFlags) actors() (messageTurnActors, error) {
	switch {
	case f.relayActor == "" && f.roleOwner == "":
		if f.dispatchURL != "" {
			return messageTurnActors{}, errors.New("--reply-dispatch-url needs --relay-actor and --role-owner")
		}
		return messageTurnActors{}, nil
	case f.relayActor == "" || f.roleOwner == "":
		return messageTurnActors{}, errors.New("give --relay-actor and --role-owner together: message turns need both")
	}
	relay, err := serviceActor("--relay-actor", f.relayActor)
	if err != nil {
		return messageTurnActors{}, err
	}
	owner, err := serviceActor("--role-owner", f.roleOwner)
	if err != nil {
		return messageTurnActors{}, err
	}
	if relay == owner {
		return messageTurnActors{}, fmt.Errorf("--relay-actor and --role-owner both name %s: a relayed message would give assigned work", relay)
	}
	return messageTurnActors{relay: relay, owner: owner}, nil
}

func serviceActor(flag, text string) (event.Actor, error) {
	actor, err := parseHarnessActor(flag, text)
	if err != nil {
		return event.Actor{}, err
	}
	if actor.Kind != event.ActorService {
		return event.Actor{}, fmt.Errorf("%s %q must name a service (service:<name>)", flag, text)
	}
	return actor, nil
}

func (a messageTurnActors) gateway(opts gateway.Options) gateway.Options {
	opts.RelayActor, opts.AssignActor = a.relay, a.owner
	return opts
}

func (f messageTurnFlags) messageTurns(a messageTurnActors, getenv func(string) string) (driver.MessageTurns, error) {
	turns := driver.MessageTurns{Relay: a.relay, RoleOwner: a.owner}
	if a.relay != (event.Actor{}) && f.dispatchURL != "" {
		client := answerreply.Client{BaseURL: f.dispatchURL}
		if err := client.Check(); err != nil {
			return driver.MessageTurns{}, fmt.Errorf("--reply-dispatch-url: %w", err)
		}
		if strings.TrimSpace(getenv(cipherclient.IdentityVar)) == cipherclient.IdentityTokenFile {
			return driver.MessageTurns{}, fmt.Errorf("--reply-dispatch-url: %s is %s, one session's token, but a harness replies for each of its sessions with its own",
				cipherclient.IdentityVar, cipherclient.IdentityTokenFile)
		}
		turns.Replies = driver.DispatchReplies{Client: client, Credentials: &brokerCredentials{getenv: getenv}}
	}
	return turns, nil
}

type brokerCredentials struct {
	getenv func(string) string
	mu     sync.Mutex
	held   map[uuid.UUID]answerreply.Credential
}

func (b *brokerCredentials) DispatchCredential(_ context.Context, sid uuid.UUID) (answerreply.Credential, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cred, ok := b.held[sid]; ok {
		return cred, nil
	}
	client, err := answerreply.BrokerClient(func(name string) string {
		if name == cipherclient.SessionVar {
			return sid.String()
		}
		return b.getenv(name)
	})
	if err != nil {
		return nil, err
	}
	cred := answerreply.BrokerCredential(client)
	if b.held == nil {
		b.held = map[uuid.UUID]answerreply.Credential{}
	}
	b.held[sid] = cred
	return cred, nil
}
