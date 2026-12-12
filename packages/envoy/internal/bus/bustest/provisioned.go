package bustest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Provisioned applies the table to the server at url (testnats.Provisioned, with none of its
// options) and returns a client connected there through bus.Connect with opts, closed when the
// test ends (Close). url is one server's URL, or a cluster's, each member's URL joined by commas
// (testnats.Cluster.URL), which the client takes as a list. It is the fixture of every test
// outside package bus whose program no longer makes its stores: the provisioning step makes them,
// and the program connects to what it made. The internal tests of package bus call
// testnats.Provisioned and bus.Connect themselves, since they cannot import this package. A failed
// provisioning or connect fails t.
func Provisioned(t testing.TB, url string, opts ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return ProvisionedWith(t, url, nil, opts...)
}

// ProvisionedWith is Provisioned with the provisioning's own options, provOpts
// (testnats.ProvisionOption: the copies, a cap on the byte limits, a row's byte or message limit
// or discard rule), and the client's, busOpts.
func ProvisionedWith(t testing.TB, url string, provOpts []testnats.ProvisionOption, busOpts ...bus.ConnectOption) *bus.Client {
	t.Helper()
	testnats.Provisioned(t, url, provOpts...)
	client, err := bus.Connect(strings.Split(url, ","), busOpts...)
	if err != nil {
		t.Fatalf("connect to the provisioned server %s: %v", url, err)
	}
	t.Cleanup(func() { Close(t, client) })
	return client
}
