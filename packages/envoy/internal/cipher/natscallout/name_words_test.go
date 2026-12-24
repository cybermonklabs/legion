//go:build unix

package natscallout

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The client names the rule's tests present: a build that names its build alone, as every build
// before selection-ttl names itself, and one that names selection-ttl after its build, as
// internal/bus's connectionName writes it.
const (
	unmarkedName = "envoy-listener legion@0123456789ab"
	markedName   = unmarkedName + " " + selectionTTLWord
)

// selectionTTLReason is the refusal of a connection whose grant, of kind kind, writes the session
// consumers' selection bucket while BROKER_NATS_REQUIRE_SELECTION_TTL is on and its client name
// lacks selection-ttl.
func selectionTTLReason(kind string) string {
	return "client name lacks selection-ttl: the " + kind + " grant writes envoy_session_consumers"
}

// edgeWriter is an edge listener's entry, listed beside exampleServices: its grant writes its own
// sessions' records and its own durable's record of the session consumers' selection bucket.
var edgeWriter = config.NATSService{Kind: config.NATSEdgeListener, MachineID: "edge-a", Account: inCluster(edgeAccount), Projects: []string{"PRIV"}}

// writerKinds names the kind each writer token below is answered as. Each row's grant is checked
// to write the bucket wherever it is read, so a row whose kind stops writing fails rather than
// passing for the wrong reason; the rule itself keeps no such list.
var writerKinds = map[string]string{
	"listener-token":         string(config.NATSListener),
	"webhook-listener-token": string(config.NATSWebhookListener),
	"edge-token":             string(config.NATSEdgeListener),
}

// writerTokens are the platform tokens of writerKinds, each live for an hour from now: a
// listener's and the webhook listener's, which exampleServices list, and the edge listener's,
// which edgeWriter lists.
func writerTokens(now time.Time) map[string]platformToken {
	return map[string]platformToken{
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"edge-token":             {account: edgeAccount, issued: now, expiry: now.Add(time.Hour)},
	}
}

// namedRequest is serviceRequest(raw) from a client whose name is name.
func namedRequest(raw, name string) Request {
	req := serviceRequest(raw)
	req.Name = name
	return req
}

// wouldRefuseCount is how many connections registry counts in
// broker_nats_callout_name_word_would_refuse_total under word and kind.
func wouldRefuseCount(t *testing.T, registry *metrics.Registry, word, kind string) int {
	t.Helper()
	prefix := `broker_nats_callout_name_word_would_refuse_total{word="` + word + `",kind="` + kind + `"} `
	return countedFor(t, registry, func(line string) bool { return strings.HasPrefix(line, prefix) })
}

// wouldRefuseTotal is how many connections registry counts in
// broker_nats_callout_name_word_would_refuse_total, of every word and kind.
func wouldRefuseTotal(t *testing.T, registry *metrics.Registry) int {
	t.Helper()
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, "broker_nats_callout_name_word_would_refuse_total{")
	})
}

// requireLacksSelectionTTL requires that err is the refusal of a connection whose grant, of kind
// kind, needs selection-ttl and whose client name lacks it, and that decision admits nothing.
func requireLacksSelectionTTL(t *testing.T, decision Decision, err error, kind, what string) {
	t.Helper()
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "%s was admitted: %+v", what, decision)
	require.Equal(t, labelLacksSelectionTTL, refused.Label, what)
	require.Equal(t, selectionTTLReason(kind), refused.Reason, what)
	require.NoError(t, refused.Cause, "%s: the refusal has no failed step to name", what)
	require.Equal(t, Decision{}, decision, what)
}

