package config

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	listenerAccount        = "system:serviceaccount:example-ns:example-listener"
	webhookListenerAccount = "system:serviceaccount:example-ns:example-webhook-listener"
	daemonAccount          = "system:serviceaccount:example-ns:example-daemon"
	measureAccount         = "envoy-measure@example-project.iam.gserviceaccount.com"
	edgeAccount            = "system:serviceaccount:example-ns:example-edge-listener"
	otherEdgeAccount       = "system:serviceaccount:example-ns:example-other-edge-listener"
)

// noIssuers is the identity providers' settings of a broker told about no issuer, under which an
// entry that names no issuer takes none.
var noIssuers boot.Settings

// issuersOf is the identity providers' settings of a broker whose BROKER_K8S_OIDC_ISSUER is value:
// oneIssuer's one bare URL, or twoIssuers' named first and second.
func issuersOf(t *testing.T, value string) boot.Settings {
	t.Helper()
	settings, err := boot.Load(func(name string) string {
		return map[string]string{"BROKER_K8S_OIDC_ISSUER": value, "BROKER_K8S_OIDC_AUDIENCE": "agent-secrets"}[name]
	})
	if err != nil {
		t.Fatalf("boot.Load(BROKER_K8S_OIDC_ISSUER=%q): %v", value, err)
	}
	return settings
}

const (
	oneIssuer  = "https://cluster.example"
	twoIssuers = "first=https://oidc.first.example,second=https://oidc.second.example"
)

// inCluster is the Kubernetes service account whose subject is address.
func inCluster(address string) identity.Account {
	return identity.Account{Kind: kubernetes.Kind, Address: address}
}

// A Kubernetes entry may end with =<issuer name>[,<issuer name>…], the issuers of
// BROKER_K8S_OIDC_ISSUER its account's token is taken from, as a BROKER_API_ACCOUNTS entry may: an
// entry that names none takes the first issuer alone, one that names some takes those in its
// order, and a Google entry takes none. Beside one bare URL an entry naming none takes that issuer,
// whose name is empty.
func TestParseNATSServicesReadsTheIssuersAnEntryNames(t *testing.T) {
	daemon, listener := "daemon/-/*="+daemonAccount, "listener/dev-stack/*="+listenerAccount+"=second,first"
	measure := "measure/-/*=google:" + measureAccount
	services, err := ParseNATSServices(daemon+" "+listener+" "+measure, issuersOf(t, twoIssuers))
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSDaemon, Account: inCluster(daemonAccount), Issuers: []string{"first"}, AllProjects: true, Text: daemon},
		{Kind: NATSListener, MachineID: "dev-stack", Account: inCluster(listenerAccount), Issuers: []string{"second", "first"}, AllProjects: true, Text: listener},
		{Kind: NATSMeasure, Account: googleAccount(t, measureAccount), AllProjects: true, Text: measure},
	}, services)
	services, err = ParseNATSServices(daemon, issuersOf(t, oneIssuer))
	require.NoError(t, err)
	require.Equal(t, []NATSService{{Kind: NATSDaemon, Account: inCluster(daemonAccount), Issuers: []string{""}, AllProjects: true, Text: daemon}}, services)
}

// An edge listener's entry names the issuers its account's token is taken from as every other
// entry does, after its account: edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>=<issuer
// name>[,<issuer name>…]. One that names both issuers takes both, in its order, and one that names
// none takes the first alone; the broker's API reads each edge listener with those issuers.
func TestParseNATSServicesReadsTheIssuersAnEdgeListenersEntryNames(t *testing.T) {
	named, unnamed := "edge-listener/edge-a/PRIV="+edgeAccount+"=second,first", "edge-listener/edge-b/OTHER="+otherEdgeAccount
	services, err := ParseNATSServices(named+" "+unnamed, issuersOf(t, twoIssuers))
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSEdgeListener, MachineID: "edge-a", Account: inCluster(edgeAccount), Issuers: []string{"second", "first"}, Projects: []string{"PRIV"}, Text: named},
		{Kind: NATSEdgeListener, MachineID: "edge-b", Account: inCluster(otherEdgeAccount), Issuers: []string{"first"}, Projects: []string{"OTHER"}, Text: unnamed},
	}, services)
	require.Equal(t, []api.EdgeListener{
		{Account: inCluster(edgeAccount), Issuers: []string{"second", "first"}, Projects: []string{"PRIV"}},
		{Account: inCluster(otherEdgeAccount), Issuers: []string{"first"}, Projects: []string{"OTHER"}},
	}, NATSCallout{Services: services}.EdgeListeners())
}

