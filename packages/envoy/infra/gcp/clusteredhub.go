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

// clusteredHubType is the component's token. pulumi-go-provider derives the same one from the
// ClusteredNatsHub type's package and name, and serves it under that token; NewClusteredNatsHub
// registers with the constant so it also runs outside the plugin, where no call carries a token.
const clusteredHubType = "envoy-infra:gcp:ClusteredNatsHub"

const (
	// maxClusteredHubNameBytes keeps <name>-listener, the longest name the hub derives, within the
	// 52 bytes a StatefulSet's or a Deployment's name may have, so its controller-revision-hash
	// label stays a valid label value.
	maxClusteredHubNameBytes = 43

	// clusteredHubServers is the number of NATS servers the hub runs, and so the most copies
	// JetStream keeps of a stream there: it refuses a stream with more replicas than servers.
	clusteredHubServers = 3

	defaultClusteredHubDiskSizeGb = 10
	defaultClusteredHubNatsCPU    = "1"
	// defaultClusteredHubNatsMemoryGi is nats-server's memory in Gi without streamMaxBytes, and
	// the least its default is with it.
	defaultClusteredHubNatsMemoryGi    = 2
	defaultClusteredHubTailnetReplicas = 2
	// minClusteredHubTailnetReplicas is the fewest tailnet hosts the hub runs: with one, every
	// drain of its node takes the hub off the tailnet.
	minClusteredHubTailnetReplicas    = 2
	defaultClusteredHubListenerCPU    = "500m"
	defaultClusteredHubListenerMemory = "1Gi"

	// The fixed sizes, request and limit, of each hub pod's two sidecars, the chart's config
	// reloader and its Prometheus exporter, which Autopilot counts in the pod's request beside
	// nats-server. Autopilot's floors and memory-per-CPU ratio apply to the pod's total
	// (clusteredHubPodMinCPU, autopilotPodMinMemory and the rest), so the sidecars need only be
	// large enough to run: the reloader watches one directory and signals one process, and the
	// exporter holds one scrape of the server's JetStream report (-jsz=all), which grows with the
	// streams and consumers.
	clusteredHubReloaderCPU    = "50m"
	clusteredHubReloaderMemory = "64Mi"
	clusteredHubExporterCPU    = "50m"
	clusteredHubExporterMemory = "128Mi"
)

// The sizes measured for the session listener's notification stream, from which the hub
// sizes JetStream's file store and nats-server's memory for a given streamMaxBytes (hubSizing):
// sjawhar/legion#2362's description, section "Sizing of ENVOY_STREAM_MAX_BYTES", over the window
// 2026-10-27 02:35:54Z to 03:55:54Z.
var (
	// clusteredHubMeanMessageBytes is a stored message's mean size, B / M: 16,823 B/s of stored
	// bytes over 8.09 messages/s, kept exact as 1682300/809 bytes.
	clusteredHubMeanMessageBytes = big.NewRat(1682300, 809)
	// clusteredHubMessageIDBytes is the heap nats-server holds per retained message carrying a
	// Nats-Msg-Id, its entry in the stream's duplicate map: 172.9 B (nats-server v2.10.29, 100,000
	// messages in-process).
	clusteredHubMessageIDBytes = big.NewRat(1729, 10)
	// clusteredHubKVBytes is the KV buckets' budget in the file store: 1 GiB (the live session
	// registry is 460 KB for 487 sessions).
	clusteredHubKVBytes = new(big.Rat).SetInt64(1 << 30)
	// clusteredHubRaftHeadroom is the Raft log's headroom in the file store, as a fraction of the
	// byte limit: 10%.
	clusteredHubRaftHeadroom = big.NewRat(1, 10)
)

var (
	// clusteredHubIdleMemory is nats-server's own memory beside the duplicate map: 38,486,016 B,
	// nats-server v2.15.1's resident memory (/varz mem) after a three-server JetStream cluster
	// formed on loopback with a meta leader, the largest of the three, measured 2026-10-27.
	clusteredHubIdleMemory = new(big.Rat).SetInt64(38486016)
	// clusteredHubGoMemLimitFraction is nats-server's GOMEMLIMIT as a fraction of its container's
	// memory limit: 80%, as the nats chart 2.15.1's README recommends ("NATS Container Resources",
	// README.md lines 120-148). Without GOMEMLIMIT the Go runtime lets the heap grow to about twice
	// its live size before it collects (GOGC=100), so a live duplicate map of 3.4 GiB could reach
	// the limit and the container be OOM-killed; with it, the runtime collects before the heap
	// reaches the limit, and the memory floor (hubSizing) is the live heap over this fraction.
	clusteredHubGoMemLimitFraction = big.NewRat(4, 5)
)