// While BROKER_NATS_REQUIRE_SELECTION_TTL is on (Deps.RequireSelectionTTL), a connection whose
// grant writes the session consumers' selection bucket, a listener's, the webhook listener's and an
// edge listener's, and whose client name lacks selection-ttl as a word after its first is refused
// under the refusal's own label, lacks_selection_ttl, with a reason naming the word and the grant's
// kind: a client that sends no name, a name of its build alone, a name whose only selection-ttl is
// its first word (the program's own name), and names that hold the word only inside another word.
// None is counted as a connection the setting would refuse. Each writer's grant is read with the
// setting off first, and must write a key of the bucket, so a row whose kind stopped writing fails
// here rather than passing for the wrong reason.
//
// It fails when the rule is not applied, when it reads the program's own first word as the word,
// when it matches the word inside another, or when the refusal's label or reason changes.
func TestAWriterWithoutSelectionTTLIsRefusedWhileTheSettingIsOn(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services := append(slices.Clone(exampleServices), edgeWriter)
	registry := metrics.New()
	on := Deps{ServiceToken: serviceTokens(writerTokens(now)), Metrics: NewMetrics(registry), RequireSelectionTTL: true}
	off := Deps{ServiceToken: serviceTokens(writerTokens(now))}
	for raw, kind := range writerKinds {
		admitted, err := Decide(t.Context(), off, services, serviceRequest(raw))
		require.NoError(t, err, "%s was refused with the setting off", kind)
		require.True(t, writesSessionConsumers(admitted.Grant), "%s's grant writes no key of %s, so its row reads nothing", kind, bus.SessionConsumersBucket)
		for _, name := range []string{
			"",
			unmarkedName,
			"selection-ttl legion@0123456789ab",
			unmarkedName + " selection-ttl-v2",
			unmarkedName + " not-selection-ttl" + natsgrant.PrivacyRequiredSuffix,
		} {
			decision, err := Decide(t.Context(), on, services, namedRequest(raw, name))
			requireLacksSelectionTTL(t, decision, err, kind, fmt.Sprintf("%s named %q", kind, name))
		}
	}
	require.Zero(t, wouldRefuseTotal(t, registry), "a refused connection was counted as one the setting would refuse")
}

// While BROKER_NATS_REQUIRE_SELECTION_TTL is off, the default, a writer whose client name lacks
// selection-ttl is admitted with the decision a broker without the rule makes, and each such
// connection is counted once in broker_nats_callout_name_word_would_refuse_total under the word and
// its grant's kind; a writer that names the word is admitted the same and not counted.
//
// It fails when the setting off refuses such a connection, when the count is missing or counts a
// connection that names the word, or when it is not kept by kind.
func TestAWriterWithoutSelectionTTLIsAdmittedAndCountedWhileTheSettingIsOff(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services := append(slices.Clone(exampleServices), edgeWriter)
	registry := metrics.New()
	deps := Deps{ServiceToken: serviceTokens(writerTokens(now)), Metrics: NewMetrics(registry)}
	want := map[string]Decision{
		"listener-token":         {Name: "listener/example-hub", Grant: natsgrant.Listener("example-hub"), Expires: now.Add(time.Hour)},
		"webhook-listener-token": {Name: "webhook-listener/example-webhook", Grant: natsgrant.WebhookListener("example-webhook"), Expires: now.Add(time.Hour)},
		"edge-token":             {Name: "edge-listener/edge-a", Grant: must(natsgrant.Edge("edge-a", []string{"PRIV"})), Expires: now.Add(time.Hour)},
	}
	for raw, kind := range writerKinds {
		require.True(t, writesSessionConsumers(want[raw].Grant), "%s's grant writes no key of %s, so its row reads nothing", kind, bus.SessionConsumersBucket)
		for connection := range 2 {
			decision, err := Decide(t.Context(), deps, services, namedRequest(raw, unmarkedName))
			require.NoError(t, err, "%s's connection %d without the word was refused with the setting off", kind, connection+1)
			require.Equal(t, want[raw], decision, "%s's connection %d without the word", kind, connection+1)
		}
		decision, err := Decide(t.Context(), deps, services, namedRequest(raw, markedName))
		require.NoError(t, err, "%s naming the word was refused with the setting off", kind)
		require.Equal(t, want[raw], decision, "%s naming the word", kind)
	}
	for _, kind := range writerKinds {
		require.Equal(t, 2, wouldRefuseCount(t, registry, selectionTTLWord, kind), "%s's connections without the word", kind)
	}
	require.Equal(t, 2*len(writerKinds), wouldRefuseTotal(t, registry), "a connection that names the word was counted")
}

