//go:build natslive

package catchup_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The service creates no store. Started on a cluster that holds none, it stays starting and names
// a store that does not exist, the queue's durable and catchup-retirements among them, until each
// of them does; meanwhile /healthz answers 200 and /readyz 503, each with the one health body. Once
// the last store exists it serves its endpoints, and both answer 200. A service that reports
// healthy while a store does not exist yet fails the test, naming the stores it did not wait for.
func TestTheServiceStaysStartingUntilEachStoreExists(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	service := catchuptest.New(t, cluster)
	started := make(chan error, 1)
	go func() { started <- service.Start(testnats.Context(t)) }()

	missing := catchuptest.Stores()
	for len(missing) > 0 {
		health := testwait.Until(t, "the starting service to name a store that does not exist, or to report healthy", func() (listenerwire.Health, bool) {
			health := service.Health()
			return health, health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthStarting && namedStore(health.Error, missing) >= 0
		})
		if health.Status == listenerwire.HealthHealthy {
			var names []string
			for _, store := range missing {
				names = append(names, store.Name())
			}
			t.Fatalf("the service reports healthy while these stores are missing: %s; want it starting until each exists", strings.Join(names, ", "))
		}
		requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
		i := namedStore(health.Error, missing)
		store := missing[i]
		missing = append(missing[:i], missing[i+1:]...)
		if len(store.Consumers) == 0 {
			catchuptest.Create(t, cluster, store)
			continue
		}
		durables := store.Consumers
		store.Consumers = nil
		catchuptest.Create(t, cluster, store)
		for _, durable := range durables {
			health := testwait.Until(t, "the starting service to name the durable "+durable.Config.Durable, func() (listenerwire.Health, bool) {
				health := service.Health()
				return health, health.Status == listenerwire.HealthStarting && strings.Contains(health.Error, "durable "+durable.Config.Durable)
			})
			requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
			admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open the operator's JetStream: %v", err)
			}
			config := durable.Config
			if _, err := admin.AddConsumer(store.Name(), &config, natsgo.Context(testnats.Context(t))); err != nil {
				t.Fatalf("make the durable %s: %v", config.Durable, err)
			}
		}
	}
	if err := testwait.Receive(t, "the service's start once each store exists", started); err != nil {
		t.Fatalf("the service did not start once each store existed: %v", err)
	}
	health := service.Health()
	if health.Status != listenerwire.HealthHealthy {
		t.Fatalf("the started service reports %+v, want healthy", health)
	}
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusOK)
}

// The endpoints live on the answering connection the replica added them on once it served. Once
// that connection closes and the answering client connects a replacement, all three clients read
// connected while no endpoint takes a request, so the service is degraded, naming the endpoints'
// connection: /healthz answers 200 and /readyz 503.
func TestTheServiceIsDegradedOnceItsEndpointsConnectionCloses(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	service := catchuptest.New(t, cluster)
	// Start returns before the replica serves, which waits for its first sending connection's
	// witness, so until then no connection holds the endpoints.
	catchuptest.StartService(t, cluster, service)
	if health := service.Health(); health.Status != listenerwire.HealthHealthy {
		t.Fatalf("the serving service reports %+v, want healthy", health)
	}
	answer := catchup.AnswerClientForTest(service)
	endpoints := answer.Connection()
	endpoints.Close()
	testwait.Until(t, "the answering client to connect a replacement for the endpoints' closed connection", func() (bool, bool) {
		replacement := answer.ConnectedConn()
		replaced := replacement != nil && replacement != endpoints
		return replaced, replaced
	})
	health := service.Health()
	if want := "the endpoints' connection to NATS is not the answering connection"; health.Status != listenerwire.HealthDegraded || health.Error != want {
		t.Fatalf("with its endpoints on the closed connection and the answering client on its replacement, the service reports %+v, want degraded naming %q", health, want)
	}
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
}

// The rig's stream of envoy_context_records carries a stream identity in its metadata, as its
// ENVOY_MAILBOXES and ENVOY_NOTIFICATIONS carry theirs.
func TestTheRigsContextRecordsStreamCarriesAStreamIdentity(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	status, err := (&bus.Client{Conn: cluster.Connect(t, 0, cluster.Operator)}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatalf("read the status of %s: %v", catchuptest.ContextRecordsStream, err)
	}
	if !native.ValidStreamID(status.ID) {
		t.Fatalf("%s carries the stream identity %q, which is no valid stream identity", catchuptest.ContextRecordsStream, status.ID)
	}
}

