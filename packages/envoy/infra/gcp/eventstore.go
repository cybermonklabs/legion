package gcp

import (
	"fmt"
	"strconv"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/internal/bus"
)

// eventStoreType is the component's token, for the reason clusteredHubType gives.
const eventStoreType = "envoy-infra:gcp:EventStore"

const (
	defaultEventStoreName = "event-store"
	// maxEventStoreNameBytes keeps the longest name the component derives, the reader's
	// Deployment <name>-reader, within the 52 bytes a StatefulSet's or Deployment's name may have,
	// as gcp:ClusteredNatsHub keeps its <name>-listener.
	maxEventStoreNameBytes  = 52 - len("-reader")
	defaultEventStoreDiskGb = 100
	// minEventStoreDiskGb is the least size of a pd-balanced disk.
	minEventStoreDiskGb     = 10
	defaultEventStoreCPU    = "2"
	defaultEventStoreMemory = "8Gi"
	// The access-sync sidecar's fixed size: clickhouse-client, run for one small query every
	// 30 seconds.
	eventStoreAccessSyncCPU    = "100m"
	eventStoreAccessSyncMemory = "256Mi"
	// The reader's fixed size: Redpanda Connect inserting at most 100 messages at a time, at
	// Autopilot's least pod size.
	eventStoreReaderCPU    = "250m"
	eventStoreReaderMemory = "512Mi"
	// maxEventStoreReplicas is the most servers a store runs: as many as the Keeper ensemble has
	// members, one for each zone of a region of three.
	maxEventStoreReplicas = 3
)

// EventStoreArgs are the inputs of an envoy-infra:gcp:EventStore. Every field of a plain Go type
// is a value the consumer's program knows when it runs; kubeconfig and natsUrls may come from
// another resource or stack.
type EventStoreArgs struct {
	// The kubeconfig of the cluster the store runs on, from which the component builds its own
	// Kubernetes provider.
	Kubeconfig pulumi.StringInput `pulumi:"kubeconfig" provider:"secret"`
	// The existing namespace the store runs in; the component never creates it.
	Namespace string `pulumi:"namespace"`
	// The StatefulSet's and its headless Service's name, and the stem of every other child's: a
	// DNS-1035 label of at most 45 bytes. event-store when unset.
	Name *string `pulumi:"name,optional"`
	// The ClickHouse server, pinned: <name>@sha256:<digest>. It also runs the access-sync sidecar.
	Image string `pulumi:"image"`
	// Redpanda Connect, the bus reader, pinned: <name>@sha256:<digest>.
	ReaderImage string `pulumi:"readerImage"`
	// The server's volume in whole GiB, at least 10: 100 when unset.
	DiskSizeGb *int `pulumi:"diskSizeGb,optional"`
	// The volume's StorageClass. Unset, the component declares its own: pd-balanced, reclaim
	// policy Retain, bound when the pod is scheduled, and expandable.
	StorageClassName *string `pulumi:"storageClassName,optional"`
	// The server container's size, a Kubernetes quantity each, set as both its request and its
	// limit: 2 CPU and 8Gi when unset.
	Cpu    *string `pulumi:"cpu,optional"`
	Memory *string `pulumi:"memory,optional"`
	// The NATS servers the reader reads the bus from, at least one.
	NatsUrls pulumi.StringArrayInput `pulumi:"natsUrls"`
	// The existing Secret in namespace, and its key, holding the reader's NATS nkey seed, which
	// the component mounts by reference and never reads.
	NatsSeedSecretName string `pulumi:"natsSeedSecretName"`
	NatsSeedSecretKey  string `pulumi:"natsSeedSecretKey"`
	// The namespaces admitted to the server's HTTP and native ports: at least one.
	ClientNamespaces []string `pulumi:"clientNamespaces"`
	// How many ClickHouse servers run, each a replica of the database events: 1, 2 or 3, 1 when
	// unset. Above 1, ClickHouse Keeper runs as a StatefulSet of three pods of its own. A running
	// store moves between 1 and more only by a backup and a restore (README.md).
	Replicas *int `pulumi:"replicas,optional"`
	// A scheduled backup of the store into a Cloud Storage bucket; unset, none. It needs the
	// consumer's gcp provider.
	Backup *EventStoreBackupArgs `pulumi:"backup,optional"`
}

