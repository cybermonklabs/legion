package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/relay"
	"github.com/sjawhar/envoy/agenthost/transport"
	"github.com/sjawhar/envoy/cipherclient"
)

func init() {
	transport.Register(transport.Relay, func(config transport.Config) (abi.Inbound, error) {
		return relay.New(config.Settings, config.Session, config.Broker)
	})
}

type selectedInbound struct {
	abi.Inbound
	status func() transport.Status
	renew  func(context.Context) error
}

func openSessionInbound(ctx context.Context, config transport.Config) (selectedInbound, error) {
	if _, err := transport.Select(config, nil); err != nil {
		return selectedInbound{}, err
	}
	broker, err := transport.SessionBroker(config)
	if err != nil {
		return selectedInbound{}, fmt.Errorf("prepare the session's broker credential: %w", err)
	}
	config.Broker = broker
	var token *cipherclient.Token
	if config.Broker != nil {
		var err error
		token, err = config.Broker.Token(ctx)
		if err != nil {
			return selectedInbound{}, fmt.Errorf("trade the session's broker credential: %w", err)
		}
	}
	controller, err := transport.New(config, token)
	if err != nil {
		return selectedInbound{}, err
	}
	inbound := selectedInbound{Inbound: controller, status: controller.Status}
	if config.Broker != nil {
		inbound.renew = func(ctx context.Context) error {
			var last string
			return config.Broker.Run(ctx, func(ctx context.Context, token *cipherclient.Token) error {
				if err := controller.Switch(ctx, token); err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if err.Error() != last {
						last = err.Error()
						slog.Warn("the session's renewed credential does not select a receiver", "error", err)
					}
					return nil
				}
				last = ""
				return nil
			})
		}
	}
	return inbound, nil
}
