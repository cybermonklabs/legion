//go:build !testhooks

package bustest

import natsgo "github.com/nats-io/nats.go"

func markFixture(*natsgo.Conn) {}
