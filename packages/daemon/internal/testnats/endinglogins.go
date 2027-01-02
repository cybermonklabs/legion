package testnats

import (
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// StartEndingServiceLogins starts a server with JetStream that ends each login of a service
// natsgrant.MailLoginLife after it began, as the deployed hub does and as the role service requires. It
// checks no token: every login has all rights, and one that names no service user has no end.
func StartEndingServiceLogins(t testing.TB) string {
	t.Helper()
	hub, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true,
		JetStream: true, StoreDir: t.TempDir(), CustomClientAuthentication: endingServiceLogins{}})
	if err != nil {
		t.Fatalf("make the NATS server that ends the logins of services: %v", err)
	}
	hub.Start()
	t.Cleanup(func() {
		hub.Shutdown()
		hub.WaitForShutdown()
	})
	if !hub.ReadyForConnections(readinessTimeout) {
		t.Fatalf("the NATS server that ends the logins of services took no connection within %s", readinessTimeout)
	}
	return hub.ClientURL()
}

type endingServiceLogins struct{}

func (endingServiceLogins) Check(login server.ClientAuthentication) bool {
	if natscred.IsServiceUser(login.GetOpts().Username) {
		login.RegisterUser(&server.User{ConnectionDeadline: time.Now().Add(natsgrant.MailLoginLife)})
	}
	return true
}