// Every issuer name the broker could not take an account's token from is refused at start, naming
// the entry, an edge listener's as any other's: one BROKER_K8S_OIDC_ISSUER does not hold, one
// named twice, one on a google: entry, any while that list is one bare URL, and an entry ending in
// "=" with no name after it.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesAnIssuerNameItCannotTake(t *testing.T) {
	const (
		unheld     = "daemon/-/*=" + daemonAccount + "=third"
		twice      = "daemon/-/*=" + daemonAccount + "=first,second,first"
		onGoogle   = "measure/-/*=google:" + measureAccount + "=first"
		besideBare = "daemon/-/*=" + daemonAccount + "=first"
		edgeUnheld = "edge-listener/edge-a/PRIV=" + edgeAccount + "=first,third"
		edgeGoogle = "edge-listener/edge-g/PRIV=google:example-edge@example-project.iam.gserviceaccount.com=first"
		emptyNames = "daemon/-/*=" + daemonAccount + "="
	)
	for name, row := range map[string]struct {
		raw, issuers string
		want         []string
	}{
		"an issuer the list does not hold":          {unheld, twoIssuers, []string{`"third"`, "first, second"}},
		"one issuer named twice":                    {twice, twoIssuers, []string{`"first"`, "twice"}},
		"an issuer name on a google: entry":         {onGoogle, twoIssuers, []string{"Google"}},
		"an issuer name beside one bare URL":        {besideBare, oneIssuer, []string{"BROKER_K8S_OIDC_ISSUER", "bare"}},
		"an edge listener naming an unheld issuer":  {edgeUnheld, twoIssuers, []string{`"third"`, "first, second"}},
		"an issuer name on a google: edge listener": {edgeGoogle, twoIssuers, []string{"Google"}},
		"an entry ending in = with no name":         {emptyNames, twoIssuers, nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseNATSServices(row.raw, issuersOf(t, row.issuers))
			require.Error(t, err)
			for _, want := range append([]string{"BROKER_NATS_SERVICES", strconv.Quote(row.raw)}, row.want...) {
				require.Contains(t, err.Error(), want)
			}
		})
	}
}

// Each entry is read as <kind>/<machine id or ->/<* or ->=<account>, the account written as
// BROKER_API_ACCOUNTS writes one, and keeps its own text for the refusals that name it.
func TestParseNATSServicesReadsEachEntry(t *testing.T) {
	listener, daemon := "listener/dev-stack/*="+listenerAccount, "daemon/-/-="+daemonAccount
	measure, dispatch := "measure/-/*=google:"+measureAccount, "dispatch/example-dispatch/*=system:serviceaccount:dispatch:dispatch"
	webhook := "webhook-listener/example-webhook/*=" + webhookListenerAccount
	services, err := ParseNATSServices(listener+"\n "+daemon+" "+measure+" "+dispatch+" "+webhook, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSListener, MachineID: "dev-stack", Account: inCluster(listenerAccount), AllProjects: true, Text: listener},
		{Kind: NATSDaemon, Account: inCluster(daemonAccount), Text: daemon},
		{Kind: NATSMeasure, Account: identity.Account{Kind: google.Kind, Address: measureAccount}, AllProjects: true, Text: measure},
		{Kind: NATSDispatch, MachineID: "example-dispatch", Account: inCluster("system:serviceaccount:dispatch:dispatch"), AllProjects: true, Text: dispatch},
		{Kind: NATSWebhookListener, MachineID: "example-webhook", Account: inCluster(webhookListenerAccount), AllProjects: true, Text: webhook},
	}, services)
	none, err := ParseNATSServices("  ", noIssuers)
	require.NoError(t, err)
	require.Empty(t, none)
}

// An edge listener's entry names its machine id and, in place of a scope, the projects it serves,
// comma separated: edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>. The projects are read
// sorted, each once. The plain listener's entry does not carry project keys.
func TestParseNATSServicesReadsAnEdgeListenersProjects(t *testing.T) {
	edge, listener := "edge-listener/edge-a/PRIV,OTHER="+edgeAccount, "listener/host-a/*="+listenerAccount
	services, err := ParseNATSServices(edge+" "+listener, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSEdgeListener, MachineID: "edge-a", Account: inCluster(edgeAccount), Projects: []string{"OTHER", "PRIV"}, Text: edge},
		{Kind: NATSListener, MachineID: "host-a", Account: inCluster(listenerAccount), AllProjects: true, Text: listener},
	}, services)
}

// EdgeListeners is each edge listener's entry as the broker's API reads it, its account and its
// projects, and no entry of another kind: a listener's account is no edge listener, whatever
// projects its own grant reaches.
func TestEdgeListenersAreTheEdgeListenerEntries(t *testing.T) {
	services, err := ParseNATSServices("listener/host-a/*="+listenerAccount+" edge-listener/edge-a/PRIV="+edgeAccount+
		" edge-listener/edge-g/OTHER=google:example-edge@example-project.iam.gserviceaccount.com daemon/-/-="+daemonAccount, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []api.EdgeListener{
		{Account: inCluster(edgeAccount), Projects: []string{"PRIV"}},
		{Account: identity.Account{Kind: google.Kind, Address: "example-edge@example-project.iam.gserviceaccount.com"}, Projects: []string{"OTHER"}},
	}, NATSCallout{Services: services}.EdgeListeners())
	require.Empty(t, NATSCallout{}.EdgeListeners())
}

// The measurement job's grant holds a KV read, which no project scope can hold, and it reads no
// project's messages, so its entry takes the whole grant and is refused at the broker's start
// naming the entry when it asks for its exchange projects.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesProjectsForMeasure(t *testing.T) {
	_, err := ParseNATSServices("measure/-/-=google:"+measureAccount, noIssuers)
	require.ErrorContains(t, err, `"measure/-/-=google:`+measureAccount+`"`)
	require.ErrorContains(t, err, "measure")
	services, err := ParseNATSServices("measure/-/*=google:"+measureAccount, noIssuers)
	require.NoError(t, err)
	require.True(t, services[0].AllProjects)
}

