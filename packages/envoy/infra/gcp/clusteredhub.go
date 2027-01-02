package gcp

import (
	"fmt"
	"math"
	"math/big"
	"net"
	"regexp"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

const clusteredHubType = "envoy-infra:gcp:ClusteredNatsHub"

const (
	maxClusteredHubNameBytes = 43

	clusteredHubServers = 3

	defaultClusteredHubDiskSizeGb      = 10
	defaultClusteredHubNatsCPU         = "1"
	defaultClusteredHubNatsMemoryGi    = 2
	defaultClusteredHubTailnetReplicas = 2
	minClusteredHubTailnetReplicas     = 2
	defaultClusteredHubListenerCPU     = "500m"
	defaultClusteredHubListenerMemory  = "1Gi"

	clusteredHubPulumiVersion = "3.217.0"

	clusteredHubReloaderCPU    = "50m"
	clusteredHubReloaderMemory = "64Mi"
	clusteredHubExporterCPU    = "50m"
	clusteredHubExporterMemory = "128Mi"
)

// clusteredHubMessageIDBytes, clusteredHubShortMessageIDBytes and clusteredHubSubjectEntryBytes are
// the largest heap rise, on any one of three nats-server 2.15.4 servers, for each retained message
// id of 127 bytes, for each one of clusteredHubShortMessageID bytes, and for each subject-index
// entry, so the floor bounds every count they were read at. No longer id was measured: the 137 bytes
// of ENVOY_CI_COPIES' ids take a little more than the cost they count at.
var (
	clusteredHubMeanMessageBytes    = big.NewRat(1682300, 809)
	clusteredHubMessageIDBytes      = big.NewRat(539932264, 2064165)
	clusteredHubShortMessageIDBytes = big.NewRat(343525786, 2064165)
	clusteredHubSubjectEntryBytes   = big.NewRat(512179135, 1600000)
	clusteredHubRaftHeadroom        = big.NewRat(1, 10)
	clusteredHubServerMemory        = new(big.Rat).SetInt64(48 << 30)
)

const clusteredHubShortMessageID = 36

// clusteredHubResidentFraction is the part of natsMemory that the resident memory of a hub with
// streamMaxBytes or maxFileStoreGb may take, and clusteredHubNonHeapMemory the most of it measured
// outside nats-server 2.15.4's heap, at 32 GiB, so its GOMEMLIMIT is the first less the second.
// clusteredHubGoMemLimitFraction is the GOMEMLIMIT of a hub with neither input.
var (
	clusteredHubIdleMemory         = new(big.Rat).SetInt64(38486016)
	clusteredHubGoMemLimitFraction = big.NewRat(4, 5)
	clusteredHubResidentFraction   = big.NewRat(7, 10)
	clusteredHubNonHeapMemory      = new(big.Rat).SetInt64(2271 << 20)
)

var dns1035LabelRule = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)

func defaultClusteredHubMetricsNamespaces() []string {
	return []string{"gmp-system", "gke-gmp-system"}
}

func clusteredHubSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "nats",
	}
}

