//go:build natslive

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

// TestMain runs the package's tests through cmdtest.Main, which makes the directory the tests
// build envoy-catchup into (cmdtest.Build) and removes it once they end.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// The drain limit and bounds of the signal rows (newDrainRig).
const (
	// drainLimit is every signal row's drain limit: the least the table takes beside request_time's
	// default of 40 seconds, divided by timeDivisor with request_time, landing_wait and the stored
	// read's 30-second wait bound, storedReadWait, in the natslive build each row starts
	// (TestTimeDivisorEnv).
	drainLimit     = 45 * time.Second / timeDivisor
	timeDivisor    = 3
	storedReadWait = time.Duration(native.StoredReadMaxWaitMs) * time.Millisecond / timeDivisor
	// drainedWithin bounds a drain that nothing holds, and the answer of a change the stop ends:
	// room for each on a loaded machine, and far under the wait of the stored read in flight and the
	// change's request_time, which a drain that waited either out would pass; it is divided by
	// timeDivisor as they are.
	drainedWithin      = 10 * time.Second / timeDivisor
	beforeStoreAttempt = 3*time.Second - 500*time.Millisecond
	// exitMargin is how long after its drain limit a program whose drain outlasts the limit may take
	// to exit.
	exitMargin = 2 * time.Second
	// atOnce bounds the end of a process after its second signal, which ends it by that signal while
	// the drain the test holds still has seconds to run.
	atOnce = 2 * time.Second
	// heldRuns is how many requests each signal row has the program hold readers for.
	heldRuns = 3
	slotRate = "2.4"
)

// drainSession is the session of the signal rows' contexts.
const drainSession = "ses_catchup_drain"

// drainReplies is the operator's reply prefix of the requests a signal row writes into the queue,
// under its _INBOX_envoy. prefix, which the answering identity publishes on.
const drainReplies = "_INBOX_envoy.operator.catchup-drain"

// readerPull is what the body of a reader's pull holds and no other request of the program's does:
// a reader pulls with no wait (catchup's sendFrames), and the queue's durable is pulled with an
// expiry. A proxy that holds these back keeps each run of the program in its reads once it has made
// its reader, as a slow mailbox read would, until the stop ends the run.
const readerPull = `"no_wait":true`

// healthClient is the tests' client of a program's health port, on a transport of its own that
// keeps no connection between requests: no other server's close of http.DefaultTransport's idle
// connections reaches its requests, and no drain of a program waits on a connection it left.
var healthClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

func TestStartupRefusesEachMalformedSettingByName(t *testing.T) {
	binary := cmdtest.Build(t, name)
	set := func(setting, value string) func(map[string]string) {
		return func(environ map[string]string) { environ[setting] = value }
	}
	type row struct {
		name   string
		change func(environ map[string]string)
		names  []string
	}
	var rows []row
	for _, setting := range []string{catchup.ReadBoundSetting, catchup.MaxQueueAgeSetting, catchup.ResponseThresholdSetting, catchup.DrainLimitSetting} {
		for _, value := range []string{"30", "never"} {
			rows = append(rows, row{setting + "=" + value, set(setting, value), []string{setting}})
		}
	}
	for _, port := range []string{"0", "65536", "99999"} {
		rows = append(rows,
			row{catchup.HealthPortSetting + "=" + port, set(catchup.HealthPortSetting, port), []string{catchup.HealthPortSetting}},
			row{catchup.NATSURLsSetting + " port " + port, set(catchup.NATSURLsSetting, "nats://127.0.0.1:"+port), []string{catchup.NATSURLsSetting}},
		)
	}
	for _, value := range []string{"39s", "29s", "never"} {
		rows = append(rows, row{catchup.RequestTimeSetting + "=" + value, set(catchup.RequestTimeSetting, value), []string{catchup.RequestTimeSetting}})
	}
	for _, value := range []string{"40s", "39s"} {
		rows = append(rows, row{catchup.RequestTimeSetting + "=" + value + " beside landing_wait=40s", func(environ map[string]string) {
			environ[catchup.RequestTimeSetting] = value
			environ[catchup.LandingWaitSetting] = "40s"
		}, []string{catchup.RequestTimeSetting}})
	}
	rows = append(rows,
		row{catchup.RequestTimeSetting + "=61s beside drain_limit=66s", func(environ map[string]string) {
			environ[catchup.RequestTimeSetting] = "61s"
			environ[catchup.DrainLimitSetting] = "66s"
			environ[catchup.LandingWaitSetting] = "10s"
		}, []string{catchup.RequestTimeSetting}},
		row{catchup.DrainLimitSetting + "=44s", set(catchup.DrainLimitSetting, "44s"), []string{catchup.DrainLimitSetting, catchup.RequestTimeSetting}},
		row{catchup.DrainLimitSetting + "=45s beside request_time=41s", func(environ map[string]string) {
			environ[catchup.DrainLimitSetting] = "45s"
			environ[catchup.RequestTimeSetting] = "41s"
		}, []string{catchup.DrainLimitSetting, catchup.RequestTimeSetting}},
		row{catchup.IdentitySetting + " unset", func(environ map[string]string) { delete(environ, catchup.IdentitySetting) }, []string{catchup.IdentitySetting}},
		row{catchup.IdentitySetting + "=", set(catchup.IdentitySetting, ""), []string{catchup.IdentitySetting}},
		row{catchup.IdentitySetting + "=a.b", set(catchup.IdentitySetting, "a.b"), []string{catchup.IdentitySetting}},
		row{catchup.IdentitySetting + "=a>", set(catchup.IdentitySetting, "a>"), []string{catchup.IdentitySetting}},
		row{catchup.ContextCapSetting + " unset", func(environ map[string]string) { delete(environ, catchup.ContextCapSetting) }, []string{catchup.ContextCapSetting}},
		row{catchup.ContextCapSetting + "=0", set(catchup.ContextCapSetting, "0"), []string{catchup.ContextCapSetting}},
		row{catchup.ContextCapSetting + "=1", set(catchup.ContextCapSetting, "1"), []string{catchup.ContextCapSetting}},
		row{catchup.ContextCapSetting + "=65", set(catchup.ContextCapSetting, "65"), []string{catchup.ContextCapSetting}},
		row{bus.SenderMessagesPerMinuteEnvVar + "=60001", set(bus.SenderMessagesPerMinuteEnvVar, strconv.Itoa(bus.MaxSenderMessagesPerMinute+1)), []string{bus.SenderMessagesPerMinuteEnvVar}},
		row{bus.SenderMessageBurstEnvVar + "=66666667 at 4 a minute", func(environ map[string]string) {
			environ[bus.SenderMessagesPerMinuteEnvVar] = "4"
			environ[bus.SenderMessageBurstEnvVar] = "66666667"
		}, []string{bus.SenderMessagesPerMinuteEnvVar, bus.SenderMessageBurstEnvVar}},
		row{catchup.DispatchHealthURLSetting + " with no scheme", set(catchup.DispatchHealthURLSetting, "dispatch.internal.example:8766/healthz"), []string{catchup.DispatchHealthURLSetting}},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			environ := validSettings(t)
			row.change(environ)
			code, logged := runProgram(t, binary, environList(environ))
			if code != 2 {
				t.Errorf("envoy-catchup exited %d, logging:\n%s\nwant 2, its settings refused before it listens or dials", code, logged)
			}
			if !errorNames(t, logged, row.names...) {
				t.Errorf("envoy-catchup logged no error line naming %s:\n%s", strings.Join(row.names, " and "), logged)
			}
		})
	}

	t.Run(catchup.PageBytesSetting+" below one source at the deployed source limit", func(t *testing.T) {
		const sourceLimit = 64 << 10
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
		p := startProgram(t, binary, catchuptest.Environ(t, cluster, catchup.PageBytesSetting+"="+strconv.FormatInt(budget-1, 10)))
		if refusing, running := p.waitHealth(t, name+" with a page budget below one source to end or report a body past its connections", func(health listenerwire.Health) bool {
			return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthStarting && !connecting(health)
		}); running {
			t.Fatalf("%s with %s below one source reports %+v, logging:\n%s\nwant exit 1 with a refusal naming %s", name, catchup.PageBytesSetting, refusing, p.Output.String(), catchup.PageBytesSetting)
		}
		_, status := p.exited(t, "its start")
		logged := p.Output.String()
		if !status.Exited() || status.ExitStatus() != 1 {
			t.Errorf("envoy-catchup ended %v, logging:\n%s\nwant exit 1, its start refused", status, logged)
		}
		if !errorNames(t, logged, catchup.PageBytesSetting) {
			t.Errorf("envoy-catchup logged no error line naming %s:\n%s", catchup.PageBytesSetting, logged)
		}
	})
}

