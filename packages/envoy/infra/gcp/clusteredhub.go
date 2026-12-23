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

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natslayout"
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

	clusteredHubReloaderCPU    = "50m"
	clusteredHubReloaderMemory = "64Mi"
	clusteredHubExporterCPU    = "50m"
	clusteredHubExporterMemory = "128Mi"
)

var (
	clusteredHubMeanMessageBytes = big.NewRat(1682300, 809)
	clusteredHubMessageIDBytes   = big.NewRat(1729, 10)
	clusteredHubKVBytes          = new(big.Rat).SetInt64(1 << 30)
	clusteredHubRaftHeadroom     = big.NewRat(1, 10)
)

var (
	clusteredHubIdleMemory         = new(big.Rat).SetInt64(38486016)
	clusteredHubGoMemLimitFraction = big.NewRat(4, 5)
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

// ClusteredNatsHubArgs are the inputs of an envoy-infra:gcp:ClusteredNatsHub. Every field of a
// plain Go type is a value the consumer's program knows when it runs; kubeconfig and
// tailnetAuthKey may come from another resource or stack.
type ClusteredNatsHubArgs struct {
	Kubeconfig             pulumi.StringInput         `pulumi:"kubeconfig" provider:"secret"`
	Namespace              string                     `pulumi:"namespace"`
	Name                   string                     `pulumi:"name"`
	ServiceName            string                     `pulumi:"serviceName"`
	NatsImage              string                     `pulumi:"natsImage"`
	ReloaderImage          string                     `pulumi:"reloaderImage"`
	ExporterImage          string                     `pulumi:"exporterImage"`
	NatsReplicas           *int                       `pulumi:"natsReplicas,optional"`
	StreamMaxBytes         *int                       `pulumi:"streamMaxBytes,optional"`
	NotificationsRetention *string                    `pulumi:"notificationsRetention,optional"`
	MaxFileStoreGb         *int                       `pulumi:"maxFileStoreGb,optional"`
	DiskSizeGb             *int                       `pulumi:"diskSizeGb,optional"`
	StorageClassName       *string                    `pulumi:"storageClassName,optional"`
	NatsCpu                *string                    `pulumi:"natsCpu,optional"`
	NatsMemory             *string                    `pulumi:"natsMemory,optional"`
	PriorityClassName      *string                    `pulumi:"priorityClassName,optional"`
	ClientNamespaces       []string                   `pulumi:"clientNamespaces"`
	MonitorNamespaces      []string                   `pulumi:"monitorNamespaces,optional"`
	MetricsNamespaces      []string                   `pulumi:"metricsNamespaces,optional"`
	Users                  []NATSUserArgs             `pulumi:"users,optional"`
	SessionUser            *SessionUserArgs           `pulumi:"sessionUser,optional"`
	AuthCallout            *nats.AuthCalloutArgs      `pulumi:"authCallout,optional"`
	Websocket              *ClusteredHubWebsocketArgs `pulumi:"websocket,optional"`
	PrivateProjects        bool                       `pulumi:"privateProjects,optional"`
	// The account layout step the hub's auth.conf declares, as natslayout.ParseStep reads it:
	// unset or "", the single-account text with no step tag; first-hold or
	// containment, that step's accounts block, its callout account and its server tag, which need
	// authCallout. Any other value is refused. A change of step rolls the pods, since the step's
	// tag sits in the callout lines the pod template's annotation hashes.
	AccountLayout string `pulumi:"accountLayout,optional"`
	// The machine ids of the edge listeners whose inbox prefixes the layout step's delivery exports
	// name; refused without accountLayout.
	AccountLayoutEdgeMachines []string `pulumi:"accountLayoutEdgeMachines,optional"`
	// The held render (core.Authorization.Held): the static writers with no stop path, the session
	// user, each daemon user and each permissions user whose publish allow overlaps the JetStream
	// API or the acknowledgements, hold their held grants for a hold's length. Unset or false, the
	// release render, which gives each such grant back. Either change rolls the pods, since only
	// the held render's pod template carries core.HeldRenderAnnotation.
	HeldRender         bool                                `pulumi:"heldRender,optional"`
	RouteAuthorization *ClusteredHubRouteAuthorizationArgs `pulumi:"routeAuthorization,optional"`
	Listener           *ClusteredHubListenerArgs           `pulumi:"listener,optional"`
	Tailnet            *ClusteredHubTailnetArgs            `pulumi:"tailnet,optional"`
	TailnetAuthKey     pulumi.StringInput                  `pulumi:"tailnetAuthKey,optional" provider:"secret"`
	TailnetIdentity    *TailnetIdentityArgs                `pulumi:"tailnetIdentity,optional"`
}

// ClusteredHubWebsocketArgs names the externally reachable DNS host and an existing TLS Secret
// in the hub namespace. The Secret holds tls.crt and tls.key and is mounted without being read.
type ClusteredHubWebsocketArgs struct {
	Hostname      string `pulumi:"hostname"`
	TLSSecretName string `pulumi:"tlsSecretName"`
}

func (w *ClusteredHubWebsocketArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubWebsocket")
}

// ClusteredHubTailnetArgs are the hub's tailnet entry: the Tailscale Service svc:<serviceName>,
// served by replicas hosts, each joined with the tags, forwarding the Service's NATS port to the
// hub and its port 9020 to the session listener the hub runs as a workload of its own. That
// listener is declared here, as listener, or beside the entry, as the hub's own listener input,
// and is required in one of the two places.
type ClusteredHubTailnetArgs struct {
	ServiceName    string                    `pulumi:"serviceName"`
	TailnetDnsName string                    `pulumi:"tailnetDnsName"`
	Tags           []string                  `pulumi:"tags"`
	Replicas       *int                      `pulumi:"replicas,optional"`
	TailscaleImage string                    `pulumi:"tailscaleImage"`
	Listener       *ClusteredHubListenerArgs `pulumi:"listener,optional"`
}

// Annotate names the type gcp:ClusteredHubTailnet in the schema, for the reason NATSUserArgs's
// gives.
func (t *ClusteredHubTailnetArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubTailnet")
}

// ClusteredHubListenerArgs are the session listener the hub runs as a workload of its own, which
// the tailnet hosts forward the Tailscale Service's port 9020 to and the pods of
// clientNamespaces reach at its cluster Service: its image, its machine id, and the NATS identity
// it connects with, one of two. In the seeded mode, natsAudience unset, that is the public key of
// its NATS user's seed, and the existing Kubernetes Secret in the hub's namespace, and the key in
// it, holding that seed, which the component mounts by reference and never reads; the hub renders
// the listener's user itself, named after the machine id and granted core.ListenerPermissions for
// it, as gcp:NatsHub renders its own listener's. In the token mode, natsAudience set beside
// authCallout, it is a projected token of the listener's own ServiceAccount for natsAudience,
// which the auth service admits it by: the hub renders no user for the listener and mounts no
// Secret. Declared as the hub's own listener input, or with clientNamespaces, the listener
// requires a credential of every caller (oidcIssuer, oidcAudience, oidcAccounts); a
// tailnet.listener without clientNamespaces serves the tailnet hosts with none, as it always has.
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
	ReplaceUnderHold        bool     `pulumi:"replaceUnderHold,optional"`
}