// The service refuses to start under a queue durable whose AckWait is longer than 10 seconds,
// naming the durable and its AckWait, and is then unhealthy: /healthz and /readyz each answer 503.
// Every other test starts it under the declared durable, whose AckWait is the 10 seconds at the
// bound.
func TestStartRefusesADurableWhoseAckWaitIsLongerThan10Seconds(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == topology.CatchupRequestsStream {
			store.Consumers[0].Config.AckWait = 10*time.Second + time.Millisecond
		}
		catchuptest.Create(t, cluster, store)
	}
	service := catchuptest.New(t, cluster)
	err := service.Start(testnats.Context(t))
	if err == nil || !strings.Contains(err.Error(), topology.CatchupRequestsDurable) || !strings.Contains(err.Error(), "AckWait 10.001s") {
		t.Fatalf("the start under a durable whose AckWait is 10.001s returned %v, want a refusal naming the durable %s and its AckWait", err, topology.CatchupRequestsDurable)
	}
	health := service.Health()
	if health.Status != listenerwire.HealthUnhealthy || health.Error != err.Error() {
		t.Fatalf("the refused service reports %+v, want unhealthy with its refusal", health)
	}
	requireHealthAnswers(t, service, health, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
}

// The service never creates the durable catchup-retirements of ENVOY_NOTIFICATIONS, which storage
// provisions beside the queue's durable. Started where every other store exists and that durable
// does not, it reads the durable and stays starting, naming it, while /healthz answers 200 and
// /readyz 503; its two connections, which reach the cluster through a proxy that records every
// subject they publish on, send no consumer create. Once the durable is made as topology declares
// it, the service starts, still having sent none.
func TestTheServiceWaitsForCatchupRetirementsAndNeverCreatesIt(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == bus.Stream {
			store.Consumers = nil
		}
		catchuptest.Create(t, cluster, store)
	}
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	service := catchuptest.New(t, cluster, catchup.NATSURLsSetting+"="+proxy.URL())
	started := make(chan error, 1)
	go func() { started <- service.Start(testnats.Context(t)) }()

	// A service that made the durable would start rather than wait, so the test waits for either.
	waiting := "durable " + topology.CatchupRetirementsDurable + " of stream " + bus.Stream
	health := testwait.Until(t, "the service to name the durable "+topology.CatchupRetirementsDurable+" it waits for, or to start", func() (listenerwire.Health, bool) {
		health := service.Health()
		return health, health.Status != listenerwire.HealthStarting || strings.Contains(health.Error, waiting)
	})
	subjects := proxy.TakeSubjects(t)
	requireNoConsumerCreate(t, "the service started without "+topology.CatchupRetirementsDurable, subjects)
	if read := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + topology.CatchupRetirementsDurable; !slices.Contains(subjects, read) {
		t.Errorf("the service sent %v, want the read of the durable %s", subjects, read)
	}
	if health.Status != listenerwire.HealthStarting {
		t.Fatalf("the service started without the durable %s reports %+v, want it starting, naming the durable", topology.CatchupRetirementsDurable, health)
	}
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)

	admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	config := topology.CatchupRetirementsFixedSettings().Config
	if _, err := admin.AddConsumer(bus.Stream, &config, natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make the durable %s: %v", config.Durable, err)
	}
	if err := testwait.Receive(t, "the service's start once "+topology.CatchupRetirementsDurable+" exists", started); err != nil {
		t.Fatalf("the service did not start once %s existed: %v", topology.CatchupRetirementsDurable, err)
	}
	if health := service.Health(); health.Status != listenerwire.HealthHealthy {
		t.Fatalf("the started service reports %+v, want healthy", health)
	}
	requireNoConsumerCreate(t, "the service started on "+topology.CatchupRetirementsDurable, proxy.TakeSubjects(t))
}

var retirementsDurableChanges = []struct {
	name   string
	change func(config *natsgo.ConsumerConfig)
}{
	{"a filter other than " + topology.CatchupRetirementsSubjects, func(config *natsgo.ConsumerConfig) {
		config.FilterSubject = "notifications.envoy.retire.>"
	}},
	{"a second filter", func(config *natsgo.ConsumerConfig) {
		config.FilterSubject = ""
		config.FilterSubjects = []string{topology.CatchupRetirementsSubjects, native.ContextPrefix + ">"}
	}},
	{"a push durable", func(config *natsgo.ConsumerConfig) {
		config.DeliverSubject = "envoy.catchup-retirements.deliver"
	}},
	{"an acknowledgement of all", func(config *natsgo.ConsumerConfig) {
		config.AckPolicy = natsgo.AckAllPolicy
	}},
	{"MaxAckPending 2", func(config *natsgo.ConsumerConfig) {
		config.MaxAckPending = 2
	}},
	{"AckWait 10s", func(config *natsgo.ConsumerConfig) {
		config.AckWait = 10 * time.Second
	}},
	{"MaxDeliver 5", func(config *natsgo.ConsumerConfig) {
		config.MaxDeliver = 5
	}},
	{"a deliver policy of new", func(config *natsgo.ConsumerConfig) {
		config.DeliverPolicy = natsgo.DeliverNewPolicy
	}},
}

