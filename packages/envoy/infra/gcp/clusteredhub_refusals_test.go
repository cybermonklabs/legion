package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
)

type clusteredRefusal struct {
	name  string
	edit  func(*gcp.ClusteredNatsHubArgs)
	input string
	err   []string
}

func requireClusteredRefusals(t *testing.T, rows []clusteredRefusal) {
	t.Helper()
	require.NotEmpty(t, rows, "the table tries no input, so it proves no refusal")
	t.Logf("%d input(s) tried", len(rows))
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			row.edit(args)
			_, err := gcp.ResolveClusteredNatsHub(args)
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, row.input, input.Input, "%v", err)
			for _, want := range row.err {
				require.ErrorContains(t, err, want)
			}
			require.NotContains(t, err.Error(), authKey)
			require.NotContains(t, err.Error(), kubeconfig)
		})
	}
}

func listener(a *gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubListenerArgs { return a.Tailnet.Listener }

const (
	clusteredListenerIssuer   = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-hub"
	clusteredListenerAudience = "envoy"
	clusteredListenerAccount  = "system:serviceaccount:legion:legion-worker"
)

func withCredential(l *gcp.ClusteredHubListenerArgs) *gcp.ClusteredHubListenerArgs {
	l.OidcIssuer, l.OidcAudience, l.OidcAccounts = clusteredListenerIssuer, clusteredListenerAudience, []string{clusteredListenerAccount}
	return l
}

func ownListener(a *gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubListenerArgs {
	if a.Listener == nil {
		a.Listener, a.Tailnet.Listener = withCredential(a.Tailnet.Listener), nil
	}
	return a.Listener
}

func standaloneListener(a *gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubListenerArgs {
	l := ownListener(a)
	withoutTailnet(a)
	l.MachineID = pulumi.StringRef("envoy-hub")
	l.ClientNamespaces = []string{"legion"}
	return l
}

func TestClusteredNatsHubResolverRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	str := pulumi.StringRef
	limit := func(a *A) *A {
		a.StreamMaxBytes = pulumi.IntRef(infra546StreamMaxBytes)
		return a
	}
	gke := func(drop string) func(*A) {
		return func(a *A) {
			g := &gcp.ClusteredHubGkeClusterArgs{Endpoint: pulumi.String(exampleGkeEndpoint), ClusterCaCertificate: pulumi.String("example-ca"), Name: pulumi.String(exampleGkeName)}
			switch drop {
			case "endpoint":
				g.Endpoint = nil
			case "clusterCaCertificate":
				g.ClusterCaCertificate = nil
			case "name":
				g.Name = nil
			default:
				a.GkeCluster = g
				return
			}
			a.Kubeconfig, a.GkeCluster = nil, g
		}
	}
	requireClusteredRefusals(t, []clusteredRefusal{
		{"no kubeconfig", func(a *A) { a.Kubeconfig = nil }, "kubeconfig", []string{"kubeconfig or gkeCluster is required"}},
		{"kubeconfig and gkeCluster", gke(""), "gkeCluster", []string{"kubeconfig and gkeCluster are both set"}},
		{"gkeCluster without an endpoint", gke("endpoint"), "gkeCluster.endpoint", []string{"gkeCluster.endpoint is required with gkeCluster"}},
		{"gkeCluster without a CA certificate", gke("clusterCaCertificate"), "gkeCluster.clusterCaCertificate", []string{"gkeCluster.clusterCaCertificate is required with gkeCluster"}},
		{"gkeCluster without a name", gke("name"), "gkeCluster.name", []string{"gkeCluster.name is required with gkeCluster"}},

		{"no name", func(a *A) { a.Name = "" }, "name", []string{`name ""`, "DNS-1035 label of at most 43 bytes"}},
		{"a 44-byte name", func(a *A) { a.Name = strings.Repeat("a", 44) }, "name", []string{"at most 43 bytes"}},
		{"a name with an uppercase letter", func(a *A) { a.Name = "Envoy-nats" }, "name", []string{`name "Envoy-nats"`}},
		{"a name ending in a hyphen", func(a *A) { a.Name = "envoy-" }, "name", []string{`name "envoy-"`}},

		{"no namespace", func(a *A) { a.Namespace = "" }, "namespace", []string{`namespace ""`}},
		{"a namespace with an underscore", func(a *A) { a.Namespace = "en_voy" }, "namespace", []string{`namespace "en_voy"`}},
		{"a 64-character namespace", func(a *A) { a.Namespace = strings.Repeat("a", 64) }, "namespace", []string{"DNS label"}},

		{"a service name starting with a digit", func(a *A) { a.ServiceName = "1nats" }, "serviceName", []string{`serviceName "1nats"`, "DNS-1035"}},
		{"a 64-character service name", func(a *A) { a.ServiceName = strings.Repeat("a", 64) }, "serviceName", []string{"DNS-1035"}},

		{"a NATS image without a digest", func(a *A) { a.NatsImage = "example.invalid/nats:2.15.1" }, "natsImage", []string{`natsImage "example.invalid/nats:2.15.1"`, "@sha256:"}},
		{"a reloader image without a digest", func(a *A) { a.ReloaderImage = "example.invalid/reloader:0.24.0" }, "reloaderImage", []string{"@sha256:"}},
		{"an exporter image without a digest", func(a *A) { a.ExporterImage = "example.invalid/exporter:0.20.2" }, "exporterImage", []string{"@sha256:"}},

		{"natsReplicas 0", func(a *A) { a.NatsReplicas = pulumi.IntRef(0) }, "natsReplicas", []string{"natsReplicas 0 must be from 1 to 3", "the hub runs 3 servers"}},
		{"natsReplicas 4", func(a *A) { a.NatsReplicas = pulumi.IntRef(4) }, "natsReplicas", []string{"natsReplicas 4 must be from 1 to 3"}},
		{"a negative natsReplicas", func(a *A) { a.NatsReplicas = pulumi.IntRef(-1) }, "natsReplicas", []string{"natsReplicas -1"}},
		{"streamMaxBytes 0", func(a *A) { a.StreamMaxBytes = pulumi.IntRef(0) }, "streamMaxBytes", []string{"streamMaxBytes 0 must be at least 1"}},
		{"an empty notificationsRetention", func(a *A) { a.NotificationsRetention = str("") }, "notificationsRetention",
			[]string{`notificationsRetention "" must be "limits" or "interest" (ENVOY_NOTIFICATIONS_RETENTION); leave it unset for limits`}},
		{"notificationsRetention workqueue", func(a *A) { a.NotificationsRetention = str("workqueue") }, "notificationsRetention",
			[]string{`notificationsRetention "workqueue" must be "limits" or "interest"`}},
		{"notificationsRetention in another case", func(a *A) { a.NotificationsRetention = str("Interest") }, "notificationsRetention",
			[]string{`notificationsRetention "Interest" must be "limits" or "interest"`}},

		{"maxFileStoreGb 0", func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(0) }, "maxFileStoreGb", []string{"maxFileStoreGb 0 must be at least 1"}},
		{"maxFileStoreGb equal to the default disk", func(a *A) { a.MaxFileStoreGb = pulumi.IntRef(10) }, "maxFileStoreGb",
			[]string{"maxFileStoreGb 10 must be below diskSizeGb 10"}},
		{"maxFileStoreGb above diskSizeGb", func(a *A) { a.DiskSizeGb, a.MaxFileStoreGb = pulumi.IntRef(20), pulumi.IntRef(21) }, "maxFileStoreGb",
			[]string{"maxFileStoreGb 21 must be below diskSizeGb 20"}},
		{"diskSizeGb 1, at its default store", func(a *A) { a.DiskSizeGb = pulumi.IntRef(1) }, "diskSizeGb",
			[]string{"diskSizeGb 1 must be above maxFileStoreGb 1"}},
		{"diskSizeGb 0", func(a *A) { a.DiskSizeGb = pulumi.IntRef(0) }, "diskSizeGb", []string{"diskSizeGb 0 must be above maxFileStoreGb 1"}},
		{"diskSizeGb at an explicit store", func(a *A) { a.DiskSizeGb, a.MaxFileStoreGb = pulumi.IntRef(5), pulumi.IntRef(5) }, "maxFileStoreGb",
			[]string{"maxFileStoreGb 5 must be below diskSizeGb 5"}},
		{"maxFileStoreGb below S", func(a *A) { limit(a).MaxFileStoreGb = pulumi.IntRef(46) }, "maxFileStoreGb",
			[]string{"maxFileStoreGb 46 is below the 46.1 GiB that streamMaxBytes 44023414784 needs", "leave it unset for 47"}},
		{"diskSizeGb at the store streamMaxBytes needs", func(a *A) { limit(a).DiskSizeGb = pulumi.IntRef(47) }, "diskSizeGb",
			[]string{"diskSizeGb 47 must be above maxFileStoreGb 47, its default for streamMaxBytes 44023414784"}},
		{"natsMemory 4Gi below F", func(a *A) { limit(a).NatsMemory = str("4Gi") }, "natsMemory",
			[]string{`natsMemory "4Gi" is below the 4.31 GiB that streamMaxBytes 44023414784 needs`, "21170387 messages", "172.9 B each", "leave it unset for 5Gi"}},
		{"natsMemory a MiB below F", func(a *A) { limit(a).NatsMemory = str("4409Mi") }, "natsMemory",
			[]string{`natsMemory "4409Mi" is below the 4.31 GiB that streamMaxBytes 44023414784 needs`}},

		{"an empty storage class", func(a *A) { a.StorageClassName = str("") }, "storageClassName", []string{"storageClassName"}},
		{"a storage class with an underscore", func(a *A) { a.StorageClassName = str("premium_rwo") }, "storageClassName", []string{`storageClassName "premium_rwo"`}},

		{"an empty natsCpu", func(a *A) { a.NatsCpu = str("") }, "natsCpu", []string{"natsCpu is empty; leave it unset for 1"}},
		{"a natsCpu that is no quantity", func(a *A) { a.NatsCpu = str("fast") }, "natsCpu", []string{`natsCpu "fast" is not a Kubernetes quantity`}},
		{"a natsCpu exponent out of range", func(a *A) { a.NatsCpu = str("1e40") }, "natsCpu", []string{"decimal exponent"}},
		{"a natsCpu below Autopilot's floor for the hub pod's shape", func(a *A) { a.NatsCpu = str("100m") }, "natsCpu",
			[]string{`natsCpu "100m" must be at least 150m`, "with the reloader's 50m and the exporter's 50m the hub pod", "less than 250m",
				"neither pod anti-affinity nor the safe-to-evict annotation"}},
		{"a natsCpu above Autopilot's ceiling", func(a *A) { a.NatsCpu, a.NatsMemory = str("30"), str("64Gi") }, "natsCpu",
			[]string{`natsCpu "30" must be at most 29900m`}},
		{"an empty natsMemory", func(a *A) { a.NatsMemory = str("") }, "natsMemory", []string{"natsMemory is empty; leave it unset for 2Gi"}},
		{"a natsMemory that is no quantity", func(a *A) { a.NatsMemory = str("lots") }, "natsMemory", []string{`natsMemory "lots" is not a Kubernetes quantity`}},
		{"a natsMemory below Autopilot's floor", func(a *A) { a.NatsCpu, a.NatsMemory = str("400m"), str("256Mi") }, "natsMemory",
			[]string{`natsMemory "256Mi" must be at least 320Mi`}},
		{"a natsMemory above Autopilot's ceiling", func(a *A) { a.NatsCpu, a.NatsMemory = str("20"), str("110Gi") }, "natsMemory",
			[]string{`natsMemory "110Gi" must be at most 112448Mi`}},
		{"too little memory per CPU", func(a *A) { a.NatsCpu, a.NatsMemory = str("4"), str("2Gi") }, "natsMemory",
			[]string{`natsCpu "4" and natsMemory "2Gi"`, "between 1 and 6.5 GiB of memory per CPU"}},
		{"too much memory per CPU", func(a *A) { a.NatsCpu, a.NatsMemory = str("500m"), str("8Gi") }, "natsCpu",
			[]string{`natsCpu "500m" and natsMemory "8Gi"`, "between 1 and 6.5 GiB of memory per CPU"}},

		{"48 GiB at 5 CPUs with no compute class", func(a *A) { a.NatsCpu, a.NatsMemory = str("5"), str("48Gi") }, "natsCpu",
			[]string{`natsCpu "5" and natsMemory "48Gi"`, "between 1 and 6.5 GiB of memory per CPU"}},
		{"too little memory per CPU on a compute class", func(a *A) {
			a.NatsComputeClassName, a.NatsCpu, a.NatsMemory = str("example-class"), str("4"), str("2Gi")
		}, "natsMemory", []string{`natsCpu "4" and natsMemory "2Gi"`, "at least 1 GiB of memory per CPU"}},
		{"a natsMemory above Autopilot's ceiling on a compute class", func(a *A) {
			a.NatsComputeClassName, a.NatsCpu, a.NatsMemory = str("example-class"), str("5"), str("110Gi")
		}, "natsMemory", []string{`natsMemory "110Gi" must be at most 112448Mi`}},
		{"an empty compute class", func(a *A) { a.NatsComputeClassName = str("") }, "natsComputeClassName", []string{`natsComputeClassName ""`}},
		{"a compute class that GKE builds in", func(a *A) { a.NatsComputeClassName = str("Balanced") }, "natsComputeClassName",
			[]string{`natsComputeClassName "Balanced" must be a DNS subdomain`}},
		{"a compute class longer than a node label's value", func(a *A) {
			a.NatsComputeClassName = str(strings.Repeat("a", 40) + "." + strings.Repeat("b", 40))
		}, "natsComputeClassName", []string{"at most 63 characters"}},

		{"an empty priority class", func(a *A) { a.PriorityClassName = str("") }, "priorityClassName", []string{"priorityClassName is empty"}},
		{"a priority class with an uppercase letter", func(a *A) { a.PriorityClassName = str("Envoy") }, "priorityClassName", []string{"DNS subdomain"}},
		{"a system priority class", func(a *A) { a.PriorityClassName = str("system-cluster-critical") }, "priorityClassName", []string{"system- prefix"}},

		{"no client namespaces", func(a *A) { a.ClientNamespaces = nil }, "clientNamespaces", []string{"at least one namespace"}},
		{"a client namespace with an uppercase letter", func(a *A) { a.ClientNamespaces = []string{"envoy", "Dispatch"} }, "clientNamespaces",
			[]string{`clientNamespaces[1] "Dispatch" must be a DNS label`}},
		{"a repeated client namespace", func(a *A) { a.ClientNamespaces = []string{"envoy", "dispatch", "envoy"} }, "clientNamespaces",
			[]string{`clientNamespaces[2] "envoy" repeats clientNamespaces[0]`}},
		{"a monitor namespace with an underscore", func(a *A) { a.MonitorNamespaces = []string{"ops_team"} }, "monitorNamespaces",
			[]string{`monitorNamespaces[0] "ops_team"`}},
		{"a repeated monitor namespace", func(a *A) { a.MonitorNamespaces = []string{"ops", "ops"} }, "monitorNamespaces", []string{"repeats monitorNamespaces[0]"}},
		{"a metrics namespace with a dot", func(a *A) { a.MetricsNamespaces = []string{"gmp.system"} }, "metricsNamespaces", []string{`metricsNamespaces[0] "gmp.system"`}},
		{"a repeated metrics namespace", func(a *A) { a.MetricsNamespaces = []string{"gmp-system", "gmp-system"} }, "metricsNamespaces",
			[]string{"repeats metricsNamespaces[0]"}},

		{"a route secret name with an underscore", func(a *A) {
			a.RouteAuthorization = routeAuthorization("env")
			a.RouteAuthorization.SecretName = "route_secret"
		}, "routeAuthorization.secretName", []string{`routeAuthorization.secretName "route_secret" must be a DNS subdomain, the name of a Secret in namespace envoy`}},
		{"no route secret key", func(a *A) {
			a.RouteAuthorization = routeAuthorization("env")
			a.RouteAuthorization.SecretKey = ""
		}, "routeAuthorization.secretKey", []string{`routeAuthorization.secretKey ""`}},
		{"a route secret key with a slash", func(a *A) {
			a.RouteAuthorization = routeAuthorization("routes")
			a.RouteAuthorization.SecretKey = "a/b"
		}, "routeAuthorization.secretKey", []string{`routeAuthorization.secretKey "a/b"`}},
		{"no route stage", func(a *A) { a.RouteAuthorization = routeAuthorization("") }, "routeAuthorization.stage",
			[]string{`routeAuthorization.stage "" must be one of env, routes, authorization: `, "a new hub with accounts starts with authorization"}},
		{"a route stage of another case", func(a *A) { a.RouteAuthorization = routeAuthorization("Authorization") }, "routeAuthorization.stage",
			[]string{`routeAuthorization.stage "Authorization"`}},

		{"tailnet without tailnetAuthKey", func(a *A) { a.TailnetAuthKey = nil }, "tailnetAuthKey", []string{"tailnet requires exactly one of tailnetAuthKey and tailnetIdentity"}},
		{"tailnetAuthKey without tailnet", func(a *A) { a.Tailnet = nil }, "tailnetAuthKey", []string{"tailnetAuthKey is given without tailnet"}},
		{"tailnet with tailnetAuthKey and tailnetIdentity", func(a *A) { a.TailnetIdentity = clusteredTailnetIdentity() },
			"tailnetIdentity", []string{"tailnetAuthKey and tailnetIdentity cannot both be given with tailnet"}},
		{"tailnetIdentity without tailnet", func(a *A) { useClusteredTailnetIdentity(a); a.Tailnet = nil },
			"tailnetIdentity", []string{"tailnetIdentity is given without tailnet"}},
		{"empty tailnet client id", func(a *A) { useClusteredTailnetIdentity(a).ClientID = "" },
			"tailnetIdentity.clientId", []string{"tailnetIdentity.clientId"}},
		{"tailnet client id with a space", func(a *A) { useClusteredTailnetIdentity(a).ClientID = "example client" },
			"tailnetIdentity.clientId", []string{"tailnetIdentity.clientId"}},
		{"tailnet client id with a control character", func(a *A) { useClusteredTailnetIdentity(a).ClientID = "example\x00client" },
			"tailnetIdentity.clientId", []string{"tailnetIdentity.clientId"}},
		{"tailnet client id with a question mark", func(a *A) { useClusteredTailnetIdentity(a).ClientID = "example?client" },
			"tailnetIdentity.clientId", []string{"tailnetIdentity.clientId"}},
		{"tailnet client id with an ampersand", func(a *A) { useClusteredTailnetIdentity(a).ClientID = "example&client" },
			"tailnetIdentity.clientId", []string{"tailnetIdentity.clientId"}},
		{"empty tailnet audience", func(a *A) { useClusteredTailnetIdentity(a).Audience = "" },
			"tailnetIdentity.audience", []string{"tailnetIdentity.audience"}},
		{"tailnet audience with a space", func(a *A) { useClusteredTailnetIdentity(a).Audience = "example audience" },
			"tailnetIdentity.audience", []string{"tailnetIdentity.audience"}},
		{"tailnet audience with a control character", func(a *A) { useClusteredTailnetIdentity(a).Audience = "example\x7faudience" },
			"tailnetIdentity.audience", []string{"tailnetIdentity.audience"}},
		{"tailnet Google account is a person's address", func(a *A) { useClusteredTailnetIdentity(a).GoogleServiceAccount = "example@example.com" },
			"tailnetIdentity.googleServiceAccount", []string{"tailnetIdentity.googleServiceAccount"}},
		{"tailnet Google account is a default Compute Engine account", func(a *A) {
			useClusteredTailnetIdentity(a).GoogleServiceAccount = "123456789012-compute@developer.gserviceaccount.com"
		}, "tailnetIdentity.googleServiceAccount", []string{"tailnetIdentity.googleServiceAccount"}},
		{"natsReplicas without a listener", func(a *A) { withoutTailnet(a).NatsReplicas = pulumi.IntRef(3) }, "natsReplicas",
			[]string{"natsReplicas is given without a session listener (listener or tailnet.listener)"}},
		{"streamsOperatorMade without a listener or a callout", func(a *A) { withoutTailnet(a).StreamsOperatorMade = pulumi.BoolRef(true) }, "streamsOperatorMade",
			[]string{"streamsOperatorMade is given without a session listener (listener or tailnet.listener) or authCallout"}},
		{"streamsOperatorMade with an auth service that may update a stream", func(a *A) {
			service := authServiceUser()
			service.Permissions.Publish.Allow = append(service.Permissions.Publish.Allow, "$JS.API.STREAM.UPDATE.KV_example")
			a.Users, a.AuthCallout, a.StreamsOperatorMade = append(a.Users, service), authCallout(), pulumi.BoolRef(true)
		}, "streamsOperatorMade", []string{`callout.serviceUser "example-auth": publish.allow[1] "$JS.API.STREAM.UPDATE.KV_example"`}},
		{"notificationsRetention without a listener", func(a *A) { withoutTailnet(a).NotificationsRetention = str("interest") }, "notificationsRetention",
			[]string{"notificationsRetention is given without a session listener (listener or tailnet.listener)", "ENVOY_NOTIFICATIONS_RETENTION"}},
		{"a tailnet service name with an uppercase letter", func(a *A) { a.Tailnet.ServiceName = "Envoy-hub" }, "tailnet.serviceName",
			[]string{`tailnet.serviceName "Envoy-hub"`}},
		{"a tailnet DNS name outside ts.net", func(a *A) { a.Tailnet.TailnetDnsName = "example.com" }, "tailnet.tailnetDnsName",
			[]string{`tailnet.tailnetDnsName "example.com"`}},
		{"no tailnet tags", func(a *A) { a.Tailnet.Tags = nil }, "tailnet.tags", []string{"at least one tag"}},
		{"a tailnet tag without its prefix", func(a *A) { a.Tailnet.Tags = []string{"tag:envoy-hub-host", "envoy"} }, "tailnet.tags",
			[]string{`tailnet.tags[1] "envoy"`}},
		{"one tailnet replica", func(a *A) { a.Tailnet.Replicas = pulumi.IntRef(1) }, "tailnet.replicas", []string{"tailnet.replicas 1 must be at least 2"}},
		{"a Tailscale image without a digest", func(a *A) { a.Tailnet.TailscaleImage = "example.invalid/tailscale:latest" }, "tailnet.tailscaleImage",
			[]string{"@sha256:"}},
		{"tailnet without a listener", func(a *A) { a.Tailnet.Listener = nil }, "tailnet.listener", []string{"tailnet.listener is required with tailnet"}},
		{"a listener image without a digest", func(a *A) { listener(a).Image = "example.invalid/envoy:latest" }, "tailnet.listener.image",
			[]string{"@sha256:"}},
		{"an empty machine id", func(a *A) { listener(a).MachineID = str("") }, "tailnet.listener.machineId", []string{"tailnet.listener.machineId is empty"}},
		{"a machine id holding the escape character", func(a *A) { listener(a).MachineID = str("envoy%2Ehub") }, "tailnet.listener.machineId", []string{"holds '%'"}},
		{"a dotted machine id, which names the listener's NATS user", func(a *A) {
			listener(a).MachineID = str("envoy.hub")
			a.ProtectedConsumers.ListenerMachineIDs = append(a.ProtectedConsumers.ListenerMachineIDs, "envoy.hub")
		}, "tailnet.listener",
			[]string{`listener "envoy.hub": name must match ^[a-z0-9](?:[a-z0-9-]{0,46}[a-z0-9])?$`}},
		{"a machine id taking a user's durable", func(a *A) { listener(a).MachineID = str("example host a") }, "users[0].machineId",
			[]string{"users[0]: machineId gives the same durable name as the hub's own listener"}},
		{"no listener nkey", func(a *A) { listener(a).NKey = "" }, "tailnet.listener.nkey", []string{"tailnet.listener.nkey is required"}},
		{"a listener nkey that is no user key", func(a *A) { listener(a).NKey = "example-key" }, "tailnet.listener", []string{`listener "envoy-hub"`}},
		{"a seed secret name with an underscore", func(a *A) { listener(a).SeedSecretName = "seed_secret" }, "tailnet.listener.seedSecretName",
			[]string{`tailnet.listener.seedSecretName "seed_secret"`}},
		{"a seed secret key with a slash", func(a *A) { listener(a).SeedSecretKey = "a/b" }, "tailnet.listener.seedSecretKey",
			[]string{`tailnet.listener.seedSecretKey "a/b"`}},
		{"an allowed host with a port", func(a *A) { listener(a).AllowedHosts = []string{"envoy.example.com", "envoy.example.com:443"} },
			"tailnet.listener.allowedHosts", []string{"tailnet.listener.allowedHosts[1]"}},
		{"an empty listener cpu", func(a *A) { listener(a).Cpu = str("") }, "tailnet.listener.cpu", []string{"tailnet.listener.cpu is empty; leave it unset for 500m"}},
		{"a listener cpu that is no quantity", func(a *A) { listener(a).Cpu = str("half") }, "tailnet.listener.cpu", []string{"not a Kubernetes quantity"}},
		{"a listener cpu below Autopilot's floor for the listener pod's shape", func(a *A) { listener(a).Cpu = str("100m") }, "tailnet.listener.cpu",
			[]string{`tailnet.listener.cpu "100m" must be at least 250m: the listener pod would request less than 250m`,
				"neither pod anti-affinity nor the safe-to-evict annotation"}},
		{"an empty listener memory", func(a *A) { listener(a).Memory = str("") }, "tailnet.listener.memory",
			[]string{"tailnet.listener.memory is empty; leave it unset for 1Gi"}},
		{"a listener memory that is no quantity", func(a *A) { listener(a).Memory = str("1 GB") }, "tailnet.listener.memory", []string{"not a Kubernetes quantity"}},
		{"a listener memory too small for the listener pod's CPU", func(a *A) { listener(a).Cpu = str("4"); listener(a).Memory = str("1Gi") }, "tailnet.listener.memory",
			[]string{"the listener pod must hold between 1 and 6.5 GiB of memory per CPU"}},

		{"a listener in both places", func(a *A) {
			a.Listener = &gcp.ClusteredHubListenerArgs{Image: listenerImage, NKey: keyListener, SeedSecretName: "s", SeedSecretKey: "k"}
		},
			"listener", []string{"listener and tailnet.listener: the hub runs one session listener"}},
		{"a listener without tailnet and with no machine id", func(a *A) { standaloneListener(a).MachineID = nil }, "listener.machineId",
			[]string{"listener.machineId is required without tailnet"}},
		{"a listener without tailnet and with no client namespace", func(a *A) { standaloneListener(a).ClientNamespaces = nil }, "listener.clientNamespaces",
			[]string{"listener.clientNamespaces: at least one namespace is required without tailnet", "nothing could reach it"}},
		{"a listener client namespace with an uppercase letter", func(a *A) { standaloneListener(a).ClientNamespaces = []string{"Legion"} }, "listener.clientNamespaces",
			[]string{`listener.clientNamespaces[0] "Legion" must be a DNS label`}},
		{"a repeated tailnet listener client namespace", func(a *A) { listener(a).ClientNamespaces = []string{"legion", "legion"} }, "tailnet.listener.clientNamespaces",
			[]string{`tailnet.listener.clientNamespaces[1] "legion" repeats tailnet.listener.clientNamespaces[0]`}},
		{"a listener image without a digest, outside the tailnet entry", func(a *A) { ownListener(a).Image = "example.invalid/envoy:latest" }, "listener.image",
			[]string{`listener.image "example.invalid/envoy:latest" must be pinned by digest`}},
		{"no listener nkey, outside the tailnet entry", func(a *A) { ownListener(a).NKey = "" }, "listener.nkey", []string{"listener.nkey is required"}},
		{"a listener nkey that is no user key, outside the tailnet entry", func(a *A) { ownListener(a).NKey = "example-key" }, "listener", []string{`listener "envoy-hub"`}},
		{"a listener cpu below Autopilot's floor, outside the tailnet entry", func(a *A) { ownListener(a).Cpu = str("100m") }, "listener.cpu",
			[]string{`listener.cpu "100m" must be at least 250m`}},

		{"an own listener with no issuer", func(a *A) { ownListener(a).OidcIssuer = "" }, "listener.oidcIssuer",
			[]string{"listener.oidcIssuer is required because the listener is the hub's own listener input", "send as any session"}},
		{"an own listener with no audience", func(a *A) { ownListener(a).OidcAudience = "" }, "listener.oidcAudience",
			[]string{"listener.oidcAudience is required because the listener is the hub's own listener input"}},
		{"a listener without tailnet and with no account", func(a *A) { standaloneListener(a).OidcAccounts = nil }, "listener.oidcAccounts",
			[]string{"listener.oidcAccounts is required because the listener is the hub's own listener input"}},
		{"a tailnet listener with client namespaces and no token check", func(a *A) { listener(a).ClientNamespaces = []string{"legion"} },
			"tailnet.listener.oidcIssuer", []string{"tailnet.listener.oidcIssuer is required because tailnet.listener has clientNamespaces"}},
		{"a tailnet listener with no client namespace given an audience", func(a *A) { listener(a).OidcAudience = clusteredListenerAudience },
			"tailnet.listener.oidcAudience", []string{"tailnet.listener.oidcAudience is given on a tailnet.listener with no clientNamespaces", "declare the listener as listener"}},
		{"a tailnet listener with no client namespace given an account", func(a *A) { listener(a).OidcAccounts = []string{clusteredListenerAccount} },
			"tailnet.listener.oidcAccounts", []string{"tailnet.listener.oidcAccounts is given on a tailnet.listener with no clientNamespaces"}},
		{"allowed hosts on a listener that requires a credential", func(a *A) { ownListener(a).AllowedHosts = []string{"envoy.example.com"} }, "listener.allowedHosts",
			[]string{"listener.allowedHosts is given on a listener that requires a credential", "reads no ENVOY_ALLOWED_HOSTS"}},
		{"an http issuer", func(a *A) { ownListener(a).OidcIssuer = "http://issuer.example.com" }, "listener.oidcIssuer",
			[]string{`listener.oidcIssuer "http://issuer.example.com" must be an https URL`}},
		{"an issuer with a query", func(a *A) { ownListener(a).OidcIssuer = clusteredListenerIssuer + "?x=1" }, "listener.oidcIssuer",
			[]string{"must be an https URL with a host and no user, query or fragment"}},
		{"an issuer with an empty query", func(a *A) { ownListener(a).OidcIssuer = clusteredListenerIssuer + "?" }, "listener.oidcIssuer",
			[]string{`must be an https URL with a host and no user, query or fragment`}},
		{"an issuer with an empty fragment", func(a *A) {
			l := withCredential(listener(a))
			l.ClientNamespaces = []string{"legion"}
			l.OidcIssuer = clusteredListenerIssuer + "#"
		}, "tailnet.listener.oidcIssuer",
			[]string{`tailnet.listener.oidcIssuer "` + clusteredListenerIssuer + `#" must be an https URL with a host and no user, query or fragment`}},
		{"an issuer with no host", func(a *A) { ownListener(a).OidcIssuer = "https:///v1" }, "listener.oidcIssuer", []string{"must be an https URL with a host"}},
		{"an audience with a space", func(a *A) { ownListener(a).OidcAudience = "envoy hub" }, "listener.oidcAudience",
			[]string{`listener.oidcAudience "envoy hub" holds whitespace or a control character`}},
		{"an account that is no ServiceAccount subject", func(a *A) { ownListener(a).OidcAccounts = []string{"legion:legion-worker"} }, "listener.oidcAccounts",
			[]string{`listener.oidcAccounts[0] "legion:legion-worker" must be system:serviceaccount:<namespace>:<name>`}},
		{"an account with a third part", func(a *A) {
			ownListener(a).OidcAccounts = []string{clusteredListenerAccount, "system:serviceaccount:legion:worker:extra"}
		}, "listener.oidcAccounts", []string{`listener.oidcAccounts[1] "system:serviceaccount:legion:worker:extra" must be`}},
		{"a repeated account", func(a *A) { ownListener(a).OidcAccounts = []string{clusteredListenerAccount, clusteredListenerAccount} }, "listener.oidcAccounts",
			[]string{`listener.oidcAccounts[1] "` + clusteredListenerAccount + `" repeats listener.oidcAccounts[0]`}},

		{"no users and no tailnet", func(a *A) { withoutTailnet(a).Users = nil }, "users", []string{"at least one user is required"}},
		{"a user with no nkey", func(a *A) { a.Users[1].NKey = "" }, "users", []string{"users[1]: nkey is required"}},
		{"a user naming no grant", func(a *A) { a.Users[1].Permissions = nil }, "users", []string{"users[1]: name machineId"}},
		{"a user naming both a machine id and clickHouse", func(a *A) { a.Users[0].ClickHouse = true }, "users",
			[]string{"users[0]: machineId and clickHouse are both set; name one"}},
		{"a user naming both a listener machine id and clickHouse", func(a *A) { a.Users[3].ClickHouse = true }, "users",
			[]string{"users[3]: listenerMachineId and clickHouse are both set; name one"}},
		{"a user naming both Dispatch and clickHouse", func(a *A) { a.Users[2].ClickHouse = true }, "users",
			[]string{"users[2]: dispatchMachineId and clickHouse are both set; name one"}},
		{"a user naming both daemon and clickHouse", func(a *A) {
			a.Users[0].MachineID, a.Users[0].Daemon, a.Users[0].ClickHouse = nil, true, true
		}, "users", []string{"users[0]: daemon and clickHouse are both set; name one"}},
		{"a user naming both clickHouse and permissions", func(a *A) { a.Users[1].ClickHouse = true }, "users",
			[]string{"users[1]: clickHouse and permissions are both set; name one"}},
		{"a user's machine id holding the escape character", func(a *A) { a.Users[0].MachineID = str("a%2Fb") }, "users[0].machineId", []string{"users[0].machineId holds '%'"}},
		{"githubWebhook beside a machine id", func(a *A) { a.Users[0].GitHubWebhook = true }, "users[0].githubWebhook",
			[]string{"users[0].githubWebhook is set beside machineId"}},
		{"a session user with no nkey", func(a *A) { a.SessionUser.NKey = "" }, "sessionUser", []string{"sessionUser.nkey is required"}},
		{"a session user named as a user", func(a *A) { a.SessionUser.Name = "example-host-a" }, "sessionUser", []string{"name repeats users[0]"}},
		{"a user named after the listener's machine id", func(a *A) { a.Users[1].Name = "envoy-hub" }, "tailnet.listener",
			[]string{`listener "envoy-hub": name repeats users[1]`}},
	})
}

type clusteredSeedRow struct {
	name, path, input string
	edit              func(a *gcp.ClusteredNatsHubArgs, seed string)
}

func clusteredSeedRows() []clusteredSeedRow {
	type A = gcp.ClusteredNatsHubArgs
	str := pulumi.StringRef
	digest := "@sha256:" + strings.Repeat("0", 64)
	return []clusteredSeedRow{
		{"protected projects", "protectedConsumers.projects[0]", "protectedConsumers.projects", func(a *A, s string) {
			a.ProtectedConsumers = &gcp.ProtectedConsumersArgs{Projects: []string{s}, ListenerMachineIDs: []string{"envoy-hub"}}
		}},
		{"protected machine ids", "protectedConsumers.listenerMachineIds[0]", "protectedConsumers.listenerMachineIds", func(a *A, s string) {
			a.ProtectedConsumers = &gcp.ProtectedConsumersArgs{Projects: []string{"INFRA"}, ListenerMachineIDs: []string{strings.ToLower(s)}}
		}},
		{"namespace", "namespace", "namespace", func(a *A, s string) { a.Namespace = s }},
		{"name", "name", "name", func(a *A, s string) { a.Name = strings.ToLower(s) }},
		{"serviceName", "serviceName", "serviceName", func(a *A, s string) { a.ServiceName = "nats-" + s }},
		{"natsImage", "natsImage", "natsImage", func(a *A, s string) { a.NatsImage = "example.invalid/" + s + digest }},
		{"reloaderImage", "reloaderImage", "reloaderImage", func(a *A, s string) { a.ReloaderImage = "example.invalid/" + strings.ToLower(s) + digest }},
		{"exporterImage", "exporterImage", "exporterImage", func(a *A, s string) { a.ExporterImage = "example.invalid/" + splitSeed(s, ".") + digest }},
		{"storageClassName", "storageClassName", "storageClassName", func(a *A, s string) { a.StorageClassName = str(strings.ToLower(s)) }},
		{"natsCpu", "natsCpu", "natsCpu", func(a *A, s string) { a.NatsCpu = str(s) }},
		{"natsMemory", "natsMemory", "natsMemory", func(a *A, s string) { a.NatsMemory = str(s + "Gi") }},
		{"priorityClassName", "priorityClassName", "priorityClassName", func(a *A, s string) { a.PriorityClassName = str("envoy-" + strings.ToLower(s)) }},
		{"natsComputeClassName", "natsComputeClassName", "natsComputeClassName", func(a *A, s string) { a.NatsComputeClassName = str(strings.ToLower(s)) }},
		{"notificationsRetention", "notificationsRetention", "notificationsRetention", func(a *A, s string) { a.NotificationsRetention = str("interest-" + s) }},
		{"clientNamespaces", "clientNamespaces[1]", "clientNamespaces", func(a *A, s string) { a.ClientNamespaces[1] = strings.ToLower(s) }},
		{"monitorNamespaces", "monitorNamespaces[0]", "monitorNamespaces", func(a *A, s string) { a.MonitorNamespaces = []string{splitSeed(s, "-")} }},
		{"metricsNamespaces", "metricsNamespaces[0]", "metricsNamespaces", func(a *A, s string) { a.MetricsNamespaces = []string{s} }},
		{"privateProjectsDaemon", "privateProjectsDaemon", "privateProjectsDaemon", func(a *A, s string) { a.PrivateProjectsDaemon = s }},
		{"accountLayout", "accountLayout", "accountLayout", func(a *A, s string) { a.AccountLayout = s }},
		{"accountLayoutEdgeMachines", "accountLayoutEdgeMachines[0]", "accountLayoutEdgeMachines", func(a *A, s string) {
			a.AccountLayoutEdgeMachines = []string{s}
		}},
		{"staticPublishDeny", "staticPublishDeny[0]", "staticPublishDeny", func(a *A, s string) { a.StaticPublishDeny = []string{s} }},
		{"websocket.hostname", "websocket.hostname", "websocket.hostname", func(a *A, s string) {
			a.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: s, TLSSecretName: "nats-websocket-tls"}
		}},
		{"websocket.tlsSecretName", "websocket.tlsSecretName", "websocket.tlsSecretName", func(a *A, s string) {
			a.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: s}
		}},
		{"a user's machine id", "users[0].machineId", "users[0].machineId", func(a *A, s string) { a.Users[0].MachineID = str("host-" + s) }},
		{"a user's Dispatch machine id", "users[2].dispatchMachineId", "users[2].dispatchMachineId", func(a *A, s string) {
			a.Users[2].DispatchMachineID = str(splitSeed(s, " "))
		}},
		{"tailnet.serviceName", "tailnet.serviceName", "tailnet.serviceName", func(a *A, s string) { a.Tailnet.ServiceName = strings.ToLower(s) }},
		{"tailnet.tailnetDnsName", "tailnet.tailnetDnsName", "tailnet.tailnetDnsName", func(a *A, s string) {
			a.Tailnet.TailnetDnsName = strings.ToLower(s) + ".ts.net"
		}},
		{"tailnet.tags", "tailnet.tags[0]", "tailnet.tags", func(a *A, s string) { a.Tailnet.Tags = []string{"tag:" + s} }},
		{"tailnet.tailscaleImage", "tailnet.tailscaleImage", "tailnet.tailscaleImage", func(a *A, s string) { a.Tailnet.TailscaleImage = "example.invalid/" + s + digest }},
		{"tailnetIdentity.clientId", "tailnetIdentity.clientId", "tailnetIdentity.clientId", func(a *A, s string) {
			useClusteredTailnetIdentity(a).ClientID = s
		}},
		{"tailnetIdentity.audience", "tailnetIdentity.audience", "tailnetIdentity.audience", func(a *A, s string) {
			useClusteredTailnetIdentity(a).Audience = s
		}},
		{"tailnetIdentity.googleServiceAccount", "tailnetIdentity.googleServiceAccount", "tailnetIdentity.googleServiceAccount", func(a *A, s string) {
			useClusteredTailnetIdentity(a).GoogleServiceAccount = s
		}},
		{"tailnet.listener.image", "tailnet.listener.image", "tailnet.listener.image", func(a *A, s string) { listener(a).Image = "example.invalid/" + s + digest }},
		{"tailnet.listener.machineId", "tailnet.listener.machineId", "tailnet.listener.machineId", func(a *A, s string) { listener(a).MachineID = str(s) }},
		{"tailnet.listener.seedSecretName", "tailnet.listener.seedSecretName", "tailnet.listener.seedSecretName", func(a *A, s string) {
			listener(a).SeedSecretName = strings.ToLower(s)
		}},
		{"tailnet.listener.seedSecretKey", "tailnet.listener.seedSecretKey", "tailnet.listener.seedSecretKey", func(a *A, s string) { listener(a).SeedSecretKey = s }},
		{"tailnet.listener.natsAudience", "tailnet.listener.natsAudience", "tailnet.listener.natsAudience", func(a *A, s string) {
			listener(a).NatsAudience = splitSeed(s, "-")
		}},
		{"tailnet.listener.allowedHosts", "tailnet.listener.allowedHosts[0]", "tailnet.listener.allowedHosts", func(a *A, s string) {
			listener(a).AllowedHosts = []string{strings.ToLower(s) + ".example.com"}
		}},
		{"tailnet.listener.cpu", "tailnet.listener.cpu", "tailnet.listener.cpu", func(a *A, s string) { listener(a).Cpu = str(s) }},
		{"tailnet.listener.memory", "tailnet.listener.memory", "tailnet.listener.memory", func(a *A, s string) { listener(a).Memory = str(s) }},
		{"tailnet.listener.clientNamespaces", "tailnet.listener.clientNamespaces[0]", "tailnet.listener.clientNamespaces", func(a *A, s string) {
			listener(a).ClientNamespaces = []string{strings.ToLower(s)}
		}},
		{"tailnet.listener.oidcIssuer", "tailnet.listener.oidcIssuer", "tailnet.listener.oidcIssuer", func(a *A, s string) {
			listener(a).OidcIssuer = "https://" + strings.ToLower(s) + ".example.com"
		}},
		{"tailnet.listener.oidcAudience", "tailnet.listener.oidcAudience", "tailnet.listener.oidcAudience", func(a *A, s string) { listener(a).OidcAudience = s }},
		{"tailnet.listener.oidcAccounts", "tailnet.listener.oidcAccounts[0]", "tailnet.listener.oidcAccounts", func(a *A, s string) {
			listener(a).OidcAccounts = []string{"system:serviceaccount:legion:" + strings.ToLower(s)}
		}},
		{"tailnet.listener.consumerNames", "tailnet.listener.consumerNames", "tailnet.listener.consumerNames", func(a *A, s string) { listener(a).ConsumerNames = "fresh-" + s }},
		{"tailnet.listener.roleFront", "tailnet.listener.roleFront", "tailnet.listener.roleFront", func(a *A, s string) { listener(a).RoleFront = s }},
		{"tailnet.listener.roleGroup", "tailnet.listener.roleGroup", "tailnet.listener.roleGroup", func(a *A, s string) {
			listener(a).RoleGroup = strings.ToLower(s) + "-{role}@example.com"
		}},
		{"tailnet.listener.rolePrincipalPrefix", "tailnet.listener.rolePrincipalPrefix", "tailnet.listener.rolePrincipalPrefix", func(a *A, s string) {
			listener(a).RolePrincipalPrefix = strings.ToLower(s)
		}},
		{"tailnet.listener.roleFrontNamespace", "tailnet.listener.roleFrontNamespace", "tailnet.listener.roleFrontNamespace", func(a *A, s string) {
			listener(a).RoleFrontNamespace = strings.ToLower(s)
		}},
		{"tailnet.listener.roleFrontPods", "tailnet.listener.roleFrontPods", "tailnet.listener.roleFrontPods", func(a *A, s string) {
			listener(a).RoleFrontPods = map[string]string{"app": s}
		}},
		{"listener.image", "listener.image", "listener.image", func(a *A, s string) { ownListener(a).Image = "example.invalid/" + s + digest }},
		{"listener.machineId", "listener.machineId", "listener.machineId", func(a *A, s string) { ownListener(a).MachineID = str(s) }},
		{"listener.seedSecretName", "listener.seedSecretName", "listener.seedSecretName", func(a *A, s string) { ownListener(a).SeedSecretName = strings.ToLower(s) }},
		{"listener.seedSecretKey", "listener.seedSecretKey", "listener.seedSecretKey", func(a *A, s string) { ownListener(a).SeedSecretKey = s }},
		{"listener.natsAudience", "listener.natsAudience", "listener.natsAudience", func(a *A, s string) { ownListener(a).NatsAudience = splitSeed(s, "-") }},
		{"listener.clientNamespaces", "listener.clientNamespaces[0]", "listener.clientNamespaces", func(a *A, s string) {
			ownListener(a).ClientNamespaces = []string{splitSeed(strings.ToLower(s), "-")}
		}},
		{"listener.allowedHosts", "listener.allowedHosts[0]", "listener.allowedHosts", func(a *A, s string) {
			ownListener(a).AllowedHosts = []string{strings.ToLower(s) + ".example.com"}
		}},
		{"listener.cpu", "listener.cpu", "listener.cpu", func(a *A, s string) { ownListener(a).Cpu = str(s) }},
		{"listener.memory", "listener.memory", "listener.memory", func(a *A, s string) { ownListener(a).Memory = str(s) }},
		{"listener.oidcIssuer", "listener.oidcIssuer", "listener.oidcIssuer", func(a *A, s string) {
			ownListener(a).OidcIssuer = "https://" + strings.ToLower(s) + ".example.com"
		}},
		{"listener.oidcAudience", "listener.oidcAudience", "listener.oidcAudience", func(a *A, s string) { ownListener(a).OidcAudience = s }},
		{"listener.oidcAccounts", "listener.oidcAccounts[0]", "listener.oidcAccounts", func(a *A, s string) {
			ownListener(a).OidcAccounts = []string{"system:serviceaccount:legion:" + strings.ToLower(s)}
		}},
		{"listener.consumerNames", "listener.consumerNames", "listener.consumerNames", func(a *A, s string) { ownListener(a).ConsumerNames = strings.ToLower(s) }},
		{"listener.roleFront", "listener.roleFront", "listener.roleFront", func(a *A, s string) { ownListener(a).RoleFront = s }},
		{"listener.roleGroup", "listener.roleGroup", "listener.roleGroup", func(a *A, s string) { ownListener(a).RoleGroup = strings.ToLower(s) + "-{role}@example.com" }},
		{"listener.rolePrincipalPrefix", "listener.rolePrincipalPrefix", "listener.rolePrincipalPrefix", func(a *A, s string) {
			ownListener(a).RolePrincipalPrefix = strings.ToLower(s)
		}},
		{"listener.roleFrontNamespace", "listener.roleFrontNamespace", "listener.roleFrontNamespace", func(a *A, s string) {
			ownListener(a).RoleFrontNamespace = splitSeed(strings.ToLower(s), "-")
		}},
		{"listener.roleFrontPods", "listener.roleFrontPods", "listener.roleFrontPods", func(a *A, s string) {
			ownListener(a).RoleFrontPods = map[string]string{strings.ToLower(s): "front"}
		}},
		{"authCallout.issuer", "authCallout.issuer", "authCallout.issuer", func(a *A, s string) { a.AuthCallout = authCallout(); a.AuthCallout.Issuer = s }},
		{"authCallout.xkey", "authCallout.xkey", "authCallout.xkey", func(a *A, s string) { a.AuthCallout = authCallout(); a.AuthCallout.XKey = strings.ToLower(s) }},
		{"authCallout.serviceUser", "authCallout.serviceUser", "authCallout.serviceUser", func(a *A, s string) {
			a.AuthCallout = authCallout()
			a.AuthCallout.ServiceUser = splitSeed(s, "-")
		}},
		{"routeAuthorization.secretName", "routeAuthorization.secretName", "routeAuthorization.secretName", func(a *A, s string) {
			a.RouteAuthorization = routeAuthorization("env")
			a.RouteAuthorization.SecretName = strings.ToLower(s)
		}},
		{"routeAuthorization.secretKey", "routeAuthorization.secretKey", "routeAuthorization.secretKey", func(a *A, s string) {
			a.RouteAuthorization = routeAuthorization("env")
			a.RouteAuthorization.SecretKey = s
		}},
		{"routeAuthorization.stage", "routeAuthorization.stage", "routeAuthorization.stage", func(a *A, s string) {
			a.RouteAuthorization = routeAuthorization("env")
			a.RouteAuthorization.Stage = s
		}},
		{"a user's name", "users", "users", func(a *A, s string) { a.Users[1].Name = s }},
		{"a user's nkey", "users", "users", func(a *A, s string) { a.Users[1].NKey = s }},
		{"the session user's name", "sessionUser", "sessionUser", func(a *A, s string) { a.SessionUser.Name = strings.ToLower(s) }},
		{"the session user's nkey", "sessionUser", "sessionUser", func(a *A, s string) { a.SessionUser.NKey = s }},
		{"tailnet.listener.nkey", "tailnet.listener", "tailnet.listener", func(a *A, s string) { listener(a).NKey = s }},
		{"listener.nkey", "listener", "listener", func(a *A, s string) { ownListener(a).NKey = s }},
	}
}

func TestClusteredNatsHubRefusesASeedInAnyPlainInput(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range clusteredSeedRows() {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			row.edit(args, seed)
			_, err := gcp.ResolveClusteredNatsHub(args)
			if !slices.Contains([]string{"users", "sessionUser", "tailnet.listener", "listener"}, row.input) {
				require.EqualError(t, err, row.path+" holds an nkey seed (not echoed)")
			}
			requireInputError(t, err, row.input)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
		})
	}
}
