// Package buckettest is the hub a test of Dispatch's routes writes the bucket envoy_private_projects
// on: one nats-server with JetStream, and the clients of a Dispatch that connects to it with a
// service token. A test that serves a router or an API over a bucket calls StartHub rather than
// starting a hub of its own.
package buckettest

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testnats"
)

// MaxPayload is the hub's max payload: small, so a project that lists a few hundred people has a
// value past it, and large enough for every request a write sends.
const MaxPayload = 8192

// StartHub starts one nats-server with JetStream and connects two clients to it, as a Dispatch that
// connects with a service token does: writer, whose user holds every subject, and putDenied, whose
// user holds every subject but the bucket's keys ($KV.envoy_private_projects.>), so it opens and
// creates the bucket, and the hub refuses each key it puts. Both close, and the hub stops, when t
// ends.
func StartHub(t testing.TB) (writer, putDenied *bus.Client) {
	t.Helper()
	_, uri := testnats.StartConfig(t, fmt.Sprintf(`max_payload: %d
jetstream {}
authorization {
  users = [
    { user: writer, password: writer, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
    { user: putdenied, password: putdenied, permissions: { publish: { allow: [">"], deny: ["$KV.%s.>"] }, subscribe: { allow: [">"] } } }
  ]
}
`, MaxPayload, privatebucket.Bucket), []string{"-js"}, false)
	connect := func(user string) *bus.Client {
		t.Helper()
		target, err := url.Parse(uri)
		if err != nil {
			t.Fatalf("parse the hub URL %q: %v", uri, err)
		}
		target.User = url.UserPassword(user, user)
		client, err := bus.Connect([]string{target.String()}, bus.WithName("dispatch-access-bucket-"+user), bus.WithEnvironment(testnats.SeedOnly("")))
		if err != nil {
			t.Fatalf("connect %s: %v", user, err)
		}
		t.Cleanup(client.Close)
		return client
	}
	return connect("writer"), connect("putdenied")
}
