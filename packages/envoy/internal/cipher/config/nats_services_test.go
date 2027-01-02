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
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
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

var noIssuers boot.Settings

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

func inCluster(address string) identity.Account {
	return identity.Account{Kind: kubernetes.Kind, Address: address}
}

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

func TestParseNATSServicesReadsEachEntry(t *testing.T) {
	listener, daemon := "listener/dev-stack/*="+listenerAccount, "daemon/-/-="+daemonAccount
	measure, dispatch := "measure/-/*=google:"+measureAccount, "dispatch/example-dispatch/*=system:serviceaccount:dispatch:dispatch"
	webhook := "webhook-listener/example-webhook/*=" + webhookListenerAccount
	broker := "broker-wake/-/*=system:serviceaccount:example-ns:broker"
	otherBroker := "broker-wake/-/*=system:serviceaccount:example-ns:other-broker"
	const role = "arn:aws:iam::111122223333:role/envoy/example-listener"
	task := "listener/example-task/*=" + role
	services, err := ParseNATSServices(listener+"\n "+daemon+" "+measure+" "+dispatch+" "+webhook+" "+broker+" "+otherBroker+" "+task, withRoles(t))
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSListener, MachineID: "dev-stack", Account: inCluster(listenerAccount), AllProjects: true, Text: listener},
		{Kind: NATSDaemon, Account: inCluster(daemonAccount), Text: daemon},
		{Kind: NATSMeasure, Account: identity.Account{Kind: google.Kind, Address: measureAccount}, AllProjects: true, Text: measure},
		{Kind: NATSDispatch, MachineID: "example-dispatch", Account: inCluster("system:serviceaccount:dispatch:dispatch"), AllProjects: true, Text: dispatch},
		{Kind: NATSWebhookListener, MachineID: "example-webhook", Account: inCluster(webhookListenerAccount), AllProjects: true, Text: webhook},
		{Kind: "broker-wake", Account: inCluster("system:serviceaccount:example-ns:broker"), AllProjects: true, Text: broker},
		{Kind: "broker-wake", Account: inCluster("system:serviceaccount:example-ns:other-broker"), AllProjects: true, Text: otherBroker},
		{Kind: NATSListener, MachineID: "example-task", Account: identity.Account{Kind: aws.Kind, Address: role}, AllProjects: true, Text: task},
	}, services)
	none, err := ParseNATSServices("  ", noIssuers)
	require.NoError(t, err)
	require.Empty(t, none)
}

func TestParseNATSServicesReadsAnEdgeListenersProjects(t *testing.T) {
	edge, listener := "edge-listener/edge-a/PRIV,OTHER="+edgeAccount, "listener/host-a/*="+listenerAccount
	services, err := ParseNATSServices(edge+" "+listener, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSEdgeListener, MachineID: "edge-a", Account: inCluster(edgeAccount), Projects: []string{"OTHER", "PRIV"}, Text: edge},
		{Kind: NATSListener, MachineID: "host-a", Account: inCluster(listenerAccount), AllProjects: true, Text: listener},
	}, services)
}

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

func TestSessionMoversAreTheSessionMoveEntries(t *testing.T) {
	const mover, other = "system:serviceaccount:example-ns:example-session-move", "example-session-move@example-project.iam.gserviceaccount.com"
	services, err := ParseNATSServices("session-move/-/*="+mover+"=second daemon/-/-="+daemonAccount+" session-move/-/*=google:"+other, issuersOf(t, twoIssuers))
	require.NoError(t, err)
	require.Equal(t, []api.SessionMover{
		{Account: inCluster(mover), Issuers: []string{"second"}},
		{Account: identity.Account{Kind: google.Kind, Address: other}},
	}, NATSCallout{Services: services}.SessionMovers())
	require.Empty(t, NATSCallout{}.SessionMovers())
}

// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesProjectsForMeasure(t *testing.T) {
	_, err := ParseNATSServices("measure/-/-=google:"+measureAccount, noIssuers)
	require.ErrorContains(t, err, `"measure/-/-=google:`+measureAccount+`"`)
	require.ErrorContains(t, err, "measure")
	services, err := ParseNATSServices("measure/-/*=google:"+measureAccount, noIssuers)
	require.NoError(t, err)
	require.True(t, services[0].AllProjects)
}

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
		"a broker wake with a machine id":             "broker-wake/host-a/*=" + daemonAccount,
		"a broker wake with an empty machine id":      "broker-wake//*=" + daemonAccount,
		"a broker wake with exchange scope":           "broker-wake/-/-=" + daemonAccount,
		"a broker wake with project scope":            "broker-wake/-/PROJ=" + daemonAccount,
		"a broker wake with empty scope":              "broker-wake/-/=" + daemonAccount,
		"a broker wake with too few parts":            "broker-wake/-=" + daemonAccount,
		"a broker wake with too many parts":           "broker-wake/-/*/extra=" + daemonAccount,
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

func TestParseNATSServicesTakesADottedMachineID(t *testing.T) {
	const machineID = "host.example.internal"
	for kind, scope := range map[NATSServiceKind]string{NATSListener: "*", NATSWebhookListener: "*", NATSDispatch: "*", NATSDispatchListener: "*", NATSEdgeListener: "PRIV"} {
		t.Run(string(kind), func(t *testing.T) {
			services, err := ParseNATSServices(string(kind)+"/"+machineID+"/"+scope+"="+listenerAccount, noIssuers)
			require.NoError(t, err)
			require.Len(t, services, 1)
			require.Equal(t, machineID, services[0].MachineID)
			require.Equal(t, string(kind)+"/"+machineID, services[0].Name())
		})
	}
}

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

func TestParseNATSServicesReadsBothKindsOfTheReadServiceForOneAccount(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-read-service"
	const store, answer = "catchup-store/-/*=" + account, "catchup-answer/-/*=" + account
	services, err := ParseNATSServices(store+" "+answer, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSCatchupStore, Account: inCluster(account), AllProjects: true, Text: store},
		{Kind: NATSCatchupAnswer, Account: inCluster(account), AllProjects: true, Text: answer},
	}, services)
	for i, user := range []string{"catchup-store", "catchup-answer"} {
		require.Equal(t, user+"/"+account, services[i].Name())
		require.Equal(t, user, services[i].User())
		for _, asked := range []string{"catchup-store", "catchup-answer", "service"} {
			require.Equal(t, asked == user, services[i].HasUser(asked), "%s asked for as %s", user, asked)
		}
		for entry, why := range map[string]string{
			user + "/host-a/*=" + account:                             "names a machine id, which a " + user + "'s grant does not take",
			user + "/-/-=" + account:                                  "scopes the read service to exchange projects",
			user + "/-/PRIV=" + account:                               "must be <kind>/<machine id or ->/<scope>=<account>",
			user + "/-/*=google:" + measureAccount:                    "must name a Kubernetes ServiceAccount",
			user + "/-/*=" + account + " " + user + "/-/*=" + account: "both entries are asked for by the user \"" + user + "\"",
		} {
			_, err := ParseNATSServices(entry, noIssuers)
			require.ErrorContains(t, err, why, "ParseNATSServices(%q)", entry)
		}
	}
	_, err = ParseNATSServices("catchup-census/-/*="+account, noIssuers)
	require.ErrorContains(t, err, "the kind one of")
}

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
}

func TestParseNATSServicesReadsTheRoleServiceKind(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-role-service"
	const raw = "role-service/-/*=" + account
	services, err := ParseNATSServices(raw+" daemon/-/*="+account, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 2)
	require.Equal(t, NATSService{Kind: NATSRoleService, Account: inCluster(account), AllProjects: true, Text: raw}, services[0])
	require.Equal(t, "role-service/"+account, services[0].Name())
	require.Equal(t, natscred.RoleServiceUser, services[0].User())
	require.True(t, services[0].HasUser("role-service"))
	require.False(t, services[0].HasUser(natscred.ServiceUser))
	require.False(t, services[1].HasUser("role-service"))
	for entry, why := range map[string]string{
		"role-service/host-a/*=" + account: "names a machine id, which a role-service's grant does not take",
		"role-service/-/-=" + account:      "scopes the role service to exchange projects",
		"role-service/-/PRIV=" + account:   "must be <kind>/<machine id or ->/<scope>=<account>",
		raw + " " + raw:                    `both entries are asked for by the user "role-service"`,
	} {
		_, err := ParseNATSServices(entry, noIssuers)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", entry)
	}
}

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

