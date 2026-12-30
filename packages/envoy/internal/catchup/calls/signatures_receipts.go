package calls

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Receipt answers the call receipt.
func (c *Calls) Receipt(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error) {
	panic("signature only")
}

// Refuse answers the call refuse.
func (c *Calls) Refuse(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
	panic("signature only")
}
