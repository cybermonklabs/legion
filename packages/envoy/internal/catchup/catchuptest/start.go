//go:build (natslive || catchupload) && unix

package catchuptest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Start is a service of New started on cluster, whose stores the test has made: it returns once
// the service serves its endpoints and every member of cluster holds the interest of each, so a
// request through any member reaches it. A stored read reaches it only once it covers a rate slot,
// which the process's monotonic clock lets it take some 40 seconds after it serves.
func Start(t testing.TB, cluster *testnats.CatchupCluster, extra ...string) *catchup.Service {
	t.Helper()
	return StartWith(t, cluster, nil, extra...)
}

// StartWith is Start of a service of NewWith.
func StartWith(t testing.TB, cluster *testnats.CatchupCluster, configure func(*catchup.Config), extra ...string) *catchup.Service {
	t.Helper()
	service := NewWith(t, cluster, configure, extra...)
	StartService(t, cluster, service)
	return service
}

// StartService starts service, one NewWith made, and returns once it serves its endpoints and every
// member of cluster holds the interest of each. The service's Start returns before it serves, which
// waits for its first sending connection's witness, and another replica's endpoints may give every
// member that interest already, so the wait reads the service's own serving first.
func StartService(t testing.TB, cluster *testnats.CatchupCluster, service *catchup.Service) {
	t.Helper()
	if err := service.Start(testnats.Context(t)); err != nil {
		t.Fatalf("start the catch-up service: %v", err)
	}
	testwait.Until(t, "the catch-up service to serve its endpoints", func() (bool, bool) {
		serving := catchup.ServingForTest(service)
		return serving, serving
	})
	for _, subject := range EndpointSubjects() {
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
}