// The built program with valid settings, a sender burst of 2,001 among them, boots. While a store
// it reads does not exist yet it is starting: /healthz answers 200 and /readyz 503. Once every
// store exists it is healthy, and both answer 200. Every answer's body decodes as
// listenerwire.Health, the one health body of Envoy's services, and as no other type. A SIGTERM
// then stops it with exit 0.
func TestValidSettingsBootAndBothHealthBodiesDecode(t *testing.T) {
	binary := cmdtest.Build(t, name)
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	p := startProgram(t, binary, catchuptest.Environ(t, cluster,
		bus.SenderMessagesPerMinuteEnvVar+"=60", bus.SenderMessageBurstEnvVar+"=2001"))

	starting, running := p.waitHealth(t, "envoy-catchup to report it starts, or that it refused to", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthStarting || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || starting.Status != listenerwire.HealthStarting {
		t.Fatalf("envoy-catchup ended or reports %+v before its stores exist, logging:\n%s\nwant it starting", starting, p.Output.String())
	}
	p.requireHealth(t, listenerwire.HealthStarting, http.StatusOK, http.StatusServiceUnavailable)

	catchuptest.CreateStores(t, cluster)
	healthy, running := p.waitHealth(t, "envoy-catchup to report it is healthy once its stores exist, or that it refused to start", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || healthy.Status != listenerwire.HealthHealthy {
		t.Fatalf("envoy-catchup with a sender burst of 2,001 ended or reports %+v once its stores exist, logging:\n%s\nwant it healthy", healthy, p.Output.String())
	}
	p.requireHealth(t, listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)

	p.signal(t, syscall.SIGTERM)
	if _, status := p.exited(t, "its SIGTERM"); !status.Exited() || status.ExitStatus() != 0 {
		t.Errorf("envoy-catchup ended %v after its SIGTERM, logging:\n%s\nwant exit 0", status, p.Output.String())
	}
	t.Run("request_time=60s", func(t *testing.T) {
		p := startProgram(t, binary, catchuptest.Environ(t, cluster, catchup.RequestTimeSetting+"=60s", catchup.DrainLimitSetting+"=65s"))
		healthy, running := p.waitHealth(t, "envoy-catchup to serve with request_time=60s", func(health listenerwire.Health) bool {
			return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
		})
		if !running || healthy.Status != listenerwire.HealthHealthy {
			t.Fatalf("request_time=60s: health %+v, running %v, logs %s", healthy, running, p.Output.String())
		}
		p.requireHealth(t, listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)
		p.signal(t, syscall.SIGTERM)
		if _, status := p.exited(t, "its SIGTERM"); !status.Exited() || status.ExitStatus() != 0 {
			t.Fatalf("request_time=60s exited %v: %s", status, p.Output.String())
		}
	})
}

// Under the longest refill time the table takes, 999,999,990 seconds for a burst of 66,666,666 at 4
// messages a minute, the built program serves, and a session's one charge is counted and stores a
// record of at most 50 bytes that holds the burst less one message and whose Nats-TTL is that
// refill time. The program's own binding reads no session's history, so the natslive build reads
// each as one created native (TestHistoryEnv).
func TestTheProgramChargesUnderTheLongestRefillTime(t *testing.T) {
	const sid = "ses_catchup_charge"
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold, SessionIDs: []string{sid}})
	catchuptest.CreateStores(t, cluster)
	catchuptest.FanoutOwned(t, cluster)
	p := startProgram(t, cmdtest.Build(t, name, "natslive"), catchuptest.Environ(t, cluster,
		bus.SenderMessagesPerMinuteEnvVar+"=4", bus.SenderMessageBurstEnvVar+"=66666666", TestHistoryEnv+"="+historyNative))
	p.awaitServing(t, cluster)

	cid := id.New() + id.New()
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbCharge), sid, cid)
	if err != nil {
		t.Fatalf("the charge subject: %v", err)
	}
	request := listenerwire.CatchupChargeRequest{RequestID: id.New(), Source: "agent"}
	msg, err := cluster.Connect(t, 1, cluster.Session(t, sid, cid)).RequestWithContext(testnats.Context(t), subject, []byte(encoded(request)))
	if err != nil {
		t.Fatalf("send the charge: %v", err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupChargeAnswer](msg.Data)
	if err != nil || answer.RequestID != request.RequestID || answer.Result == nil || !answer.Result.Counted {
		t.Fatalf("the charge was answered %q (%v), want it counted", msg.Data, err)
	}
	store := &bus.Client{Conn: cluster.Connect(t, 0, cluster.Operator)}
	stored, err := store.LastBySubject(testnats.Context(t), "KV_"+topology.SenderBudgetBucket, "$KV."+topology.SenderBudgetBucket+"."+sid)
	if err != nil {
		t.Fatalf("read the session's budget record: %v", err)
	}
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](stored.Data)
	if err != nil || record.Balance != 66666665 || len(stored.Data) > 50 {
		t.Errorf("the charge stored %s, %d bytes (%v), want the balance 66666665 in at most 50 bytes", stored.Data, len(stored.Data), err)
	}
	header := natsgo.Header(stored.Header).Get(native.HeaderNatsTTL)
	if ttl, err := time.ParseDuration(header); err != nil || ttl != 999999990*time.Second {
		t.Errorf("the charge's write carries the TTL %q (%v), want its refill time, 999,999,990 seconds", header, err)
	}
}

