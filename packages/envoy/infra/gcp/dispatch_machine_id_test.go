package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

// envoy-dispatch and the listener beside it read one ENVOY_MACHINE_ID, the component's hostname:
// the machine id Dispatch's NATS user is granted under (natsgrant.Dispatch: the listener's beside
// it), which names the reply subjects of the coverage asks a replica under DISPATCH_CI_LOOPS=intake
// sends the intake processor. The component renders it into both containers from the one value, so
// an apply that turns intake mode on sets no machine id of its own and the two copies cannot differ
// (dispatch://INFRA-8421/comment/4d38543a-04b3-493b-8cf4-48163ac0839e). Each row reads the value of
// both containers, with the default hostname, another hostname, and in-cluster NATS, where no
// front door's proxy runs.
func TestDispatchAndItsListenerReadOneMachineID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		hostname string
		edit     func(*gcp.DispatchArgs)
	}{
		{"the default hostname", "example-dispatch", func(*gcp.DispatchArgs) {}},
		{"another hostname", "other-dispatch", func(a *gcp.DispatchArgs) { a.Hostname = "other-dispatch" }},
		{"in-cluster NATS", "example-dispatch", setInClusterNats},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := dispatchArgs()
			row.edit(args)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			app := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, row.hostname), "envoy-dispatch"))
			listener := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, row.hostname+"-listener"), "envoy-listener"))
			require.Equal(t, row.hostname, listener["ENVOY_MACHINE_ID"], "the listener runs as machine <hostname>")
			require.Equal(t, listener["ENVOY_MACHINE_ID"], app["ENVOY_MACHINE_ID"], "envoy-dispatch reads the listener's machine id")
		})
	}
}
