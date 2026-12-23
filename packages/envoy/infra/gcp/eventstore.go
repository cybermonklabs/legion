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

const eventStoreType = "envoy-infra:gcp:EventStore"

const (
	defaultEventStoreName      = "event-store"
	maxEventStoreNameBytes     = 52 - len("-reader")
	defaultEventStoreDiskGb    = 100
	minEventStoreDiskGb        = 10
	defaultEventStoreCPU       = "2"
	defaultEventStoreMemory    = "8Gi"
	eventStoreAccessSyncCPU    = "100m"
	eventStoreAccessSyncMemory = "256Mi"
	eventStoreReaderCPU        = "250m"
	eventStoreReaderMemory     = "512Mi"
	maxEventStoreReplicas      = 3
)

// EventStoreArgs are the inputs of an envoy-infra:gcp:EventStore. Every field of a plain Go type
// is a value the consumer's program knows when it runs; kubeconfig and natsUrls may come from
// another resource or stack.
type EventStoreArgs struct {
	Kubeconfig         pulumi.StringInput      `pulumi:"kubeconfig" provider:"secret"`
	Namespace          string                  `pulumi:"namespace"`
	Name               *string                 `pulumi:"name,optional"`
	Image              string                  `pulumi:"image"`
	ReaderImage        string                  `pulumi:"readerImage"`
	DiskSizeGb         *int                    `pulumi:"diskSizeGb,optional"`
	StorageClassName   *string                 `pulumi:"storageClassName,optional"`
	Cpu                *string                 `pulumi:"cpu,optional"`
	Memory             *string                 `pulumi:"memory,optional"`
	NatsUrls           pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsSeedSecretName string                  `pulumi:"natsSeedSecretName"`
	NatsSeedSecretKey  string                  `pulumi:"natsSeedSecretKey"`
	ClientNamespaces   []string                `pulumi:"clientNamespaces"`
	Replicas           *int                    `pulumi:"replicas,optional"`
	Backup             *EventStoreBackupArgs   `pulumi:"backup,optional"`
}

// EventStoreBackupArgs is gcp:EventStore's backup: when it runs, how many backups it keeps, and
// the bucket it writes them to.
type EventStoreBackupArgs struct {
	Schedule  string             `pulumi:"schedule"`
	Keep      *int               `pulumi:"keep,optional"`
	Bucket    pulumi.StringInput `pulumi:"bucket,optional"`
	Location  *string            `pulumi:"location,optional"`
	Prefix    *string            `pulumi:"prefix,optional"`
	AccountId *string            `pulumi:"accountId,optional"`
}

func (b *EventStoreBackupArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "EventStoreBackup")
}

// EventStore is Legion's event store on a Kubernetes cluster: ClickHouse, one server with
// ClickHouse Keeper inside it or several beside a Keeper ensemble, the bus reader beside it, and
// with backup, the scheduled backup.
type EventStore struct {
	pulumi.ResourceState
	Namespace              pulumi.StringOutput `pulumi:"namespace"`
	HttpUrl                pulumi.StringOutput `pulumi:"httpUrl"`
	NativeAddress          pulumi.StringOutput `pulumi:"nativeAddress"`
	SchemaUser             pulumi.StringOutput `pulumi:"schemaUser"`
	SchemaPassword         pulumi.StringOutput `pulumi:"schemaPassword" provider:"secret"`
	ReaderUser             pulumi.StringOutput `pulumi:"readerUser"`
	ReaderPassword         pulumi.StringOutput `pulumi:"readerPassword" provider:"secret"`
	DispatchReaderUser     pulumi.StringOutput `pulumi:"dispatchReaderUser"`
	DispatchReaderPassword pulumi.StringOutput `pulumi:"dispatchReaderPassword" provider:"secret"`
	BackupBucket           pulumi.StringOutput `pulumi:"backupBucket"`
	BackupPrefix           pulumi.StringOutput `pulumi:"backupPrefix"`
}

type eventStoreSettings struct {
	name, namespace               string
	image, readerImage            string
	diskSizeGb                    int
	storageClassName              string
	cpu, memory                   string
	seedSecretName, seedSecretKey string
	clientNamespaces              []string
	configXML, accessSync         string
	readerConfig                  string
	replicas                      int
	keeperHosts                   []string
	backup                        *eventStoreBackup
}

func (s eventStoreSettings) address() string {
	return clusterLocal(s.name, s.namespace)
}

func (s eventStoreSettings) httpURL() string {
	return "http://" + s.address() + ":" + strconv.Itoa(eventstore.HTTPPort)
}

func (s eventStoreSettings) nativeAddress() string {
	return s.address() + ":" + strconv.Itoa(eventstore.NativePort)
}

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