func TestParseNATSServicesReadsTheWakeAdvisoriesKind(t *testing.T) {
	const account = "system:serviceaccount:example-ns:wake-advisories"
	services, err := ParseNATSServices("wake-advisories/-/*="+account, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 1)
	require.Equal(t, NATSWakeAdvisories, services[0].Kind)
	require.Equal(t, NATSServiceKind("wake-advisories"), services[0].Kind)
	require.Empty(t, services[0].MachineID)
	require.True(t, services[0].AllProjects)
	require.Equal(t, account, services[0].Account.Address)
	require.Equal(t, "wake-advisories/"+account, services[0].Name())
	require.Equal(t, natscred.ServiceUser, services[0].User())
	for raw, why := range map[string]string{
		"wake-advisories/host-a/*=" + account:  "names a machine id, which a wake-advisories's grant does not take",
		"wake-advisories/-/-=" + account:       "holds the wake-advisories subscriber to its exchange projects",
		"wake-advisories/-/EXAMPLE=" + account: "must be <kind>/<machine id or ->/<scope>=<account>",
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
}

// BROKER_NATS_WAKE_READERS takes the wake readers of the hub's Legion projects and the session
// watch's reader, each once, and refuses every other name; a wake-advisories entry refuses the
// variable unset or empty, whose grant would enroll no reader.
func TestParseNATSWakeReadersTakesTheHubsWakeReadersAlone(t *testing.T) {
	const entry = "wake-advisories/-/*=system:serviceaccount:example-ns:wake-advisories"
	wake, err := ParseNATSServices(entry, noIssuers)
	require.NoError(t, err)
	other, err := ParseNATSServices("consumer-age/-/*=system:serviceaccount:example-ns:consumer-age", noIssuers)
	require.NoError(t, err)
	projects := []string{"ACME", "PEER"}

	for _, raw := range []string{
		"legion-go-ACME-wake",
		"legion-go-ACME-wake legion-go-ACME-wake-project legion-go-ACME-wake-project%2 legion-go-ACME-private-wake theorem-session-watch-wake",
		" legion-go-PEER-wake-project%2\tlegion-go-ACME-wake\n",
	} {
		readers, err := ParseNATSWakeReaders(raw, projects, wake)
		require.NoError(t, err, "%q", raw)
		require.Equal(t, strings.Fields(raw), readers, "%q", raw)
	}
	for _, raw := range []string{"", " \t\n"} {
		_, err := ParseNATSWakeReaders(raw, projects, wake)
		require.ErrorContains(t, err, NATSWakeReadersVariable+" is unset or empty", "%q with the wake-advisories entry", raw)
		require.ErrorContains(t, err, strconv.Quote(entry))
		readers, err := ParseNATSWakeReaders(raw, projects, other)
		require.NoError(t, err, "%q with no wake-advisories entry", raw)
		require.Empty(t, readers)
	}
	for raw, why := range map[string]string{
		"legion-go-ACME-dispatch":                                            "entry 1 is no wake reader",
		"legion-go-ACME-wake legion-go-OTHER-wake":                           "entry 2 is no wake reader",
		"legion-go-ACME-wake%2":                                              "entry 1 is no wake reader",
		"legion-go-ACME-wake.>":                                              "entry 1 is no wake reader",
		"wake-advisories-0-all":                                              "entry 1 is no wake reader",
		"legion-go-ACME-wake,legion-go-PEER-wake":                            "entry 1 is no wake reader",
		"legion-go-ACME-wake theorem-session-watch-wake legion-go-ACME-wake": "entry 3 names the reader that entry 1 names",
	} {
		_, err := ParseNATSWakeReaders(raw, projects, wake)
		require.ErrorContains(t, err, NATSWakeReadersVariable+" "+why, "%q", raw)
	}
	_, err = ParseNATSWakeReaders("legion-go-ACME-wake", []string{"acme"}, wake)
	require.Error(t, err, "an invalid project key")
}

// cipherd reads BROKER_NATS_WAKE_READERS into the auth service's settings, against the projects of
// BROKER_NATS_LEGION_PROJECTS.
func TestLoadReadsTheWakeReadersAgainstTheLegionProjects(t *testing.T) {
	user, account, curve, _ := natsSeeds(t)
	base := withK8sIssuer()
	maps.Copy(base, map[string]string{
		"BROKER_NATS_URLS":                 "nats://hub-a:4222",
		"BROKER_NATS_LEGION_PROJECTS":      "ACME",
		"BROKER_NATS_LISTENER_MACHINE_IDS": "dev-stack",
		"BROKER_NATS_SEED_FILE":            user,
		"BROKER_NATS_ISSUER_SEED_FILE":     account,
		"BROKER_NATS_XKEY_SEED_FILE":       curve,
		"BROKER_NATS_SERVICES":             "wake-advisories/-/*=system:serviceaccount:example-ns:wake-advisories",
		"BROKER_NATS_K8S_AUDIENCE":         "example-envoy-nats",
	})
	with := func(readers string) map[string]string {
		e := maps.Clone(base)
		e[NATSWakeReadersVariable] = readers
		return e
	}
	cfg, err := Load(env(with("legion-go-ACME-wake theorem-session-watch-wake")))
	require.NoError(t, err)
	require.Equal(t, []string{"legion-go-ACME-wake", "theorem-session-watch-wake"}, cfg.NATS.WakeReaders)
	_, err = Load(env(base))
	require.ErrorContains(t, err, NATSWakeReadersVariable+" is unset or empty")
	_, err = Load(env(with("legion-go-PEER-wake")))
	require.ErrorContains(t, err, NATSWakeReadersVariable+" entry 1 is no wake reader", "a reader of a project BROKER_NATS_LEGION_PROJECTS does not list")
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

const cutoverOperatorAccount = "system:serviceaccount:dispatch:dispatch-cutover-operator"

func TestParseNATSServicesReadsTheCutoverOperatorKind(t *testing.T) {
	const raw = "cutover-operator/-/*=" + cutoverOperatorAccount
	services, err := ParseNATSServices(raw, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{{Kind: NATSCutoverOperator, Account: inCluster(cutoverOperatorAccount), AllProjects: true, Text: raw}}, services)
	require.Equal(t, NATSServiceKind("cutover-operator"), services[0].Kind)
	require.Equal(t, "cutover-operator/"+cutoverOperatorAccount, services[0].Name())
	require.Equal(t, "service", services[0].User())
	require.Equal(t, []string{"service"}, services[0].Users())
	require.Contains(t, NATSServiceKinds(), NATSCutoverOperator)

	named, err := ParseNATSServices(raw+"=second", issuersOf(t, twoIssuers))
	require.NoError(t, err)
	require.Equal(t, []string{"second"}, named[0].Issuers)
}

func TestParseNATSServicesRefusesInvalidCutoverOperatorEntries(t *testing.T) {
	const entry = "cutover-operator/-/*=" + cutoverOperatorAccount
	const second = "cutover-operator/-/*=system:serviceaccount:dispatch:second-cutover-operator"
	for _, tc := range []struct{ name, raw, why string }{
		{"machine ID", "cutover-operator/host-a/*=" + cutoverOperatorAccount, "names a machine id, which a cutover-operator's grant does not take"},
		{"exchange scope", "cutover-operator/-/-=" + cutoverOperatorAccount, "holds the cutover operator to its exchange projects"},
		{"project scope", "cutover-operator/-/EXAMPLE=" + cutoverOperatorAccount, "must be <kind>/<machine id or ->/<scope>=<account>"},
		{"second entry", entry + " " + second, "lists a second cutover-operator entry, " + strconv.Quote(second) + ", beside " + strconv.Quote(entry)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNATSServices(tc.raw, noIssuers)
			require.ErrorContains(t, err, tc.why)
		})
	}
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

func TestParseNATSServicesReadsTheSessionMoveKind(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-session-move"
	const raw = "session-move/-/*=" + account
	services, err := ParseNATSServices(raw, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{{Kind: "session-move", Account: inCluster(account), AllProjects: true, Text: raw}}, services)
	require.Equal(t, "session-move/"+account, services[0].Name())
	require.Contains(t, NATSServiceKinds(), NATSServiceKind("session-move"))

	named, err := ParseNATSServices(raw+"=second", issuersOf(t, twoIssuers))
	require.NoError(t, err)
	require.Equal(t, []string{"second"}, named[0].Issuers)
}

func TestParseNATSServicesRefusesInvalidSessionMoveEntries(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-session-move"
	const entry = "session-move/-/*=" + account
	for _, tc := range []struct{ name, raw, why string }{
		{"machine ID", "session-move/host-a/*=" + account, "names a machine id, which a session-move's grant does not take"},
		{"exchange scope", "session-move/-/-=" + account, "holds the move tool to its exchange projects"},
		{"project scope", "session-move/-/EXAMPLE=" + account, "must be <kind>/<machine id or ->/<scope>=<account>"},
		{"one account twice", entry + " jsread/-/*=" + account, "one account connects as one service for each CONNECT user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNATSServices(tc.raw, noIssuers)
			require.ErrorContains(t, err, tc.why)
		})
	}
}

func TestParseNATSServicesReadsTheSessionWatchKind(t *testing.T) {
	const account = "system:serviceaccount:example-sessions:example-watch"
	const raw = "session-watch/-/*=" + account
	services, err := ParseNATSServices(raw, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{{Kind: NATSSessionWatch, Account: inCluster(account), AllProjects: true, Text: raw}}, services)
	require.Equal(t, NATSServiceKind("session-watch"), NATSSessionWatch)
	require.Equal(t, "session-watch/"+account, services[0].Name())
	require.Equal(t, natscred.ServiceUser, services[0].User())
	require.Contains(t, NATSServiceKinds(), NATSSessionWatch)
}

// If this test fails because it is brittle, delete it.
func TestParseNATSServicesRefusesInvalidSessionWatchEntries(t *testing.T) {
	const account = "system:serviceaccount:example-sessions:example-watch"
	const entry = "session-watch/-/*=" + account
	const second = "session-watch/-/*=system:serviceaccount:example-sessions:second-watch"
	for _, tc := range []struct{ name, raw, why string }{
		{"machine ID", "session-watch/host-a/*=" + account, "names a machine id, which a session-watch's grant does not take"},
		{"exchange scope", "session-watch/-/-=" + account, "holds the session watch to its exchange projects"},
		{"project scope", "session-watch/-/EXAMPLE=" + account, "must be <kind>/<machine id or ->/<scope>=<account>"},
		{"Google account", "session-watch/-/*=google:" + measureAccount, "must name a Kubernetes ServiceAccount"},
		{"a second watch", entry + " " + second, "lists a second session-watch entry"},
		{"one account twice", entry + " jsread/-/*=" + account, "one account connects as one service for each CONNECT user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNATSServices(tc.raw, noIssuers)
			require.ErrorContains(t, err, tc.why)
		})
	}
}