// EventStoreBackupArgs is gcp:EventStore's backup: when it runs, how many backups it keeps, and
// the bucket it writes them to.
type EventStoreBackupArgs struct {
	// When the backup runs, a Kubernetes CronJob schedule in UTC: five fields, or a macro such as
	// @daily.
	Schedule string `pulumi:"schedule"`
	// How many backups the prefix keeps, the newest: 7 when unset, 1 to 1000.
	Keep *int `pulumi:"keep,optional"`
	// An existing bucket the deployment owns, which the backups go to, by name, which may come
	// from another resource; unset, the component makes one in location.
	Bucket pulumi.StringInput `pulumi:"bucket,optional"`
	// The location of the bucket the component makes, such as us-central1; refused with bucket.
	Location *string `pulumi:"location,optional"`
	// The prefix of each backup's object name: lowercase letters, digits, '.', '_' and '-' in
	// segments, each ending in '/'. events/ when unset.
	Prefix *string `pulumi:"prefix,optional"`
	// The id of the Google service account the component makes for the backups, which the
	// servers sign their writes with and the backup job its deletes: <name>-backup when unset.
	AccountId *string `pulumi:"accountId,optional"`
}

func (b *EventStoreBackupArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "EventStoreBackup")
}

// EventStore is Legion's event store on a Kubernetes cluster: ClickHouse, one server with
// ClickHouse Keeper inside it or several beside a Keeper ensemble, the bus reader beside it, and
// with backup, the scheduled backup.
type EventStore struct {
	pulumi.ResourceState
	Namespace     pulumi.StringOutput `pulumi:"namespace"`
	HttpUrl       pulumi.StringOutput `pulumi:"httpUrl"`       // http://<name>.<namespace>.svc.cluster.local:8123
	NativeAddress pulumi.StringOutput `pulumi:"nativeAddress"` // <name>.<namespace>.svc.cluster.local:9000
	// The schema runner's login, Dispatch's DISPATCH_CLICKHOUSE_SCHEMA_USER and its password.
	SchemaUser     pulumi.StringOutput `pulumi:"schemaUser"`
	SchemaPassword pulumi.StringOutput `pulumi:"schemaPassword" provider:"secret"`
	// The login of the role legion_reader and its password.
	ReaderUser     pulumi.StringOutput `pulumi:"readerUser"`
	ReaderPassword pulumi.StringOutput `pulumi:"readerPassword" provider:"secret"`
	// The login of the role legion_dispatch_reader and its password.
	DispatchReaderUser     pulumi.StringOutput `pulumi:"dispatchReaderUser"`
	DispatchReaderPassword pulumi.StringOutput `pulumi:"dispatchReaderPassword" provider:"secret"`
	// With backup, the bucket the backups are in and the prefix of their names; empty without.
	BackupBucket pulumi.StringOutput `pulumi:"backupBucket"`
	BackupPrefix pulumi.StringOutput `pulumi:"backupPrefix"`
}

// eventStoreSettings are the store's plain inputs, validated, with the defaults applied, and what
// they alone render, so all of it is known at preview.
type eventStoreSettings struct {
	name, namespace               string
	image, readerImage            string
	diskSizeGb                    int
	storageClassName              string // "" for the component's own class
	cpu, memory                   string
	seedSecretName, seedSecretKey string
	clientNamespaces              []string
	configXML, accessSync         string
	readerConfig                  string
	// replicas is the servers' count; keeperHosts, above one, the Keeper ensemble's members.
	replicas    int
	keeperHosts []string
	backup      *eventStoreBackup // nil without backup
}

// address is the server's in-cluster DNS name, its headless Service's.
func (s eventStoreSettings) address() string {
	return clusterLocal(s.name, s.namespace)
}

func (s eventStoreSettings) httpURL() string {
	return "http://" + s.address() + ":" + strconv.Itoa(eventstore.HTTPPort)
}

func (s eventStoreSettings) nativeAddress() string {
	return s.address() + ":" + strconv.Itoa(eventstore.NativePort)
}

// eventStoreSeededInput names the first plain string input of args that holds an nkey seed
// (bus.HoldsSeed), by its path and never its value: each reaches a Kubernetes object or a refusal
// that quotes it. kubeconfig and natsUrls are Inputs, checked once they resolve.
func eventStoreSeededInput(args *EventStoreArgs) (string, bool) {
	type field struct{ path, value string }
	fields := []field{
		{"namespace", args.Namespace}, {"image", args.Image}, {"readerImage", args.ReaderImage},
		{"natsSeedSecretName", args.NatsSeedSecretName}, {"natsSeedSecretKey", args.NatsSeedSecretKey},
	}
	for path, value := range map[string]*string{"name": args.Name, "storageClassName": args.StorageClassName, "cpu": args.Cpu, "memory": args.Memory} {
		if value != nil {
			fields = append(fields, field{path, *value})
		}
	}
	for i, namespace := range args.ClientNamespaces {
		fields = append(fields, field{fmt.Sprintf("clientNamespaces[%d]", i), namespace})
	}
	if b := args.Backup; b != nil {
		fields = append(fields, field{"backup.schedule", b.Schedule})
		for path, value := range map[string]*string{"backup.location": b.Location, "backup.prefix": b.Prefix, "backup.accountId": b.AccountId} {
			if value != nil {
				fields = append(fields, field{path, *value})
			}
		}
	}
	for _, f := range fields {
		if bus.HoldsSeed(f.value) {
			return f.path, true
		}
	}
	return "", false
}