// Every entry the broker could not serve is refused at start, naming the entry.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusals(t *testing.T) {
	for name, raw := range map[string]string{
		"an unknown kind":                             "relay/-/*=" + daemonAccount,
		"a dispatch entry with no machine id":         "dispatch/-/*=" + daemonAccount,
		"a listener entry with no machine id":         "listener/-/*=" + listenerAccount,
		"a webhook-listener entry with no machine id": "webhook-listener/-/*=" + webhookListenerAccount,
		"a daemon entry with a machine id":            "daemon/host-a/-=" + daemonAccount,
		"an empty machine id":                         "listener//*=" + listenerAccount,
		"a machine id holding a control character":    "listener/a\x01b/*=" + listenerAccount,
		"a machine id holding a wildcard":             "listener/a*b/*=" + listenerAccount,
		"a machine id holding a space":                "listener/a\u00a0b/*=" + listenerAccount,
		"a machine id holding the escape character":   "listener/a%2Eb/*=" + listenerAccount,
		"a machine id whose durable name is too long": "listener/" + strings.Repeat("a", 250) + "/*=" + listenerAccount,
		"an edge machine id holding the escape":       "edge-listener/a%2Eb/PRIV=" + edgeAccount,
		"a scope that is neither":                     "daemon/-/PROJ=" + daemonAccount,
		"no account":                                  "daemon/-/-",
		"too few parts":                               "daemon/-=" + daemonAccount,
		"an account of neither form":                  "daemon/-/-=example-daemon",
		"a namespace's default account":               "daemon/-/-=system:serviceaccount:example-ns:default",
		"a Google default account":                    "measure/-/*=google:123-compute@developer.gserviceaccount.com",
		"a Google service agent":                      "measure/-/*=google:service-123@gcp-sa-pubsub.iam.gserviceaccount.com",
		"an account given twice":                      "daemon/-/-=" + daemonAccount + " listener/host-a/*=" + daemonAccount,
		"an edge listener with no machine id":         "edge-listener/-/PRIV=" + edgeAccount,
		"an edge listener naming no project key":      "edge-listener/edge-a/priv=" + edgeAccount,
		"an edge listener naming a project twice":     "edge-listener/edge-a/PRIV,PRIV=" + edgeAccount,
		"an edge listener naming an empty project":    "edge-listener/edge-a/PRIV,=" + edgeAccount,
		"an edge listener naming seventeen projects":  "edge-listener/edge-a/AA,AB,AC,AD,AE,AF,AG,AH,AI,AJ,AK,AL,AM,AN,AO,AP,AQ=" + edgeAccount,
		"projects for a listener":                     "listener/host-a/PRIV=" + listenerAccount,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseNATSServices(raw, noIssuers)
			require.Error(t, err)
			require.Contains(t, err.Error(), "BROKER_NATS_SERVICES")
		})
	}
}

// Check l16 of dispatch://INFRA-3589 (R18) at the setting: each kind of entry that names a machine
// takes a dotted machine id, as the listener starts with one (bus.CheckListenerMachineID), and
// keeps that id whole. natscallout's TestADottedMachineIDStartsAndDelivers checks the grant the auth
// service answers such an entry with, and its TestADottedEdgeMachineIDIsGrantedItsSpelledPrefix
// the edge listener's.
func TestParseNATSServicesTakesADottedMachineID(t *testing.T) {
	const machineID = "host.example.internal"
	for kind, scope := range map[NATSServiceKind]string{NATSListener: "*", NATSWebhookListener: "*", NATSDispatch: "*", NATSEdgeListener: "PRIV"} {
		t.Run(string(kind), func(t *testing.T) {
			services, err := ParseNATSServices(string(kind)+"/"+machineID+"/"+scope+"="+listenerAccount, noIssuers)
			require.NoError(t, err)
			require.Len(t, services, 1)
			require.Equal(t, machineID, services[0].MachineID)
			require.Equal(t, string(kind)+"/"+machineID, services[0].Name())
		})
	}
}

// The deployment's one operator identity and the writer hold's one probe are entries of their own
// kinds, each listed once, with no machine id and the whole grant: the hold and the buckets
// command reach no project's messages, and no project scope can hold a stream create. A second
// entry of either kind, a machine id, or the scope - is refused, naming the entry.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesReadsTheOperatorKind(t *testing.T) {
	const operator = "system:serviceaccount:envoy-operator:envoy-operator"
	const probe = "system:serviceaccount:envoy-operator:envoy-hold-probe"
	operatorText, probeText := "operator/-/*="+operator, "probe/-/*="+probe
	services, err := ParseNATSServices(operatorText+" "+probeText, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSOperator, Account: inCluster(operator), AllProjects: true, Text: operatorText},
		{Kind: NATSProbe, Account: inCluster(probe), AllProjects: true, Text: probeText},
	}, services)
	require.Equal(t, "operator/"+operator, services[0].Name())
	for raw, names := range map[string]string{
		"operator/m1/*=" + operator: "operator/m1/*=" + operator,
		"operator/-/-=" + operator:  "operator/-/-=" + operator,
		"operator/-/*=" + operator + " operator/-/*=system:serviceaccount:envoy-operator:second": "operator/-/*=system:serviceaccount:envoy-operator:second",
		"probe/m1/*=" + probe: "probe/m1/*=" + probe,
		"probe/-/-=" + probe:  "probe/-/-=" + probe,
		"probe/-/*=" + probe + " probe/-/*=system:serviceaccount:envoy-operator:second": "probe/-/*=system:serviceaccount:envoy-operator:second",
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(names), "ParseNATSServices(%q)", raw)
	}
}