func TestParseNATSServicesReadsTheRoleStorageKind(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-roles"
	const storage, other = "role-storage/-/*=" + account, "jsread/-/*=" + account
	services, err := ParseNATSServices(storage+" "+other, noIssuers)
	require.NoError(t, err, "one account holds the storage entry beside an entry for the user service")
	require.Equal(t, NATSService{Kind: NATSRoleStorage, Account: inCluster(account), AllProjects: true, Text: storage}, services[0])
	require.Equal(t, "role-storage/"+account, services[0].Name())
	require.Equal(t, []string{natscred.RoleStorageUser}, services[0].Users())
	for raw, why := range map[string]string{
		"role-storage/host-a/*=" + account: "names a machine id, which a role-storage's grant does not take",
		"role-storage/-/-=" + account:      "holds the role service's storage to its exchange projects",
		"role-storage/-/PRIV=" + account:   "must be <kind>/<machine id or ->/<scope>=<account>",
		storage + " " + storage:            `both entries are asked for by the user "role-storage"`,
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
}

var roleSettings = map[string]string{
	"BROKER_AWS_OIDC_ISSUER":   "https://0a1b2c3d-1111-4222-8333-444455556666.tokens.sts.global.api.aws",
	"BROKER_NATS_AWS_AUDIENCE": "envoy-nats",
}

func withRoles(t *testing.T) boot.Settings {
	t.Helper()
	settings, err := boot.Load(func(name string) string { return roleSettings[name] })
	require.NoError(t, err)
	return settings
}

func TestAnAWSRoleIsAnAccountOfTheHubAlone(t *testing.T) {
	const role = "arn:aws:iam::111122223333:role/envoy/example-listener"
	_, err := ParseNATSServices("listener/example/*="+role, noIssuers)
	require.ErrorContains(t, err, "BROKER_NATS_AWS_AUDIENCE", "a broker without the settings")
	_, err = ParseNATSServices("listener/example/*=arn:aws:sts::111122223333:assumed-role/example/task", withRoles(t))
	require.ErrorContains(t, err, aws.AccountForm, "the session of a role")
	_, err = ParseNATSServices("listener/example/*=example", noIssuers)
	require.ErrorContains(t, err, aws.AccountForm, "an account of no form")

	e := validEnv()
	maps.Copy(e, roleSettings)
	e["BROKER_NATS_URLS"], e["BROKER_NATS_SERVICES"] = "nats://hub-a:4222", "listener/example/*="+role
	e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"], _ = natsSeeds(t)
	e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "example"
	_, err = Load(env(e))
	require.NoError(t, err)
	for setting, value := range map[string]string{"BROKER_PANE_REGISTRARS": role, "BROKER_API_ACCOUNTS": "listener=" + role} {
		set := maps.Clone(e)
		set[setting] = value
		_, err = Load(env(set))
		require.ErrorContains(t, err, setting)
		require.ErrorContains(t, err, role)
		require.NotContains(t, err.Error(), aws.AccountForm, "the forms that %s takes", setting)
	}
}

func TestOnlyFanoutAndTheReadServiceTakeTheRoleOfTheirTasks(t *testing.T) {
	const role = "arn:aws:iam::111122223333:role/example-service"
	settings := withRoles(t)
	for entry, taken := range map[string]bool{
		"fanout/-/*": true, "fanout-answer/-/*": true, "catchup-store/-/*": true, "catchup-answer/-/*": true,
		"capture-read/-/*": false, "audit-read/-/*": false, "audit-drill/-/*": false, "audit-drill-control/-/*": false,
		"connection-cut/-/*": false, "session-watch/-/*": false, "proof-frontier/-/EXAMPLE": false,
	} {
		services, err := ParseNATSServices(entry+"="+role, settings)
		if !taken {
			require.ErrorContains(t, err, "must name a Kubernetes ServiceAccount", entry)
			continue
		}
		require.NoError(t, err, entry)
		require.Equal(t, identity.Account{Kind: aws.Kind, Address: role}, services[0].Account, entry)
	}
}

func TestParseNATSServicesReadsTheRoleMoveKind(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-role-move"
	const mover, other = "role-move/-/*=" + account, "jsread/-/*=" + account
	services, err := ParseNATSServices(mover+" "+other, noIssuers)
	require.NoError(t, err, "one account holds the mover's entry beside an entry for the user service")
	require.Equal(t, NATSService{Kind: NATSRoleMove, Account: inCluster(account), AllProjects: true, Text: mover}, services[0])
	require.Equal(t, "role-move/"+account, services[0].Name())
	require.Equal(t, natscred.RoleMoveUser, services[0].User())
	require.Equal(t, []string{"role-move", "role-move-census"}, services[0].Users())
	for user, has := range map[string]bool{"role-move": true, "role-move-census": true, "service": false, "connection-cut": false, "hold-census": false, "role-storage": false} {
		require.Equal(t, has, services[0].HasUser(user), "the entry has the user %s", user)
		require.Equal(t, user == "service", services[1].HasUser(user), "another kind's entry has the user %s", user)
	}
	for raw, why := range map[string]string{
		"role-move/host-a/*=" + account: "names a machine id, which a role-move's grant does not take",
		"role-move/-/-=" + account:      "holds the tool that moves role groups to its exchange projects",
		"role-move/-/PRIV=" + account:   "must be <kind>/<machine id or ->/<scope>=<account>",
		mover + " " + mover:             `both entries are asked for by the user "role-move"`,
	} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", raw)
	}
}