// The service refuses to start under a catchup-retirements durable that differs from the one
// storage provisions, naming the durable, is then unhealthy, and leaves the durable as it was made:
// the rows of retirementsDurableChanges at even indexes.
func TestStartRefusesACatchupRetirementsDurableThatDiffersPart1Of2(t *testing.T) {
	refusedRetirementsDurables(t, 1, 2)
}

// TestStartRefusesACatchupRetirementsDurableThatDiffersPart1Of2's refusal, for the rows of
// retirementsDurableChanges at odd indexes.
func TestStartRefusesACatchupRetirementsDurableThatDiffersPart2Of2(t *testing.T) {
	refusedRetirementsDurables(t, 2, 2)
}

func refusedRetirementsDurables(t *testing.T, part, parts int) {
	for i, row := range retirementsDurableChanges {
		if i%parts == part-1 {
			t.Run(row.name, func(t *testing.T) { refusedRetirementsDurable(t, row.name, row.change) })
		}
	}
}

func refusedRetirementsDurable(t *testing.T, name string, change func(config *natsgo.ConsumerConfig)) {
	t.Helper()
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	var differing natsgo.ConsumerConfig
	for _, store := range catchuptest.Stores() {
		if store.Name() == bus.Stream {
			change(&store.Consumers[0].Config)
			differing = store.Consumers[0].Config
		}
		catchuptest.Create(t, cluster, store)
	}
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	service := catchuptest.New(t, cluster, catchup.NATSURLsSetting+"="+proxy.URL())
	started := make(chan error, 1)
	go func() { started <- service.Start(testnats.Context(t)) }()
	// A start that took the durable reads the queue's durable next, which a refused start
	// never reaches, and may then wait for the durable it took until the test's deadline.
	queueRead := "$JS.API.CONSUMER.INFO." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable
	var subjects []string
	returned := testwait.Until(t, "the start to return, or to read the queue's durable", func() (*error, bool) {
		select {
		case err := <-started:
			return &err, true
		default:
		}
		subjects = append(subjects, proxy.TakeSubjects(t)...)
		return nil, slices.Contains(subjects, queueRead)
	})
	if returned == nil {
		t.Fatalf("the start on a durable %s with %s read the queue's durable %s, which a refused start never reaches, and has not returned", topology.CatchupRetirementsDurable, name, topology.CatchupRequestsDurable)
	}
	err := *returned
	if err == nil || !strings.Contains(err.Error(), "durable "+topology.CatchupRetirementsDurable+" of stream "+bus.Stream) {
		t.Fatalf("the start on a durable %s with %s returned %v, want a refusal naming the durable", topology.CatchupRetirementsDurable, name, err)
	}
	health := service.Health()
	if health.Status != listenerwire.HealthUnhealthy || health.Error != err.Error() {
		t.Fatalf("the refused service reports %+v, want unhealthy with its refusal", health)
	}
	requireHealthAnswers(t, service, health, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	requireNoConsumerCreate(t, "the refused service", append(subjects, proxy.TakeSubjects(t)...))
	admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	info, err := admin.ConsumerInfo(bus.Stream, topology.CatchupRetirementsDurable, natsgo.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read the durable %s: %v", topology.CatchupRetirementsDurable, err)
	}
	if got := info.Config; got.FilterSubject != differing.FilterSubject || !slices.Equal(got.FilterSubjects, differing.FilterSubjects) ||
		got.DeliverSubject != differing.DeliverSubject || got.AckPolicy != differing.AckPolicy || got.DeliverPolicy != differing.DeliverPolicy ||
		got.MaxAckPending != differing.MaxAckPending || got.AckWait != differing.AckWait || got.MaxDeliver != differing.MaxDeliver {
		t.Errorf("after the refused start the durable %s filters on %q %q, delivers to %q, takes acknowledgement %v, delivers from %v and has MaxAckPending %d, AckWait %s and MaxDeliver %d; want it as made, %q %q, %q, %v, %v, %d, %s and %d",
			topology.CatchupRetirementsDurable, got.FilterSubject, got.FilterSubjects, got.DeliverSubject, got.AckPolicy, got.DeliverPolicy, got.MaxAckPending, got.AckWait, got.MaxDeliver,
			differing.FilterSubject, differing.FilterSubjects, differing.DeliverSubject, differing.AckPolicy, differing.DeliverPolicy, differing.MaxAckPending, differing.AckWait, differing.MaxDeliver)
	}
}

// The service refuses to start on a sender-budget store that allows no per-message TTL, naming the
// store: every write of a sender's budget record carries one (Nats-TTL), which such a stream
// refuses, so no charge could be counted. It is then unhealthy: /healthz and /readyz each
// answer 503. Every other test starts it on the declared store, which allows them.
func TestStartRefusesASenderBudgetStoreWithoutMessageTTLs(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == "KV_"+topology.SenderBudgetBucket {
			store.Stream.AllowMsgTTL = false
		}
		catchuptest.Create(t, cluster, store)
	}
	service := catchuptest.New(t, cluster)
	err := service.Start(testnats.Context(t))
	if err == nil || !strings.Contains(err.Error(), topology.SenderBudgetBucket) || !strings.Contains(err.Error(), "per-message TTL") {
		t.Fatalf("the start on a sender-budget store that allows no per-message TTL returned %v, want a refusal naming the store %s and its per-message TTLs", err, topology.SenderBudgetBucket)
	}
	health := service.Health()
	if health.Status != listenerwire.HealthUnhealthy || health.Error != err.Error() {
		t.Fatalf("the refused service reports %+v, want unhealthy with its refusal", health)
	}
	requireHealthAnswers(t, service, health, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
}

// The start refuses a sender burst whose refill time is above 1,000,000,000 seconds, naming both
// sender settings, and clamps nothing: at 4 messages a minute a burst of 66,666,667, which refills
// in 1,000,000,005 seconds, is refused when the program reads its settings, and Values written by
// hand with it are refused when the service is made of them. A burst of 66,666,666, which refills
// in 999,999,990, one of 2,001, and a rate of 2,001 with no burst, which takes the rate as its
// burst, are taken.
func TestTheStartRefusesARefillTimeAboveABillionSeconds(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("a.projected.token"), 0o600); err != nil {
		t.Fatalf("write %s: %v", tokenFile, err)
	}
	environ := func(sender ...string) []string {
		return append([]string{
			catchup.NATSURLsSetting + "=nats://127.0.0.1:4222",
			catchup.IdentitySetting + "=catchup-test",
			catchup.NATSTokenFileSetting + "=" + tokenFile,
			catchup.ContextCapSetting + "=2",
		}, sender...)
	}
	rate := func(n int) string { return bus.SenderMessagesPerMinuteEnvVar + "=" + strconv.Itoa(n) }
	burst := func(n int) string { return bus.SenderMessageBurstEnvVar + "=" + strconv.Itoa(n) }
	requireRefused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), bus.SenderMessagesPerMinuteEnvVar) || !strings.Contains(err.Error(), bus.SenderMessageBurstEnvVar) {
			t.Errorf("%s was answered %v, want a refusal naming %s and %s", what, err, bus.SenderMessagesPerMinuteEnvVar, bus.SenderMessageBurstEnvVar)
		}
	}
	_, err := catchup.ReadSettings(environ(rate(4), burst(66666667)))
	requireRefused("a burst of 66,666,667 at 4 a minute", err)

	for _, taken := range []struct {
		sender []string
		burst  int
	}{
		{[]string{rate(4), burst(2001)}, 2001},
		{[]string{rate(2001)}, 2001},
		{[]string{rate(4), burst(66666666)}, 66666666},
	} {
		values, err := catchup.ReadSettings(environ(taken.sender...))
		if err != nil || values.SenderMessageBurst != taken.burst {
			t.Errorf("%v read as the burst %d (%v), want %d", taken.sender, values.SenderMessageBurst, err, taken.burst)
			continue
		}
		config := catchup.Config{Settings: values, ProfileHistory: catchuptest.NewHistories(), HubGate: catchuptest.HubGate(t)}
		if _, err := catchup.New(config); err != nil {
			t.Errorf("the service of %v: %v, want it made", taken.sender, err)
		}
		config.Settings.SenderMessagesPerMinute, config.Settings.SenderMessageBurst = 4, 66666667
		_, err = catchup.New(config)
		requireRefused("Values with a burst of 66,666,667 at 4 a minute", err)
	}
}