// While BROKER_NATS_REQUIRE_SELECTION_TTL is on, a writer whose client name holds selection-ttl as
// a whitespace-separated word after its first is admitted with the decision a broker without the
// rule makes, and is not counted: after its build, as internal/bus writes it; before a trailing
// privacy-required, the order a private listener's name keeps; before its build; parted from its
// neighbours by tabs, doubled spaces or a trailing newline; and as the one word after the program's
// name.
//
// It fails when the rule refuses a name that names the word, or reads it in one place only.
func TestAWriterNamingSelectionTTLIsAdmittedWhileTheSettingIsOn(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services := append(slices.Clone(exampleServices), edgeWriter)
	registry := metrics.New()
	on := Deps{ServiceToken: serviceTokens(writerTokens(now)), Metrics: NewMetrics(registry), RequireSelectionTTL: true}
	off := Deps{ServiceToken: serviceTokens(writerTokens(now))}
	for raw, kind := range writerKinds {
		want, err := Decide(t.Context(), off, services, serviceRequest(raw))
		require.NoError(t, err, "%s was refused with the setting off", kind)
		require.True(t, writesSessionConsumers(want.Grant), "%s's grant writes no key of %s, so its row reads nothing", kind, bus.SessionConsumersBucket)
		for _, name := range []string{
			markedName,
			markedName + natsgrant.PrivacyRequiredSuffix,
			"envoy-listener selection-ttl legion@0123456789ab",
			"envoy-listener\tlegion@0123456789ab  selection-ttl\n",
			"envoy-listener selection-ttl",
		} {
			decision, err := Decide(t.Context(), on, services, namedRequest(raw, name))
			require.NoError(t, err, "%s named %q was refused", kind, name)
			require.Equal(t, want, decision, "%s named %q", kind, name)
		}
	}
	require.Zero(t, wouldRefuseTotal(t, registry), "a connection that names the word was counted")
}