func TestParseNATSServicesReadsTheAuditKinds(t *testing.T) {
	const reader, pods = "system:serviceaccount:example-ns:audit-reader", "system:serviceaccount:example-ns:example-worker"
	services, err := ParseNATSServices("audit-read/-/*="+reader+
		" jsread/-/*="+pods+" capture-read/-/*="+pods+" audit-drill/-/*="+pods+" audit-drill-control/-/*="+pods, noIssuers)
	require.NoError(t, err)
	var named []string
	for _, service := range services {
		named = append(named, service.Name()+" as "+service.User())
	}
	require.Equal(t, []string{
		"audit-read/" + reader + " as service",
		"jsread/" + pods + " as service",
		"capture-read/" + pods + " as capture-read",
		"audit-drill/" + pods + " as audit-drill",
		"audit-drill-control/" + pods + " as audit-drill-control",
	}, named)
	for _, kind := range []string{"audit-read", "audit-drill", "audit-drill-control"} {
		for entry, why := range map[string]string{
			"/host-a/*=" + pods:             "names a machine id",
			"/-/-=" + pods:                  "write *",
			"/-/EXAMPLE=" + pods:            "scope * or - where allowed",
			"/-/*=google:" + measureAccount: "must name a Kubernetes ServiceAccount",
		} {
			_, err := ParseNATSServices(kind+entry, noIssuers)
			require.ErrorContains(t, err, why, "ParseNATSServices(%q)", kind+entry)
		}
	}
}

