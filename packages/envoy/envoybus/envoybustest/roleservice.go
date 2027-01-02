package envoybustest

import (
	"context"
	"log/slog"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/server"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ProvisionRoleStores makes each store of the role service that the server lacks, and leaves every role to the listeners.
func ProvisionRoleStores(js natsgo.JetStreamContext) error {
	return rolestoretest.ProvisionOn(js)
}

type roleSends func(context.Context, native.RoleSendRequest) (native.RoleSendAnswer, error)

func (answer roleSends) Send(ctx context.Context, _ server.Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	return answer(ctx, request)
}

// ServeRoleSends serves the role service's sends on conn until the test ends, and answers each of them with answer.
func ServeRoleSends(t testing.TB, conn *natsgo.Conn, answer func(context.Context, native.RoleSendRequest) (native.RoleSendAnswer, error), logger *slog.Logger) {
	t.Helper()
	ctx := testwait.Context(t)
	endpoint, err := server.Serve(conn, roleSends(answer), nil, server.NewSends(metrics.New()), logger)
	if err != nil {
		t.Fatalf("serve the role service: %v", err)
	}
	t.Cleanup(func() { _ = endpoint.Stop(ctx) })
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("wait until the server knows the role service: %v", err)
	}
}