// newEventStoreSettings validates args and renders what the plain inputs alone decide. Every
// refusal is a core.InputError naming the input, a seed in any plain string input first.
func newEventStoreSettings(args *EventStoreArgs) (eventStoreSettings, error) {
	if input, ok := eventStoreSeededInput(args); ok {
		return eventStoreSettings{}, core.InputErrorf(seedInput(input), "%w", core.SeedRefusal(input))
	}
	if args.Kubeconfig == nil {
		return eventStoreSettings{}, core.InputErrorf("kubeconfig", "kubeconfig is required: the store builds its own Kubernetes provider from it")
	}
	if args.NatsUrls == nil {
		return eventStoreSettings{}, core.InputErrorf("natsUrls", "natsUrls is required: the reader reads the bus from those NATS servers")
	}
	s := eventStoreSettings{name: defaultEventStoreName, namespace: args.Namespace, diskSizeGb: defaultEventStoreDiskGb}
	if args.Name != nil {
		s.name = *args.Name
	}
	if len(s.name) > maxEventStoreNameBytes || !dns1035LabelRule.MatchString(s.name) {
		return eventStoreSettings{}, core.InputErrorf("name", "name %q must be a DNS-1035 label of at most %d bytes, a letter first: it names the headless Service, which Kubernetes holds to that shape, and <name>-reader must stay within the 52 bytes a Deployment's name may have",
			s.name, maxEventStoreNameBytes)
	}
	if !dnsLabel(s.namespace) {
		return eventStoreSettings{}, core.InputErrorf("namespace", "namespace %q must be a DNS label", s.namespace)
	}
	for _, image := range []struct{ input, ref string }{{"image", args.Image}, {"readerImage", args.ReaderImage}} {
		if !imageRule.MatchString(image.ref) {
			return eventStoreSettings{}, core.InputErrorf(image.input, "%s %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", image.input, image.ref)
		}
	}
	s.image, s.readerImage = args.Image, args.ReaderImage
	if args.DiskSizeGb != nil {
		if *args.DiskSizeGb < minEventStoreDiskGb {
			return eventStoreSettings{}, core.InputErrorf("diskSizeGb", "diskSizeGb %d must be at least %d, the least size of a pd-balanced disk", *args.DiskSizeGb, minEventStoreDiskGb)
		}
		s.diskSizeGb = *args.DiskSizeGb
	}
	if args.StorageClassName != nil {
		if !dnsSubdomain(*args.StorageClassName) {
			return eventStoreSettings{}, core.InputErrorf("storageClassName", "storageClassName %q must be a DNS subdomain, the shape of a StorageClass's name; leave it unset for the component's own class", *args.StorageClassName)
		}
		s.storageClassName = *args.StorageClassName
	}
	var err error
	if s.cpu, s.memory, err = autopilotPodSize(autopilotPod{
		name:     "the server pod",
		cpuInput: "cpu", memoryInput: "memory",
		cpu: args.Cpu, memory: args.Memory,
		defaultCPU: defaultEventStoreCPU, defaultMemory: defaultEventStoreMemory,
		memoryExamples: "8Gi or 8192Mi",
		sidecars:       []autopilotSidecar{{name: "the access-sync sidecar", cpu: eventStoreAccessSyncCPU, memory: eventStoreAccessSyncMemory}},
	}); err != nil {
		return eventStoreSettings{}, err
	}
	if !dnsSubdomain(args.NatsSeedSecretName) {
		return eventStoreSettings{}, core.InputErrorf("natsSeedSecretName", "natsSeedSecretName %q must be a DNS subdomain, the name of a Secret in namespace %s", args.NatsSeedSecretName, s.namespace)
	}
	if !isSecretKey(args.NatsSeedSecretKey) {
		return eventStoreSettings{}, core.InputErrorf("natsSeedSecretKey", "natsSeedSecretKey %q must match %s", args.NatsSeedSecretKey, secretKeyRule)
	}
	s.seedSecretName, s.seedSecretKey = args.NatsSeedSecretName, args.NatsSeedSecretKey
	if len(args.ClientNamespaces) == 0 {
		return eventStoreSettings{}, core.InputErrorf("clientNamespaces", "clientNamespaces needs at least one namespace: no other pod reaches the server's HTTP and native ports")
	}
	if err := checkNamespaces("clientNamespaces", args.ClientNamespaces); err != nil {
		return eventStoreSettings{}, err
	}
	s.clientNamespaces = args.ClientNamespaces
	s.replicas = 1
	if args.Replicas != nil {
		if *args.Replicas < 1 || *args.Replicas > maxEventStoreReplicas {
			return eventStoreSettings{}, core.InputErrorf("replicas", "replicas %d must be 1, 2 or %d: each server is a replica of the whole store, and more than %d buys no read the others cannot answer", *args.Replicas, maxEventStoreReplicas, maxEventStoreReplicas)
		}
		s.replicas = *args.Replicas
	}
	s.configXML = eventstore.ConfigXML()
	if s.replicas > 1 {
		s.keeperHosts = eventStoreKeeperHosts(s)
		s.configXML = eventstore.EnsembleConfigXML(s.keeperHosts)
	}
	if s.backup, err = resolveEventStoreBackup(s.name, args.Backup); err != nil {
		return eventStoreSettings{}, err
	}
	s.accessSync, s.readerConfig = eventstore.AccessSync(), eventstore.ReaderConfig()
	return s, nil
}