// dns1035LabelRule is a DNS-1035 label's shape, the one a Kubernetes Service's name takes: a
// letter first, a letter or digit last, at most 63 characters (checked beside it).
var dns1035LabelRule = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)

// defaultClusteredHubMetricsNamespaces are the namespaces Google Managed Prometheus's collectors
// run in: gmp-system on a Standard cluster, gke-gmp-system on Autopilot.
func defaultClusteredHubMetricsNamespaces() []string {
	return []string{"gmp-system", "gke-gmp-system"}
}

// clusteredHubSelector is the hub pods' selector labels, as the nats chart (2.15.1,
// templates/_helpers.tpl, nats.selectorLabels) renders them for release name with no
// nameOverride: the chart's name, the release and the component. The component installs the chart
// under release name, so these labels select exactly its NATS pods.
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
	// The kubeconfig of the cluster the hub runs on, from which the component builds its own
	// Kubernetes provider.
	Kubeconfig pulumi.StringInput `pulumi:"kubeconfig" provider:"secret"`
	// The existing namespace the hub runs in; the component never creates it.
	Namespace string `pulumi:"namespace"`
	// The chart's release name and fullnameOverride, and so the StatefulSet's name and the names
	// of the Services the chart and the component render: a DNS-1035 label of at most 43 bytes.
	Name string `pulumi:"name"`
	// The in-cluster client Service's name, a DNS-1035 label.
	ServiceName   string `pulumi:"serviceName"`
	NatsImage     string `pulumi:"natsImage"`     // pinned: <name>@sha256:<digest>
	ReloaderImage string `pulumi:"reloaderImage"` // pinned: <name>@sha256:<digest>
	ExporterImage string `pulumi:"exporterImage"` // pinned: <name>@sha256:<digest>
	// The copies JetStream keeps of every stream and bucket the session listener creates,
	// ENVOY_NATS_REPLICAS, 1 to 3: refused without a session listener (listener or
	// tailnet.listener), which alone takes it. Unset, the variable is unset.
	NatsReplicas *int `pulumi:"natsReplicas,optional"`
	// The byte limit of the session listener's notification stream, ENVOY_STREAM_MAX_BYTES, at
	// least 1. Unset, the variable is unset. Set, it sizes maxFileStoreGb, diskSizeGb and
	// natsMemory: their defaults and the least maxFileStoreGb and natsMemory may be (hubSizing).
	StreamMaxBytes *int `pulumi:"streamMaxBytes,optional"`
	// The retention of the session listener's notification stream, ENVOY_NOTIFICATIONS_RETENTION:
	// "limits", which leaves the stream's deployed retention as it is, or "interest", which has the
	// listener switch the stream to interest retention once its retention durable exists. Refused
	// without a session listener (listener or tailnet.listener), which alone takes it, and as any
	// other value (core.CheckNotificationsRetention). Unset, the variable is unset and the listener
	// runs limits.
	NotificationsRetention *string `pulumi:"notificationsRetention,optional"`
	// JetStream's max_file_store in whole GiB, below diskSizeGb. With streamMaxBytes, at least S,
	// the stream at that limit, the KV buckets' 1 GiB and the Raft log's 10% of the limit, in GiB,
	// and ⌈S⌉ by default; without it, ⌊0.9 × diskSizeGb⌋ (at least 1) by default.
	MaxFileStoreGb *int `pulumi:"maxFileStoreGb,optional"`
	// Each pod's volume size in whole GiB, above maxFileStoreGb. With streamMaxBytes,
	// ⌈maxFileStoreGb / 0.9⌉ and at least maxFileStoreGb + 1 by default; without it, 10.
	DiskSizeGb *int `pulumi:"diskSizeGb,optional"`
	// The volumes' StorageClass; the cluster's default class when unset.
	StorageClassName *string `pulumi:"storageClassName,optional"`
	// nats-server's container size, a Kubernetes quantity each, set as both its request and its
	// limit: 1 CPU and 2Gi by default. With streamMaxBytes, natsMemory is at least the memory the
	// stream's duplicate window needs at that limit, beside nats-server's idle memory, under its
	// GOMEMLIMIT (hubSizing), and by default that rounded up to a whole Gi, never below 2Gi.
	NatsCpu    *string `pulumi:"natsCpu,optional"`
	NatsMemory *string `pulumi:"natsMemory,optional"`
	// The name of an existing PriorityClass every pod of the component names; none when unset.
	PriorityClassName *string `pulumi:"priorityClassName,optional"`
	// The namespaces admitted to NATS's client port: at least one.
	ClientNamespaces []string `pulumi:"clientNamespaces"`
	// The namespaces admitted to NATS's monitoring port; none when unset. Refused beside
	// privateProjects (monitorBesidePrivateProjects).
	MonitorNamespaces []string `pulumi:"monitorNamespaces,optional"`
	// The namespaces admitted to the exporter's metrics port: gmp-system and gke-gmp-system,
	// Google Managed Prometheus's, when unset.
	MetricsNamespaces []string `pulumi:"metricsNamespaces,optional"`
	// The hub's NATS users, as gcp:NatsHub's; see authorization for what may be empty.
	Users []NATSUserArgs `pulumi:"users,optional"`
	// The user a client presenting no credential becomes, granted core.SessionPermissions.
	SessionUser *SessionUserArgs `pulumi:"sessionUser,optional"`
	// The auth service's callout, as gcp:NatsHub's: unset, the hub renders exactly what it rendered
	// before callouts existed.
	AuthCallout *nats.AuthCalloutArgs `pulumi:"authCallout,optional"`
	// The TLS WebSocket endpoint's private DNS name and certificate Secret. Unset, no listener
	// or WebSocket ingress is rendered.
	Websocket *ClusteredHubWebsocketArgs `pulumi:"websocket,optional"`
	// The deployment may make a Dispatch project private, as gcp:NatsHub's privateProjects.
	PrivateProjects bool `pulumi:"privateProjects,optional"`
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
	HeldRender bool `pulumi:"heldRender,optional"`
	// The credential the hub's servers present to one another on their routes, from a Kubernetes
	// Secret the component names by reference and never reads, and how far the hub requires it
	// (clusteredHubRoute). Unset, routes carry no credential and any server that reaches the route
	// port joins the cluster, as before this input existed.
	RouteAuthorization *ClusteredHubRouteAuthorizationArgs `pulumi:"routeAuthorization,optional"`
	// The session listener the hub runs as a workload of its own, declared outside the tailnet
	// entry: with tailnet the entry's hosts forward the Tailscale Service's port 9020 to it, as
	// they do to tailnet.listener, and its render is tailnet.listener's but for the listener
	// container's token check, which this listener always carries and tailnet.listener carries
	// only with clientNamespaces (clusteredHubListenerCredentialFor); without tailnet it is reached
	// inside the cluster alone, by the pods of listener.clientNamespaces. The hub runs one
	// listener, so this and tailnet.listener are refused together.
	Listener *ClusteredHubListenerArgs `pulumi:"listener,optional"`
	// The hub's tailnet entry: a Tailscale Service serving NATS and the session listener.
	Tailnet *ClusteredHubTailnetArgs `pulumi:"tailnet,optional"`
	// The tailnet auth key the tailnet hosts join with: with tailnet, it or tailnetIdentity, exactly
	// one; refused without.
	TailnetAuthKey pulumi.StringInput `pulumi:"tailnetAuthKey,optional" provider:"secret"`
	// The federated identity the tailnet hosts join with in place of tailnetAuthKey: with tailnet,
	// it or tailnetAuthKey, exactly one; refused without.
	TailnetIdentity *TailnetIdentityArgs `pulumi:"tailnetIdentity,optional"`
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
	ServiceName    string                    `pulumi:"serviceName"`    // the Service's name without svc:
	TailnetDnsName string                    `pulumi:"tailnetDnsName"` // <tailnet>.ts.net
	Tags           []string                  `pulumi:"tags"`           // "tag:<name>", at least one
	Replicas       *int                      `pulumi:"replicas,optional"`
	TailscaleImage string                    `pulumi:"tailscaleImage"` // pinned: <name>@sha256:<digest>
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
	Image string `pulumi:"image"` // pinned: <name>@sha256:<digest>
	// The listener's machine id: tailnet.serviceName by default with tailnet, and required
	// without it. In the seeded mode it names the listener's NATS user, so a dotted one is refused;
	// in the token mode it names no user, so a dotted one is taken, and one holding a space, '*',
	// '>', '/', '=' or a control character, or the id '-', which no BROKER_NATS_SERVICES entry can
	// name, is refused.
	MachineID *string `pulumi:"machineId,optional"`
	// The seeded mode's NATS user: the seed's public key, never the seed, and the Secret in the
	// hub's namespace, and the key in it, holding the seed. Each is required without natsAudience
	// and refused beside it.
	NKey           string `pulumi:"nkey,optional"`
	SeedSecretName string `pulumi:"seedSecretName,optional"`
	SeedSecretKey  string `pulumi:"seedSecretKey,optional"`
	// The token mode: the audience of the projected ServiceAccount token the listener presents to
	// the auth service as its NATS credential, from the file NATS_SERVICE_TOKEN_FILE names. It is
	// the broker's BROKER_NATS_K8S_AUDIENCE, whose BROKER_NATS_SERVICES lists the listener's
	// account, system:serviceaccount:<namespace>:<name>-listener, as a listener of its machine id.
	// Refused without authCallout, beside nkey, seedSecretName or seedSecretKey, holding whitespace
	// or a control character anywhere (the broker trims its own audience, so one with leading or
	// trailing whitespace would never verify), and equal to oidcAudience or oidcIssuer. Unset, the
	// listener runs in the seeded mode, as it always has.
	NatsAudience string `pulumi:"natsAudience,optional"`
	// The namespaces whose pods reach the listener's port at its cluster Service,
	// <name>-listener.<namespace>.svc.cluster.local, which the listener then serves beside the
	// tailnet hosts: none when unset, and at least one without tailnet, where no tailnet host
	// forwards to it.
	ClientNamespaces []string `pulumi:"clientNamespaces,optional"`
	// Any further address a client dials the listener by, beyond <serviceName>.<tailnetDnsName>,
	// which it always serves with tailnet. Only where the listener serves with no credential: one
	// that requires a credential serves /v1 to any Host and reads no ENVOY_ALLOWED_HOSTS, so it
	// refuses this.
	AllowedHosts []string `pulumi:"allowedHosts,optional"`
	// The credential the listener requires of a caller, which it checks itself
	// (ENVOY_OIDC_ISSUER, ENVOY_OIDC_AUDIENCE, ENVOY_OIDC_ACCOUNTS): a projected Kubernetes
	// ServiceAccount token oidcIssuer signed for oidcAudience, whose subject is one oidcAccounts
	// lists, each system:serviceaccount:<namespace>:<name>. All three are required where the
	// listener is the hub's own listener input or has clientNamespaces, since its NetworkPolicy
	// alone would let every pod it admits send as any session, and refused on a tailnet.listener
	// without clientNamespaces, which serves the tailnet hosts with no credential. oidcIssuer is an
	// https URL with no user, query or fragment, an empty one included, such as the hub's own
	// cluster's,
	// https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>.
	// A listener that requires the credential must run legion-envoy-v30.32.0 or later, the first
	// release whose listener reads ENVOY_OIDC_ACCOUNTS: an older one admits every subject the
	// issuer signs for the audience, and image, a digest, says nothing the component could refuse
	// it by.
	OidcIssuer   string   `pulumi:"oidcIssuer,optional"`
	OidcAudience string   `pulumi:"oidcAudience,optional"`
	OidcAccounts []string `pulumi:"oidcAccounts,optional"`
	// The limit on the messages each agent session sends through the listener: how many a minute,
	// from 1 to 60000, and how many at once, at least 1 and only with a rate. Unset, there is no
	// limit, and a rate with no burst takes the rate as its burst.
	SenderMessagesPerMinute *int `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int `pulumi:"senderMessageBurst,optional"`
	// The listener container's size, a Kubernetes quantity each, set as both its request and its
	// limit: 500m and 1Gi by default.
	Cpu    *string `pulumi:"cpu,optional"`
	Memory *string `pulumi:"memory,optional"`
	// How the listener names the JetStream consumers it creates, ENVOY_CONSUMER_NAMES: "fixed" or
	// "fresh". Unset renders no variable, and the listener runs fixed; any other value is refused
	// (core.CheckConsumerNames). The listener reads it only at its start, so a change rolls its pod.
	ConsumerNames string `pulumi:"consumerNames,optional"`
	// The writer hold's update rule (heldReplacement): true recreates the listener's Deployment,
	// so its old pod stops before the new one starts, and lets the apply finish without waiting for
	// the new pod, whose startup probe cannot pass while the hold refuses its NATS connection. Unset
	// or false, the Deployment rolls, the new pod surged in before the old one stops, and the apply
	// waits for it, as it always has.
	ReplaceUnderHold bool `pulumi:"replaceUnderHold,optional"`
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
	ServiceUrl      pulumi.StringOutput    `pulumi:"serviceUrl"`      // nats://<serviceName>.<namespace>.svc.cluster.local:4222
	PodSelector     pulumi.StringMapOutput `pulumi:"podSelector"`     // the hub pods' selector labels
	StatefulSetName pulumi.StringOutput    `pulumi:"statefulSetName"` // name
	// With tailnet: nats://<tailnet.serviceName>.<tailnetDnsName>:4222 and http://…:9020; null
	// without. They take no optional tag: pulumi-go-provider v1.7.0 (introspect.StructToMap) and
	// the SDK's construct result key a component's outputs by the whole pulumi tag, so
	// "tailnetNatsUrl,optional" would be the output's name.
	TailnetNatsUrl  pulumi.StringPtrOutput `pulumi:"tailnetNatsUrl"`
	TailnetEnvoyUrl pulumi.StringPtrOutput `pulumi:"tailnetEnvoyUrl"`
}

// clusteredHubSettings are the hub's plain inputs, validated, with the defaults applied, and what
// they alone render, so all of it is known at preview: the users' auth.conf and, with a session
// listener, the listener's environment.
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
	podAnnotations map[string]string
	// privateProjects is the input of that name: the chart waits on the hub pods' NetworkPolicy
	// beside it (newClusteredHubKubernetes).
	privateProjects bool
	websocket       *ClusteredHubWebsocketArgs
	// route is the resolved route credential, nil without routeAuthorization.
	route    *clusteredHubRoute
	tailnet  *clusteredHubTailnet
	listener *clusteredHubListener
}

// clusteredHubSize is each hub pod's volume, JetStream's file store within it, nats-server's
// container size, and the GOMEMLIMIT it runs under (clusteredHubGoMemLimit).
type clusteredHubSize struct {
	diskSizeGb, maxFileStoreGb      int
	natsCPU, natsMemory, goMemLimit string
}

// clusteredHubRoute is the resolved routeAuthorization: the Secret and key the nats container's
// route password comes from, and the stage the rendering has reached.
type clusteredHubRoute struct {
	secretName, secretKey string
	stage                 clusteredHubRouteStage
}

// clusteredHubTailnet is the resolved tailnet entry, nil without tailnet.
type clusteredHubTailnet struct {
	serviceName, tailnetDNSName string
	tags                        []string
	replicas                    int
	tailscaleImage              string
	identity                    *TailnetIdentityArgs
	natsURL, envoyURL           string
}

// clusteredHubSeededInput names the first plain string input of args that holds an nkey seed
// (bus.HoldsSeed), by its path and never its value. Every one of them reaches a Kubernetes object,
// the chart's values or a refusal that quotes it, and each user's machine id becomes that user's
// rules before core sees them, as seededInput says of gcp:NatsHub's; the authCallout's fields are
// named by the hub's own path, as gcp:NatsHub names them (calloutSeedFields). A user's name, nkey
// and rule entries, the session user's, and the listener's nkey are core's to refuse, as they are
// for gcp:NatsHub; kubeconfig and tailnetAuthKey are Inputs, checked once they resolve.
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

// newClusteredHubSettings validates args and renders what the plain inputs alone decide. Every
// refusal is a core.InputError naming the input, a seed in any plain string input first. Beside
// privateProjects a session listener in the token mode that serves /v1 with no credential is
// refused (openListenerBesidePrivateProjects), as the monitoring port open to a namespace is.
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

// monitorBesidePrivateProjects refuses monitorNamespaces beside privateProjects. nats-server's
// monitoring port answers /connz, /subsz and /jsz with no authentication (v2.15.1
// server/monitor.go), naming the subjects, connections and consumers of every client, a private
// project's among them, to every pod of each namespace the NetworkPolicy admits to it. No reader
// needs that reach: the kubelet probes from the pod's own node, which the NetworkPolicy does not
// fence; the exporter in each pod reads localhost:8222; an operator's kubectl port-forward and exec
// reach the pod through the API server; and Managed Prometheus scrapes the exporter's own port,
// metricsNamespaces'.
func monitorBesidePrivateProjects(namespaces []string) error {
	return core.InputErrorf("monitorNamespaces", "monitorNamespaces and privateProjects: nats-server's monitoring port, 8222, answers /connz, /subsz and /jsz with no authentication, "+
		"naming the subjects, connections and consumers of every client, a private project's among them, to every pod of %q; "+
		"leave monitorNamespaces empty: the kubelet's probes, the exporter in each pod, kubectl port-forward and exec, and Managed Prometheus need none of it", namespaces)
}

// openListenerBesidePrivateProjects refuses privateProjects beside a session listener in the token
// mode that requires no credential on /v1: a tailnet.listener with no clientNamespaces
// (clusteredHubListenerCredentialFor), which renders ENVOY_API_ALLOW_UNAUTHENTICATED
// (clusteredHubListenerEnv). Its /v1 serves the sessions and messages of every project, a private
// project's among them, to every caller that reaches it with no credential at all, and what keeps
// it to the tailnet hosts is its NetworkPolicy alone, as the monitoring port's reach is
// (monitorBesidePrivateProjects). A token-mode listener that requires a credential of every
// caller, the hub's own listener input or a tailnet.listener with clientNamespaces, is accepted.
// The seeded listener is core's to refuse beside privateProjects, for the user whose seed the hub
// stores, so this refusal reads the token mode alone.
func openListenerBesidePrivateProjects() error {
	return core.InputErrorf("tailnet.listener", "tailnet.listener and privateProjects: a tailnet.listener with no clientNamespaces serves /v1 with no credential (ENVOY_API_ALLOW_UNAUTHENTICATED), "+
		"answering the sessions and messages of every project, a private project's among them, to every caller the tailnet hosts forward; "+
		"declare it as listener, or give it clientNamespaces with oidcIssuer, oidcAudience and oidcAccounts: either way the listener requires every caller's projected ServiceAccount token")
}

// hubSizing resolves each hub pod's volume (diskSizeGb), JetStream's file store within it
// (maxFileStoreGb), nats-server's container size (natsCpu, natsMemory) and its GOMEMLIMIT. The
// file store stays below the volume, which the filesystem's own overhead takes part of. A store at
// or above the volume is refused naming both inputs: maxFileStoreGb when it was given, diskSizeGb
// when the store is its default. The container's size is refused where Autopilot would not run
// the pod as rendered (clusteredHubPod).
//
// Without streamMaxBytes, the volume is 10 GiB, the store ⌊0.9 × diskSizeGb⌋ and at least 1, and
// nats-server's memory 2Gi. With streamMaxBytes, which newClusteredHubSettings has checked is at
// least 1, the sizes follow the measurement above:
//   - the store holds S (clusteredHubStoreBytes), the stream at its limit, the KV buckets' budget
//     and the Raft log's headroom: ⌈S⌉ GiB by default, and an explicit maxFileStoreGb below S is
//     refused naming it and streamMaxBytes, since JetStream refuses to create a stream past
//     max_file_store;
//   - the volume is ⌈maxFileStoreGb / 0.9⌉ GiB by default, and at least maxFileStoreGb + 1;
//   - nats-server's memory holds F (clusteredHubMemoryFloor), the duplicate window's message ids
//     at the limit and the server's idle memory under its GOMEMLIMIT: ⌈F⌉ in whole Gi by default,
//     never below 2Gi, and an explicit natsMemory below F is refused naming it and
//     streamMaxBytes.
func hubSizing(args *ClusteredNatsHubArgs) (clusteredHubSize, error) {
	defaultMemoryGi := int64(defaultClusteredHubNatsMemoryGi)
	var limit, storeGiB, memoryFloor, memoryFloorGiB *big.Rat // streamMaxBytes, S in GiB, F in bytes and in GiB; nil without streamMaxBytes
	var storeGb int                                           // ⌈S⌉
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
	memory, _ := quantityValue(size.natsMemory) // a quantity: autopilotPodSize has read it
	if memoryFloor != nil && memory.Cmp(memoryFloor) < 0 {
		messages := new(big.Rat).Quo(limit, clusteredHubMeanMessageBytes)
		return clusteredHubSize{}, core.InputErrorf("natsMemory", "natsMemory %q is below the %s GiB that streamMaxBytes %d needs: nats-server holds the id of each of the stream's %s messages at that limit for its duplicate window, %s B each, beside its idle memory, and runs with GOMEMLIMIT at 80%% of natsMemory; leave it unset for %dGi",
			size.natsMemory, ceilDecimals(memoryFloorGiB, 2), *args.StreamMaxBytes,
			messages.FloatString(0), clusteredHubMessageIDBytes.FloatString(1), defaultMemoryGi)
	}
	size.goMemLimit = clusteredHubGoMemLimit(memory)
	return size, nil
}

// clusteredHubStoreBytes is S, the file store a stream of byte limit limit needs, in bytes: the
// limit, the KV buckets' budget and the Raft log's headroom on the limit.
func clusteredHubStoreBytes(limit *big.Rat) *big.Rat {
	store := new(big.Rat).Mul(limit, clusteredHubRaftHeadroom)
	return store.Add(store, limit).Add(store, clusteredHubKVBytes)
}

// clusteredHubMemoryFloor is F, the least memory nats-server's container takes for a stream of
// byte limit limit, in bytes: the stream's message count at the limit (limit over the mean stored
// message size) times the heap each retained message id takes in the duplicate map, plus the
// server's idle memory, over the GOMEMLIMIT fraction, so that heap fits under GOMEMLIMIT.
func clusteredHubMemoryFloor(limit *big.Rat) *big.Rat {
	floor := new(big.Rat).Quo(limit, clusteredHubMeanMessageBytes)
	floor.Mul(floor, clusteredHubMessageIDBytes).Add(floor, clusteredHubIdleMemory)
	return floor.Quo(floor, clusteredHubGoMemLimitFraction)
}

// clusteredHubGoMemLimit is nats-server's GOMEMLIMIT for a container memory limit of memory
// bytes: ⌊80% of memory⌋ in whole MiB, written with the MiB suffix Go's runtime reads.
func clusteredHubGoMemLimit(memory *big.Rat) string {
	limit := new(big.Rat).Mul(memory, clusteredHubGoMemLimitFraction)
	limit.Quo(limit, new(big.Rat).SetInt64(1<<20))
	return new(big.Int).Quo(limit.Num(), limit.Denom()).String() + "MiB"
}

// gibibyte is 1 GiB in bytes.
var gibibyte = new(big.Rat).SetInt64(1 << 30)

// ceilRat is ⌈r⌉ for r ≥ 0.
func ceilRat(r *big.Rat) *big.Int {
	q, m := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

// ceilDecimals writes r ≥ 0 rounded up to decimals places, so a least size a refusal quotes is
// never below the size it stands for.
func ceilDecimals(r *big.Rat, decimals int) string {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	scaled := ceilRat(new(big.Rat).Mul(r, new(big.Rat).SetInt(scale)))
	return new(big.Rat).SetFrac(scaled, scale).FloatString(decimals)
}

// ninetyPercent is ⌊0.9 × n⌋ for n ≥ 0, n − ⌈n / 10⌉, computed without overflow. A negative n gives
// a negative result, which the caller raises to 1.
func ninetyPercent(n int) int {
	tenth := n / 10
	if n%10 > 0 {
		tenth++
	}
	return n - tenth
}

// tenNinths is ⌈n / 0.9⌉ for n ≥ 1, n + ⌈n / 9⌉, and so at least n + 1: false when it exceeds an
// int.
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

// clusteredHubPod resolves natsCpu and natsMemory, nats-server's request and limit, natsMemory
// defaultMemory when unset, and refuses a size at which Autopilot would not run the hub pod as
// rendered, with the reloader's and the exporter's fixed sizes beside it (autopilotPodSize).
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

// checkNamespaces refuses an entry of input, a list of namespaces, that is not a DNS label or
// repeats an earlier one, naming input and the entry's index.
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

// newClusteredHubTailnet resolves the tailnet entry: nil without tailnet, where tailnetAuthKey and
// tailnetIdentity, which only the tailnet hosts use, are refused; with it, exactly one of the two,
// and the identity's fields judged (checkTailnetIdentity). Its session listener, which its hosts
// forward the Tailscale Service's port 9020 to, is resolved apart, wherever it is declared
// (newClusteredHubListenerSettings).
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
	// The name is quoted in every refusal below and the component registers under it, so a seed
	// there is refused first, as NewNatsHub refuses one in its own name.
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
	// Registering replaces every output field with one the engine's answer resolves, so the
	// outputs are set after it.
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
