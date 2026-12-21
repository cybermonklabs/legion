//go:build natslive

package catchup_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// The role service's bucket of role leases, which the rig makes and catch-up holds no grant on:
// across a registration and its confirmation the last sequence of its stream stays where the rig
// left it, and nothing of the catch-up service names the bucket or its stream. That is no subject
// the replica sent on any of its connections from its start, whose reads take every store it uses
// by name, the confirmation's write among them; no endpoint its $SRV.INFO answer lists, and no
// subject an endpoint is declared on; none of the session account's exports; and no name, subject
// or durable of a store the service reads. The grant of the service's storage identity refuses a
// write of the bucket.
func TestCatchupNeitherWritesNorNamesTheRoleLeasesBucket(t *testing.T) {
	r := newRig(t, rigConfig{})
	leased := r.roleLeasesLast()
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair == nil {
		t.Fatalf("the registration left the head %+v, want its confirmation", h)
	}
	if got := r.roleLeasesLast(); got != leased {
		t.Errorf("the registration and its confirmation moved the role leases' last sequence from %d to %d", leased, got)
	}

	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}
	sent := slices.Concat(a.subjects(t), a.pinnedSubjects(t))
	headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
	if !slices.Contains(sent, headKey) {
		t.Fatalf("the replica's connections sent no write of the head key %s, so its subjects show no confirmation", headKey)
	}
	names := map[string][]string{
		"the subjects the replica sent":               sent,
		"the endpoints the replica's discovery lists": listedEndpoints(t, r),
		"the endpoints' declared subjects":            catchuptest.EndpointSubjects(),
	}
	for _, export := range listenerwire.CatchupSessionExports {
		names["the session account's exports"] = append(names["the session account's exports"], export.Subject)
	}
	for _, store := range catchuptest.Stores() {
		config := store.Config()
		declared := append([]string{config.Name}, config.Subjects...)
		for _, consumer := range store.Consumers {
			declared = append(append(declared, consumer.Config.Durable, consumer.Config.FilterSubject), consumer.Config.FilterSubjects...)
		}
		names["the stores the service reads"] = append(names["the stores the service reads"], declared...)
	}
	for what, list := range names {
		for _, name := range list {
			if strings.Contains(name, catchuptest.RoleLeasesBucket) {
				t.Errorf("%s name %s: %s", what, catchuptest.RoleLeasesBucket, name)
			}
		}
	}
	requirePublishRefused(t, r.cluster.Connect(t, 0, r.cluster.Storage), "$KV."+catchuptest.RoleLeasesBucket+".role.lease", []byte("taken"))
}

// listedEndpoints is the subject of each endpoint that the rig's one replica lists in its NATS
// Services $SRV.INFO answer.
func listedEndpoints(t *testing.T, r *rig) []string {
	t.Helper()
	discovery := "$SRV.INFO." + catchup.ServiceName
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, discovery)
	msg, err := r.operator.RequestWithContext(testnats.Context(t), discovery, nil)
	if err != nil {
		t.Fatalf("ask the replica for its %s: %v", discovery, err)
	}
	var info micro.Info
	if err := json.Unmarshal(msg.Data, &info); err != nil {
		t.Fatalf("decode the %s answer %q: %v", discovery, msg.Data, err)
	}
	subjects := make([]string, 0, len(info.Endpoints))
	for _, endpoint := range info.Endpoints {
		subjects = append(subjects, endpoint.Subject)
	}
	if len(subjects) == 0 {
		t.Fatalf("the replica's %s answer lists no endpoint", discovery)
	}
	return subjects
}