// ENVOY_CATCHUP_PAGE_BYTES is at least the stored-read page budget of one source at the deployed
// source limit, ENVOY_NOTIFICATIONS's max_msg_size: one byte below it refuses the start naming the
// setting, and the budget itself starts.
func TestStartRefusesAPageBoundBelowOneSourceAtTheDeployedLimit(t *testing.T) {
	const sourceLimit = 65536
	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		t.Fatalf("the page budget of the source limit %d: %v", sourceLimit, err)
	}
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == bus.Stream {
			store.Stream.MaxMsgSize = sourceLimit
		}
		catchuptest.Create(t, cluster, store)
	}
	below := catchuptest.New(t, cluster, catchup.PageBytesSetting+"="+strconv.FormatInt(budget-1, 10))
	if err := below.Start(testnats.Context(t)); err == nil || !strings.Contains(err.Error(), catchup.PageBytesSetting) {
		t.Fatalf("the start with a page bound one byte below the budget %d returned %v, want a refusal naming %s", budget, err, catchup.PageBytesSetting)
	}
	if err := catchuptest.New(t, cluster, catchup.PageBytesSetting+"="+strconv.FormatInt(budget, 10)).Start(testnats.Context(t)); err != nil {
		t.Fatalf("the start with a page bound of the budget %d: %v", budget, err)
	}
}

