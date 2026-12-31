package core_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func TestTheContainmentEdgeWaitingHandoffStaysWithItsMachine(t *testing.T) {
	t.Parallel()
	const otherMachine = "other.edge"
	otherGrant, err := natsgrant.Edge(otherMachine, []string{"P1"})
	require.NoError(t, err)
	ownGrant, err := natsgrant.Edge(rigEdge, []string{"P1"})
	require.NoError(t, err)
	widened := ownGrant
	widened.Publish = append(slices.Clone(widened.Publish), bus.EdgeWaitingSubjects)
	widened.Subscribe = append(slices.Clone(widened.Subscribe), bus.EdgeWaitingReplyPrefix+">")
	other := &rigStatic{name: "other-edge", account: natslayout.ClientsAccount, grant: otherGrant}
	control := &rigStatic{name: "edge-with-other-machines-grants", account: natslayout.ClientsAccount, grant: widened}
	in := productionInputs(t, []string{rigEdge, otherMachine})
	r := startStepRig(t, natslayout.StepContainment, &in, "released", other, control)
	edge, err := service(t, r.s.url, natsgrant.KindEdgeListener, "", "")
	require.NoError(t, err)
	listener := static(t, r.s.url, rigListener, r.hub.seeds[rigListener])
	requests, err := listener.QueueSubscribeSync(bus.EdgeWaitingSubjects, bus.EdgeWaitingQueue)
	require.NoError(t, err)
	require.NoError(t, listener.Flush())
	for _, conn := range []*rigClient{edge, listener} {
		require.Equal(t, natslayout.ClientsAccount, r.s.account(t, conn.Conn))
	}
	roundTrip := func(t *testing.T, requester *rigClient, machine string) {
		t.Helper()
		reply := bus.EdgeWaitingMachineReplyPrefix(machine) + "answer"
		answer, err := requester.SubscribeSync(reply)
		require.NoError(t, err)
		defer func() { _ = answer.Unsubscribe() }()
		require.NoError(t, requester.Flush())
		require.NoError(t, requester.LastError())
		const request = `{"session":"ses-waiting","stream_id":"notification-stream","sequence":7}`
		require.NoError(t, requester.PublishRequest(bus.EdgeWaitingSubject(machine), reply, []byte(request)))
		received, err := requests.NextMsgWithContext(rigContext(t))
		require.NoError(t, err)
		require.Equal(t, bus.EdgeWaitingSubject(machine), received.Subject)
		require.Equal(t, request, string(received.Data))
		require.Equal(t, reply, received.Reply)
		require.NoError(t, listener.Publish(received.Reply, []byte(`{"stored":true}`)))
		got, err := answer.NextMsgWithContext(rigContext(t))
		require.NoError(t, err)
		require.Equal(t, `{"stored":true}`, string(got.Data))
	}
	roundTrip(t, edge, rigEdge)
	roundTrip(t, static(t, r.s.url, other.name, other.seed), otherMachine)
	outsiders := map[string]*rigClient{
		"another edge": edge,
		"host":         static(t, r.s.url, rigHost, r.hub.seeds[rigHost]),
		"session":      mustConnect(t, r.s.url, rigSessions),
		"dispatch":     static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch]),
	}
	for name, conn := range outsiders {
		t.Run(name, func(t *testing.T) {
			requireRefusedPublish(t, conn, bus.EdgeWaitingSubject(otherMachine), "", []byte(`{"session":"forged"}`))
			before := conn.LastError()
			_, err := conn.SubscribeSync(bus.EdgeWaitingMachineReplyPrefix(otherMachine) + ">")
			require.NoError(t, err)
			requireNewViolation(t, conn, before, "Subscription", bus.EdgeWaitingMachineReplyPrefix(otherMachine)+">")
			requireRefusedPublish(t, conn, bus.EdgeWaitingMachineReplyPrefix(otherMachine)+"answer", "", []byte(`{"stored":true}`))
		})
	}
	t.Run("control: widened edge can ask and read as another machine", func(t *testing.T) {
		roundTrip(t, static(t, r.s.url, control.name, control.seed), otherMachine)
	})
}