// Each of the built program's connections presents the token its token file holds, as its kind's
// CONNECT user: the cluster's callout reads the storage and the pinned connections' requests as
// catchup-store and the answering connection's as catchup-answer, each with the file's text as
// its password, and the program then serves. The test reads each connection's first request by
// the name the program gives that connection; the reading that holds a request of all three, or
// one that presents another user or password, decides, so a build that presents another user
// fails at it whether or not the callout admitted it, and whether or not it then dials the rest.
func TestEachIdentityConnectsWithItsTokenAsItsKindsUser(t *testing.T) {
	binary := cmdtest.Build(t, name)
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	raw, err := os.ReadFile(cluster.TokenFile())
	if err != nil {
		t.Fatalf("read the cluster's token: %v", err)
	}
	token := strings.TrimSpace(string(raw))
	p := startProgram(t, binary, catchuptest.Environ(t, cluster))
	want := map[string]string{name + "-store": natscred.CatchupStoreUser, name + "-pinned": natscred.CatchupStoreUser, name + "-answer": natscred.CatchupAnswerUser}
	presented := func(request testnats.CatchupCalloutRequest, connection string) bool {
		return request.User == want[connection] && request.Token == token
	}
	first := testwait.Until(t, "a request of each of the program's three connections, or one of another user or password", func() (map[string]testnats.CatchupCalloutRequest, bool) {
		first := map[string]testnats.CatchupCalloutRequest{}
		wrong := false
		for _, request := range cluster.Callout().Requests() {
			for connection := range want {
				if _, read := first[connection]; !read && (request.Name == connection || strings.HasPrefix(request.Name, connection+" ")) {
					first[connection] = request
					wrong = wrong || !presented(request, connection)
				}
			}
		}
		return first, wrong || len(first) == len(want)
	})
	for connection, user := range want {
		if got := first[connection]; !presented(got, connection) {
			t.Errorf("the program's %s connection presented user %q with a password of %d bytes (the token file's text: %t), want user %q with the token file's text", connection, got.User, len(got.Token), got.Token == token, user)
		}
	}
	if t.Failed() {
		return
	}
	healthy, running := p.waitHealth(t, name+" to report it is healthy, or that it refused to start", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || healthy.Status != listenerwire.HealthHealthy {
		t.Fatalf("%s ended or reports %+v, logging:\n%s\nwant it healthy on the connections its token admitted", name, healthy, p.Output.String())
	}
}

// With catchup-retirements missing or differing from the durable the service takes the partition
// owners' retirement requests through, the built program reports an error that names the durable.
// Missing, it waits for the durable, starting: /healthz answers 200 and /readyz 503, and the body
// names the durable as the store it waits for. Differing, here in its MaxDeliver, it logs an error
// line that names the durable and exits 1. The test made every other store, so each case is judged
// at the first starting body past the program's connections (connecting): a program that waits
// naming something else, or that waits on the differing durable instead of refusing it, fails there
// and not when the wait gives up.
func TestTheProgramNamesACatchupRetirementsDurableThatIsMissingOrDiffers(t *testing.T) {
	binary := cmdtest.Build(t, name)
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	for _, store := range catchuptest.Stores() {
		if store.Name() == bus.Stream {
			store.Consumers = nil
		}
		catchuptest.Create(t, cluster, store)
	}
	durable := topology.CatchupRetirementsDurable

	missing := startProgram(t, binary, catchuptest.Environ(t, cluster))
	waiting, running := missing.waitHealth(t, name+" to report a body past its connections", func(health listenerwire.Health) bool {
		return !connecting(health)
	})
	if !running || waiting.Status != listenerwire.HealthStarting || !strings.Contains(waiting.Error, durable) {
		t.Fatalf("%s without the %s ended or reports %+v, logging:\n%s\nwant it starting and naming the durable", name, durable, waiting, missing.Output.String())
	}
	missing.requireHealth(t, listenerwire.HealthStarting, http.StatusOK, http.StatusServiceUnavailable)
	missing.signal(t, syscall.SIGTERM)
	missing.exited(t, "its SIGTERM")

	admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	config := topology.CatchupRetirementsFixedSettings().Config
	config.MaxDeliver = 5
	if _, err := admin.AddConsumer(bus.Stream, &config, natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make the %s with MaxDeliver 5: %v", durable, err)
	}
	differs := startProgram(t, binary, catchuptest.Environ(t, cluster))
	if refusing, running := differs.waitHealth(t, name+" on a differing durable to end, to report it is healthy, or to report a starting body past its connections", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthStarting && !connecting(health)
	}); running {
		t.Fatalf("%s on a %s with MaxDeliver 5 reports %+v, logging:\n%s\nwant it to refuse its start", name, durable, refusing, differs.Output.String())
	}
	_, status := differs.exited(t, "its refused start")
	logged := differs.Output.String()
	if !status.Exited() || status.ExitStatus() != 1 {
		t.Errorf("%s on a %s with MaxDeliver 5 ended %v, logging:\n%s\nwant exit 1", name, durable, status, logged)
	}
	if !errorNames(t, logged, durable) {
		t.Errorf("%s on a %s with MaxDeliver 5 logged no error line naming it:\n%s", name, durable, logged)
	}
}

// testHubRuleEnv is the variable a build with natsversion's test seam, the tag hubruletest, takes
// its hub rule from. natsversion names it (TestHubRuleEnv) only in that build, which the program's
// is not.
const testHubRuleEnv = "ENVOY_TEST_HUB_RULE"

// hubCheckLine is the message of the line the program logs at each run of its hub check, and
// hubCheckPasses the verdict that line holds for a check that passes.
const (
	hubCheckLine   = "catch-up's hub check"
	hubCheckPasses = "passes"
)