// A replica serves the series of its writes of envoy_context_records on /metrics from New, before
// Start dials anything: its landing waits and their seconds, and its count of the owner retirement
// requests it terminated undecoded.
func TestANewReplicaServesItsContextRecordsSeriesBeforeItStarts(t *testing.T) {
	service, err := catchup.New(catchup.Config{
		Settings: catchup.Values{
			NATSURLs: []string{"nats://127.0.0.1:4222"}, Identity: "catchup-test", NATSTokenFile: "token",
			HealthPort: 8080, ContextCap: 2, ReadBound: time.Minute, MaxQueueAge: time.Minute,
			ResponseThreshold: time.Hour, DrainLimit: 45 * time.Second, LandingWait: time.Second,
			FollowsRate: 40,
			RequestTime: 40 * time.Second,
		},
		ProfileHistory: catchuptest.NewHistories(),
		HubGate:        catchuptest.HubGate(t),
	})
	if err != nil {
		t.Fatalf("make the catch-up service: %v", err)
	}
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, series := range []string{catchup.LandingWaitsSeries, catchup.LandingSecondsSeries, catchup.UndecodableRetirementsSeries} {
		if !strings.Contains(recorder.Body.String(), "# TYPE "+series+" ") {
			t.Errorf("the service not yet started serves no %s on /metrics:\n%s", series, recorder.Body.String())
		}
	}
}

// namedStore is the index of the store of stores whose name error names, as the service names a
// store it waits for, or -1 when it names none.
func namedStore(error string, stores []topology.Store) int {
	for i, store := range stores {
		if strings.Contains(error, " "+strings.TrimPrefix(store.Name(), "KV_")+",") {
			return i
		}
	}
	return -1
}

// requireHealthAnswers fails the test unless service's /healthz answers healthz and its /readyz
// answers readyz, each with a body that decodes as listenerwire.Health and no other type and holds
// want.
func requireHealthAnswers(t *testing.T, service *catchup.Service, want listenerwire.Health, healthz, readyz int) {
	t.Helper()
	handler := service.Handler()
	for _, route := range []struct {
		path   string
		status int
	}{{"/healthz", healthz}, {"/readyz", readyz}} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, route.path, nil))
		decoder := json.NewDecoder(bytes.NewReader(recorder.Body.Bytes()))
		decoder.DisallowUnknownFields()
		var got listenerwire.Health
		if err := decoder.Decode(&got); err != nil {
			t.Fatalf("%s answered %q, which does not decode as listenerwire.Health: %v", route.path, recorder.Body.Bytes(), err)
		}
		if recorder.Code != route.status || got.Status != want.Status || got.Error != want.Error {
			t.Errorf("%s answered %d %+v, want %d %+v", route.path, recorder.Code, got, route.status, want)
		}
	}
}

// requireNoConsumerCreate fails the test for each consumer create among subjects, the subjects a
// service's connections published on, which what names: a create and an update of a consumer each
// go to $JS.API.CONSUMER.CREATE., or in the older form $JS.API.CONSUMER.DURABLE.CREATE..
func requireNoConsumerCreate(t *testing.T, what string, subjects []string) {
	t.Helper()
	for _, subject := range subjects {
		if strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.") || strings.HasPrefix(subject, "$JS.API.CONSUMER.DURABLE.CREATE.") {
			t.Errorf("%s sent the consumer create %s", what, subject)
		}
	}
}
