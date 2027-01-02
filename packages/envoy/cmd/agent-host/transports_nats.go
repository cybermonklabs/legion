//go:build agenthost_nats

package main

import (
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/native"
	"github.com/sjawhar/envoy/agenthost/todayhub"
	"github.com/sjawhar/envoy/agenthost/transport"
)

func init() {
	transport.Register(transport.Today, func(config transport.Config) (abi.Inbound, error) {
		return todayhub.New(config.TodayServers(), config.Lookup, config.Broker)
	})
	transport.Register(transport.Native, native.New)
}