// Annotate names the type gcp:ClusteredHubListener in the schema, for the reason NATSUserArgs's
// gives.
func (l *ClusteredHubListenerArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubListener")
}

// ClusteredHubRouteAuthorizationArgs are the route credential of the hub's servers: the existing
// Kubernetes Secret in the hub's namespace, and the key in it, holding the route password, which
// the component names by reference (a secretKeyRef) and never reads, and the stage of its rollout,
// env, routes or authorization, each one apply after the one before has finished
// (clusteredHubRouteStageNames says what each renders and why the order holds). The password is
// written into the route URLs whole, and nats-server types a variable's value as it types a
// literal of nats.conf, so a password of digits alone is an integer it refuses, printing the value
// in its error, one such as 1k is a size, and yes, on, true or False a boolean: the password holds
// letters and digits only, a letter first, and at least 32 characters, which rules the boolean
// words out. The component never sees it, so its minter holds it to that. Lowering stage below routes,
// or removing routeAuthorization from routes or authorization, makes each server log every route
// URL it removes, password included (nats-server 2.15.4 server/reload.go:595, "Removed route %v"),
// so the password must be changed after such a rollback. A new secretKey, or a new value under it,
// reaches each pod as it starts, and at authorization a pod on a password its peers do not hold
// has no route to them, so secretKey changes only with stage env in the same apply, and the
// password's sync names a version, never the latest. Authorization fences no process that joined
// as a route before it applied, which can then read the password, so after it the rollout runs
// `envoy-infra routes check` (docs/nats-hub.md, Route authorization).
type ClusteredHubRouteAuthorizationArgs struct {
	SecretName string `pulumi:"secretName"`
	SecretKey  string `pulumi:"secretKey"`
	Stage      string `pulumi:"stage"`
}

