package bus_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheAdviceForAMissingStoreOfTheRoleServiceNamesNoListener(t *testing.T) {
	t.Parallel()
	for _, stream := range natsgrant.RoleServiceStores() {
		for _, operatorMade := range []bool{false, true} {
			if said := bus.MissingStore(stream, operatorMade, false, nil).Error(); !strings.Contains(said, stream) || !strings.Contains(said, "cmd/role-service/README.md") || strings.Contains(said, "listener") {
				t.Errorf("the error of a missing %s, in a process that makes no store: %t, is %q, want the role service's guide and no listener", stream, operatorMade, said)
			}
		}
	}
}
