//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestTheTopologyJobMakesAndUpdatesADeclaredStoreWhenStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:example-topology"
	keys := testnats.NewCalloutKeys(t)
	url := startPatientCallout(t, keys)
	settings := serviceSettings(t, url, keys)
	settings.Services = append(slices.Clone(exampleServices), config.NATSService{Kind: config.NATSTopology, Account: inCluster(account), AllProjects: true})
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken, StreamsOperatorMade: true}, Decide)

	declared := func(name string) int {
		return slices.IndexFunc(topology.Declared(), func(store topology.Store) bool { return store.Name() == name })
	}
	const (
		store      = "KV_" + topology.ListenerStateBucket
		undeclared = "KV_" + bus.InterestBucket
	)
	require.GreaterOrEqual(t, declared(store), 0, "the topology table declares no %s", store)
	require.Negative(t, declared(undeclared), "the topology table declares %s", undeclared)
	made := topology.Declared()[declared(store)].Config()
	made.Replicas = 1
	other := nats.StreamConfig{Name: undeclared, Subjects: []string{"$KV." + bus.InterestBucket + ".>"}}
	require.Subset(t, listenerAnswer("example-hub").Publish, []string{"$JS.API.STREAM.CREATE." + store, "$JS.API.STREAM.UPDATE." + store},
		"the listener's grant holds no create and update of %s for the setting to take out", store)

	listener := connectService(t, url, hourLong(listenerAccount), "")
	job := connectService(t, url, hourLong(account), natsgrant.TopologyInbox)
	succeedsAsTheJob := func(verb string, stream nats.StreamConfig) {
		t.Helper()
		subject, body := "$JS.API.STREAM."+verb+"."+stream.Name, encoded(t, stream)
		job.answers(t, subject, func(ctx context.Context) error {
			msg, err := job.RequestWithContext(ctx, subject, body)
			if err != nil {
				return err
			}
			var answer apiAnswer
			if err := json.Unmarshal(msg.Data, &answer); err != nil {
				return err
			}
			if answer.Error != nil {
				return fmt.Errorf("answered %s", msg.Data)
			}
			return nil
		})
	}

	listener.refused(t, "$JS.API.STREAM.CREATE."+store, made)
	succeedsAsTheJob("CREATE", made)
	raised := made
	raised.MaxAge = 2 * made.MaxAge
	listener.refused(t, "$JS.API.STREAM.UPDATE."+store, raised)
	require.Equal(t, float64(made.MaxAge), streamConfig(t, job.Conn, store)["max_age"], "%s before the Job's update", store)
	succeedsAsTheJob("UPDATE", raised)
	job.refused(t, "$JS.API.STREAM.DELETE."+store, nil)
	job.refused(t, "$JS.API.STREAM.RESTORE."+store, nil)
	job.refused(t, "$JS.API.STREAM.CREATE."+undeclared, other)
	job.refused(t, "$JS.API.STREAM.UPDATE."+undeclared, other)
	job.refused(t, "$JS.API.STREAM.CREATE."+bus.Stream, nats.StreamConfig{Name: bus.Stream})
	require.Equal(t, float64(raised.MaxAge), streamConfig(t, job.Conn, store)["max_age"], "%s after the Job's update", store)
}
