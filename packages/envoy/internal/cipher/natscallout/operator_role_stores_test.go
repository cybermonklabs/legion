//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

var roleServiceStores = []string{
	"KV_envoy_role_groups", "KV_envoy_role_groups_copy", "KV_envoy_role_leases", "KV_envoy_role_outcomes", "KV_envoy_role_succession",
	"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3",
}

func storeStanding(t *testing.T, admin *nats.Conn, store string) map[string]any {
	t.Helper()
	var info map[string]any
	require.NoError(t, json.Unmarshal(succeeds(t, admin, "$JS.API.STREAM.INFO."+store, nil).raw, &info))
	return map[string]any{"created": info["created"], "config": info["config"], "state": info["state"]}
}

func (o *operatorConn) deletes(t *testing.T, store string) {
	t.Helper()
	subject := "$JS.API.STREAM.DELETE." + store
	var msg *nats.Msg
	refused, err := o.refusedFirst(t, subject, func(ctx context.Context) (err error) {
		msg, err = o.RequestWithContext(ctx, subject, nil)
		return err
	})
	require.False(t, refused, "the server refused the operator's %s", subject)
	require.NoError(t, err, "%s", subject)
	var answer apiAnswer
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s answered %q", subject, msg.Data)
	require.Nil(t, answer.Error, "%s was answered: %s", subject, msg.Data)
}

// Outside a hold the operator deletes each of the role service's nine stores by its name, and that is
// all it may do to them: a purge, a read of a message, a create and an update are refused, and so is
// the delete of any other store and the same delete by another login. The server leaves the store as it
// was after each refusal.
func TestTheOperatorDeletesTheRoleServicesStores(t *testing.T) {
	t.Parallel()
	r := newOperatorRig(t, nil)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	admin, js := r.admin(t)
	listener := connectService(t, r.url, hourLong(listenerAccount), "")
	others := []string{"ENVOY_ROLE_MAILBOXES_4", "KV_envoy_role_other", kvBucket(bus.InterestBucket)}
	subjectOf := func(store string) string { return "role.stores." + store }
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
		t.Run(string(phase), func(t *testing.T) {
			r.setPhase(t, phase)
			seen := r.decisions.count(operatorName)
			operator := r.connectOperator(t, hourLong(operatorAccount))
			requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), phase)
			made := map[string]map[string]any{}
			for _, store := range slices.Concat(others, roleServiceStores) {
				testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: store, Subjects: []string{subjectOf(store)}, Storage: nats.MemoryStorage})
				t.Cleanup(func() {
					if err := js.DeleteStream(store); !errors.Is(err, nats.ErrStreamNotFound) {
						require.NoError(t, err)
					}
				})
				writeWhenRouted(t, "the admin's message to "+store, func() error {
					_, err := js.Publish(subjectOf(store), []byte("kept"))
					return err
				})
				made[store] = storeStanding(t, admin, store)
			}
			refused := func(conn *operatorConn, who, call, store string, body any) {
				t.Helper()
				subject := "$JS.API.STREAM." + call + "." + store
				require.NoError(t, conn.outcome(t, subject, body), "the %s's %s was not refused", who, subject)
				require.Equal(t, made[store], storeStanding(t, admin, store), "%s changed by the %s's refused %s", store, who, subject)
			}
			for _, store := range others {
				refused(operator, "operator", "DELETE", store, nil)
			}
			for _, store := range roleServiceStores {
				refused(listener, "listener", "DELETE", store, nil)
				refused(operator, "operator", "PURGE", store, nil)
				refused(operator, "operator", "MSG.GET", store, map[string]any{"seq": 1})
				refused(operator, "operator", "CREATE", store,
					map[string]any{"name": store, "subjects": []string{subjectOf(store)}, "storage": "memory"})
				refused(operator, "operator", "UPDATE", store,
					map[string]any{"name": store, "subjects": []string{subjectOf(store), subjectOf(store) + ".more"}, "storage": "memory"})
			}
			for _, store := range roleServiceStores {
				operator.deletes(t, store)
				requireStreamGone(t, js, store)
			}
			for _, store := range others {
				require.Equal(t, made[store], storeStanding(t, admin, store), "%s changed by the deletes of the nine", store)
			}
		})
	}
}