// The built program has no code that reads ENVOY_TEST_HUB_RULE, so it runs under its compiled hub
// rule whatever that variable holds. Started with valid settings and the variable set to a rule no
// release may carry, a hold that names catch-up with no patched build, on which a build with the
// test seam stops at its start, it boots: /healthz answers 200. Started again on the cluster's
// servers, which its compiled rule passes, with the variable set to a rule a release may carry
// that refuses each of those servers, a hold that names catch-up and fan-out on a patched build no
// server announces, the first run of its hub check logs the verdict that it passes and, for each of
// its three connections, the version and git_commit a server of the cluster announces; once it is
// healthy, /readyz answers 200. The test waits for that first run, so a build that applies the
// rule fails at the verdict it logs there.
func TestTheProgramReadsNoTestHubRule(t *testing.T) {
	binary := cmdtest.Build(t, name)
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)

	invalid := natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceCatchUp}}
	if invalid.Invalid() == nil {
		t.Fatalf("the hub rule %+v is one a release may carry, want one a build with the test seam stops on", invalid)
	}
	booted := startProgram(t, binary, catchuptest.Environ(t, cluster, hubRuleSetting(t, invalid)))
	if code, health := booted.health(t, "/healthz"); code != http.StatusOK {
		t.Fatalf("%s under %s answered /healthz %d %+v, logging:\n%s\nwant 200", name, hubRuleSetting(t, invalid), code, health, booted.Output.String())
	}
	booted.signal(t, syscall.SIGTERM)
	booted.exited(t, "its SIGTERM")

	refusing := natsversion.HubRule{
		Hold:    []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut},
		Patched: []natsversion.HubBuild{{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}},
	}
	if err := refusing.Invalid(); err != nil {
		t.Fatalf("the hub rule %+v is none a release may carry (%v), want one a build with the test seam takes", refusing, err)
	}
	builds := announcedBuilds(t, cluster)
	for _, build := range builds {
		announced := func(context.Context) (natsversion.HubBuild, error) { return build, nil }
		if err := refusing.Refusal(testwait.Context(t), natsversion.ServiceCatchUp, announced); !errors.Is(err, natsversion.ErrHubNotFixed) {
			t.Fatalf("the hub rule %+v answers %v for %+v, the build a server of the cluster announces, want it refused", refusing, err, build)
		}
	}
	served := startProgram(t, binary, catchuptest.Environ(t, cluster, hubRuleSetting(t, refusing)))
	check := testwait.Until(t, name+" to log the first run of its hub check, or to end", func() (map[string]any, bool) {
		ended := false
		select {
		case <-served.Exited:
			ended = true
		default:
		}
		logged := served.Output.String()
		// A line the program is still writing waits for the next reading.
		whole := logged[:strings.LastIndexByte(logged, '\n')+1]
		if line, ok := logtest.LineWhere(logtest.JSONLines(t, whole), func(line map[string]any) bool { return line["msg"] == hubCheckLine }); ok {
			return line, true
		}
		return nil, ended
	})
	if check == nil {
		t.Fatalf("%s under %s ended before it logged a run of its hub check, logging:\n%s", name, hubRuleSetting(t, refusing), served.Output.String())
	}
	if verdict := check["verdict"]; verdict != hubCheckPasses {
		t.Errorf("%s under %s logged the hub check verdict %v, want %q under its compiled rule: %v", name, hubRuleSetting(t, refusing), verdict, hubCheckPasses, check)
	}
	for _, kind := range []string{"pinned", "storage", "answering"} {
		connection, _ := check[kind].(map[string]any)
		version, _ := connection["version"].(string)
		commit, _ := connection["git_commit"].(string)
		if connection == nil || !slices.Contains(builds, natsversion.HubBuild{Version: version, GitCommit: commit}) {
			t.Errorf("the hub check logged, of the %s connection, %v, want the version and git_commit a server of the cluster announces, one of %+v", kind, check[kind], builds)
		}
	}
	healthy, running := served.waitHealth(t, name+" to report it is healthy, or that it refused to start", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || healthy.Status != listenerwire.HealthHealthy {
		t.Fatalf("%s under %s ended or reports %+v, logging:\n%s\nwant it healthy", name, hubRuleSetting(t, refusing), healthy, served.Output.String())
	}
	served.requireHealth(t, listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)
}

// hubRuleSetting is ENVOY_TEST_HUB_RULE set to rule, in the JSON a build with the test seam reads.
func hubRuleSetting(t *testing.T, rule natsversion.HubRule) string {
	t.Helper()
	text, err := json.Marshal(rule)
	if err != nil {
		t.Fatalf("encode the hub rule %+v: %v", rule, err)
	}
	return testHubRuleEnv + "=" + string(text)
}

// announcedBuilds is the build each server of cluster announces in the INFO it sends first on a
// client's connection, the INFO the program's hub check reads the build of its server from.
func announcedBuilds(t *testing.T, cluster *testnats.CatchupCluster) []natsversion.HubBuild {
	t.Helper()
	ctx := testwait.Context(t)
	builds := make([]natsversion.HubBuild, 0, len(cluster.URLs()))
	for _, member := range cluster.URLs() {
		address, err := url.Parse(member)
		if err != nil {
			t.Fatalf("read the server URL %q: %v", member, err)
		}
		line, err := func() (string, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address.Host)
			if err != nil {
				return "", err
			}
			defer func() { _ = conn.Close() }()
			if deadline, ok := ctx.Deadline(); ok {
				if err := conn.SetReadDeadline(deadline); err != nil {
					return "", err
				}
			}
			return bufio.NewReader(conn).ReadString('\n')
		}()
		if err != nil {
			t.Fatalf("read the first line of the server at %s: %v", address.Host, err)
		}
		info, found := strings.CutPrefix(line, "INFO ")
		var build struct {
			Version   string `json:"version"`
			GitCommit string `json:"git_commit"`
		}
		if !found || json.Unmarshal([]byte(info), &build) != nil {
			t.Fatalf("the server at %s sent first %q, want its INFO", address.Host, line)
		}
		builds = append(builds, natsversion.HubBuild{Version: build.Version, GitCommit: build.GitCommit})
	}
	return builds
}

// The first SIGTERM drains the built program within the table's drain limit
// (firstSignalDrainsWithinTheLimit).
func TestTheFirstSIGTERMDrainsWithinTheLimit(t *testing.T) {
	firstSignalDrainsWithinTheLimit(t, "SIGTERM", syscall.SIGTERM)
}

// The first SIGINT drains the built program within the table's drain limit
// (firstSignalDrainsWithinTheLimit).
func TestTheFirstSIGINTDrainsWithinTheLimit(t *testing.T) {
	firstSignalDrainsWithinTheLimit(t, "SIGINT", syscall.SIGINT)
}

// A drain held past the limit ends at the limit after a SIGTERM (heldDrainEndsAtTheLimit).
func TestADrainHeldPastTheLimitEndsAtTheLimitAfterASIGTERM(t *testing.T) {
	heldDrainEndsAtTheLimit(t, "SIGTERM", syscall.SIGTERM)
}

// A drain held past the limit ends at the limit after a SIGINT (heldDrainEndsAtTheLimit).
func TestADrainHeldPastTheLimitEndsAtTheLimitAfterASIGINT(t *testing.T) {
	heldDrainEndsAtTheLimit(t, "SIGINT", syscall.SIGINT)
}

// A change held at its store ends at a SIGTERM (heldChangeEndsAtTheStop).
func TestAChangeHeldAtItsStoreEndsAtASIGTERM(t *testing.T) {
	heldChangeEndsAtTheStop(t, "SIGTERM", syscall.SIGTERM)
}

// A change held at its store ends at a SIGINT (heldChangeEndsAtTheStop).
func TestAChangeHeldAtItsStoreEndsAtASIGINT(t *testing.T) {
	heldChangeEndsAtTheStop(t, "SIGINT", syscall.SIGINT)
}

// A second SIGTERM ends the process at once (secondSignalEndsAtOnce).
func TestASecondSIGTERMEndsTheProcessAtOnce(t *testing.T) {
	secondSignalEndsAtOnce(t, "SIGTERM", syscall.SIGTERM)
}

// A second SIGINT ends the process at once (secondSignalEndsAtOnce).
func TestASecondSIGINTEndsTheProcessAtOnce(t *testing.T) {
	secondSignalEndsAtOnce(t, "SIGINT", syscall.SIGINT)
}

