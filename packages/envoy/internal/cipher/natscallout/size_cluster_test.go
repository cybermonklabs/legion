//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// The longest list that the service accepts signs in the kind with the largest answer. At the same
// list, consumer-age signs in, reads the info of each wake reader of the list's last project, and
// gets an answer of the size that the service measured at its start for the hub's layout step.
func TestLoginSizeLongestListSignsIn(t *testing.T) {
	t.Parallel()
	const signInWait = 30
	largest := config.NATSServiceKind(largestSubject.kind)
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	adminSeed, adminKey := testnats.User(t)
	admin := testnats.StaticUser{NKey: adminKey, Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}
	hub := testnats.CalloutAccountsConfig(keys, testnats.CalloutAccounts{JetStream: "JETSTREAM", Clients: "CLIENTS", Services: []string{"$JS.API.>"}}, wire.static, admin)
	timeout := fmt.Sprintf("timeout: %d\n", testnats.CalloutAuthTimeout)
	require.Equal(t, 1, strings.Count(hub, timeout), "the hub's config sets its sign-in timeout in another form")
	hub = strings.Replace(hub, timeout, fmt.Sprintf("timeout: %d\n", signInWait), 1)
	_, url := testnats.StartConfig(t, "server_tags: [\""+containmentTag+"\"]\n"+hub, []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
	wire.listen(t, url)
	r := newSizeRig(t, url, keys, largest, config.NATSConsumerAge)
	longest := r.longestAccepted(t)
	settings := r.listing(t, longest)
	startServiceWith(t, settings, r.deps, Decide)
	began := time.Now()
	client, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, string(largest)+"-token"), nats.Timeout(signInWait*time.Second), nats.NoReconnect())
	require.NoError(t, err, "the hub refused the largest answer for %d projects", longest)
	t.Cleanup(client.Close)
	t.Logf("%s signed in with %d projects in %s", largest, longest, time.Since(began))
	require.Equal(t, "CLIENTS", testnats.ConnAccount(t, client))

	last := longestProjectKeys(longest)[longest-1]
	readers := []string{"legion-go-" + last + "-wake", "legion-go-" + last + "-private-wake", "legion-go-" + last + "-wake-project"}
	store, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	storeJS, err := store.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = storeJS.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}, nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	for _, reader := range readers {
		_, err := storeJS.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: reader, FilterSubject: bus.LegionWakeTopic, AckPolicy: nats.AckExplicitPolicy}, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
	}
	refusals := &serverErrors{}
	age, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, string(config.NATSConsumerAge)+"-token"), nats.CustomInboxPrefix(natsgrant.ConsumerAgeInbox),
		nats.Timeout(signInWait*time.Second), nats.NoReconnect(), nats.ErrorHandler(refusals.handle))
	require.NoError(t, err, "the hub refused consumer-age with %d projects", longest)
	t.Cleanup(age.Close)
	require.Equal(t, "CLIENTS", testnats.ConnAccount(t, age))
	ageJS, err := age.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	// Each read ends at the server's refusal of its publish, if one comes, and not at the test's
	// deadline.
	watched := &operatorConn{Conn: age, errs: refusals}
	for _, reader := range readers {
		var info *nats.ConsumerInfo
		watched.answers(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+reader, func(ctx context.Context) (err error) {
			info, err = ageJS.ConsumerInfo(bus.Stream, reader, nats.Context(ctx))
			return err
		})
		require.Equal(t, reader, info.Name, "consumer-age's read of the info of %s, a wake reader of the last of %d projects", reader, longest)
	}
	clientID, err := age.GetClientID()
	require.NoError(t, err)
	var answer []byte
	testwait.Until(t, "the observer to hear consumer-age's sign-in answer", func() (string, bool) {
		var heard string
		_, _, answer, heard = wire.exchange(age.ConnectedServerId(), clientID)
		return heard, answer != nil
	})
	wire.admitted(t, age)
	// The service measures once a decision that two layout steps give alike, under the earlier step,
	// so the hub's step, containment, has its own measure only where its decision differs.
	sizes := r.measured(t, settings)
	var measured int
	ok := false
	for _, step := range []natslayout.Step{natslayout.StepContainment, natslayout.StepFirstHold} {
		if measured, ok = sizes[answerSubject{kind: string(config.NATSConsumerAge), step: step}]; ok {
			break
		}
	}
	require.True(t, ok, "the service measures no answer to consumer-age at a layout step that places it in CLIENTS")
	t.Logf("%s signed in with %d projects: its answer is %d bytes, and the service measured %d", config.NATSConsumerAge, longest, len(answer), measured)
	require.Equal(t, measured, len(answer), "the answer that consumer-age got with %d projects is not the size that the service measured", longest)

	_, err = start(t.Context(), r.listing(t, longest+1), r.deps, Decide)
	require.ErrorContains(t, err, "the limit is 838860 bytes", "the service started with %d projects", longest+1)
}