// ClusteredNatsHubArgs are the inputs of gcp:ClusteredNatsHub.
//
// Kubeconfig and GkeCluster each name the cluster the hub's Kubernetes providers reach; set exactly
// one. Kubeconfig is a secret input, and the providers take it as a secret however the caller gave
// it. GkeCluster is the GKE cluster's endpoint, CA certificate and name: the hub checks each value
// and renders from them the kubeconfig whose user runs gke-gcloud-auth-plugin, which holds no
// credential, and the providers take that kubeconfig plain, also where the CA certificate came as a
// secret, so a preview can read the namespace of each object through its provider.
//
// Give GkeCluster as an object of three values, each of which may be an output of another resource.
// GkeCluster as one output of another resource fails before the hub builds anything, with "expected
// destination type to implement pulumi.Input", as the hub's other object inputs do. A move from
// Kubeconfig to GkeCluster replaces no object of the hub only where the old kubeconfig's current
// cluster entry equals the one GkeCluster renders after parsing: the same server, the same decoded
// CA certificate bytes, and the same value for every other field, such as proxy-url or
// disable-compression, since the Kubernetes provider compares that whole parsed entry. Where it
// differs, or a GkeCluster value is unknown in the preview, the provider plans to replace every
// object of the hub; read the preview first.
//
// ReloaderImage needs /bin/sh, as each release of NATS's own reloader image has: the pods' first
// container runs on it too, and chooses the file that the server starts with (docs/nats-hub.md,
// "Closing the servers while lost stores are copied back").
//
// StreamsOperatorMade says that the operator and the topology Job make the hub's streams: true
// renders ENVOY_STREAMS_OPERATOR_MADE=1 on the session listener, whose start then reads its streams
// and makes none, and beside AuthCallout it narrows the static users
// (core.Authorization.StreamsOperatorMade). It is refused with neither a session listener nor
// AuthCallout, where nothing takes it. Unset or false, the render is as if the input did not exist.
//
// SyncAlways sets JetStream's sync_interval to always on every server, so an acknowledged write to a
// store of three copies is on disk on two servers. No nats-server build released so far may have it
// on where the hub has more than one server (docs/nats-hub.md, "Synced writes"). Unset or false, the
// render is as if the input did not exist. Either change rolls the pods.
//
// AccountLayout is the account layout step the hub's auth.conf declares, as natslayout.ParseStep
// reads it: unset or "", the single-account text with no step tag; first-hold or containment,
// that step's accounts block, its callout account and its server tag, which need AuthCallout; native,
// the same for servers that start with it, whose one user is the auth service's. Any other value is
// refused. With a step, auth.conf stands in an immutable ConfigMap of its own whose
// name holds its hash, and nats.conf in the pod template, so each change of either rolls the pods
// and no server reloads it. A hub has a step from its first start or never: a deploy that gives one to
// a hub that runs without, or takes it from one that runs with it, is refused, in the preview too.
// An auth.conf with a step or a LoginLevel also names itself to the
// servers, by natslayout.FileEntryKey; without a step that entry rolls no pod. A step is refused beside
// Listener and Tailnet, in the preview too: the hub's own session listener starts with the servers, so
// before a deploy can compare their accounts with the file (docs/nats-hub.md, "The comparison in a
// deploy"). Websocket needs neither.
// TopologySet is the set of servers that this hub is, as the --set of its topology runs: today, native or one.
// Unset, it is one. With StreamMaxBytes or MaxFileStoreGb, the rows of that set alone size the hub.
// AccountLayoutEdgeMachines are the machine ids of the edge listeners whose inbox prefixes the
// step's delivery exports name; refused without AccountLayout.
//
// HeldRender is the held render (core.Authorization.Held): the static writers with no stop path,
// the session user, each daemon user and each permissions user whose publish allow overlaps the
// JetStream API or the acknowledgements, hold their held grants for a hold's length. Unset or
// false, it is the release render, which gives each such grant back. Either change rolls the pods,
// since only the held render's pod template carries core.HeldRenderAnnotation.
//
// PrivateProjectsDaemon names the one user, beside AuthCallout's, that PrivateProjects takes
// (core.Authorization.PrivateProjectsDaemon): the login that daemons share until its key is gone. It
// is refused without PrivateProjects, and with a user that has more rights than a daemon.
//
// LoginLevel is the login level of the hub (core.Authorization.LoginLevel): only an auth service that
// offers this level answers a sign-in. It needs AuthCallout, and a level that this release has no
// record of is refused. Unset, auth.conf names no level, and every auth service answers. A change
// rolls the pods, since a server takes a level only when it starts. Lower a hub that has had a level
// to 0, never to unset, except to take its first raise back (infra/docs/nats-hub.md, "The login level").
//
// LoginJudge lets a second program that holds the login user's key see each sign-in, in a queue of its own,
// while the auth service answers (core.Authorization.LoginJudge). It needs AuthCallout. Unset or false, the
// render is as if the input did not exist. Either change rolls the pods. On a hub without a LoginLevel, first
// see that the auth service listens in the queue envoy-auth: no other answers a sign-in from then on
// (infra/docs/nats-hub.md, "The judge's queue").
type ClusteredNatsHubArgs struct {
	Kubeconfig                pulumi.StringInput                  `pulumi:"kubeconfig,optional" provider:"secret"`
	GkeCluster                *ClusteredHubGkeClusterArgs         `pulumi:"gkeCluster,optional"`
	Namespace                 string                              `pulumi:"namespace"`
	Name                      string                              `pulumi:"name"`
	ServiceName               string                              `pulumi:"serviceName"`
	NatsImage                 string                              `pulumi:"natsImage"`
	ReloaderImage             string                              `pulumi:"reloaderImage"`
	ExporterImage             string                              `pulumi:"exporterImage"`
	NatsReplicas              *int                                `pulumi:"natsReplicas,optional"`
	TopologySet               *string                             `pulumi:"topologySet,optional"`
	StreamMaxBytes            *int                                `pulumi:"streamMaxBytes,optional"`
	StreamsOperatorMade       *bool                               `pulumi:"streamsOperatorMade,optional"`
	NotificationsRetention    *string                             `pulumi:"notificationsRetention,optional"`
	MaxFileStoreGb            *int                                `pulumi:"maxFileStoreGb,optional"`
	SyncAlways                bool                                `pulumi:"syncAlways,optional"`
	DiskSizeGb                *int                                `pulumi:"diskSizeGb,optional"`
	StorageClassName          *string                             `pulumi:"storageClassName,optional"`
	NatsCpu                   *string                             `pulumi:"natsCpu,optional"`
	NatsMemory                *string                             `pulumi:"natsMemory,optional"`
	NatsComputeClassName      *string                             `pulumi:"natsComputeClassName,optional"`
	PriorityClassName         *string                             `pulumi:"priorityClassName,optional"`
	ClientNamespaces          []string                            `pulumi:"clientNamespaces"`
	MonitorNamespaces         []string                            `pulumi:"monitorNamespaces,optional"`
	MetricsNamespaces         []string                            `pulumi:"metricsNamespaces,optional"`
	Users                     []NATSUserArgs                      `pulumi:"users,optional"`
	SessionUser               *SessionUserArgs                    `pulumi:"sessionUser,optional"`
	AuthCallout               *nats.AuthCalloutArgs               `pulumi:"authCallout,optional"`
	Websocket                 *ClusteredHubWebsocketArgs          `pulumi:"websocket,optional"`
	PrivateProjects           bool                                `pulumi:"privateProjects,optional"`
	PrivateProjectsDaemon     string                              `pulumi:"privateProjectsDaemon,optional"`
	AccountLayout             string                              `pulumi:"accountLayout,optional"`
	AccountLayoutEdgeMachines []string                            `pulumi:"accountLayoutEdgeMachines,optional"`
	HeldRender                bool                                `pulumi:"heldRender,optional"`
	RouteAuthorization        *ClusteredHubRouteAuthorizationArgs `pulumi:"routeAuthorization,optional"`
	Listener                  *ClusteredHubListenerArgs           `pulumi:"listener,optional"`
	BucketProvisioning        *BucketProvisioningArgs             `pulumi:"bucketProvisioning,optional"`
	Tailnet                   *ClusteredHubTailnetArgs            `pulumi:"tailnet,optional"`
	TailnetAuthKey            pulumi.StringInput                  `pulumi:"tailnetAuthKey,optional" provider:"secret"`
	TailnetIdentity           *TailnetIdentityArgs                `pulumi:"tailnetIdentity,optional"`
	ProtectedConsumers        *ProtectedConsumersArgs             `pulumi:"protectedConsumers,optional"`

	StaticPublishDeny []string `pulumi:"staticPublishDeny,optional"`
	LoginLevel        *int     `pulumi:"loginLevel,optional"`
	LoginJudge        bool     `pulumi:"loginJudge,optional"`
}

type ClusteredHubWebsocketArgs struct {
	Hostname      string `pulumi:"hostname"`
	TLSSecretName string `pulumi:"tlsSecretName"`
}

func (w *ClusteredHubWebsocketArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubWebsocket")
}

type ClusteredHubTailnetArgs struct {
	ServiceName    string                    `pulumi:"serviceName"`
	TailnetDnsName string                    `pulumi:"tailnetDnsName"`
	Tags           []string                  `pulumi:"tags"`
	Replicas       *int                      `pulumi:"replicas,optional"`
	TailscaleImage string                    `pulumi:"tailscaleImage"`
	Listener       *ClusteredHubListenerArgs `pulumi:"listener,optional"`
}

func (t *ClusteredHubTailnetArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubTailnet")
}