// The JetStream reader's entries are of their own kind, jsread, each with no machine id and the
// whole grant (natsgrant.JSRead). A deployment runs its Legion pods under more than one account, so
// it may list more than one jsread entry, each its own account, of either form, and each is named
// jsread/<account>, as a server's connection listing reports it.
func TestParseNATSServicesReadsTheJSReadKind(t *testing.T) {
	const (
		worker = "system:serviceaccount:example-ns:example-jsread"
		other  = "system:serviceaccount:example-other-ns:example-jsread"
		google = "example-jsread@example-project.iam.gserviceaccount.com"
	)
	first, second, third := "jsread/-/*="+worker, "jsread/-/*="+other, "jsread/-/*=google:"+google
	services, err := ParseNATSServices(first+" "+second+" "+third, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSJSRead, Account: inCluster(worker), AllProjects: true, Text: first},
		{Kind: NATSJSRead, Account: inCluster(other), AllProjects: true, Text: second},
		{Kind: NATSJSRead, Account: googleAccount(t, google), AllProjects: true, Text: third},
	}, services)
	for index, account := range []string{worker, other, google} {
		require.Equal(t, "jsread/"+account, services[index].Name())
	}
}

// A jsread entry is refused at the broker's start, naming the entry, when it names a machine id,
// which the reader's grant does not take, or holds the reader to its exchange projects (-), which
// its grant cannot be held to: its stream reads list every project's subjects. An entry of an
// unknown kind is refused naming jsread among the kinds an entry may name.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesAJSReadEntryWithAMachineIDOrExchangeProjects(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-jsread"
	for raw, why := range map[string]string{
		"jsread/host-a/*=" + account: "names a machine id, which a jsread's grant does not take",
		"jsread/-/-=" + account:      "holds the JetStream reader to its exchange projects",
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
	_, err := ParseNATSServices("relay/-/*="+account, noIssuers)
	require.ErrorContains(t, err, "the kind one of dispatch, listener, webhook-listener, intake-receiver, edge-listener, daemon, measure, jsread, proof-frontier, stepdown, ossv-find, ossv-find-consumers, topology, consumer-age, consumer-drill, capture-read, operator or probe")
}

// A consumer-age entry is read as its kind, with no machine id and *, asked for with the CONNECT
// user service, and is refused at the broker's start, naming the entry, when it names a machine id
// or holds the job to its exchange projects (-), which its grant cannot be held to.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesReadsTheConsumerAgeKind(t *testing.T) {
	const account = "system:serviceaccount:example-ns:consumer-age"
	services, err := ParseNATSServices("consumer-age/-/*="+account, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 1)
	require.Equal(t, NATSConsumerAge, services[0].Kind)
	require.True(t, services[0].AllProjects)
	require.Equal(t, "consumer-age/"+account, services[0].Name())
	require.Equal(t, natscred.ServiceUser, services[0].User())
	for raw, why := range map[string]string{
		"consumer-age/host-a/*=" + account: "names a machine id, which a consumer-age's grant does not take",
		"consumer-age/-/-=" + account:      "holds the consumer-age job to its exchange projects",
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
}

func TestParseNATSServicesReadsTheConsumerDrillKind(t *testing.T) {
	const account = "system:serviceaccount:example-ns:consumer-drill"
	const raw = "consumer-drill/-/*=" + account
	services, err := ParseNATSServices(raw, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 1)
	require.Equal(t, NATSConsumerDrill, services[0].Kind)
	require.Empty(t, services[0].MachineID)
	require.True(t, services[0].AllProjects)
	require.Equal(t, account, services[0].Account.Address)
	require.Equal(t, "consumer-drill/"+account, services[0].Name())
	require.Equal(t, natscred.ServiceUser, services[0].User())
}

// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesInvalidConsumerDrillEntries(t *testing.T) {
	const account = "system:serviceaccount:example-ns:consumer-drill"
	for raw, why := range map[string]string{
		"consumer-drill/host-a/*=" + account:  "names a machine id, which a consumer-drill's grant does not take",
		"consumer-drill/-/-=" + account:       "holds the consumer-drill job to its exchange projects",
		"consumer-drill/-/EXAMPLE=" + account: "must be <kind>/<machine id or ->/<scope>=<account>",
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw))
		require.ErrorContains(t, err, why)
	}

	const first = "consumer-drill/-/*=" + account
	const second = "consumer-drill/-/*=system:serviceaccount:example-ns:second-drill"
	_, err := ParseNATSServices(first+" "+second, noIssuers)
	require.ErrorContains(t, err, "lists a second consumer-drill entry")
	require.ErrorContains(t, err, strconv.Quote(first))
	require.ErrorContains(t, err, strconv.Quote(second))
}

// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesInvalidCaptureReadEntries(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-worker"
	const capture = "capture-read/-/*=" + account
	for _, tc := range []struct{ name, raw, why string }{
		{"machine ID", "capture-read/host-a/*=" + account, "names a machine id"},
		{"exchange scope", "capture-read/-/-=" + account, "write *"},
		{"project scope", "capture-read/-/PRIV=" + account, "scope * or - where allowed"},
		{"Google account", "capture-read/-/*=google:" + measureAccount, "must name a Kubernetes ServiceAccount"},
		{"duplicate profile", capture + " jsread/-/*=" + account + " " + capture, `both entries are asked for by the user "capture-read"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNATSServices(tc.raw, noIssuers)
			require.ErrorContains(t, err, tc.why)
		})
	}
}

func TestParseNATSServicesReadsProofFrontierProjects(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-proof-frontier"
	const raw = "proof-frontier/-/SECOND,EXAMPLE=" + account
	services, err := ParseNATSServices(raw, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSProofFrontier, Account: inCluster(account), Projects: []string{"EXAMPLE", "SECOND"}, Text: raw},
	}, services)
	require.Equal(t, "proof-frontier/"+account, services[0].Name())
	require.Equal(t, natscred.ServiceUser, services[0].User())
}

// A proof-frontier entry names the issuers its account's token is taken from as every other
// Kubernetes entry does, after its account: one that names the second issuer takes that one alone,
// and one that names none takes the first issuer of BROKER_K8S_OIDC_ISSUER alone. An issuer that
// list does not hold is refused, naming the entry.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesReadsTheIssuersAProofFrontierEntryNames(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-proof-frontier"
	for raw, issuers := range map[string][]string{
		"proof-frontier/-/SECOND,EXAMPLE=" + account + "=second": {"second"},
		"proof-frontier/-/SECOND,EXAMPLE=" + account:             {"first"},
	} {
		services, err := ParseNATSServices(raw, issuersOf(t, twoIssuers))
		require.NoError(t, err, "ParseNATSServices(%q)", raw)
		require.Equal(t, []NATSService{
			{Kind: NATSProofFrontier, Account: inCluster(account), Issuers: issuers, Projects: []string{"EXAMPLE", "SECOND"}, Text: raw},
		}, services, "ParseNATSServices(%q)", raw)
	}
	const unheld = "proof-frontier/-/EXAMPLE=" + account + "=third"
	_, err := ParseNATSServices(unheld, issuersOf(t, twoIssuers))
	require.ErrorContains(t, err, strconv.Quote(unheld))
	require.ErrorContains(t, err, strconv.Quote("third"))
}

// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesInvalidProofFrontierEntries(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-proof-frontier"
	const first = "proof-frontier/-/EXAMPLE=" + account
	for _, row := range []struct {
		name, entry, why string
	}{
		{"machine id", "proof-frontier/host-a/EXAMPLE=" + account, "names a machine id"},
		{"wildcard scope", "proof-frontier/-/*=" + account, "is not a project key"},
		{"exchange scope", "proof-frontier/-/-=" + account, "is not a project key"},
		{"empty scope", "proof-frontier/-/=" + account, "is not a project key"},
		{"empty key", "proof-frontier/-/EXAMPLE,=" + account, "is not a project key"},
		{"wildcard mixed with keys", "proof-frontier/-/EXAMPLE,*=" + account, "is not a project key"},
		{"lowercase", "proof-frontier/-/example=" + account, "is not a project key"},
		{"repeated key", "proof-frontier/-/EXAMPLE,EXAMPLE=" + account, "not sorted and named once each"},
		{"dotted", "proof-frontier/-/EXAMPLE.SECOND=" + account, "is not a project key"},
		{"too many keys", "proof-frontier/-/AA,AB,AC,AD,AE,AF,AG,AH,AI,AJ,AK,AL,AM,AN,AO,AP,AQ=" + account, "names at most 16"},
		{"consumer selector", "proof-frontier/-/proof-frontier-dispatch-EXAMPLE=" + account, "is not a project key"},
		{"Google account", "proof-frontier/-/EXAMPLE=google:" + measureAccount, "must name a Kubernetes ServiceAccount"},
		{"namespace default account", "proof-frontier/-/EXAMPLE=system:serviceaccount:example-ns:default", "default service account"},
		{"static credential shape", "proof-frontier/-/EXAMPLE=nkey:example", "account system:serviceaccount:"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := ParseNATSServices(row.entry, noIssuers)
			require.ErrorContains(t, err, strconv.Quote(row.entry))
			require.ErrorContains(t, err, row.why)
		})
	}
	const second = "proof-frontier/-/EXAMPLE=system:serviceaccount:example-other-ns:example-proof-frontier"
	_, err := ParseNATSServices(first+" "+second, noIssuers)
	require.ErrorContains(t, err, "lists a second proof-frontier entry")
	require.ErrorContains(t, err, strconv.Quote(first))
	require.ErrorContains(t, err, strconv.Quote(second))
}

// The leader step-down service's entries are of their own kind, stepdown, each with no machine id
// and the whole grant (natsgrant.StepDown). The operator's step-down command may run under more
// than one account, so a deployment may list more than one stepdown entry, each its own account,
// of either form, and each is named stepdown/<account>, as a server's connection listing reports
// it.
func TestParseNATSServicesReadsTheStepDownKind(t *testing.T) {
	const (
		worker = "system:serviceaccount:example-ns:example-stepdown"
		other  = "system:serviceaccount:example-other-ns:example-stepdown"
		vm     = "example-stepdown@example-project.iam.gserviceaccount.com"
	)
	first, second, third := "stepdown/-/*="+worker, "stepdown/-/*="+other, "stepdown/-/*=google:"+vm
	services, err := ParseNATSServices(first+" "+second+" "+third, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSStepDown, Account: inCluster(worker), AllProjects: true, Text: first},
		{Kind: NATSStepDown, Account: inCluster(other), AllProjects: true, Text: second},
		{Kind: NATSStepDown, Account: googleAccount(t, vm), AllProjects: true, Text: third},
	}, services)
	for index, account := range []string{worker, other, vm} {
		require.Equal(t, "stepdown/"+account, services[index].Name())
	}
}

// A stepdown entry is refused at the broker's start, naming the entry, when it names a machine id,
// which the service's grant does not take, or holds the service to anything narrower than every
// project: its exchange projects (-), which its grant cannot be held to, since it holds the leader
// step-down of the notification stream, which serves every project, or an explicit project list.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesAStepDownEntryWithAMachineIDOrANarrowerScope(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-stepdown"
	for raw, why := range map[string]string{
		"stepdown/host-a/*=" + account: "names a machine id, which a stepdown's grant does not take",
		"stepdown/-/-=" + account:      "holds the leader step-down service to its exchange projects, which its grant cannot be held to",
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
	raw := "stepdown/-/ACME=" + account
	_, err := ParseNATSServices(raw, noIssuers)
	require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
}

// The OSS Verify find-index runner's entry and the entry of the Job that makes its durable are
// each of a kind of its own, ossv-find and ossv-find-consumers, each with no machine id and the
// whole grant (natsgrant.OSSVFind, natsgrant.OSSVFindConsumers). Each is named <kind>/<account>,
// as a server's connection listing reports it, and is asked for with the CONNECT user service
// (natscred.ServiceUser), as an entry of every kind but stepdown is.
func TestParseNATSServicesReadsTheOSSVFindKinds(t *testing.T) {
	const (
		runner    = "system:serviceaccount:ossv-find:ossv-find-builder"
		consumers = "system:serviceaccount:ossv-find:ossv-find-consumers"
	)
	find, job := "ossv-find/-/*="+runner, "ossv-find-consumers/-/*="+consumers
	services, err := ParseNATSServices(find+" "+job, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSOSSVFind, Account: inCluster(runner), AllProjects: true, Text: find},
		{Kind: NATSOSSVFindConsumers, Account: inCluster(consumers), AllProjects: true, Text: job},
	}, services)
	require.Equal(t, "ossv-find/"+runner, services[0].Name())
	require.Equal(t, "ossv-find-consumers/"+consumers, services[1].Name())
	for _, entry := range services {
		require.Equal(t, natscred.ServiceUser, entry.User(), "the CONNECT user that asks for %q", entry.Text)
	}
}

// An ossv-find or ossv-find-consumers entry is refused at the broker's start, naming the entry,
// when it names a machine id, which its grant does not take, or holds its service to anything
// narrower than every project: its exchange projects (-), which its grant cannot be held to, since
// it names a consumer of the notification stream, which serves every project, or a list of
// projects, which only an edge listener's entry writes.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesAnOSSVFindEntryWithAMachineIDOrANarrowerScope(t *testing.T) {
	const (
		runner    = "system:serviceaccount:ossv-find:ossv-find-builder"
		consumers = "system:serviceaccount:ossv-find:ossv-find-consumers"
		heldBy    = "which its grant cannot be held to: it names a consumer of the notification stream, which serves every project, so write *"
		form      = "must be <kind>/<machine id or ->/<scope>=<account> entries"
	)
	for raw, why := range map[string]string{
		"ossv-find/host-a/*=" + runner:              "names a machine id, which a ossv-find's grant does not take",
		"ossv-find/-/-=" + runner:                   "holds the OSS Verify find-index runner to its exchange projects, " + heldBy,
		"ossv-find/-/ACME=" + runner:                form,
		"ossv-find-consumers/host-a/*=" + consumers: "names a machine id, which a ossv-find-consumers's grant does not take",
		"ossv-find-consumers/-/-=" + consumers:      "holds the Job that makes the OSS Verify find-index runner's durable to its exchange projects, " + heldBy,
		"ossv-find-consumers/-/ACME=" + consumers:   form,
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
}

// The topology service's entry, the provisioning Job that applies topology's public table, is of
// a kind of its own, topology, read as a jsread entry is: no machine id and the whole grant
// (natsgrant.Topology). It is named topology/<account>, as a server's connection listing reports
// it, and is asked for with the CONNECT user service (natscred.ServiceUser), as an entry of every
// kind but stepdown is.
func TestParseNATSServicesReadsTheTopologyKind(t *testing.T) {
	const (
		account = "system:serviceaccount:envoy:topology"
		text    = "topology/-/*=" + account
	)
	services, err := ParseNATSServices(text, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{{Kind: NATSTopology, Account: inCluster(account), AllProjects: true, Text: text}}, services)
	require.Equal(t, "topology/system:serviceaccount:envoy:topology", services[0].Name())
	require.Equal(t, natscred.ServiceUser, services[0].User())
}

// A topology entry is refused at the broker's start, naming the entry, when it names a machine id,
// which its grant does not take, or holds the service to its exchange projects (-), which its
// grant cannot be held to: it creates and updates streams, and no project scope can hold a stream
// create. Load reads BROKER_NATS_SERVICES through ParseNATSServices, so either entry stops the
// broker's start.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesATopologyEntryWithAMachineIDOrExchangeProjects(t *testing.T) {
	const account = "system:serviceaccount:envoy:topology"
	for raw, why := range map[string]string{
		"topology/m/*=" + account: "names a machine id, which a topology's grant does not take",
		"topology/-/-=" + account: "holds the topology service to its exchange projects, which its grant cannot be held to: it creates and updates streams, and no project scope can hold a stream create, so write *",
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
}

// One account may be named in a jsread entry and in a stepdown entry, as a deployment names each
// account its Legion pods run under in both, in either order: a client asks for the stepdown entry
// with the CONNECT user stepdown (natscred.StepDownUser) and for the other with the user service
// (natscred.ServiceUser), so each connection asks for one entry. Each entry is read with its own
// kind, and User answers the user that asks for it.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesTakesOneAccountInAJSReadAndAStepDownEntry(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-legion"
	jsread, stepdown := "jsread/-/*="+account, "stepdown/-/*="+account
	clusterAccount := inCluster(account)
	jsreadEntry := NATSService{Kind: NATSJSRead, Account: clusterAccount, AllProjects: true, Text: jsread}
	stepdownEntry := NATSService{Kind: NATSStepDown, Account: clusterAccount, AllProjects: true, Text: stepdown}
	for raw, want := range map[string][]NATSService{
		jsread + " " + stepdown: {jsreadEntry, stepdownEntry},
		stepdown + " " + jsread: {stepdownEntry, jsreadEntry},
	} {
		services, err := ParseNATSServices(raw, noIssuers)
		require.NoError(t, err, "ParseNATSServices(%q)", raw)
		require.Equal(t, want, services, "ParseNATSServices(%q)", raw)
	}
	require.Equal(t, natscred.ServiceUser, jsreadEntry.User())
	require.Equal(t, natscred.StepDownUser, stepdownEntry.User())
}

// An account is named once for each CONNECT user: two stepdown entries of one account, asked for
// by the user stepdown, or two entries of one account of other kinds, a jsread and a daemon entry,
// both asked for by the user service, are refused at the broker's start, naming both entries and
// the user that asks for both, since the auth service could not tell which of the two a
// connection asks for. An entry of the other user's kind listed between them changes nothing.
// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesOneAccountTwiceForTheStepDownUserOrTheServiceUser(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-legion"
	jsread, stepdown, daemon := "jsread/-/*="+account, "stepdown/-/*="+account, "daemon/-/*="+account
	for name, row := range map[string]struct {
		entries             []string
		first, second, user string
	}{
		"two stepdown entries":                                {[]string{stepdown, stepdown}, stepdown, stepdown, natscred.StepDownUser},
		"a jsread and a daemon entry":                         {[]string{jsread, daemon}, jsread, daemon, natscred.ServiceUser},
		"a second stepdown entry beside a jsread entry":       {[]string{stepdown, jsread, stepdown}, stepdown, stepdown, natscred.StepDownUser},
		"a daemon entry beside a jsread and a stepdown entry": {[]string{jsread, stepdown, daemon}, jsread, daemon, natscred.ServiceUser},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseNATSServices(strings.Join(row.entries, " "), noIssuers)
			require.ErrorContains(t, err, fmt.Sprintf("names the account %s in both %s and %s", account, strconv.Quote(row.first), strconv.Quote(row.second)))
			require.ErrorContains(t, err, "one account connects as one service for each CONNECT user, and both entries are asked for by the user "+strconv.Quote(row.user))
		})
	}
}

// The operator entry is asked for by more than one CONNECT user: service, the hold's census
// user, and the operator user of each store account of each layout step,
// operator-<account word>, which each step that declares the account places in it. Every one of
// them asks for the one entry, so each is answered under the entry's one name. An entry of every
// other kind is asked for by its one user. The users and accounts below are written by hand,
// apart from the declaration, so the test holds the declaration to them.
func TestTheOperatorEntryAdmitsOneUserPerStoreAccount(t *testing.T) {
	t.Parallel()
	const operator = "system:serviceaccount:envoy-operator:envoy-operator"
	text := "operator/-/*=" + operator
	services, err := ParseNATSServices(text, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 1)
	entry := services[0]
	stores := map[natslayout.Step]map[string]string{
		natslayout.StepFirstHold: {"operator-notifications": "JETSTREAM"},
		natslayout.StepContainment: {
			"operator-notifications": "JETSTREAM", "operator-mailboxes": "MAILBOXES", "operator-legacy": "LEGACY",
			"operator-roleclaims": "ROLECLAIMS", "operator-cistate": "CISTATE", "operator-roleleases": "ROLELEASES",
			"operator-rolesuccession": "ROLESUCCESSION", "operator-presence": "PRESENCE", "operator-redelivery": "REDELIVERY",
			"operator-store": "STORE",
		},
	}
	want := []string{"service", "hold-census"}
	for user := range stores[natslayout.StepContainment] {
		want = append(want, user)
	}
	require.ElementsMatch(t, want, entry.Users(), "the CONNECT users that ask for %q", text)
	require.Equal(t, natscred.ServiceUser, entry.Users()[0], "service asks for the operator entry first, as it does with no layout")
	require.Equal(t, "operator/"+operator, entry.Name(), "the operator entry's one name")
	for step, users := range stores {
		layout, err := natslayout.Declared(step, natslayout.Inputs{})
		require.NoError(t, err)
		var declared []string
		for _, account := range layout.StoreAccounts() {
			declared = append(declared, natslayout.OperatorUser(account.Name))
		}
		require.ElementsMatch(t, slices.Collect(maps.Keys(users)), declared, "the store accounts' operator users at %s", step)
		for user, account := range users {
			require.Equal(t, account, layout.Place(natslayout.Occupant{Kind: string(NATSOperator), User: user}), "%s at %s", user, step)
		}
	}
	candidates := append(slices.Clone(want), natscred.StepDownUser, "operator-unknown", "listener")
	for _, user := range candidates {
		require.Equal(t, slices.Contains(entry.Users(), user), entry.HasUser(user), "HasUser(%q) of the operator entry", user)
	}
	for _, other := range []NATSServiceKind{NATSDispatch, NATSDaemon, NATSJSRead, NATSStepDown, NATSProbe, NATSConsumerAge} {
		entry := NATSService{Kind: other}
		require.Equal(t, []string{entry.User()}, entry.Users(), "the CONNECT users of a %s entry", other)
		for _, user := range candidates {
			require.Equal(t, slices.Contains(entry.Users(), user), entry.HasUser(user), "HasUser(%q) of a %s entry", user, other)
		}
	}
}

// Two entries that one CONNECT user of one account asks for are refused at the broker's start,
// naming both and the user, whichever of an entry's users it is: the operator entry is asked for
// by service too, so a listener or a daemon entry of the operator's account is refused beside it.
// A stepdown entry of that account is asked for by stepdown alone, which no user of the operator
// entry is, so the two stand side by side.
func TestTwoEntriesCannotClaimOneUserOfOneAccount(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:envoy-operator:envoy-operator"
	operator, listener, daemon, stepdown := "operator/-/*="+account, "listener/example-hub/*="+account, "daemon/-/*="+account, "stepdown/-/*="+account
	for name, row := range map[string]struct {
		entries       []string
		first, second string
	}{
		"an operator and a listener entry":  {[]string{operator, listener}, operator, listener},
		"a daemon and an operator entry":    {[]string{daemon, operator}, daemon, operator},
		"a stepdown between the two claims": {[]string{operator, stepdown, daemon}, operator, daemon},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseNATSServices(strings.Join(row.entries, " "), noIssuers)
			require.ErrorContains(t, err, fmt.Sprintf("names the account %s in both %s and %s", account, strconv.Quote(row.first), strconv.Quote(row.second)))
			require.ErrorContains(t, err, "both entries are asked for by the user "+strconv.Quote(natscred.ServiceUser))
		})
	}
	services, err := ParseNATSServices(operator+" "+stepdown, noIssuers)
	require.NoError(t, err, "an operator and a stepdown entry of one account")
	require.Len(t, services, 2)
}

// An edge listener's entry that gives it every project (*) or its exchange's projects (-) is
// refused by its own rule, naming the form an edge entry takes, before its scope is read as a
// list of project keys: an edge listener serves only the projects its entry names.
// If this test fails because it is brittle, delete it.
func TestAnEdgeEntryOfEveryOrTheExchangeProjectsIsRefusedNamingWhy(t *testing.T) {
	for _, scope := range []string{allProjectsScope, exchangeScope} {
		_, err := ParseNATSServices("edge-listener/edge-a/"+scope+"="+edgeAccount, noIssuers)
		require.ErrorContains(t, err, "an edge listener serves only the projects its entry names", "scope %q", scope)
	}
}

// googleAccount is the account a google: entry of a setting parses to, read through the same
// parse the broker reads its settings with, so this test names no kind of its own.
func googleAccount(t *testing.T, address string) identity.Account {
	t.Helper()
	account, err := ParseAccount("BROKER_NATS_SERVICES", "measure/-/*=google:"+address, "google:"+address)
	if err != nil {
		t.Fatalf("ParseAccount(google:%s): %v", address, err)
	}
	return account
}
