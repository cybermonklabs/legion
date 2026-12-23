package bus

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A client's HubBuild is the version and git_commit its server's INFO named when the bus dialled
// it, the build a HubGate checks, and a connection the bus did not dial has none.
func TestAClientsHubBuildIsTheBuildItsServerAnnounced(t *testing.T) {
	t.Parallel()
	address, _, _ := fakeHub(t, listed)
	conn, err := Dial(t.Name(), []string{"nats://" + address}, lookupOf(nil))
	if err != nil {
		t.Fatalf("dial the fake hub: %v", err)
	}
	t.Cleanup(conn.Close)
	if build, err := (&Client{Conn: conn}).HubBuild(testwait.Context(t)); err != nil || build != listed {
		t.Errorf("the client's HubBuild is %+v (%v), want %+v", build, err, listed)
	}

	plain, err := nats.Connect("nats://" + address)
	if err != nil {
		t.Fatalf("connect to the fake hub with nats.go alone: %v", err)
	}
	t.Cleanup(plain.Close)
	if build, err := (&Client{Conn: plain}).HubBuild(testwait.Context(t)); err == nil {
		t.Errorf("a connection the bus did not dial has HubBuild %+v, want an error", build)
	}
}
