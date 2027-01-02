package main

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
)

const brokerAccountToken = "the-account-token-of-dispatch"

type brokerRig struct {
	*cipherfake.Broker
	URL string
}

func newBrokerRig(t *testing.T) *brokerRig {
	t.Helper()
	broker := cipherfake.New()
	server := httptest.NewServer(broker)
	t.Cleanup(server.Close)
	return &brokerRig{Broker: broker, URL: server.URL}
}