// The first drains within the limit: the drain hands each request a reader holds back to the queue
// at once, so the replica beside it, which pulls nothing until then, answers each with its frames'
// result before the queue's own redelivery could (redeliveryFloor); it ends the stored read in
// flight, sent once the program covers its rate slots so that a stored read reaches it, and whose
// wait of storedReadWait has barely begun, with a page that says its bound ended and keeps its
// cursor; and the program exits 0 within drainedWithin.
func firstSignalDrainsWithinTheLimit(t *testing.T, signal string, sig syscall.Signal) {
	r := newDrainRig(t)
	row := r.row(t)
	p := row.start()
	row.awaitStoredReads()
	held := row.hold(heldRuns)
	read := row.storedReadInFlight()
	refund := row.pendingRefund()
	catchuptest.Start(t, r.cluster)

	signalled := p.signal(t, sig)
	if waitEnds := read.sent.Add(storedReadWait); !signalled.Add(drainedWithin).Before(waitEnds) {
		t.Fatalf("the %s came %s after the stored read in flight was sent, so the read's own wait of %s could end within %s of it, and the row could not tell its drain from that end",
			signal, signalled.Sub(read.sent), storedReadWait, drainedWithin)
	}
	refund.read.Release()
	exitedAt, status := p.exited(t, "its "+signal)
	if !status.Exited() || status.ExitStatus() != 0 || exitedAt.Sub(signalled) >= drainedWithin {
		t.Errorf("envoy-catchup ended %v %s after its %s, logging:\n%s\nwant exit 0 within %s",
			status, exitedAt.Sub(signalled), signal, p.Output.String(), drainedWithin)
	}
	row.requireRefunded(refund)
	for range held.contexts {
		got := testwait.Receive(t, "the answer of a request the stopped replica held", held.answers)
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](got.data)
		requestID := strings.TrimPrefix(got.subject, held.replies+".")
		switch want, ok := held.last[requestID]; {
		case !ok:
			t.Errorf("an answer came on %s, the reply subject of no request of the row", got.subject)
		case err != nil || answer.Result == nil || answer.Result.LastFrameSeq != want:
			t.Errorf("the request %s was answered %q (%v), want its frames' result through the copy %d", requestID, got.data, err, want)
		case got.at.Sub(signalled) >= r.redeliveryFloor():
			t.Errorf("the request %s was answered %s after the %s, want an answer before %s, the earliest the queue offers a request it was not handed back",
				requestID, got.at.Sub(signalled), signal, r.redeliveryFloor())
		}
	}
	got := testwait.Receive(t, "the answer of the stored read in flight", read.answer)
	switch {
	case got.err != nil:
		t.Errorf("the stored read in flight failed: %v", got.err)
	case got.answer.Result == nil || !got.answer.Result.BoundEnded || len(got.answer.Result.Messages) != 0 ||
		got.answer.Result.NextSeq != read.afterSeq || got.answer.Result.StreamID != read.streamID:
		t.Errorf("the stored read in flight was answered %s, want a page with no message whose bound ended, next_seq %d under %s", encoded(got.answer), read.afterSeq, read.streamID)
	case got.at.Before(signalled) || got.at.Sub(signalled) >= drainedWithin:
		t.Errorf("the stored read in flight was answered %s after the %s, want within %s", got.at.Sub(signalled), signal, drainedWithin)
	}
}

// A drain held past the limit ends at the limit: the proxy also holds back the delete of each run's
// reader and every read of a pending refund's budget, so the drain waits on that refund, and the
// program exits 1 within exitMargin of the limit, naming the setting, with the refund counted
// refund_dropped.
func heldDrainEndsAtTheLimit(t *testing.T, signal string, sig syscall.Signal) {
	row := newDrainRig(t).row(t)
	p := row.start()
	row.holdDeletes(row.hold(heldRuns))
	refund := row.pendingRefund()

	signalled := p.signal(t, sig)
	exitedAt, status := p.exited(t, "its "+signal)
	logged := p.Output.String()
	if !status.Exited() || status.ExitStatus() != 1 || exitedAt.Sub(signalled) >= drainLimit+exitMargin {
		t.Errorf("envoy-catchup ended %v %s after its %s, logging:\n%s\nwant exit 1 within %s of its drain limit %s",
			status, exitedAt.Sub(signalled), signal, logged, exitMargin, drainLimit)
	}
	if !errorNames(t, logged, catchup.DrainLimitSetting) {
		t.Errorf("envoy-catchup logged no error line naming %s:\n%s", catchup.DrainLimitSetting, logged)
	}
	requireDroppedRefund(t, logged, refund)
}

// A change held at its store ends at the stop: the stop ends the change, whose store the proxy
// holds back, at once rather than at its request_time, so it is answered unavailable within
// drainedWithin with the 4 s retry interval of a store in flight; the store goes unanswered 3 s
// after its send, so its charge is refunded before the program exits 0 within the limit, and no
// refund is lost.
func heldChangeEndsAtTheStop(t *testing.T, signal string, sig syscall.Signal) {
	row := newDrainRig(t).row(t)
	p := row.start()
	change := row.chargedChange()

	signalled := p.signal(t, sig)
	got := testwait.Receive(t, "the answer of the change held at its store", change.answer)
	exitedAt, status := p.exited(t, "its "+signal)
	logged := p.Output.String()
	refusal, err := native.DecodeContextRefusal(got.data)
	t.Logf("the change held at its store was answered %s after its store's send, %s after the %s", got.at.Sub(change.stored), got.at.Sub(signalled), signal)
	switch {
	case got.err != nil || err != nil || refusal.Change != change.id || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != 4000:
		t.Errorf("the change held at its store was answered %q (%v, %v), want unavailable for its change %s with a retry of 4000 ms", got.data, got.err, err, change.id)
	case got.at.Sub(signalled) >= drainedWithin:
		t.Errorf("the change held at its store was answered %s after the %s, want within %s", got.at.Sub(signalled), signal, drainedWithin)
	case got.at.Sub(change.stored) >= beforeStoreAttempt:
		t.Errorf("the change held at its store was answered %s after its store's send, want within %s, before the store's own 3 s attempt ends the change", got.at.Sub(change.stored), beforeStoreAttempt)
	}
	if !status.Exited() || status.ExitStatus() != 0 || exitedAt.Sub(signalled) >= drainLimit {
		t.Errorf("envoy-catchup ended %v %s after its %s, logging:\n%s\nwant exit 0 within the drain limit %s",
			status, exitedAt.Sub(signalled), signal, logged, drainLimit)
	}
	row.requireRefunded(change.refund)
	if strings.Contains(logged, `"msg":"budget refund lost"`) {
		t.Errorf("the refund of the store the stop left in flight was lost, logging:\n%s", logged)
	}
}

// A second ends the process at once: with the same drain held, the second signal, sent once the
// program reports its drain, ends the process by that signal within atOnce.
func secondSignalEndsAtOnce(t *testing.T, signal string, sig syscall.Signal) {
	row := newDrainRig(t).row(t)
	p := row.start()
	row.holdDeletes(row.hold(heldRuns))
	refund := row.pendingRefund()

	p.signal(t, sig)
	testwait.Until(t, "envoy-catchup to report its drain", func() (listenerwire.Health, bool) {
		_, health := p.health(t, "/healthz")
		return health, health.Status != listenerwire.HealthHealthy
	})
	second := p.signal(t, sig)
	exitedAt, status := p.exited(t, "its second "+signal)
	if !status.Signaled() || status.Signal() != sig || exitedAt.Sub(second) >= atOnce {
		t.Errorf("envoy-catchup ended %v %s after its second %s, logging:\n%s\nwant it ended by that signal within %s",
			status, exitedAt.Sub(second), signal, p.Output.String(), atOnce)
	}
	if strings.Contains(p.Output.String(), `"msg":"budget refund lost"`) {
		t.Errorf("second signal counted or logged the pending refund of %s", refund.ctx)
	}
}