// NewEventStore registers an event store. It refuses a seed in its name, then every invalid plain
// input, then requires the random provider, which its passwords take, and with backup the gcp
// provider, which its bucket and Google account take, all before it registers anything; then it
// registers its passwords, with backup its Google objects (newEventStoreBackupCloud), and its
// Kubernetes children on the provider it builds from kubeconfig (newEventStoreKubernetes), and
// sets the outputs after the component registers.
func NewEventStore(ctx *pulumi.Context, name string, args *EventStoreArgs, opts ...pulumi.ResourceOption) (*EventStore, error) {
	// The name is quoted in every refusal below and the component registers under it, so a seed
	// there is refused first, as NewNatsHub refuses one in its own name.
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", eventStoreType, core.SeedRefusal("the component's name"))
	}
	s, err := newEventStoreSettings(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", eventStoreType, name, err)
	}
	if err := providers.Require(ctx.Context(), eventStoreType, "random", opts...); err != nil {
		return nil, err
	}
	if s.backup != nil {
		if err := providers.Require(ctx.Context(), eventStoreType, "gcp", opts...); err != nil {
			return nil, err
		}
	}

	comp := &EventStore{}
	if err := ctx.RegisterComponentResource(eventStoreType, name, comp, opts...); err != nil {
		return nil, err
	}
	passwords, err := newEventStorePasswords(ctx, comp, s)
	if err != nil {
		return nil, err
	}
	var cloud *eventStoreBackupCloud
	if s.backup != nil {
		if cloud, err = newEventStoreBackupCloud(ctx, comp, name, s); err != nil {
			return nil, err
		}
	}
	// Registering replaces every output field with one the engine's answer resolves, so the
	// outputs are set after it.
	comp.Namespace = pulumi.String(s.namespace).ToStringOutput()
	comp.HttpUrl = pulumi.String(s.httpURL()).ToStringOutput()
	comp.NativeAddress = pulumi.String(s.nativeAddress()).ToStringOutput()
	comp.SchemaUser = pulumi.String(eventstore.SchemaUser).ToStringOutput()
	comp.SchemaPassword = pulumi.ToSecret(passwords.schema).(pulumi.StringOutput)
	comp.ReaderUser = pulumi.String(eventstore.ReaderUser).ToStringOutput()
	comp.ReaderPassword = pulumi.ToSecret(passwords.reader).(pulumi.StringOutput)
	comp.DispatchReaderUser = pulumi.String(eventstore.DispatchReaderUser).ToStringOutput()
	comp.DispatchReaderPassword = pulumi.ToSecret(passwords.dispatchReader).(pulumi.StringOutput)
	comp.BackupBucket, comp.BackupPrefix = pulumi.String("").ToStringOutput(), pulumi.String("").ToStringOutput()
	if cloud != nil {
		comp.BackupBucket, comp.BackupPrefix = cloud.bucket, pulumi.String(s.backup.prefix).ToStringOutput()
	}
	if err := newEventStoreKubernetes(ctx, comp, name, args, s, passwords, cloud); err != nil {
		return nil, err
	}
	return comp, nil
}
