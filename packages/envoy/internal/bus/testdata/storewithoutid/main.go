// Command storewithoutid calls Store with no publication id, which must not compile
// (TestAStoreWithoutAPublicationIDDoesNotCompile).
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
	if _, err := client.Store(context.Background(), "notifications.agent.ses_a", contracts.Envelope{EventID: "evt-1"}); err != nil {
		panic(err)
	}
}