// responseThreshold is the response threshold of each catch-up cluster's session exports: the
// export list's default, which the program's R takes when its setting is unset.
const responseThreshold = time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond

func runProgram(t *testing.T, binary string, environ []string) (int, string) {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = environ
	p := cmdtest.Start(t, name, cmd)
	logged := testwait.UntilChanged(t, name+" to exit or listen on its health port", func() (string, bool, <-chan struct{}) {
		logged, changed := p.Output.Snapshot()
		if strings.Contains(logged, `"msg":"catch-up started"`) {
			return logged, true, nil
		}
		select {
		case <-p.Exited:
			return p.Output.String(), true, nil
		default:
			return logged, false, changed
		}
	})
	if strings.Contains(logged, `"msg":"catch-up started"`) {
		t.Fatalf("%s listened on its health port with malformed settings, logging:\n%s\nwant exit 2 before it listens or dials", name, logged)
	}
	return p.Cmd.ProcessState.ExitCode(), logged
}

// errorNames reports whether logged, the program's log, holds an error line that names each of
// settings.
func errorNames(t *testing.T, logged string, settings ...string) bool {
	t.Helper()
	_, ok := logtest.LineWhere(logtest.JSONLines(t, logged), func(line map[string]any) bool {
		encoded, err := json.Marshal(line)
		return err == nil && line["level"] == "ERROR" && !slices.ContainsFunc(settings, func(setting string) bool {
			return !strings.Contains(string(encoded), setting)
		})
	})
	return ok
}

// connectingErrors are the errors of the starting bodies the program reports before it reads its
// first store: the body it holds before its start begins, and its wait for each of its three
// connections to NATS.
var connectingErrors = []string{
	"the catch-up service has not started",
	"waiting for the answering connection to NATS",
	"waiting for the storage connection to NATS",
	"waiting for the pinned connection to NATS",
}

// connecting reports whether health is a starting body the program reports before it reads its
// first store (connectingErrors).
func connecting(health listenerwire.Health) bool {
	return health.Status == listenerwire.HealthStarting && slices.Contains(connectingErrors, health.Error)
}

// encoded is v as the catch-up codec writes it (listenerwire.EncodeCatchup), for a failure's text,
// or v as Go prints it where the codec refuses it.
func encoded[T listenerwire.CatchupWireType](v T) string {
	raw, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		return fmt.Sprintf("%+v (which the catch-up codec refuses: %v)", v, err)
	}
	return string(raw)
}

// program is a process of the built program that a test started (startProgram), the port it
// serves /healthz and /readyz on, and the context of each request to that port: one per process,
// since a context of the test's deadline lives until the test ends, and a wait asks again and
// again.
type program struct {
	*cmdtest.Process
	port     int
	requests context.Context
}

// startProgram starts binary with environ and nothing else as its environment, and a health port
// of its own, and returns once it listens there. The port is one the kernel gave a probe on every
// address and the probe let go, so another program can take it before this one binds it: a start
// whose health listen is refused for that is made again on a fresh port
// (testport.RetryAddressInUse).
func startProgram(t *testing.T, binary string, environ []string) *program {
	t.Helper()
	var started *program
	err := testport.RetryAddressInUse(func() error {
		port := freePort(t)
		cmd := exec.Command(binary)
		cmd.Env = append(slices.Clip(environ), catchup.HealthPortSetting+"="+strconv.Itoa(port))
		p := cmdtest.Start(t, name, cmd)
		listening := testwait.Until(t, name+" to listen on its health port or end", func() (bool, bool) {
			if strings.Contains(p.Output.String(), `"msg":"catch-up started"`) {
				return true, true
			}
			select {
			case <-p.Exited:
				return false, true
			default:
				return false, false
			}
		})
		if !listening {
			return fmt.Errorf("%s ended before it listened on its health port %d, logging:\n%s", name, port, p.Output.String())
		}
		started = &program{Process: p, port: port, requests: testwait.Context(t)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return started
}

// freePort is a TCP port the kernel gave a probe listening on every address, which the probe has
// let go again.
func freePort(t *testing.T) int {
	t.Helper()
	probe, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatalf("probe for a free health port: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	if err := probe.Close(); err != nil {
		t.Fatalf("let the probed health port %d go: %v", port, err)
	}
	return port
}

// health is the program's answer to GET path on its health port: the status code, and the body,
// which must decode as listenerwire.Health and as no other type (decodeHealth).
func (p *program) health(t *testing.T, path string) (int, listenerwire.Health) {
	t.Helper()
	code, health, err := p.healthNow(t, path)
	if err != nil {
		t.Fatalf("%v; %s logged:\n%s", err, name, p.Output.String())
	}
	return code, health
}

// healthNow is health, or the error of a request that got no answer, as from a program that has
// ended.
func (p *program) healthNow(t *testing.T, path string) (int, listenerwire.Health, error) {
	t.Helper()
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port)) + path
	request, err := http.NewRequestWithContext(p.requests, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("make the request GET %s: %v", url, err)
	}
	response, err := healthClient.Do(request)
	if err != nil {
		return 0, listenerwire.Health{}, fmt.Errorf("GET %s: %w", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, listenerwire.Health{}, fmt.Errorf("read the answer of GET %s: %w", url, err)
	}
	return response.StatusCode, decodeHealth(t, path, body), nil
}

// waitHealth waits until the program's /healthz body is one settled reports true of, which it
// returns, or until the program ends, and reports whether the program still runs.
func (p *program) waitHealth(t *testing.T, what string, settled func(listenerwire.Health) bool) (listenerwire.Health, bool) {
	t.Helper()
	type reading struct {
		health  listenerwire.Health
		running bool
	}
	read := testwait.Until(t, what, func() (reading, bool) {
		select {
		case <-p.Exited:
			return reading{}, true
		default:
		}
		if _, health, err := p.healthNow(t, "/healthz"); err == nil {
			return reading{health, true}, settled(health)
		}
		return reading{}, false
	})
	return read.health, read.running
}

// decodeHealth is body, the answer of path, as listenerwire.Health, failing t unless it decodes as
// that type and as no other: one JSON object, each of its fields one the health body declares, and
// a status the body declares.
func decodeHealth(t *testing.T, path string, body []byte) listenerwire.Health {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var health listenerwire.Health
	if err := decoder.Decode(&health); err != nil {
		t.Fatalf("%s answered %q, which does not decode as listenerwire.Health: %v", path, body, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("%s answered %q, which holds more than one health body", path, body)
	}
	switch health.Status {
	case listenerwire.HealthStarting, listenerwire.HealthNotReady, listenerwire.HealthHealthy, listenerwire.HealthDegraded, listenerwire.HealthUnhealthy:
	default:
		t.Fatalf("%s answered %q, whose status is none the health body declares", path, body)
	}
	return health
}

// requireHealth fails t unless /healthz answers healthz and /readyz answers readyz, each with a body
// of status. Where readyz is 200 it first waits for /readyz to answer 200: a replica reports healthy
// before its confirmation record's first read, and turns ready only once that read holds.
func (p *program) requireHealth(t *testing.T, status string, healthz, readyz int) {
	t.Helper()
	if readyz == http.StatusOK {
		testwait.Until(t, "/readyz to answer 200", func() (int, bool) {
			code, _, err := p.healthNow(t, "/readyz")
			return code, err == nil && code == http.StatusOK
		})
	}
	for _, route := range []struct {
		path string
		code int
	}{{"/healthz", healthz}, {"/readyz", readyz}} {
		if code, health := p.health(t, route.path); code != route.code || health.Status != status {
			t.Errorf("%s answered %d %+v, want %d with status %s", route.path, code, health, route.code, status)
		}
	}
}

// signal sends the program sig and returns when it was sent.
func (p *program) signal(t *testing.T, sig syscall.Signal) time.Time {
	t.Helper()
	sent := time.Now()
	if err := p.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send %s %v: %v", name, sig, err)
	}
	return sent
}

// exited waits for the program to end after what after names, and returns when the test saw it end
// and how it ended.
func (p *program) exited(t *testing.T, after string) (time.Time, syscall.WaitStatus) {
	t.Helper()
	p.WaitExit(t, after)
	return time.Now(), p.Cmd.ProcessState.Sys().(syscall.WaitStatus)
}

// drainRig is the catch-up cluster of the signal rows, with every store the program reads, and the
// program's natslive build.
type drainRig struct {
	binary  string
	cluster *testnats.CatchupCluster
	// ackWait is the queue durable's AckWait, as the stores declare it.
	ackWait time.Duration
}

// redeliveryFloor is the earliest, after a stop, that the queue's durable offers again a request
// the stopped replica did not hand back: the replica keeps each request it runs in progress every
// third of the AckWait until its run ends, after the stop, and the durable offers the request again
// only an AckWait after the last of them.
func (r *drainRig) redeliveryFloor() time.Duration { return r.ackWait - r.ackWait/3 }

// With active readers, the first SIGTERM or SIGINT drains the built program within the table's
// drain limit, ENVOY_CATCHUP_DRAIN_LIMIT, here drainLimit, and a second ends it at once. Each row's
// program reaches NATS through a proxy that holds back every pull of a reader (readerPull), so each
// request it runs stays in its reads, its reader made, until the stop.
func newDrainRig(t *testing.T) *drainRig {
	t.Helper()
	r := &drainRig{
		binary:  cmdtest.Build(t, name, "natslive"),
		cluster: catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold, SessionIDs: []string{drainSession}}),
	}
	catchuptest.CreateStores(t, r.cluster)
	for _, store := range catchuptest.Stores() {
		if store.Name() == topology.CatchupRequestsStream {
			r.ackWait = store.Consumers[0].Config.AckWait
		}
	}
	return r
}

