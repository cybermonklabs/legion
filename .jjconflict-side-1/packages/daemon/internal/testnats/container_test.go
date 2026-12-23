package testnats

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A server StartContainer starts with nkey users refuses a client with no credential with its
// authorization violation and admits its user, and its log, which a test reads through Logs, comes
// to hold the line the server logs when it is ready. The image helper writes the container's log
// to its file as the log comes, while its start answers once its own read of the log has found
// that line, so the line can reach the file after the start has answered and after the connects:
// the row waits for it (testwait.Until, which ends at the end of its span or at the test binary's
// deadline less testwait.Margin, whichever comes first).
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
	const ready = "Server is ready"
	testwait.Until(t, "the server's log to hold a line containing "+`"`+ready+`"`+" (the last read is the log)", func() (string, bool) {
		logs, err := server.Logs()
		if err != nil {
			t.Fatal(err)
		}
		return logs, strings.Contains(logs, ready)
	})
}
