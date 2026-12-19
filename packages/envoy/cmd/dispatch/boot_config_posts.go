package main

import "github.com/sjawhar/envoy/internal/dispatch/api"

func fillPostsDepsInput(boot bootConfig, input *api.PostsDepsInput) {
	input.OutboxPublishes = !boot.NATSDisabled
}
