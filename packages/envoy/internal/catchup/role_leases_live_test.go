//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

// The role service's bucket of role leases, which the rig makes and catch-up holds no grant on:
// across a registration, its confirmation, a retirement and its collection, the stream of the
// bucket stays as the rig left it, which the rig's cleanup reads, and nothing of the catch-up
// service names the bucket or its stream. That is no subject the replica sent on any of its
// connections from its start, whose reads take every store it uses by name, the confirmation's,
// the retirement's and the collection's writes among them; no subscription the members list for it,
// and no subject an endpoint is declared on; none of the session account's exports; no publish or
// subscribe entry of the grants of the service's answering and storage identities, from which the
// rig's cluster renders those users; and no name, subject or durable of a store the service reads.
// Nor does any entry of those grants match a subject of the bucket or its stream by NATS's
// wildcard rules (roleLeasesSubjects), and the grant of the storage identity refuses a write of
// the bucket.
func TestCatchupNeitherWritesNorNamesTheRoleLeasesBucket(t *testing.T) {
	r := newRig(t, rigConfig{})
	if leased := r.roleLeasesLast(); leased != 1 {
		t.Fatalf("the rig made the role leases' bucket and stored one lease in it, so its stream's last sequence is 1, not %d", leased)
	}
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair == nil {
		t.Fatalf("the registration left the head %+v, want its confirmation", h)
	}
	c.retired()
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	if h := r.writer.Head(c.sid, c.ctx); !h.Marker {
		t.Fatalf("the collection pass left the retired context's head %+v, want it deleted", h)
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
		"the subjects the replica sent":                          sent,
		"the subscriptions the members list for the replica":     listedEndpoints(t, r),
		"the endpoints' and the stored reads' declared subjects": slices.Concat(catchuptest.EndpointSubjects(), catchuptest.StoredReadSubjects()),
	}
	for _, export := range listenerwire.CatchupSessionExports {
		names["the session account's exports"] = append(names["the session account's exports"], export.Subject)
	}
	forbidden := roleLeasesSubjects(t)
	for identity, grant := range map[string]testnats.Grant{
		"the answering identity's": catchuptest.AnswerGrant(t),
		"the storage identity's":   catchuptest.StorageGrant(),
	} {
		for direction, rules := range map[string]testnats.GrantRules{"publish": grant.Publish, "subscribe": grant.Subscribe} {
			names[identity+" "+direction+" grant"] = slices.Concat(rules.Allow, rules.Deny)
			for _, entry := range testnats.Colliding(rules.Allow, rules.Deny, forbidden) {
				t.Errorf("%s %s grant holds %s, which matches a subject of the role leases' bucket or its stream", identity, direction, entry)
			}
		}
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
	requirePublishRefused(t, r.cluster.ConnectCatchup(t, 0, natscred.CatchupStoreUser), "$KV."+catchuptest.RoleLeasesBucket+".role.lease", []byte("taken"))
}

// The storage identity's grant refuses a purge of the role leases' stream: a purge leaves the
// stream's last sequence where it was and moves its first sequence and its message count.
func TestTheStorageIdentityCannotPurgeTheRoleLeasesStream(t *testing.T) {
	r := newRig(t, rigConfig{})
	purge := fmt.Sprintf(natsserver.JSApiStreamPurgeT, "KV_"+catchuptest.RoleLeasesBucket)
	requirePublishRefused(t, r.cluster.ConnectCatchup(t, 0, natscred.CatchupStoreUser), purge, nil, natsgo.NewInbox())
}

// roleLeasesField is what a field of a JetStream API subject template holds.
type roleLeasesField int

const (
	// streamField is the stream the call names.
	streamField roleLeasesField = iota
	// nameField is an account, a consumer or a durable: any one token.
	nameField
	// subjectField is a subject: one token or more.
	subjectField
)

// streamAPITemplates are nats-server v2.15.4's exported JetStream API subject templates that take
// a stream (server/jetstream_api.go, the JSApi*T and JSDirect*T constants), each with what its
// fields hold, in order. Go cannot list a package's constants, so a nats-server upgrade that adds
// such a template, or changes one, updates this table.
var streamAPITemplates = []struct {
	template string
	fields   []roleLeasesField
}{
	{natsserver.JSApiStreamCreateT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamUpdateT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamInfoT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamDeleteT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamPurgeT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamSnapshotT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamRestoreT, []roleLeasesField{streamField}},
	{natsserver.JSApiMsgDeleteT, []roleLeasesField{streamField}},
	{natsserver.JSApiMsgGetT, []roleLeasesField{streamField}},
	{natsserver.JSDirectMsgGetT, []roleLeasesField{streamField}},
	{natsserver.JSDirectGetLastBySubjectT, []roleLeasesField{streamField, subjectField}},
	{natsserver.JSApiConsumerCreateT, []roleLeasesField{streamField}},
	{natsserver.JSApiConsumerCreateExT, []roleLeasesField{streamField, nameField, subjectField}},
	{natsserver.JSApiDurableCreateT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiConsumersT, []roleLeasesField{streamField}},
	{natsserver.JSApiConsumerListT, []roleLeasesField{streamField}},
	{natsserver.JSApiConsumerInfoT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiConsumerDeleteT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiConsumerPauseT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiRequestNextT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiConsumerResetT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiConsumerUnpinT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiStreamRemovePeerT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamEvacuatePeerT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamCancelMoveT, []roleLeasesField{streamField}},
	{natsserver.JSApiStreamLeaderStepDownT, []roleLeasesField{streamField}},
	{natsserver.JSApiConsumerLeaderStepDownT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiConsumerRemovePeerT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiConsumerEvacuatePeerT, []roleLeasesField{streamField, nameField}},
	{natsserver.JSApiServerStreamMoveT, []roleLeasesField{nameField, streamField}},
	{natsserver.JSApiServerStreamCancelMoveT, []roleLeasesField{nameField, streamField}},
}

// roleLeasesSubjects are the subjects of the role leases' bucket and its stream, as filters: its
// keys; the acknowledgements of any consumer of its stream, in the two forms nats-server's
// consumer takes them on (server/consumer.go in v2.15.4), $JS.ACK.<stream>.<consumer> and five
// fields, and $JS.ACK.<domain>.<account hash>.<stream>.<consumer> and five fields or more; and
// each JetStream API call on its stream (streamAPITemplates).
func roleLeasesSubjects(t *testing.T) []string {
	t.Helper()
	stream := "KV_" + catchuptest.RoleLeasesBucket
	subjects := []string{
		"$KV." + catchuptest.RoleLeasesBucket + ".>",
		"$JS.ACK." + stream + ".*.*.*.*.*.*",
		"$JS.ACK.*.*." + stream + ".*.*.*.*.*.>",
	}
	for _, api := range streamAPITemplates {
		values := make([]any, len(api.fields))
		for i, field := range api.fields {
			values[i] = map[roleLeasesField]string{streamField: stream, nameField: "*", subjectField: ">"}[field]
		}
		subject := fmt.Sprintf(api.template, values...)
		if strings.Contains(subject, "%!") {
			t.Fatalf("the template %s takes other fields than the table's %v: %s", api.template, api.fields, subject)
		}
		subjects = append(subjects, subject)
	}
	return subjects
}

// listedEndpoints is the subject of each subscription the members list (subsz) under catch-up's
// request prefix or NATS Services' $SRV., the subjects the rig's one replica serves on.
func listedEndpoints(t *testing.T, r *rig) []string {
	t.Helper()
	var subjects []string
	for member := range r.cluster.Servers {
		for _, sub := range listedSubscriptions(t, r.cluster, member) {
			if strings.HasPrefix(sub.Subject, native.CatchupPrefix) || strings.HasPrefix(sub.Subject, "$SRV.") {
				subjects = append(subjects, sub.Subject)
			}
		}
	}
	if len(subjects) == 0 {
		t.Fatal("the members list no subscription of the replica's endpoints")
	}
	return subjects
}