func TestParseNATSServicesReadsTheConnectionCutKind(t *testing.T) {
	const first, second = "system:serviceaccount:example-ns:example-broker", "system:serviceaccount:example-ns:example-public-broker"
	services, err := ParseNATSServices("connection-cut/-/*="+first+" jsread/-/*="+first+" connection-cut/-/*="+second, noIssuers)
	require.NoError(t, err)
	var named []string
	for _, service := range services {
		named = append(named, service.Name()+" as "+service.User())
	}
	require.Equal(t, []string{
		"connection-cut/" + first + " as connection-cut",
		"jsread/" + first + " as service",
		"connection-cut/" + second + " as connection-cut",
	}, named)
	for entry, why := range map[string]string{
		"/host-a/*=" + first:            "names a machine id",
		"/-/-=" + first:                 "write *",
		"/-/EXAMPLE=" + first:           "scope * or - where allowed",
		"/-/*=google:" + measureAccount: "must name a Kubernetes ServiceAccount",
	} {
		_, err := ParseNATSServices("connection-cut"+entry, noIssuers)
		require.ErrorContains(t, err, why, "ParseNATSServices(%q)", "connection-cut"+entry)
	}
}

func TestParseNATSServicesReadsBothFanoutKindsFromOneServiceAccount(t *testing.T) {
	const account, other = "system:serviceaccount:example-ns:example-fanout", "system:serviceaccount:example-ns:example-other"
	const store, answer = "fanout/-/*=" + account, "fanout-answer/-/*=" + account
	services, err := ParseNATSServices(store+" "+answer, noIssuers)
	require.NoError(t, err)
	require.Equal(t, []NATSService{
		{Kind: NATSFanout, Account: inCluster(account), AllProjects: true, Text: store},
		{Kind: NATSFanoutAnswer, Account: inCluster(account), AllProjects: true, Text: answer},
	}, services)
	for i, user := range []string{"fanout", "fanout-answer"} {
		require.Equal(t, user, services[i].User())
		for entry, why := range map[string]string{
			user + "/host-a/*=" + account:                           "names a machine id",
			user + "/-/-=" + account:                                "scopes fan-out to exchange projects",
			user + "/-/EXAMPLE=" + account:                          "scope * or - where allowed",
			user + "/-/*=google:" + measureAccount:                  "must name a Kubernetes ServiceAccount",
			user + "/-/*=" + account + " " + user + "/-/*=" + other: "lists a second " + user + " entry",
		} {
			_, err := ParseNATSServices(entry, noIssuers)
			require.ErrorContains(t, err, why, "ParseNATSServices(%q)", entry)
		}
	}
	for _, raw := range []string{store + " fanout-answer/-/*=" + other, answer + " fanout/-/*=" + other} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, "name the same in both", "another account than fan-out's signs in for it")
	}
	issuers := issuersOf(t, twoIssuers)
	_, err = ParseNATSServices(store+"=second,first "+answer+"=first,second", issuers)
	require.NoError(t, err)
	_, err = ParseNATSServices(store+" "+answer+"=first,second", issuers)
	require.ErrorContains(t, err, "name the same in both", "a token of an issuer that fan-out's store login does not take signs in for its answers")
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

