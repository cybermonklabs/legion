package config

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/natscred"
)

const (
	listenerAccount        = "system:serviceaccount:example-ns:example-listener"
	webhookListenerAccount = "system:serviceaccount:example-ns:example-webhook-listener"
	daemonAccount          = "system:serviceaccount:example-ns:example-daemon"
	measureAccount         = "envoy-measure@example-project.iam.gserviceaccount.com"
	edgeAccount            = "system:serviceaccount:example-ns:example-edge-listener"
)

// inCluster is the Kubernetes service account whose subject is address.
func inCluster(address string) identity.Account {
	return identity.Account{Kind: kubernetes.Kind, Address: address}
}

// Each entry is read as <kind>/<machine id or ->/<* or ->=<account>, the account written as
// BROKER_API_ACCOUNTS writes one, and keeps its own text for the refusals that name it.
func TestParseNATSServicesReadsEachEntry(t *testing.T) {
	listener, daemon := "listener/dev-stack/*="+listenerAccount, "daemon/-/-="+daemonAccount
	measure, dispatch := "measure/-/*=google:"+measureAccount, "dispatch/example-dispatch/*=system:serviceaccount:dispatch:dispatch"
	webhook := "webhook-listener/example-webhook/*=" + webhookListenerAccount
	services, err := ParseNATSServices(listener + "\n " + daemon + " " + measure + " " + dispatch + " " + webhook)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSListener, MachineID: "dev-stack", Account: inCluster(listenerAccount), AllProjects: true, Text: listener},
		{Kind: NATSDaemon, Account: inCluster(daemonAccount), Text: daemon},
		{Kind: NATSMeasure, Account: identity.Account{Kind: google.Kind, Address: measureAccount}, AllProjects: true, Text: measure},
		{Kind: NATSDispatch, MachineID: "example-dispatch", Account: inCluster("system:serviceaccount:dispatch:dispatch"), AllProjects: true, Text: dispatch},
		{Kind: NATSWebhookListener, MachineID: "example-webhook", Account: inCluster(webhookListenerAccount), AllProjects: true, Text: webhook},
	}, services)
	none, err := ParseNATSServices("  ")
	require.NoError(t, err)
	require.Empty(t, none)
}

// An edge listener's entry names its machine id and, in place of a scope, the projects it served,
// comma separated: edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>. It still parses, so a broker
// starts under a setting that lists one (the auth service refuses its connection), and it sets
// neither AllProjects nor any project of its own.
func TestParseNATSServicesStillReadsAnEdgeListenersEntry(t *testing.T) {
	edge, listener := "edge-listener/edge-a/PRIV,OTHER="+edgeAccount, "listener/host-a/*="+listenerAccount
	services, err := ParseNATSServices(edge + " " + listener)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSEdgeListener, MachineID: "edge-a", Account: inCluster(edgeAccount), Text: edge},
		{Kind: NATSListener, MachineID: "host-a", Account: inCluster(listenerAccount), AllProjects: true, Text: listener},
	}, services)
}

// TestEdgeSessionEntryNamesNoProject: an edge session's entry is edge-session/<machine id>/*=<account>,
// read with its machine id, its account and the * that names no project, so it holds neither
// AllProjects nor any project of its own, named edge-session/<machine id>, and asked for by the
// CONNECT user natscred.EdgeSessionUserPrefix and a session's id (Asks, NATSServiceFor), which is
// no service's user, so its account may also hold an edge-listener entry, whose connection the auth
// service refuses. Every other scope - a project, a list of them, the exchange's projects (-) - is
// refused at the broker's start naming the entry and saying that the entry names no project, and
// so are an entry with no machine id, one whose machine id the listener refuses, and an entry of
// any other kind that names the account, a second edge-session entry among them, in either order,
// naming both entries: the edge's platform token would connect as that entry's service with its
// grant.
func TestEdgeSessionEntryNamesNoProject(t *testing.T) {
	const edgeSession = "edge-session/example-edge/*=" + edgeAccount
	services, err := ParseNATSServices(edgeSession + " edge-listener/edge-a/PRIV=" + edgeAccount)
	require.NoError(t, err)
	require.Equal(t, NATSService{Kind: NATSEdgeSession, MachineID: "example-edge", Account: inCluster(edgeAccount), Text: edgeSession}, services[0])
	require.Equal(t, "edge-session/example-edge", services[0].Name())
	require.True(t, services[0].Asks(natscred.EdgeSessionUserPrefix+"ses_a"))
	require.False(t, services[0].Asks(natscred.ServiceUser))
	require.True(t, services[1].Asks(natscred.ServiceUser))
	require.False(t, services[1].Asks(natscred.EdgeSessionUserPrefix+"ses_a"))
	for user, want := range map[string]string{natscred.EdgeSessionUserPrefix + "ses_a": edgeSession, natscred.ServiceUser: services[1].Text} {
		entry, listed := NATSServiceFor(services, inCluster(edgeAccount), user)
		require.True(t, listed, "the entry the user %q asks for", user)
		require.Equal(t, want, entry.Text, "the entry the user %q asks for", user)
	}
	for _, other := range []string{"listener/host-a/*=", "dispatch/example-dispatch/*=", "daemon/-/-=", "stepdown/-/*=", "jsread/-/*=", "edge-session/example-edge-b/*="} {
		for _, pair := range [][2]string{{edgeSession, other + edgeAccount}, {other + edgeAccount, edgeSession}} {
			_, err := ParseNATSServices(pair[0] + " " + pair[1])
			require.ErrorContains(t, err, fmt.Sprintf("names the account %s in both %s and %s", edgeAccount, strconv.Quote(pair[0]), strconv.Quote(pair[1])), "an edge-session entry beside %q", other)
			require.ErrorContains(t, err, "an edge-session entry's account is the public edge's", "an edge-session entry beside %q", other)
		}
	}

	for _, scope := range []string{"PRIV", "PRIV,OTHER", "-"} {
		entry := "edge-session/example-edge/" + scope + "=" + edgeAccount
		_, err := ParseNATSServices(entry)
		require.ErrorContains(t, err, strconv.Quote(entry), "scope %q", scope)
		require.ErrorContains(t, err, "an edge session's grant names no project", "scope %q", scope)
	}
	for name, raw := range map[string]string{
		"no machine id":                   "edge-session/-/*=" + edgeAccount,
		"a machine id holding the escape": "edge-session/a%2Eb/*=" + edgeAccount,
		"a machine id holding a wildcard": "edge-session/a*b/*=" + edgeAccount,
	} {
		_, err := ParseNATSServices(raw)
		require.ErrorContains(t, err, "BROKER_NATS_SERVICES", name)
		require.ErrorContains(t, err, strconv.Quote(strings.Fields(raw)[len(strings.Fields(raw))-1]), name)
	}
}

