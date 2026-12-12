// Command withid is storewithoutid's call of Store passing a publication id, which compiles: the
// control of TestAStoreWithoutAPublicationIDDoesNotCompile.
package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func main() {
	client, err := bus.Connect([]string{"nats://127.0.0.1:4222"})
	if err != nil {
		panic(err)
	}
	defer client.Close()
	if _, err := client.Store(context.Background(), "notifications.agent.ses_a", "evt-1", contracts.Envelope{EventID: "evt-1"}); err != nil {
		panic(err)
	}
}