func TestTwoEdgeEntriesShareNoMachineID(t *testing.T) {
	t.Parallel()
	const first = "edge-listener/edge-a/PRIV=system:serviceaccount:example-ns:edge-one"
	const second = "edge-listener/edge-a/OTHER=system:serviceaccount:example-ns:edge-two"
	_, err := ParseNATSServices(first+" "+second, noIssuers)
	require.ErrorContains(t, err, fmt.Sprintf("gives the machine id edge-a to both %q and %q", first, second))
	for _, other := range []string{strings.Replace(second, "edge-a", "edge-b", 1), strings.Replace(second, "edge-listener/edge-a/OTHER", "listener/edge-a/*", 1)} {
		services, err := ParseNATSServices(first+" "+other, noIssuers)
		require.NoError(t, err)
		require.Len(t, services, 2)
	}
}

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
		users := []string{entry.User()}
		if other == NATSJSRead {
			users = []string{"service", "jsread-mailboxes", "jsread-roleleases", "jsread-rolesuccession", "jsread-store"}
		}
		require.Equal(t, users, entry.Users(), "the CONNECT users of a %s entry", other)
		for _, user := range append(slices.Clone(candidates), "jsread-store", "jsread-unknown") {
			require.Equal(t, slices.Contains(entry.Users(), user), entry.HasUser(user), "HasUser(%q) of a %s entry", user, other)
		}
	}
}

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

// If this test fails because it is brittle, delete it.
func TestAnEdgeEntryOfEveryOrTheExchangeProjectsIsRefusedNamingWhy(t *testing.T) {
	for _, scope := range []string{allProjectsScope, exchangeScope} {
		_, err := ParseNATSServices("edge-listener/edge-a/"+scope+"="+edgeAccount, noIssuers)
		require.ErrorContains(t, err, "an edge listener serves only the projects its entry names", "scope %q", scope)
	}
}

func googleAccount(t *testing.T, address string) identity.Account {
	t.Helper()
	account, err := ParseAccount("BROKER_NATS_SERVICES", "measure/-/*=google:"+address, "google:"+address)
	if err != nil {
		t.Fatalf("ParseAccount(google:%s): %v", address, err)
	}
	return account
}