// A connection whose grant writes no key of the session consumers' selection bucket is held to no
// word, with BROKER_NATS_REQUIRE_SELECTION_TTL on or off: a session, Dispatch, a daemon, the
// measurement job, the JetStream reader, the step-down service, the OSS Verify runner and the Job
// that makes its durable, the topology service, the backup service and the hold's probe, each from
// a client that sends no name, are admitted with the decision a broker without the rule makes
// (decideCredential), and none is counted. Each such grant is checked to write no key, so a kind
// whose grant comes to write the bucket fails here, and belongs with the writers.
//
// It fails when the rule reads a kind rather than the grant, or asks a grant that writes no key
// for the word.
func TestANonWriterWithoutSelectionTTLIsAdmittedAndNotCounted(t *testing.T) {
	t.Parallel()
	const (
		topologyAccount = "system:serviceaccount:envoy:topology"
		backupAccount   = "system:serviceaccount:envoy:envoy-store-backup"
	)
	now := time.Now()
	a := newSession(t, "ses_a", 15*time.Minute)
	services := append(slices.Clone(holdServices),
		config.NATSService{Kind: config.NATSTopology, Account: inCluster(topologyAccount), AllProjects: true},
		config.NATSService{Kind: config.NATSBackup, Account: inCluster(backupAccount), AllProjects: true},
	)
	tokens := map[string]platformToken{
		"dispatch-token":            {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"daemon-token":              {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"measure-token":             {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
		"jsread-token":              {account: jsreadAccount, issued: now, expiry: now.Add(time.Hour)},
		"stepdown-token":            {account: stepdownAccount, issued: now, expiry: now.Add(time.Hour)},
		"ossv-find-token":           {account: ossvFindAccount, issued: now, expiry: now.Add(time.Hour)},
		"ossv-find-consumers-token": {account: ossvFindConsumersAccount, issued: now, expiry: now.Add(time.Hour)},
		"topology-token":            {account: topologyAccount, issued: now, expiry: now.Add(time.Hour)},
		"backup-token":              {account: backupAccount, issued: now, expiry: now.Add(time.Hour)},
		"probe-token":               {account: probeAccount, issued: now, expiry: now.Add(time.Hour)},
	}
	requests := map[string]Request{"a session": a.request(t, "nonce")}
	for raw := range tokens {
		requests[raw] = serviceRequest(raw)
	}
	requests["stepdown-token"] = stepDownRequest("stepdown-token")
	without := Deps{Introspect: introspector(a), ServiceToken: serviceTokens(tokens)}
	for _, setting := range []bool{false, true} {
		t.Run(fmt.Sprintf("the setting %t", setting), func(t *testing.T) {
			registry := metrics.New()
			deps := Deps{Introspect: introspector(a), ServiceToken: serviceTokens(tokens), Metrics: NewMetrics(registry), RequireSelectionTTL: setting}
			for name, req := range requests {
				want, err := decideCredential(t.Context(), without, services, req)
				require.NoError(t, err, "%s was refused for its credential", name)
				require.False(t, writesSessionConsumers(want.Grant), "%s's grant writes a key of %s: it is a writer", want.Name, bus.SessionConsumersBucket)
				decision, err := Decide(t.Context(), deps, services, req)
				require.NoError(t, err, "%s, whose grant writes no key, was refused", want.Name)
				require.Equal(t, want, decision, "%s", want.Name)
			}
			require.Zero(t, wouldRefuseTotal(t, registry), "a connection whose grant writes no key was counted")
		})
	}
}

// The operator's grant follows the writer hold's row (decideOperator), and so does the rule. Under
// held its grant writes the session consumers' selection bucket (natsgrant.Operator's
// $KV.envoy_session_consumers.>), so while BROKER_NATS_REQUIRE_SELECTION_TTL is on an operator
// whose client name lacks selection-ttl is refused lacks_selection_ttl naming the operator's kind,
// and one that names the word is admitted with held's grant; while the setting is off the first is
// admitted with held's grant too, and counted under kind operator. Under released and prepare, and
// while the row is unknown, which answers released's grant, its grant writes no key: the operator
// is admitted without the word whatever the setting, and is not counted.
//
// It fails when the rule skips the operator's path, or reads the operator's kind rather than its
// phase's grant.
func TestTheHeldOperatorIsHeldToSelectionTTLAndNoOtherPhaseIs(t *testing.T) {
	t.Parallel()
	now := time.Now()
	signer := newHoldSigner(t)
	tokens := serviceTokens(map[string]platformToken{
		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
	})
	kind := string(config.NATSOperator)
	for _, row := range []struct {
		name   string
		answer holdAnswer
		// phase is the phase whose grant the operator is answered with.
		phase natsgrant.OperatorPhase
	}{
		{"released", rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1")), natsgrant.OperatorPhaseReleased},
		{"prepare", rowOf(signer.reading(t, 2, natsgrant.OperatorPhasePrepare, "h-1")), natsgrant.OperatorPhasePrepare},
		{"held", rowOf(signer.reading(t, 3, natsgrant.OperatorPhaseHeld, "h-1")), natsgrant.OperatorPhaseHeld},
		{"unknown: no row", holdAnswer{}, natsgrant.OperatorPhaseReleased},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stub := &holdStub{}
			stub.set(row.answer)
			registry := metrics.New()
			deps := Deps{ServiceToken: tokens, Now: func() time.Time { return now }, Hold: NewHoldView(stub.read, signer.HoldKeys, nil, nil),
				Metrics: NewMetrics(registry)}
			want := Decision{Name: kind + "/" + operatorAccount, Grant: natsgrant.Operator(row.phase), Expires: now.Add(operatorLife)}
			writes := row.phase == natsgrant.OperatorPhaseHeld
			require.Equal(t, writes, writesSessionConsumers(want.Grant), "whether the %s operator's grant writes a key of %s", row.phase, bus.SessionConsumersBucket)

			deps.RequireSelectionTTL = true
			decision, err := Decide(t.Context(), deps, holdServices, namedRequest("operator-token", unmarkedName))
			if writes {
				requireLacksSelectionTTL(t, decision, err, kind, "the held operator without the word, the setting on")
			} else {
				require.NoError(t, err, "the %s operator without the word was refused with the setting on", row.phase)
				require.Equal(t, want, decision, "the %s operator without the word, the setting on", row.phase)
			}
			decision, err = Decide(t.Context(), deps, holdServices, namedRequest("operator-token", markedName))
			require.NoError(t, err, "the %s operator naming the word was refused", row.phase)
			require.Equal(t, want, decision, "the %s operator naming the word", row.phase)
			require.Zero(t, wouldRefuseTotal(t, registry), "the setting on counted a connection as one it would refuse")

			deps.RequireSelectionTTL = false
			decision, err = Decide(t.Context(), deps, holdServices, namedRequest("operator-token", unmarkedName))
			require.NoError(t, err, "the %s operator without the word was refused with the setting off", row.phase)
			require.Equal(t, want, decision, "the %s operator without the word, the setting off", row.phase)
			counted := 0
			if writes {
				counted = 1
			}
			require.Equal(t, counted, wouldRefuseCount(t, registry, selectionTTLWord, kind), "the %s operator without the word, the setting off", row.phase)
			require.Equal(t, counted, wouldRefuseTotal(t, registry), "the %s operator was counted under another kind", row.phase)
		})
	}
}

// The rule reads the grant, never a list of kinds. A decision under a kind no BROKER_NATS_SERVICES
// entry has, whose grant publishes a key subject of the session consumers' selection bucket in any
// form NATS matches it by (one key, every key, a wildcard for the key, for the bucket's name or for
// $KV's, $KV.> and >), is refused lacks_selection_ttl naming that kind while the setting is on,
// counted under that kind while it is off, and admitted from a client that names the word. A grant
// whose publish reaches only the bucket's name with no key, another bucket's keys, the bucket's
// stream through the JetStream API, or the JetStream API whole writes no key, and is admitted with
// the setting on and counted nowhere. So a kind added later whose grant writes the bucket is held
// to the word with no change to the rule.
//
// It fails when the rule keeps a list of kinds, or reads the grant's subjects as strings rather
// than by NATS's matching.
func TestTheRuleFollowsTheGrantNotAListOfKinds(t *testing.T) {
	t.Parallel()
	const kind = "unheard-of"
	for _, row := range []struct {
		entry  string
		writes bool
	}{
		{"$KV.envoy_session_consumers.s-1", true},
		{"$KV.envoy_session_consumers.>", true},
		{"$KV.envoy_session_consumers.*", true},
		{"$KV.*.s-1", true},
		{"*.envoy_session_consumers.>", true},
		{"$KV.>", true},
		{">", true},
		{"$KV.envoy_session_consumers", false},
		{"$KV.envoy_interests.>", false},
		{"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers", false},
		{"$JS.API.>", false},
	} {
		t.Run(row.entry, func(t *testing.T) {
			t.Parallel()
			decision := Decision{
				Name:    kind + "/somewhere",
				Grant:   natsgrant.Permissions{Publish: []string{"_INBOX_unheard_of.>", row.entry}, Subscribe: []string{"_INBOX_unheard_of.>"}},
				Expires: time.Now().Add(time.Hour),
			}
			registry := metrics.New()
			off := Deps{Metrics: NewMetrics(registry)}
			on := Deps{Metrics: NewMetrics(registry), RequireSelectionTTL: true}
			unmarked := Request{UserNkey: "UUSER", ServerID: "NSERVER", Name: unmarkedName}
			marked := Request{UserNkey: "UUSER", ServerID: "NSERVER", Name: markedName}

			answered, err := requireNameWords(off, unmarked, decision)
			require.NoError(t, err, "the setting off refused the grant publishing %s", row.entry)
			require.Equal(t, decision, answered)
			answered, err = requireNameWords(on, marked, decision)
			require.NoError(t, err, "the grant publishing %s was refused from a client that names the word", row.entry)
			require.Equal(t, decision, answered)
			answered, err = requireNameWords(on, unmarked, decision)
			if !row.writes {
				require.NoError(t, err, "the grant publishing %s, which writes no key, was refused", row.entry)
				require.Equal(t, decision, answered)
				require.Zero(t, wouldRefuseTotal(t, registry), "the grant publishing %s, which writes no key, was counted", row.entry)
				return
			}
			requireLacksSelectionTTL(t, answered, err, kind, "the "+kind+" grant publishing "+row.entry)
			require.Equal(t, 1, wouldRefuseCount(t, registry, selectionTTLWord, kind), "the setting off did not count the grant publishing %s under its kind", row.entry)
			require.Equal(t, 1, wouldRefuseTotal(t, registry), "the grant publishing %s was counted more than once", row.entry)
		})
	}
}

// Through the service on a real hub, the rule reads the client name the hub copies into the
// authorization request (ConnectOptions.Name). With BROKER_NATS_REQUIRE_SELECTION_TTL on, a
// listener's token connection named for its build alone is refused: the hub reads the refusal's
// reason, and the decision counter counts it as every refusal is counted, under its credential's
// kind and the label lacks_selection_ttl. The same token on a connection whose name holds
// selection-ttl is admitted. With the setting off, the connection named for its build alone is
// admitted and counted under kind listener.
//
// It fails when the request's name is not copied from the authorization request: the connection
// that names the word is then refused too.
func TestTheHubReadsTheClientNameForSelectionTTL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		setting  bool
		client   string
		admitted bool
	}{
		{"the setting on, a name holding the word", true, markedName, true},
		{"the setting on, a name of the build alone", true, unmarkedName, false},
		{"the setting off, a name of the build alone", false, unmarkedName, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			server, url := testnats.StartWithCalloutServer(t, keys)
			registry := metrics.New()
			deps := Deps{ServiceToken: serviceTokens(writerTokens(time.Now())), Metrics: NewMetrics(registry), RequireSelectionTTL: row.setting}
			startService(t, url, keys, deps, Decide)

			nc, err := nats.Connect(url, nats.Name(row.client), nats.UserInfo(natscred.ServiceUser, "listener-token"),
				nats.Timeout(10*time.Second), nats.NoReconnect())
			if err == nil {
				t.Cleanup(nc.Close)
			}
			if row.admitted {
				require.NoError(t, err, "the hub refused the listener named %q", row.client)
				counted := 0
				if !row.setting {
					counted = 1
				}
				require.Equal(t, counted, wouldRefuseCount(t, registry, selectionTTLWord, string(config.NATSListener)), "the listener named %q", row.client)
				require.Zero(t, refusedFor(t, registry, labelLacksSelectionTTL), "the listener named %q was counted refused", row.client)
				return
			}
			require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted the listener named %q", row.client)
			reason := selectionTTLReason(string(config.NATSListener))
			testwait.Until(t, "the hub to read the refusal and the service to count it", func() (string, bool) {
				read, counted := hubReadRefusals(server, reason), refusedFor(t, registry, labelLacksSelectionTTL)
				return fmt.Sprintf("the hub read %d refusals %q, the service counted %d", read, reason, counted), read == 1 && counted == 1
			})
			require.Contains(t, scrape(t, registry),
				`broker_nats_callout_decisions_total{kind="service",outcome="refused",reason="`+labelLacksSelectionTTL+`"} 1`,
				"the refusal was not counted under the service's credential kind")
			require.Zero(t, wouldRefuseTotal(t, registry), "the refused listener was counted as one the setting would refuse")
		})
	}
}