// drainRow is one signal row on the rig: its own writer and operator connection, the proxy its
// program reaches NATS through, which holds back every pull of a reader (readerPull), and the
// program start started.
type drainRow struct {
	t        *testing.T
	rig      *drainRig
	writer   *catchuptest.Writer
	operator *natsgo.Conn
	js       jetstream.JetStream
	proxy    *testnats.Proxy
	program  *program
}

// row is a fresh row of r for t, its proxy holding back every pull of a reader from the start.
func (r *drainRig) row(t *testing.T) *drainRow {
	t.Helper()
	operator := r.cluster.Connect(t, 0, r.cluster.Operator)
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	row := &drainRow{t: t, rig: r, writer: catchuptest.NewWriter(t, r.cluster), operator: operator, js: js,
		proxy: testnats.StartProxy(t, r.cluster.URLs()[0])}
	row.proxy.Withhold("", readerPull)
	return row
}

// start stores a fresh readiness entry of fan-out's, so the program's start check reads fan-out's
// partitions owned, starts the program on the row's proxy with the drain limit drainLimit, its
// durations divided by timeDivisor and its rate slots at slotRate times the process's clock
// (TestTimeDivisorEnv, TestSlotRateEnv), and returns once it serves (awaitServing).
func (row *drainRow) start(extraSettings ...string) *program {
	row.t.Helper()
	catchuptest.FanoutOwned(row.t, row.rig.cluster)
	p := startProgram(row.t, row.rig.binary, append(catchuptest.Environ(row.t, row.rig.cluster,
		catchup.NATSURLsSetting+"="+row.proxy.URL(), catchup.DrainLimitSetting+"="+(drainLimit*timeDivisor).String(),
		TestTimeDivisorEnv+"="+strconv.Itoa(timeDivisor), TestSlotRateEnv+"="+slotRate), extraSettings...))
	p.awaitServing(row.t, row.rig.cluster)
	row.program = p
	return p
}

