package gcp_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

func TestClusteredNatsHubRefusesANameThatIsNoDNS1035Label(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	requireClusteredRefusals(t, []clusteredRefusal{
		{"a name starting with a digit", func(a *A) { a.Name = "9nats" }, "name", []string{`name "9nats"`, "DNS-1035"}},
	})
}