type ClusteredHubListenerArgs struct {
	Image                   string   `pulumi:"image"`
	MachineID               *string  `pulumi:"machineId,optional"`
	NKey                    string   `pulumi:"nkey,optional"`
	SeedSecretName          string   `pulumi:"seedSecretName,optional"`
	SeedSecretKey           string   `pulumi:"seedSecretKey,optional"`
	NatsAudience            string   `pulumi:"natsAudience,optional"`
	ClientNamespaces        []string `pulumi:"clientNamespaces,optional"`
	AllowedHosts            []string `pulumi:"allowedHosts,optional"`
	OidcIssuer              string   `pulumi:"oidcIssuer,optional"`
	OidcAudience            string   `pulumi:"oidcAudience,optional"`
	OidcAccounts            []string `pulumi:"oidcAccounts,optional"`
	SenderMessagesPerMinute *int     `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int     `pulumi:"senderMessageBurst,optional"`
	Cpu                     *string  `pulumi:"cpu,optional"`
	Memory                  *string  `pulumi:"memory,optional"`
	ConsumerNames           string   `pulumi:"consumerNames,optional"`
	SourceCheck             bool     `pulumi:"sourceCheck,optional"`
	ReplaceUnderHold        bool     `pulumi:"replaceUnderHold,optional"`

	Alarms *ListenerAlarmsArgs `pulumi:"alarms,optional"`
}

func (l *ClusteredHubListenerArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubListener")
}

type ClusteredHubRouteAuthorizationArgs struct {
	SecretName string `pulumi:"secretName"`
	SecretKey  string `pulumi:"secretKey"`
	Stage      string `pulumi:"stage"`
}

func (r *ClusteredHubRouteAuthorizationArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubRouteAuthorization")
}

type ClusteredHubGkeClusterArgs struct {
	Endpoint             pulumi.StringInput `pulumi:"endpoint"`
	ClusterCaCertificate pulumi.StringInput `pulumi:"clusterCaCertificate"`
	Name                 pulumi.StringInput `pulumi:"name"`
}

func (g *ClusteredHubGkeClusterArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubGkeCluster")
}

type ClusteredNatsHub struct {
	pulumi.ResourceState
	ServiceUrl        pulumi.StringOutput    `pulumi:"serviceUrl"`
	PodSelector       pulumi.StringMapOutput `pulumi:"podSelector"`
	StatefulSetName   pulumi.StringOutput    `pulumi:"statefulSetName"`
	TailnetNatsUrl    pulumi.StringPtrOutput `pulumi:"tailnetNatsUrl"`
	TailnetEnvoyUrl   pulumi.StringPtrOutput `pulumi:"tailnetEnvoyUrl"`
	Accounts          pulumi.StringOutput    `pulumi:"accounts"`
	FileConfigMapName pulumi.StringOutput    `pulumi:"fileConfigMapName"`
	ChartValuesHash   pulumi.StringPtrOutput `pulumi:"chartValuesHash"`
}

type clusteredHubSettings struct {
	name, namespace, serviceName string
	serviceURL                   string
	images                       struct{ nats, reloader, exporter string }
	natsReplicas, streamMaxBytes int
	notificationsRetention       string
	syncAlways                   bool
	size                         clusteredHubSize
	storageClassName             string
	natsComputeClassName         string
	priorityClassName            string
	clientNamespaces             []string
	monitorNamespaces            []string
	metricsNamespaces            []string
	authConf                     string
	recoveryConfTemplate         string
	fileConfigMap                string
	chartValuesHash              string
	podAnnotations               map[string]string
	privateProjects              bool
	websocket                    *ClusteredHubWebsocketArgs
	route                        *clusteredHubRoute
	tailnet                      *clusteredHubTailnet
	listener                     *clusteredHubListener
	listenerAlarms               *ListenerAlarmsArgs
	bucketProvisioning           *BucketProvisioningArgs
}

type clusteredHubSize struct {
	diskSizeGb, maxFileStoreGb      int
	natsCPU, natsMemory, goMemLimit string
}

type clusteredHubRoute struct {
	secretName, secretKey string
	stage                 clusteredHubRouteStage
}

type clusteredHubTailnet struct {
	serviceName, tailnetDNSName string
	tags                        []string
	replicas                    int
	tailscaleImage              string
	identity                    *TailnetIdentityArgs
	natsURL, envoyURL           string
}

func clusteredHubSeededInput(args *ClusteredNatsHubArgs) (string, bool) {
	if args.Listener != nil {
		if input, ok := args.Listener.Alarms.seededInput("listener.alarms"); ok {
			return input, true
		}
	}
	if args.Tailnet != nil && args.Tailnet.Listener != nil {
		if input, ok := args.Tailnet.Listener.Alarms.seededInput("tailnet.listener.alarms"); ok {
			return input, true
		}
	}
	type field struct{ path, value string }
	fields := []field{
		{"namespace", args.Namespace}, {"name", args.Name}, {"serviceName", args.ServiceName},
		{"natsImage", args.NatsImage}, {"reloaderImage", args.ReloaderImage}, {"exporterImage", args.ExporterImage},
	}
	opt := func(path string, value *string) {
		if value != nil {
			fields = append(fields, field{path, *value})
		}
	}
	list := func(input string, values []string) {
		for i, value := range values {
			fields = append(fields, field{fmt.Sprintf("%s[%d]", input, i), value})
		}
	}
	opt("storageClassName", args.StorageClassName)
	opt("natsCpu", args.NatsCpu)
	opt("natsMemory", args.NatsMemory)
	opt("natsComputeClassName", args.NatsComputeClassName)
	opt("priorityClassName", args.PriorityClassName)
	opt("notificationsRetention", args.NotificationsRetention)
	list("clientNamespaces", args.ClientNamespaces)
	list("monitorNamespaces", args.MonitorNamespaces)
	list("metricsNamespaces", args.MetricsNamespaces)
	fields = append(fields, field{"privateProjectsDaemon", args.PrivateProjectsDaemon}, field{"accountLayout", args.AccountLayout})
	list("accountLayoutEdgeMachines", args.AccountLayoutEdgeMachines)
	list("staticPublishDeny", args.StaticPublishDeny)
	for i, u := range args.Users {
		for _, id := range userMachineIDs(u) {
			if id.value != nil {
				fields = append(fields, field{fmt.Sprintf("users[%d].%s", i, id.name), *id.value})
			}
		}
	}
	if w := args.Websocket; w != nil {
		fields = append(fields, field{"websocket.hostname", w.Hostname}, field{"websocket.tlsSecretName", w.TLSSecretName})
	}
	if r := args.RouteAuthorization; r != nil {
		fields = append(fields, field{"routeAuthorization.secretName", r.SecretName},
			field{"routeAuthorization.secretKey", r.SecretKey}, field{"routeAuthorization.stage", r.Stage})
	}
	listener := func(path string, l *ClusteredHubListenerArgs) {
		if l == nil {
			return
		}
		fields = append(fields, field{path + ".image", l.Image},
			field{path + ".seedSecretName", l.SeedSecretName}, field{path + ".seedSecretKey", l.SeedSecretKey},
			field{path + ".natsAudience", l.NatsAudience})
		opt(path+".machineId", l.MachineID)
		opt(path+".cpu", l.Cpu)
		opt(path+".memory", l.Memory)
		list(path+".clientNamespaces", l.ClientNamespaces)
		list(path+".allowedHosts", l.AllowedHosts)
		fields = append(fields, field{path + ".oidcIssuer", l.OidcIssuer}, field{path + ".oidcAudience", l.OidcAudience})
		list(path+".oidcAccounts", l.OidcAccounts)
		fields = append(fields, field{path + ".consumerNames", l.ConsumerNames})
	}
	listener("listener", args.Listener)
	if t := args.Tailnet; t != nil {
		fields = append(fields, field{"tailnet.serviceName", t.ServiceName}, field{"tailnet.tailnetDnsName", t.TailnetDnsName},
			field{"tailnet.tailscaleImage", t.TailscaleImage})
		list("tailnet.tags", t.Tags)
		listener("tailnet.listener", t.Listener)
	}
	for _, f := range tailnetIdentitySeedFields(args.TailnetIdentity) {
		fields = append(fields, f)
	}
	for _, f := range calloutSeedFields(args.AuthCallout) {
		fields = append(fields, f)
	}
	for _, f := range protectedConsumersSeedFields(args.ProtectedConsumers) {
		fields = append(fields, f)
	}
	for _, f := range fields {
		if bus.HoldsSeed(f.value) {
			return f.path, true
		}
	}
	return "", false
}

func refuseCluster(component string, kubeconfig pulumi.StringInput, g *ClusteredHubGkeClusterArgs) error {
	switch {
	case kubeconfig != nil && g != nil:
		return core.InputErrorf("gkeCluster", "kubeconfig and gkeCluster are both set: %s builds its own Kubernetes provider from one of them, so set one alone", component)
	case kubeconfig == nil && g == nil:
		return core.InputErrorf("kubeconfig", "kubeconfig or gkeCluster is required: %s builds its own Kubernetes provider from one of them", component)
	case g == nil:
		return nil
	}
	for _, in := range []struct {
		input string
		value pulumi.StringInput
	}{
		{"gkeCluster.endpoint", g.Endpoint}, {"gkeCluster.clusterCaCertificate", g.ClusterCaCertificate}, {"gkeCluster.name", g.Name},
	} {
		if in.value == nil {
			return core.InputErrorf(in.input, "%s is required with gkeCluster: %s renders its kubeconfig from the cluster's endpoint, CA certificate and name", in.input, component)
		}
	}
	return nil
}

func newClusteredHubSettings(args *ClusteredNatsHubArgs) (clusteredHubSettings, error) {
	if input, ok := clusteredHubSeededInput(args); ok {
		return clusteredHubSettings{}, core.InputErrorf(seedInput(input), "%w", core.SeedRefusal(input))
	}
	if err := refuseCluster("the hub", args.Kubeconfig, args.GkeCluster); err != nil {
		return clusteredHubSettings{}, err
	}
	if len(args.Name) > maxClusteredHubNameBytes || !dns1035LabelRule.MatchString(args.Name) {
		return clusteredHubSettings{}, core.InputErrorf("name", "name %q must be a DNS-1035 label of at most %d bytes, a letter first: the chart renders the Service <name>-headless and the component the Service <name>-listener, which Kubernetes holds to that shape, and <name>-listener must stay within the 52 bytes a StatefulSet's or Deployment's name may have",
			args.Name, maxClusteredHubNameBytes)
	}
	if !dnsLabel(args.Namespace) {
		return clusteredHubSettings{}, core.InputErrorf("namespace", "namespace %q must be a DNS label", args.Namespace)
	}
	if len(args.ServiceName) > 63 || !dns1035LabelRule.MatchString(args.ServiceName) {
		return clusteredHubSettings{}, core.InputErrorf("serviceName", "serviceName %q must be a DNS-1035 label, a Service's name: a letter first, at most 63 characters", args.ServiceName)
	}
	for _, image := range []struct{ input, ref string }{
		{"natsImage", args.NatsImage}, {"reloaderImage", args.ReloaderImage}, {"exporterImage", args.ExporterImage},
	} {
		if !imageRule.MatchString(image.ref) {
			return clusteredHubSettings{}, core.InputErrorf(image.input, "%s %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", image.input, image.ref)
		}
	}
	s := clusteredHubSettings{
		name:        args.Name,
		namespace:   args.Namespace,
		serviceName: args.ServiceName,
		serviceURL:  fmt.Sprintf("nats://%s:%d", clusterLocal(args.ServiceName, args.Namespace), natsPort),
	}
	s.images.nats, s.images.reloader, s.images.exporter = args.NatsImage, args.ReloaderImage, args.ExporterImage
	if w := args.Websocket; w != nil {
		if !dnsSubdomain(w.Hostname) || !strings.Contains(w.Hostname, ".") || net.ParseIP(w.Hostname) != nil {
			return clusteredHubSettings{}, core.InputErrorf("websocket.hostname", "websocket.hostname must be a DNS hostname, without a scheme or port")
		}
		if !dnsSubdomain(w.TLSSecretName) {
			return clusteredHubSettings{}, core.InputErrorf("websocket.tlsSecretName", "websocket.tlsSecretName must name a Kubernetes Secret")
		}
		if args.AuthCallout == nil {
			return clusteredHubSettings{}, core.InputErrorf("websocket", "websocket requires authCallout")
		}
		s.websocket = w
	}
	if args.NatsReplicas != nil {
		if *args.NatsReplicas < 1 || *args.NatsReplicas > clusteredHubServers {
			return clusteredHubSettings{}, core.InputErrorf("natsReplicas", "natsReplicas %d must be from 1 to %d: the hub runs %d servers, and JetStream keeps no more copies of a stream than it has servers; leave it unset for the listener's default",
				*args.NatsReplicas, clusteredHubServers, clusteredHubServers)
		}
		s.natsReplicas = *args.NatsReplicas
	}
	if args.StreamMaxBytes != nil {
		if *args.StreamMaxBytes < 1 {
			return clusteredHubSettings{}, core.InputErrorf("streamMaxBytes", "streamMaxBytes %d must be at least 1; leave it unset for the listener's default", *args.StreamMaxBytes)
		}
		s.streamMaxBytes = *args.StreamMaxBytes
	}
	if args.NotificationsRetention != nil {
		if err := core.CheckNotificationsRetention("notificationsRetention", *args.NotificationsRetention); err != nil {
			return clusteredHubSettings{}, err
		}
		s.notificationsRetention = *args.NotificationsRetention
	}
	s.syncAlways = args.SyncAlways
	var err error
	if s.size, err = hubSizing(args); err != nil {
		return clusteredHubSettings{}, err
	}
	if args.StorageClassName != nil {
		if !dnsSubdomain(*args.StorageClassName) {
			return clusteredHubSettings{}, core.InputErrorf("storageClassName", "storageClassName %q must be a DNS subdomain, the shape of a StorageClass's name; leave it unset for the cluster's default class", *args.StorageClassName)
		}
		s.storageClassName = *args.StorageClassName
	}
	if class := args.NatsComputeClassName; class != nil {
		if !dnsSubdomain(*class) || len(*class) > 63 {
			return clusteredHubSettings{}, core.InputErrorf("natsComputeClassName", "natsComputeClassName %q must be a DNS subdomain of at most 63 characters, the shape of a ComputeClass's name in a node label; leave it unset for the cluster's default nodes", *class)
		}
		s.natsComputeClassName = *class
	}
	if s.priorityClassName, err = podPriorityClass("priorityClassName", args.PriorityClassName); err != nil {
		return clusteredHubSettings{}, err
	}
	if len(args.ClientNamespaces) == 0 {
		return clusteredHubSettings{}, core.InputErrorf("clientNamespaces", "clientNamespaces: at least one namespace is required, or no client reaches NATS")
	}
	s.metricsNamespaces = defaultClusteredHubMetricsNamespaces()
	if len(args.MetricsNamespaces) > 0 {
		s.metricsNamespaces = args.MetricsNamespaces
	}
	s.clientNamespaces, s.monitorNamespaces = args.ClientNamespaces, args.MonitorNamespaces
	for _, list := range []struct {
		input      string
		namespaces []string
	}{
		{"clientNamespaces", s.clientNamespaces}, {"monitorNamespaces", s.monitorNamespaces}, {"metricsNamespaces", s.metricsNamespaces},
	} {
		if err := checkNamespaces(list.input, list.namespaces); err != nil {
			return clusteredHubSettings{}, err
		}
	}
	if args.PrivateProjects && len(s.monitorNamespaces) > 0 {
		return clusteredHubSettings{}, monitorBesidePrivateProjects(s.monitorNamespaces)
	}
	s.privateProjects = args.PrivateProjects
	if s.route, err = newClusteredHubRoute(args.RouteAuthorization, s.namespace); err != nil {
		return clusteredHubSettings{}, err
	}
	listenerArgs, listenerPath, err := clusteredHubListenerArgs(args)
	if err != nil {
		return clusteredHubSettings{}, err
	}
	if listenerArgs != nil {
		if err := listenerArgs.Alarms.check(listenerPath + ".alarms"); err != nil {
			return clusteredHubSettings{}, err
		}
		s.listenerAlarms = listenerArgs.Alarms
	}
	if s.tailnet, err = newClusteredHubTailnet(args); err != nil {
		return clusteredHubSettings{}, err
	}
	var listener *listenerUser
	if s.listener, listener, err = newClusteredHubListenerSettings(args, listenerArgs, listenerPath, s); err != nil {
		return clusteredHubSettings{}, err
	}
	if err := validateBucketProvisioning(args, s.listener); err != nil {
		return clusteredHubSettings{}, err
	}
	s.bucketProvisioning = args.BucketProvisioning
	if args.PrivateProjects && s.listener != nil && s.listener.natsAudience != "" && s.listener.credential == nil {
		return clusteredHubSettings{}, openListenerBesidePrivateProjects()
	}
	auth, err := authorization(args.Users, listener, args.SessionUser, args.AuthCallout, args.PrivateProjects, args.StaticPublishDeny, args.ProtectedConsumers)
	if err != nil {
		return clusteredHubSettings{}, err
	}
	auth.StreamsOperatorMade = args.StreamsOperatorMade != nil && *args.StreamsOperatorMade
	if auth.Layout, err = natslayout.ParseStep(args.AccountLayout); err != nil {
		return clusteredHubSettings{}, core.InputErrorf("accountLayout", "accountLayout: %w", err)
	}
	if auth.Layout != natslayout.StepNone && listenerArgs != nil {
		return clusteredHubSettings{}, listenerBesideAccounts(listenerPath)
	}
	auth.EdgeMachines = args.AccountLayoutEdgeMachines
	auth.Held = args.HeldRender
	auth.LoginLevel = args.LoginLevel
	auth.PrivateProjectsDaemon = args.PrivateProjectsDaemon
	auth.StaticUsersTCPOnly = s.websocket != nil
	auth.LoginJudge = args.LoginJudge
	if s.authConf, err = auth.Render([]string{confHeader}); err != nil {
		return clusteredHubSettings{}, authorizationRefusal(err, listenerPath, false)
	}
	if auth.Layout != natslayout.StepNone {
		if s.fileConfigMap, err = hubfile.ConfigMapName(s.name, []byte(s.authConf)); err != nil {
			return clusteredHubSettings{}, err
		}
	}
	if auth.LoginLevel != nil || auth.Layout != natslayout.StepNone {
		named, err := natslayout.WithFileEntry(s.fileHolder(), []byte(s.authConf))
		if err != nil {
			return clusteredHubSettings{}, err
		}
		s.authConf = string(named)
	}
	if err := refuseClusteredHubFile(s, natsversion.CurrentHubRule()); err != nil {
		return clusteredHubSettings{}, err
	}
	if s.podAnnotations, err = core.PodTemplateAnnotations(auth); err != nil {
		return clusteredHubSettings{}, authorizationRefusal(err, listenerPath, false)
	}
	if s.recoveryConfTemplate, err = clusteredHubRecoveryConfTemplate(s); err != nil {
		return clusteredHubSettings{}, err
	}
	if s.fileConfigMap != "" {
		s.chartValuesHash = chartValuesDigest(pulumi.Map{"chart": pulumi.String(natschart.Archive), "values": clusteredHubChartValues(s)})
	}
	return s, nil
}

func monitorBesidePrivateProjects(namespaces []string) error {
	return core.InputErrorf("monitorNamespaces", "monitorNamespaces and privateProjects: nats-server's monitoring port, 8222, answers /connz, /subsz and /jsz with no authentication, "+
		"naming the subjects, connections and consumers of every client, a private project's among them, to every pod of %q; "+
		"leave monitorNamespaces empty: the kubelet's probes, the exporter in each pod, kubectl port-forward and exec, and Managed Prometheus need none of it", namespaces)
}

func openListenerBesidePrivateProjects() error {
	return core.InputErrorf("tailnet.listener", "tailnet.listener and privateProjects: a tailnet.listener with no clientNamespaces serves /v1 with no credential (ENVOY_API_ALLOW_UNAUTHENTICATED), "+
		"answering the sessions and messages of every project, a private project's among them, to every caller the tailnet hosts forward; "+
		"declare it as listener, or give it clientNamespaces with oidcIssuer, oidcAudience and oidcAccounts: either way the listener requires every caller's projected ServiceAccount token")
}

func listenerBesideAccounts(path string) error {
	return core.InputErrorf(path, "%s and accountLayout: the hub's own session listener starts with the servers, makes the stream of all messages or waits for it, and so comes before the deploy can compare the accounts of the servers (AccountGate); "+
		"a hub with accounts runs without listener and tailnet", path)
}

func hubSizing(args *ClusteredNatsHubArgs) (clusteredHubSize, error) {
	defaultMemoryGi := int64(defaultClusteredHubNatsMemoryGi)
	holdsTable := args.MaxFileStoreGb != nil || args.StreamMaxBytes != nil
	set := topology.OneSet
	if args.TopologySet != nil {
		set = *args.TopologySet
	}
	if !topology.IsSet(set) {
		return clusteredHubSize{}, core.InputErrorf("topologySet", "topologySet is %q: want today, native or one, as the --set of this hub's topology runs", set)
	}
	if set == topology.NativeSet && args.StreamMaxBytes != nil {
		return clusteredHubSize{}, core.InputErrorf("streamMaxBytes", "streamMaxBytes is the limit of ENVOY_NOTIFICATIONS, which does not stand on the native servers; leave it unset where topologySet is native")
	}
	var table clusteredHubTable
	var memoryFloor, needGiB *big.Rat
	var owed []string
	if holdsTable {
		var err error
		if table, err = readClusteredHubTable(set); err != nil {
			return clusteredHubSize{}, err
		}
		memoryFloor = clusteredHubMemoryFloor(table.notificationsLimit(args.StreamMaxBytes), table.memory)
		defaultMemoryGi = max(defaultMemoryGi, ceilRat(new(big.Rat).Quo(memoryFloor, gibibyte)).Int64())
		need, owedTerms := table.storeNeed(args.StreamMaxBytes)
		needGiB, owed = need.Quo(need, gibibyte), owedTerms
	}
	size := clusteredHubSize{diskSizeGb: defaultClusteredHubDiskSizeGb}
	if args.DiskSizeGb != nil {
		size.diskSizeGb = *args.DiskSizeGb
	}
	storeDefault := "its default for this volume"
	switch {
	case args.MaxFileStoreGb != nil:
		size.maxFileStoreGb = *args.MaxFileStoreGb
		if size.maxFileStoreGb < 1 {
			return clusteredHubSize{}, core.InputErrorf("maxFileStoreGb", "maxFileStoreGb %d must be at least 1", size.maxFileStoreGb)
		}
		if new(big.Rat).SetInt64(int64(size.maxFileStoreGb)).Cmp(needGiB) < 0 {
			return clusteredHubSize{}, storeBelowNeed(size.maxFileStoreGb, needGiB, owed, args.StreamMaxBytes != nil, set)
		}
	case args.StreamMaxBytes != nil:
		size.maxFileStoreGb = int(ceilRat(needGiB).Int64())
		storeDefault = fmt.Sprintf("its default for streamMaxBytes %d", *args.StreamMaxBytes)
	default:
		size.maxFileStoreGb = max(1, ninetyPercent(size.diskSizeGb))
	}
	if args.StreamMaxBytes != nil && args.DiskSizeGb == nil {
		var ok bool
		if size.diskSizeGb, ok = tenNinths(size.maxFileStoreGb); !ok {
			return clusteredHubSize{}, core.InputErrorf("maxFileStoreGb", "maxFileStoreGb %d leaves no int for diskSizeGb's default, ⌈maxFileStoreGb / 0.9⌉", size.maxFileStoreGb)
		}
	}
	if size.maxFileStoreGb >= size.diskSizeGb {
		if args.MaxFileStoreGb != nil {
			return clusteredHubSize{}, core.InputErrorf("maxFileStoreGb", "maxFileStoreGb %d must be below diskSizeGb %d: the filesystem takes part of the volume, so a store as large as the volume fills it before JetStream's limit holds",
				size.maxFileStoreGb, size.diskSizeGb)
		}
		return clusteredHubSize{}, core.InputErrorf("diskSizeGb", "diskSizeGb %d must be above maxFileStoreGb %d, %s: the filesystem takes part of the volume, so a store as large as the volume fills it before JetStream's limit holds",
			size.diskSizeGb, size.maxFileStoreGb, storeDefault)
	}
	var err error
	if size.natsCPU, size.natsMemory, err = clusteredHubPod(args, fmt.Sprintf("%dGi", defaultMemoryGi)); err != nil {
		return clusteredHubSize{}, err
	}
	memory, _ := quantityValue(size.natsMemory)
	if memoryFloor != nil && memory.Cmp(memoryFloor) < 0 {
		return clusteredHubSize{}, memoryBelowFloor(size.natsMemory, args.StreamMaxBytes, memoryFloor, table, defaultMemoryGi)
	}
	size.goMemLimit = clusteredHubGoMemLimit(memory, holdsTable)
	return size, nil
}

func storeBelowNeed(store int, needGiB *big.Rat, owed []string, streamMaxBytes bool, set string) error {
	fix := fmt.Sprintf("set it to at least %s", ceilRat(needGiB))
	if streamMaxBytes {
		fix = fmt.Sprintf("leave it unset for %s", ceilRat(needGiB))
	}
	needs := "the topology table needs"
	if set != topology.OneSet {
		needs = fmt.Sprintf("the topology table needs for topologySet %s", set)
	}
	text := fmt.Sprintf("maxFileStoreGb %d is below the %s GiB %s: every declared byte limit, ENVOY_NOTIFICATIONS' at the larger of streamMaxBytes and its own, the last one of each retired stream, "+
		"and a tenth of their sum for the Raft log, and JetStream refuses a store past max_file_store; %s",
		store, ceilDecimals(needGiB, 1), needs, fix)
	if set == topology.OneSet {
		text += ". This counts the stores of both sets of servers: where this hub is one of the two, set topologySet to today or native"
	}
	if len(owed) > 0 {
		text += fmt.Sprintf(". The need is a lower bound while %d of its terms are owed, each counted at the least the spec or the table states: %s", len(owed), strings.Join(owed, "; "))
	}
	return core.InputErrorf("maxFileStoreGb", "%s", text)
}

func memoryBelowFloor(natsMemory string, streamMaxBytes *int, floor *big.Rat, table clusteredHubTable, defaultMemoryGi int64) error {
	notifications := table.notificationsLimit(streamMaxBytes)
	limit := fmt.Sprintf("its declared limit of %d B", notifications)
	if notifications > table.notifications {
		limit = fmt.Sprintf("streamMaxBytes %d", notifications)
	}
	rows, ids := "the native servers' rows of the topology table", ""
	if notifications > 0 {
		rows = fmt.Sprintf("ENVOY_NOTIFICATIONS at %s and the rest of the topology table", limit)
		ids = fmt.Sprintf("the id of each of the stream's %s messages at that limit for its duplicate window, %s B each, the ids in the duplicate windows of %s, and ",
			clusteredHubStreamMessages(notifications).FloatString(0), clusteredHubMessageIDBytes.FloatString(2), strings.Join(table.memory.windows, ", "))
	}
	text := fmt.Sprintf("natsMemory %q is below the %s GiB that %s need: nats-server holds %s"+
		"a subject-index entry of %s B for each of the %s subjects the table's stores hold at ten times, beside its idle memory, and runs with GOMEMLIMIT at 70%% of natsMemory less 2271 MiB, the most memory measured outside its heap; leave it unset for %dGi",
		natsMemory, ceilDecimals(new(big.Rat).Quo(floor, gibibyte), 2), rows, ids, clusteredHubSubjectEntryBytes.FloatString(2), table.memory.subjects.FloatString(0), defaultMemoryGi)
	if floor.Cmp(clusteredHubServerMemory) > 0 {
		text += ". That is above the 48 GiB each server of the clustered hub runs with: before you give a server more, make sure that its node can hold it, or lower streamMaxBytes where that is the limit counted"
	}
	// natsMemory's default is in whole GiB, so a placeholder that takes less than one explains nothing.
	if placeholder := table.memory.placeholder; placeholder.store != "" {
		part := new(big.Rat).Mul(placeholder.subjects, clusteredHubSubjectEntryBytes)
		part.Quo(part, clusteredHubResidentFraction).Quo(part, gibibyte)
		if part.Cmp(big.NewRat(1, 1)) >= 0 {
			text += fmt.Sprintf(". %s GiB of the floor is for %s alone: its %s subjects are a placeholder, and its real count, still owed, takes that part's place",
				part.FloatString(2), placeholder.store, placeholder.subjects.FloatString(0))
		}
	}
	if owed := table.memory.subjectsOwed; len(owed) > 0 {
		text += fmt.Sprintf(". The floor is a lower bound while %d subject counts are owed: %s", len(owed), strings.Join(owed, "; "))
	}
	return core.InputErrorf("natsMemory", "%s", text)
}

func clusteredHubStreamMessages(notifications int64) *big.Rat {
	return new(big.Rat).Quo(big.NewRat(notifications, 1), clusteredHubMeanMessageBytes)
}

func clusteredHubMemoryFloor(notifications int64, table clusteredHubTableMemory) *big.Rat {
	floor := new(big.Rat).Mul(clusteredHubStreamMessages(notifications), clusteredHubMessageIDBytes)
	floor.Add(floor, table.messageIDs).Add(floor, new(big.Rat).Mul(table.subjects, clusteredHubSubjectEntryBytes))
	floor.Add(floor, clusteredHubIdleMemory).Add(floor, clusteredHubNonHeapMemory)
	return floor.Quo(floor, clusteredHubResidentFraction)
}

func clusteredHubGoMemLimit(memory *big.Rat, holdsTable bool) string {
	limit := new(big.Rat).Mul(memory, clusteredHubResidentFraction)
	limit.Sub(limit, clusteredHubNonHeapMemory)
	if !holdsTable {
		limit.Mul(memory, clusteredHubGoMemLimitFraction)
	}
	limit.Quo(limit, new(big.Rat).SetInt64(1<<20))
	return new(big.Int).Quo(limit.Num(), limit.Denom()).String() + "MiB"
}

var gibibyte = new(big.Rat).SetInt64(1 << 30)

func ceilRat(r *big.Rat) *big.Int {
	q, m := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

func ceilDecimals(r *big.Rat, decimals int) string {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	scaled := ceilRat(new(big.Rat).Mul(r, new(big.Rat).SetInt(scale)))
	return new(big.Rat).SetFrac(scaled, scale).FloatString(decimals)
}

func ninetyPercent(n int) int {
	tenth := n / 10
	if n%10 > 0 {
		tenth++
	}
	return n - tenth
}

func tenNinths(n int) (int, bool) {
	ninth := n / 9
	if n%9 > 0 {
		ninth++
	}
	if n > math.MaxInt-ninth {
		return 0, false
	}
	return n + ninth, true
}

func clusteredHubPod(args *ClusteredNatsHubArgs, defaultMemory string) (cpu, memory string, err error) {
	return autopilotPodSize(autopilotPod{
		name:     "the hub pod",
		cpuInput: "natsCpu", memoryInput: "natsMemory",
		cpu: args.NatsCpu, memory: args.NatsMemory,
		defaultCPU: defaultClusteredHubNatsCPU, defaultMemory: defaultMemory,
		memoryExamples: "2Gi or 4096Mi",
		sidecars: []autopilotSidecar{
			{name: "the reloader", cpu: clusteredHubReloaderCPU, memory: clusteredHubReloaderMemory},
			{name: "the exporter", cpu: clusteredHubExporterCPU, memory: clusteredHubExporterMemory},
		},
		namedMachines: args.NatsComputeClassName != nil,
	})
}

func checkNamespaces(input string, namespaces []string) error {
	seen := make(map[string]int, len(namespaces))
	for i, namespace := range namespaces {
		if !dnsLabel(namespace) {
			return core.InputErrorf(input, "%s[%d] %q must be a DNS label, a namespace's name", input, i, namespace)
		}
		if first, ok := seen[namespace]; ok {
			return core.InputErrorf(input, "%s[%d] %q repeats %s[%d]", input, i, namespace, input, first)
		}
		seen[namespace] = i
	}
	return nil
}

func newClusteredHubTailnet(args *ClusteredNatsHubArgs) (*clusteredHubTailnet, error) {
	t := args.Tailnet
	if t == nil {
		if args.TailnetAuthKey != nil {
			return nil, core.InputErrorf("tailnetAuthKey", "tailnetAuthKey is given without tailnet, the only part of the hub that joins the tailnet")
		}
		if args.TailnetIdentity != nil {
			return nil, core.InputErrorf("tailnetIdentity", "tailnetIdentity is given without tailnet, the only part of the hub that joins the tailnet")
		}
		return nil, nil
	}
	if args.TailnetAuthKey == nil && args.TailnetIdentity == nil {
		return nil, core.InputErrorf("tailnetAuthKey", "tailnet requires exactly one of tailnetAuthKey and tailnetIdentity")
	}
	if args.TailnetAuthKey != nil && args.TailnetIdentity != nil {
		return nil, core.InputErrorf("tailnetIdentity", "tailnetAuthKey and tailnetIdentity cannot both be given with tailnet")
	}
	if err := checkTailnetIdentity(args.TailnetIdentity); err != nil {
		return nil, err
	}
	if !hostnameRule.MatchString(t.ServiceName) {
		return nil, core.InputErrorf("tailnet.serviceName", "tailnet.serviceName %q must match %s", t.ServiceName, hostnameRule)
	}
	if !tailnetDNSNameRule.MatchString(t.TailnetDnsName) {
		return nil, core.InputErrorf("tailnet.tailnetDnsName", "tailnet.tailnetDnsName %q must match %s", t.TailnetDnsName, tailnetDNSNameRule)
	}
	if len(t.Tags) == 0 {
		return nil, core.InputErrorf("tailnet.tags", "tailnet.tags: at least one tag is required; the tailnet hosts advertise their tags as their tailnet identity")
	}
	for i, tag := range t.Tags {
		if !tagRule.MatchString(tag) {
			return nil, core.InputErrorf("tailnet.tags", "tailnet.tags[%d] %q must match %s", i, tag, tagRule)
		}
	}
	tailnet := &clusteredHubTailnet{
		serviceName:    t.ServiceName,
		tailnetDNSName: t.TailnetDnsName,
		tags:           t.Tags,
		replicas:       defaultClusteredHubTailnetReplicas,
		tailscaleImage: t.TailscaleImage,
		identity:       args.TailnetIdentity,
	}
	if t.Replicas != nil {
		if *t.Replicas < minClusteredHubTailnetReplicas {
			return nil, core.InputErrorf("tailnet.replicas", "tailnet.replicas %d must be at least %d, so a drained host leaves another serving the tailnet", *t.Replicas, minClusteredHubTailnetReplicas)
		}
		tailnet.replicas = *t.Replicas
	}
	if !imageRule.MatchString(t.TailscaleImage) {
		return nil, core.InputErrorf("tailnet.tailscaleImage", "tailnet.tailscaleImage %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", t.TailscaleImage)
	}
	host := core.TailnetHostName(t.ServiceName, t.TailnetDnsName)
	tailnet.natsURL = fmt.Sprintf("nats://%s:%d", host, natsPort)
	tailnet.envoyURL = fmt.Sprintf("http://%s:%d", host, core.DefaultListenerPort)
	return tailnet, nil
}

func NewClusteredNatsHub(ctx *pulumi.Context, name string, args *ClusteredNatsHubArgs, opts ...pulumi.ResourceOption) (*ClusteredNatsHub, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", clusteredHubType, core.SeedRefusal("the component's name"))
	}
	s, err := newClusteredHubSettings(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", clusteredHubType, name, err)
	}
	if s.listenerAlarms != nil {
		if err := providers.Require(ctx.Context(), clusteredHubType, "gcp", opts...); err != nil {
			return nil, err
		}
	}

	accounts, err := accountgate.AccountsOf([]byte(s.authConf))
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", clusteredHubType, name, err)
	}

	if err := ctx.RequirePulumiVersion(">=" + clusteredHubPulumiVersion); err != nil {
		return nil, fmt.Errorf("%s %s needs version %s or later of the Pulumi CLI: %w", clusteredHubType, name, clusteredHubPulumiVersion, err)
	}

	comp := &ClusteredNatsHub{}
	if err := ctx.RegisterComponentResource(clusteredHubType, name, comp, opts...); err != nil {
		return nil, err
	}
	comp.ServiceUrl = pulumi.String(s.serviceURL).ToStringOutput()
	comp.PodSelector = pulumi.ToStringMap(clusteredHubSelector(s.name)).ToStringMapOutput()
	comp.StatefulSetName = pulumi.String(s.name).ToStringOutput()
	comp.Accounts = pulumi.String(accounts).ToStringOutput()
	comp.FileConfigMapName = pulumi.String(s.fileHolder()).ToStringOutput()
	comp.ChartValuesHash = pulumi.ToOutput((*string)(nil)).(pulumi.StringPtrOutput)
	if s.chartValuesHash != "" {
		comp.ChartValuesHash = pulumi.StringPtr(s.chartValuesHash).ToStringPtrOutput()
	}
	comp.TailnetNatsUrl = pulumi.ToOutput((*string)(nil)).(pulumi.StringPtrOutput)
	comp.TailnetEnvoyUrl = pulumi.ToOutput((*string)(nil)).(pulumi.StringPtrOutput)
	if t := s.tailnet; t != nil {
		comp.TailnetNatsUrl = pulumi.StringPtr(t.natsURL).ToStringPtrOutput()
		comp.TailnetEnvoyUrl = pulumi.StringPtr(t.envoyURL).ToStringPtrOutput()
	}
	if err := newClusteredHubKubernetes(ctx, comp, name, args, s); err != nil {
		return nil, err
	}
	return comp, nil
}
