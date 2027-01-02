package app

import (
	"context"
	"fmt"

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
	return selectedInbound{Inbound: controller, status: controller.Status, renew: func(ctx context.Context) error {
		return config.Broker.Run(ctx, controller.Switch)
	}}, nil
}