// The measurement job's grant holds a KV read, which no project scope can hold, and it reads no
// project's messages, so its entry takes the whole grant and is refused at the broker's start
// naming the entry when it asks for its exchange projects.
func TestParseNATSServicesRefusesProjectsForMeasure(t *testing.T) {
	_, err := ParseNATSServices("measure/-/-=google:" + measureAccount)
	require.ErrorContains(t, err, `"measure/-/-=google:`+measureAccount+`"`)
	require.ErrorContains(t, err, "measure")
	services, err := ParseNATSServices("measure/-/*=google:" + measureAccount)
	require.NoError(t, err)
	require.True(t, services[0].AllProjects)
}

// Every entry the broker could not serve is refused at start, naming the entry.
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
			_, err := ParseNATSServices(raw)
			require.Error(t, err)
			require.Contains(t, err.Error(), "BROKER_NATS_SERVICES")
		})
	}
}

// Check l16 of dispatch://INFRA-3589 (R18) at the setting: each kind of entry that names a machine
// takes a dotted machine id, as the listener starts with one (bus.CheckListenerMachineID), and
// keeps that id whole. natscallout's TestADottedMachineIDStartsAndDelivers checks the grant the auth
// service answers such an entry with.
func TestParseNATSServicesTakesADottedMachineID(t *testing.T) {
	const machineID = "host.example.internal"
	for kind, scope := range map[NATSServiceKind]string{NATSListener: "*", NATSWebhookListener: "*", NATSDispatch: "*", NATSEdgeListener: "PRIV", NATSEdgeSession: "*"} {
		t.Run(string(kind), func(t *testing.T) {
			services, err := ParseNATSServices(string(kind) + "/" + machineID + "/" + scope + "=" + listenerAccount)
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
func TestParseNATSServicesReadsTheOperatorKind(t *testing.T) {
	const operator = "system:serviceaccount:envoy-operator:envoy-operator"
	const probe = "system:serviceaccount:envoy-operator:envoy-hold-probe"
	operatorText, probeText := "operator/-/*="+operator, "probe/-/*="+probe
	services, err := ParseNATSServices(operatorText + " " + probeText)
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
		_, err := ParseNATSServices(raw)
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
	services, err := ParseNATSServices(first + " " + second + " " + third)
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
func TestParseNATSServicesRefusesAJSReadEntryWithAMachineIDOrExchangeProjects(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-jsread"
	for raw, why := range map[string]string{
		"jsread/host-a/*=" + account: "names a machine id, which a jsread's grant does not take",
		"jsread/-/-=" + account:      "holds the JetStream reader to its exchange projects",
	} {
		_, err := ParseNATSServices(raw)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
	_, err := ParseNATSServices("relay/-/*=" + account)
	require.ErrorContains(t, err, "the kind one of dispatch, listener, webhook-listener, edge-listener, edge-session, daemon, measure, jsread, stepdown, ossv-find, ossv-find-consumers, operator or probe")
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
	services, err := ParseNATSServices(first + " " + second + " " + third)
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
// step-down of the notification stream, which serves every project, or a list of projects, which
// only an edge listener's entry writes.
func TestParseNATSServicesRefusesAStepDownEntryWithAMachineIDOrANarrowerScope(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-stepdown"
	for raw, why := range map[string]string{
		"stepdown/host-a/*=" + account: "names a machine id, which a stepdown's grant does not take",
		"stepdown/-/-=" + account:      "holds the leader step-down service to its exchange projects, which its grant cannot be held to",
		"stepdown/-/ACME=" + account:   "must be <kind>/<machine id or ->/<* or ->=<account> entries",
	} {
		_, err := ParseNATSServices(raw)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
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
	services, err := ParseNATSServices(find + " " + job)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSOSSVFind, Account: inCluster(runner), AllProjects: true, Text: find},
		{Kind: NATSOSSVFindConsumers, Account: inCluster(consumers), AllProjects: true, Text: job},
	}, services)
	require.Equal(t, "ossv-find/"+runner, services[0].Name())
	require.Equal(t, "ossv-find-consumers/"+consumers, services[1].Name())
	for _, entry := range services {
		require.True(t, entry.Asks(natscred.ServiceUser), "the CONNECT user that asks for %q", entry.Text)
	}
}

// An ossv-find or ossv-find-consumers entry is refused at the broker's start, naming the entry,
// when it names a machine id, which its grant does not take, or holds its service to anything
// narrower than every project: its exchange projects (-), which its grant cannot be held to, since
// it names a consumer of the notification stream, which serves every project, or a list of
// projects, which only an edge listener's entry writes.
func TestParseNATSServicesRefusesAnOSSVFindEntryWithAMachineIDOrANarrowerScope(t *testing.T) {
	const (
		runner    = "system:serviceaccount:ossv-find:ossv-find-builder"
		consumers = "system:serviceaccount:ossv-find:ossv-find-consumers"
		heldBy    = "which its grant cannot be held to: it names a consumer of the notification stream, which serves every project, so write *"
		form      = "must be <kind>/<machine id or ->/<* or ->=<account> entries"
	)
	for raw, why := range map[string]string{
		"ossv-find/host-a/*=" + runner:              "names a machine id, which a ossv-find's grant does not take",
		"ossv-find/-/-=" + runner:                   "holds the OSS Verify find-index runner to its exchange projects, " + heldBy,
		"ossv-find/-/ACME=" + runner:                form,
		"ossv-find-consumers/host-a/*=" + consumers: "names a machine id, which a ossv-find-consumers's grant does not take",
		"ossv-find-consumers/-/-=" + consumers:      "holds the Job that makes the OSS Verify find-index runner's durable to its exchange projects, " + heldBy,
		"ossv-find-consumers/-/ACME=" + consumers:   form,
	} {
		_, err := ParseNATSServices(raw)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
}

// One account may be named in a jsread entry and in a stepdown entry, as a deployment names each
// account its Legion pods run under in both, in either order: a client asks for the stepdown entry
// with the CONNECT user stepdown (natscred.StepDownUser) and for the other with the user service
// (natscred.ServiceUser), so each connection asks for one entry. Each entry is read with its own
// kind, and Asks answers for the user that asks for it alone.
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
		services, err := ParseNATSServices(raw)
		require.NoError(t, err, "ParseNATSServices(%q)", raw)
		require.Equal(t, want, services, "ParseNATSServices(%q)", raw)
	}
	require.True(t, jsreadEntry.Asks(natscred.ServiceUser) && !jsreadEntry.Asks(natscred.StepDownUser))
	require.True(t, stepdownEntry.Asks(natscred.StepDownUser) && !stepdownEntry.Asks(natscred.ServiceUser))
}

// An account is named once for each CONNECT user: two stepdown entries of one account, asked for
// by the user stepdown, or two entries of one account of other kinds, a jsread and a daemon entry,
// both asked for by the user service, are refused at the broker's start, naming both entries and
// the user that asks for both, since the auth service could not tell which of the two a
// connection asks for. An entry of the other user's kind listed between them changes nothing.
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
			_, err := ParseNATSServices(strings.Join(row.entries, " "))
			require.ErrorContains(t, err, fmt.Sprintf("names the account %s in both %s and %s", account, strconv.Quote(row.first), strconv.Quote(row.second)))
			require.ErrorContains(t, err, "one account connects as one service for each CONNECT user, and both entries are asked for by the user "+strconv.Quote(row.user))
		})
	}
}

// An edge listener's entry that gives it every project (*) or its exchange's projects (-) is
// refused by its own rule, naming the form an edge entry takes, before its scope is read as a
// list of project keys.
func TestAnEdgeEntryOfEveryOrTheExchangeProjectsIsRefusedNamingWhy(t *testing.T) {
	for _, scope := range []string{allProjectsScope, exchangeScope} {
		_, err := ParseNATSServices("edge-listener/edge-a/" + scope + "=" + edgeAccount)
		require.ErrorContains(t, err, "an edge-listener entry's scope is a list of project keys", "scope %q", scope)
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