// awaitServing returns once the program is healthy, serves its endpoints and every member of
// cluster holds the interest of each. The program reports healthy before it serves, which waits
// for its first sending connection's witness and its start check, so a request sent at the healthy
// report can reach no endpoint.
func (p *program) awaitServing(t *testing.T, cluster *testnats.CatchupCluster) {
	t.Helper()
	testwait.Until(t, name+" to report it is healthy", func() (listenerwire.Health, bool) {
		_, health := p.health(t, "/readyz")
		return health, health.Status == listenerwire.HealthHealthy
	})
	testwait.Until(t, name+" to serve its endpoints", func() (bool, bool) {
		select {
		case <-p.Exited:
			t.Fatalf("%s ended before it served its endpoints, logging:\n%s", name, p.Output.String())
		default:
		}
		served := strings.Contains(p.Output.String(), `"msg":"catch-up serves its endpoints"`)
		return served, served
	})
	for _, subject := range catchuptest.EndpointSubjects() {
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
}

// heldRequests is what hold wrote: the contexts, the reader of each one's mailbox, the reply prefix
// of their requests and the channel each answer comes on, and the last copy of each request's
// mailbox by its request id.
type heldRequests struct {
	contexts []string
	readers  []string
	replies  string
	answers  <-chan queuedAnswer
	last     map[string]uint64
}

// queuedAnswer is a message the operator took on a request's reply subject, and when it came.
type queuedAnswer struct {
	subject string
	data    []byte
	at      time.Time
}

// hold registers n fresh contexts of drainSession, each with two copies in its own mailbox, then
// writes an own-mailbox request of each from mailbox_seq 0 into the queue as the endpoint stores
// one, and returns once ENVOY_MAILBOXES holds a reader of each mailbox: the program runs each, and,
// its reader's pulls held back while copies remain, stays in its reads. A run decides each copy
// under its context's scope before it sends it, so a context with no registration in force is
// answered unknown at its first copy. Every copy lands before the first request, so each run
// captures the last context's last copy as its tail; the wait knows a reader by its consumer's
// filter, the mailbox it reads. Once the program has ended, or a request it holds has been
// answered, that reader can no longer be made or has been deleted, so the wait fails then, naming
// which.
func (row *drainRow) hold(n int) heldRequests {
	row.t.Helper()
	held := heldRequests{replies: drainReplies + "." + id.New(), last: map[string]uint64{}}
	answers := make(chan queuedAnswer, 2*n)
	subscription, err := row.operator.Subscribe(held.replies+".>", func(msg *natsgo.Msg) {
		select {
		case answers <- queuedAnswer{subject: msg.Subject, data: msg.Data, at: time.Now()}:
		default:
		}
	})
	if err != nil {
		row.t.Fatalf("subscribe to the replies %s.>: %v", held.replies, err)
	}
	row.t.Cleanup(func() { _ = subscription.Unsubscribe() })
	row.rig.cluster.AwaitAccountInterest(row.t, testnats.CatchupStoreAccount, held.replies+".interest")
	held.answers = answers

	mailboxes := map[string]bool{}
	lasts := make([]uint64, n)
	for i := range n {
		projects := []string{catchuptest.CopyProject, "Z" + strings.ToUpper(id.New()[:8])}
		ctx := catchuptest.ContextID(row.t, drainSession, projects...)
		row.writer.ContextRecord(listenerwire.CatchupContextRecord{
			SessionID: drainSession, ContextID: ctx, Kind: listenerwire.CatchupContextRegistration,
			Change: id.New(), Scope: native.ProjectScopePerson, Projects: projects, Topics: []string{},
			MailboxStreamID: row.writer.MailboxIdentity(), TailSeq: row.writer.MailboxTail(), TailAt: time.Now(),
		})
		mailbox, err := native.SessionMailboxSubject(drainSession, ctx)
		if err != nil {
			row.t.Fatalf("the mailbox of context %s: %v", ctx, err)
		}
		mailboxes[mailbox] = true
		for range 2 {
			lasts[i] = row.writer.SessionCopy(catchuptest.SessionCopy{SessionID: drainSession, ContextID: ctx})
		}
		held.contexts = append(held.contexts, ctx)
	}
	for i, ctx := range held.contexts {
		requestID := id.New()
		from := uint64(0)
		row.writer.QueuedRequest(listenerwire.CatchupQueuedRequest{
			SessionID:    drainSession,
			ContextID:    ctx,
			Request:      &listenerwire.CatchupCatchupRequest{RequestID: requestID, MailboxSeq: &from},
			ReplySubject: held.replies + "." + requestID,
			ReceivedAt:   time.Now(),
		})
		held.last[requestID] = lasts[i]
	}
	listing := testwait.Context(row.t)
	read := readersRead{Logged: row.program.Output}
	read = testwait.Until(row.t, "a reader of each held request's mailbox", func() (readersRead, bool) {
		select {
		case <-row.program.Exited:
			row.t.Fatalf("%s ended before ENVOY_MAILBOXES held a reader of each held request's mailbox, logging:\n%s", name, row.program.Output.String())
		default:
		}
		if len(answers) > 0 {
			answer := <-answers
			row.t.Fatalf("an answer came on %s, %q, before ENVOY_MAILBOXES held a reader of each held request's mailbox, and a run that has answered holds none; %s logged:\n%s",
				answer.subject, answer.data, name, row.program.Output.String())
		}
		stream, err := row.js.Stream(listing, native.MailboxStream)
		if err != nil {
			read.Err = err.Error()
			return read, false
		}
		var readers []string
		consumers := stream.ListConsumers(listing)
		for info := range consumers.Info() {
			if mailboxes[info.Config.FilterSubject] {
				readers = append(readers, info.Name)
			}
		}
		if err := consumers.Err(); err != nil {
			read.Err = err.Error()
			return read, false
		}
		read = readersRead{Readers: readers, Logged: row.program.Output}
		return read, len(readers) == n
	})
	held.readers = read.Readers
	return held
}

// readersRead is what hold's wait read last: the held mailboxes' readers its last listing found,
// the error of a listing that failed after it, and the program's log, so a give-up prints what the
// program did meanwhile.
type readersRead struct {
	Readers []string
	Err     string
	Logged  *cmdtest.LockedBuffer
}

// holdDeletes has the row's proxy hold back the delete of each of held's readers, which each run
// makes, and waits up to five seconds for, as its read ends at the stop and before it hands its
// request back: the drain lasts that long.
func (row *drainRow) holdDeletes(held heldRequests) {
	for _, reader := range held.readers {
		row.proxy.Withhold("$JS.API.CONSUMER.DELETE."+native.MailboxStream+"."+reader, "")
	}
}

// awaitStoredReads waits until every member holds the interest of each stored-read subject: the
// program serves the stored reads only on the subscriptions its rate slots give it, which its slot
// clock, at slotRate times the process's, lets it take some 40 seconds ÷ slotRate after it serves.
func (row *drainRow) awaitStoredReads() {
	row.t.Helper()
	interest := strings.NewReplacer("*", "interest", ">", "interest")
	for _, subject := range catchuptest.StoredReadSubjects() {
		row.rig.cluster.AwaitAccountInterest(row.t, testnats.CatchupStoreAccount, interest.Replace(subject))
	}
}

// inFlightRead is a stored read storedReadInFlight sent: the channel its answer comes on, the cursor
// and stream identity it reads after, and when it was sent.
type inFlightRead struct {
	answer   <-chan storedReadAnswer
	afterSeq uint64
	streamID string
	sent     time.Time
}

// storedReadAnswer is a stored read's answer, or why it failed, and when it came.
type storedReadAnswer struct {
	answer listenerwire.CatchupStoredReadAnswer
	err    error
	at     time.Time
}

// storedReadInFlight registers drainSession's context, whose id its authority hashes, and sends, as
// that context, a stored read of a team subject that holds nothing with the longest wait, and
// returns once the program has sent its first read of that subject, which the row's proxy holds
// back until then; after it the read finds nothing and waits, holding no subscription.
func (row *drainRow) storedReadInFlight() inFlightRead {
	row.t.Helper()
	ctx, err := native.ContextID(drainSession, native.NewContextAuthority(native.ProjectScopePerson, false, []string{catchuptest.CopyProject}, "", 0))
	if err != nil {
		row.t.Fatalf("the context id of %s: %v", drainSession, err)
	}
	row.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       drainSession,
		ContextID:       ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          id.New(),
		Scope:           native.ProjectScopePerson,
		Projects:        []string{catchuptest.CopyProject},
		Topics:          []string{},
		MailboxStreamID: row.writer.MailboxIdentity(),
		TailSeq:         row.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	read := inFlightRead{streamID: row.writer.NotificationsIdentity()}
	topic := "notifications.team.drain-" + id.New()
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupStoredReadRequest{
		RequestID: id.New(), Subject: topic, StreamID: read.streamID, AfterSeq: &read.afterSeq,
		WaitMs: native.StoredReadMaxWaitMs, Max: 10,
	})
	if err != nil {
		row.t.Fatalf("encode the stored read: %v", err)
	}
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRead), drainSession, ctx)
	if err != nil {
		row.t.Fatalf("the read subject: %v", err)
	}
	conn := row.rig.cluster.Connect(row.t, 1, row.rig.cluster.Session(row.t, drainSession, ctx))
	answers := make(chan storedReadAnswer, 1)
	requestCtx := testwait.Context(row.t)
	first := row.proxy.Withhold("", topic)
	read.sent = time.Now()
	go func() {
		msg, err := conn.RequestWithContext(requestCtx, subject, body)
		if err != nil {
			answers <- storedReadAnswer{err: err, at: time.Now()}
			return
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data)
		answers <- storedReadAnswer{answer: answer, err: err, at: time.Now()}
	}()
	testwait.Receive(row.t, "the program's first read of the subject the stored read reads", first.Held())
	first.Release()
	read.answer = answers
	return read
}
