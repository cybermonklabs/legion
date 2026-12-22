package testnats

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// A server StartContainer starts with nkey users refuses a client with no credential with its
// authorization violation and admits its user, and its log, which a test reads through Logs, holds
// the line the server logs when it is ready.
func TestAnNkeyServerAdmitsItsUserAlone(t *testing.T) {
	t.Parallel()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatalf("create an nkey user: %v", err)
	}
	public, err := user.PublicKey()
	if err != nil {
		t.Fatalf("read the nkey user's public key: %v", err)
	}
	server, address := StartContainer(t, Release, NkeyUser{Public: public})
	if conn, err := nats.Connect(address, nats.Timeout(5*time.Second), nats.NoReconnect()); err == nil {
		conn.Close()
		t.Fatalf("the server at %s admitted a client with no credential", address)
	} else if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("the server at %s refused a client with no credential with %v, not its authorization violation", address, err)
	}
	conn, err := nats.Connect(address, nats.Nkey(public, user.Sign), nats.Name(t.Name()), nats.Timeout(5*time.Second), nats.NoReconnect())
	if err != nil {
		t.Fatalf("the server at %s refused its own nkey user: %v", address, err)
	}
	conn.Close()
	logs, err := server.Logs()
	if err != nil {
		t.Fatal(err)
	}
	if want := "Server is ready"; !strings.Contains(logs, want) {
		t.Errorf("the server's log holds no line containing %q:\n%s", want, logs)
	}
}