// Annotate names the type gcp:ClusteredHubRouteAuthorization in the schema, for the reason
// NATSUserArgs's gives.
func (r *ClusteredHubRouteAuthorizationArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubRouteAuthorization")
}

// ClusteredNatsHub is NATS with JetStream as a three-server cluster on a Kubernetes cluster, with
// an optional session listener and an optional tailnet entry.
type ClusteredNatsHub struct {
	pulumi.ResourceState
	ServiceUrl      pulumi.StringOutput    `pulumi:"serviceUrl"`
	PodSelector     pulumi.StringMapOutput `pulumi:"podSelector"`
	StatefulSetName pulumi.StringOutput    `pulumi:"statefulSetName"`
	TailnetNatsUrl  pulumi.StringPtrOutput `pulumi:"tailnetNatsUrl"`
	TailnetEnvoyUrl pulumi.StringPtrOutput `pulumi:"tailnetEnvoyUrl"`
}

type clusteredHubSettings struct {
	name, namespace, serviceName string
	serviceURL                   string
	images                       struct{ nats, reloader, exporter string }
	natsReplicas, streamMaxBytes int
	notificationsRetention       string
	size                         clusteredHubSize
	storageClassName             string
	priorityClassName            string
	clientNamespaces             []string
	monitorNamespaces            []string
	metricsNamespaces            []string
	authConf                     string
	// podAnnotations are the hub pods' annotations its authorization calls for
	// (core.PodTemplateAnnotations): the session user's key, the callout lines' digest, the deny
	// digest and the held render's annotation, each of which rolls the pods when it changes.
	podAnnotations  map[string]string
	privateProjects bool
	websocket       *ClusteredHubWebsocketArgs
	route           *clusteredHubRoute
	tailnet         *clusteredHubTailnet
	listener        *clusteredHubListener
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
	opt("priorityClassName", args.PriorityClassName)
	opt("notificationsRetention", args.NotificationsRetention)
	list("clientNamespaces", args.ClientNamespaces)
	list("monitorNamespaces", args.MonitorNamespaces)
	list("metricsNamespaces", args.MetricsNamespaces)
	fields = append(fields, field{"accountLayout", args.AccountLayout})
	list("accountLayoutEdgeMachines", args.AccountLayoutEdgeMachines)
	for i, u := range args.Users {
		for _, kind := range userKinds(u) {
			if kind.id != nil {
				fields = append(fields, field{fmt.Sprintf("users[%d].%s", i, kind.input), *kind.id})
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
	for _, f := range fields {
		if bus.HoldsSeed(f.value) {
			return f.path, true
		}
	}
	return "", false
}

func newClusteredHubSettings(args *ClusteredNatsHubArgs) (clusteredHubSettings, error) {
	if input, ok := clusteredHubSeededInput(args); ok {
		return clusteredHubSettings{}, core.InputErrorf(seedInput(input), "%w", core.SeedRefusal(input))
	}
	if args.Kubeconfig == nil {
		return clusteredHubSettings{}, core.InputErrorf("kubeconfig", "kubeconfig is required: the hub builds its own Kubernetes provider from it")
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
	if s.tailnet, err = newClusteredHubTailnet(args); err != nil {
		return clusteredHubSettings{}, err
	}
	var listener *listenerUser
	if s.listener, listener, err = newClusteredHubListenerSettings(args, listenerArgs, listenerPath, s); err != nil {
		return clusteredHubSettings{}, err
	}
	if args.PrivateProjects && s.listener != nil && s.listener.natsAudience != "" && s.listener.credential == nil {
		return clusteredHubSettings{}, openListenerBesidePrivateProjects()
	}
	auth, err := authorization(args.Users, listener, args.SessionUser, args.AuthCallout, args.PrivateProjects)
	if err != nil {
		return clusteredHubSettings{}, err
	}
	if auth.Layout, err = natslayout.ParseStep(args.AccountLayout); err != nil {
		return clusteredHubSettings{}, core.InputErrorf("accountLayout", "accountLayout: %w", err)
	}
	auth.EdgeMachines = args.AccountLayoutEdgeMachines
	auth.Held = args.HeldRender
	auth.StaticUsersTCPOnly = s.websocket != nil
	if s.authConf, err = auth.Render([]string{confHeader}); err != nil {
		return clusteredHubSettings{}, authorizationRefusal(err, listenerPath, false)
	}
	if s.podAnnotations, err = core.PodTemplateAnnotations(auth); err != nil {
		return clusteredHubSettings{}, authorizationRefusal(err, listenerPath, false)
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

func hubSizing(args *ClusteredNatsHubArgs) (clusteredHubSize, error) {
	defaultMemoryGi := int64(defaultClusteredHubNatsMemoryGi)
	var limit, storeGiB, memoryFloor, memoryFloorGiB *big.Rat
	var storeGb int
	if args.StreamMaxBytes != nil {
		limit = new(big.Rat).SetInt64(int64(*args.StreamMaxBytes))
		storeGiB = new(big.Rat).Quo(clusteredHubStoreBytes(limit), gibibyte)
		storeGb = int(ceilRat(storeGiB).Int64())
		memoryFloor = clusteredHubMemoryFloor(limit)
		memoryFloorGiB = new(big.Rat).Quo(memoryFloor, gibibyte)
		defaultMemoryGi = max(defaultMemoryGi, ceilRat(memoryFloorGiB).Int64())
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
		if storeGiB != nil && new(big.Rat).SetInt64(int64(size.maxFileStoreGb)).Cmp(storeGiB) < 0 {
			return clusteredHubSize{}, core.InputErrorf("maxFileStoreGb", "maxFileStoreGb %d is below the %s GiB that streamMaxBytes %d needs: the stream at that limit, the KV buckets' 1 GiB and the Raft log's 10%% of the limit, and JetStream refuses to create a stream past max_file_store; leave it unset for %d",
				size.maxFileStoreGb, ceilDecimals(storeGiB, 1), *args.StreamMaxBytes, storeGb)
		}
	case storeGiB != nil:
		size.maxFileStoreGb = storeGb
		storeDefault = fmt.Sprintf("its default for streamMaxBytes %d", *args.StreamMaxBytes)
	default:
		size.maxFileStoreGb = max(1, ninetyPercent(size.diskSizeGb))
	}
	if storeGiB != nil && args.DiskSizeGb == nil {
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
		messages := new(big.Rat).Quo(limit, clusteredHubMeanMessageBytes)
		return clusteredHubSize{}, core.InputErrorf("natsMemory", "natsMemory %q is below the %s GiB that streamMaxBytes %d needs: nats-server holds the id of each of the stream's %s messages at that limit for its duplicate window, %s B each, beside its idle memory, and runs with GOMEMLIMIT at 80%% of natsMemory; leave it unset for %dGi",
			size.natsMemory, ceilDecimals(memoryFloorGiB, 2), *args.StreamMaxBytes,
			messages.FloatString(0), clusteredHubMessageIDBytes.FloatString(1), defaultMemoryGi)
	}
	size.goMemLimit = clusteredHubGoMemLimit(memory)
	return size, nil
}

func clusteredHubStoreBytes(limit *big.Rat) *big.Rat {
	store := new(big.Rat).Mul(limit, clusteredHubRaftHeadroom)
	return store.Add(store, limit).Add(store, clusteredHubKVBytes)
}

func clusteredHubMemoryFloor(limit *big.Rat) *big.Rat {
	floor := new(big.Rat).Quo(limit, clusteredHubMeanMessageBytes)
	floor.Mul(floor, clusteredHubMessageIDBytes).Add(floor, clusteredHubIdleMemory)
	return floor.Quo(floor, clusteredHubGoMemLimitFraction)
}

func clusteredHubGoMemLimit(memory *big.Rat) string {
	limit := new(big.Rat).Mul(memory, clusteredHubGoMemLimitFraction)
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

// NewClusteredNatsHub registers a clustered hub. It refuses a seed in its name, then every invalid
// plain input, before it registers anything, then registers its Kubernetes children on the
// provider it builds from kubeconfig (newClusteredHubKubernetes), and sets the outputs, which the
// plain inputs alone decide, after the component registers.
func NewClusteredNatsHub(ctx *pulumi.Context, name string, args *ClusteredNatsHubArgs, opts ...pulumi.ResourceOption) (*ClusteredNatsHub, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", clusteredHubType, core.SeedRefusal("the component's name"))
	}
	s, err := newClusteredHubSettings(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", clusteredHubType, name, err)
	}

	comp := &ClusteredNatsHub{}
	if err := ctx.RegisterComponentResource(clusteredHubType, name, comp, opts...); err != nil {
		return nil, err
	}
	comp.ServiceUrl = pulumi.String(s.serviceURL).ToStringOutput()
	comp.PodSelector = pulumi.ToStringMap(clusteredHubSelector(s.name)).ToStringMapOutput()
	comp.StatefulSetName = pulumi.String(s.name).ToStringOutput()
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
