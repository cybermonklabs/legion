// Package buckettest is the hub a test of Dispatch's routes writes the bucket envoy_private_projects
// on: one nats-server with JetStream, and the clients of a Dispatch that connects to it with a
// service token. A test that serves a router or an API over a bucket calls StartHub rather than
// starting a hub of its own, and reads the limited-members entry the hub holds with LimitedMembers.
package buckettest

import (
	"errors"
	"fmt"
	"net/url"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testnats"
)

// maxPayload is the hub's max payload: small, so a project that lists a few hundred people has a
// value past it, and large enough for every request a write sends.
const maxPayload = 8192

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
`, maxPayload, privatebucket.Bucket), []string{"-js"}, false)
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

// LimitedMembers is the bucket's limited-members entry as the hub holds it, read through writer,
// with the entry's bytes and its revision: the zero LimitedMembers, no bytes and revision 0 while
// the hub holds no bucket or no such key. It fails t when the bucket or the key cannot be read, or
// the key holds no limited-members record.
func LimitedMembers(t testing.TB, writer *bus.Client) (privatebucket.LimitedMembers, []byte, uint64) {
	t.Helper()
	kv, err := writer.JS().KeyValue(privatebucket.Bucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return privatebucket.LimitedMembers{}, nil, 0
	}
	if err != nil {
		t.Fatalf("open the bucket %s: %v", privatebucket.Bucket, err)
	}
	entry, err := kv.Get(privatebucket.LimitedMembersKey)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return privatebucket.LimitedMembers{}, nil, 0
	}
	if err != nil {
		t.Fatalf("read the key %s: %v", privatebucket.LimitedMembersKey, err)
	}
	value, err := privatebucket.Decode(privatebucket.LimitedMembersKey, entry.Value())
	limited, ok := value.(privatebucket.LimitedMembers)
	if err != nil || !ok {
		t.Fatalf("the key %s holds %s, no limited-members record: %v", privatebucket.LimitedMembersKey, entry.Value(), err)
	}
	return limited, entry.Value(), entry.Revision()
}
