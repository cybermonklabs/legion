package aws

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

// dispatchType is the component's token.
const dispatchType = "envoy-infra:aws:Dispatch"

// DispatchArgs are the inputs of an envoy-infra:aws:Dispatch: native Dispatch on ECS Fargate with
// its database, its buckets, its nightly backup and its alarms. Only what has no safe value is
// required: the image, the Envoy it talks to, and one way in (listener or tailnet). Every other
// input names an existing piece or sets a value; left out, the component makes the piece or
// derives the value from its name and namePrefix (resolveDispatch).
type DispatchArgs struct {
	// The image every Dispatch task runs, by digest; webDist the web app folder in it the server
	// serves (DISPATCH_WEB_DIST) and the asset copy reads; unset, the image's default.
	Image   string `pulumi:"image"`
	WebDist string `pulumi:"webDist,optional"`

	// Envoy: the NATS URL and the listener's URL and API token Dispatch calls.
	NatsUrl                pulumi.StringInput `pulumi:"natsUrl"`
	EnvoyUrl               pulumi.StringInput `pulumi:"envoyUrl"`
	EnvoyApiTokenSecretArn pulumi.StringInput `pulumi:"envoyApiTokenSecretArn"`

	// EventStore is the event store's ClickHouse, whose event schema Dispatch applies once its own
	// migrations have run; unset, Dispatch runs without one. Its three fields are Inputs, since
	// envoy-infra:aws:EventStore's httpUrl, schemaUser and schemaPasswordSecretArn outputs give
	// them. Dispatch reaches the store's port through a peers entry naming the store's group.
	EventStore *DispatchEventStoreArgs `pulumi:"eventStore,optional"`

	// Naming. Physical names are <namePrefix><name>[-<part>]; secrets are named
	// <secretNamePrefix><part>, <namePrefix><name>/ unset; roles sit under iamPath, /<name>/ unset.
	NamePrefix       string            `pulumi:"namePrefix,optional"`
	SecretNamePrefix string            `pulumi:"secretNamePrefix,optional"`
	IamPath          string            `pulumi:"iamPath,optional"`
	BaseTags         map[string]string `pulumi:"baseTags,optional"` // the component adds `service`
	// The logical name prefix of the backup bucket's resources; unset: <name>-backup.
	BackupLogicalNamePrefix string `pulumi:"backupLogicalNamePrefix,optional"`
	// The backup bucket's physical name; unset: <namePrefix><name>-pg-backups.
	BackupBucketName string `pulumi:"backupBucketName,optional"`
	// The two CloudWatch namespaces Dispatch's and the backup's metrics go to; unset:
	// Dispatch/<name> and Dispatch/<name>-backup.
	MetricNamespace       string `pulumi:"metricNamespace,optional"`
	BackupMetricNamespace string `pulumi:"backupMetricNamespace,optional"`
	// Each child takes over the root-level resource of its own name and type.
	Adopt bool `pulumi:"adopt,optional"`

	// Environment is the backup metric's Environment dimension and its upload's DISPATCH_ENV;
	// unset: <namePrefix><name>.
	Environment string `pulumi:"environment,optional"`
	// Protection: deletionProtection (unset: true) protects the database credentials, the files
	// bucket, the backup bucket, its key and alias, and the database the component makes;
	// disposable sets zero secret recovery windows and lets a destroy empty the buckets.
	DeletionProtection *bool `pulumi:"deletionProtection,optional"`
	Disposable         bool  `pulumi:"disposable,optional"`

	// IAM: the boundary every role takes but the backup schedule's, which with
	// scheduleRoleBoundary (unset: true) takes a boundary policy the component makes, limiting it to
	// running Dispatch's backup task.
	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	ScheduleRoleBoundary   *bool              `pulumi:"scheduleRoleBoundary,optional"`
	// Who may change Dispatch's own secrets and read the values Pulumi generates (the deployers),
	// and who else may change them, as aws:PrincipalArn patterns. With either set, each secret the
	// component holds carries a resource policy naming only its readers and these; neither set, none.
	// The deployers must match the principal that runs pulumi up and pulumi refresh, which reads
	// back each value it writes, so administrators without deployers are refused.
	SecretDeployers      []string `pulumi:"secretDeployers,optional"`
	SecretAdministrators []string `pulumi:"secretAdministrators,optional"`
	// SecretPolicies are the resource policies the operator keeps on the secrets it passes by ARN;
	// each task that reads those secrets starts only after them.
	SecretPolicies pulumi.StringArrayInput `pulumi:"secretPolicies,optional"`

	// Network: vpcId with subnetIds names it; neither, the component makes its own. peers are the
	// groups Dispatch's task reaches.
	VpcId     pulumi.StringInput      `pulumi:"vpcId,optional"`
	SubnetIds pulumi.StringArrayInput `pulumi:"subnetIds,optional"`
	Peers     []DispatchPeerArgs      `pulumi:"peers,optional"`

	ClusterArn pulumi.StringInput `pulumi:"clusterArn,optional"`

	// EcsExec enables ECS Exec and its task-role policy.
	EcsExec bool `pulumi:"ecsExec,optional"`

	// Database: a server the operator runs, in which the bootstrap makes Dispatch's database and
	// login; unset, the component makes an Aurora PostgreSQL Serverless v2 cluster.
	ExistingDatabaseServer *DispatchDatabaseServerArgs `pulumi:"existingDatabaseServer,optional"`
	DatabaseName           string                      `pulumi:"databaseName,optional"` // unset: dispatch
	DatabaseUser           string                      `pulumi:"databaseUser,optional"` // unset: dispatch
	DatabaseMinCapacity    *float64                    `pulumi:"databaseMinCapacity,optional"`
	DatabaseMaxCapacity    *float64                    `pulumi:"databaseMaxCapacity,optional"`
	// DatabaseTls verifies RDS endpoints by default; require keeps encrypted, unverified connections.
	DatabaseTls string `pulumi:"databaseTls,optional"`
	// DatabaseMasterSecretProtection selects key-and-policy (default), policy, or none.
	DatabaseMasterSecretProtection string `pulumi:"databaseMasterSecretProtection,optional"`
	// DatabaseClientImage is the PostgreSQL client the database bootstrap and restore run.
	// The restore runs apk add, so the image must be Alpine-based. Unset, postgresImage, by digest;
	// postgres:16.11-alpine keeps the tag earlier versions ran.
	DatabaseClientImage string `pulumi:"databaseClientImage,optional"`

	// The way in: exactly one.
	Listener *DispatchListenerArgs `pulumi:"listener,optional"`
	Tailnet  *DispatchTailnetArgs  `pulumi:"tailnet,optional"`
	// PrivateDns registers the listener's hostname in the operator's Cloud Map namespace.
	PrivateDns *DispatchPrivateDnsArgs `pulumi:"privateDns,optional"`

	// Secrets the operator holds, by ARN. Unset: the agent token and the signing key are random
	// values in secrets the component makes; the GitHub App is off; the sign-in client's secret is
	// the one the client the component makes holds.
	AgentTokenSecretArn   pulumi.StringInput  `pulumi:"agentTokenSecretArn,optional"`
	SigningKeySecretArn   pulumi.StringInput  `pulumi:"signingKeySecretArn,optional"`
	GithubAppPemSecretArn pulumi.StringInput  `pulumi:"githubAppPemSecretArn,optional"`
	GithubAppClientId     string              `pulumi:"githubAppClientId,optional"`
	SignInClientSecretArn pulumi.StringInput  `pulumi:"signInClientSecretArn,optional"`
	SignIn                *DispatchSignInArgs `pulumi:"signIn,optional"`
	Broker                *DispatchBrokerArgs `pulumi:"broker,optional"`
	AlarmTopicArn         pulumi.StringInput  `pulumi:"alarmTopicArn,optional"`
	// AlarmTopicEncryption is how the topic the component makes is encrypted: key (unset) under
	// <N>-alarms-key, which the component makes and lets CloudWatch alarms of the account publish
	// under; none keeps it unencrypted. Refused beside alarmTopicArn.
	AlarmTopicEncryption string `pulumi:"alarmTopicEncryption,optional"`
	// RunningTaskAlarm (unset: true) registers <N>-no-running-task on a tailnet, where nothing else
	// watches Dispatch's one task. False keeps the earlier alarms; behind a listener,
	// no-healthy-targets watches it.
	RunningTaskAlarm *bool  `pulumi:"runningTaskAlarm,optional"`
	BackupSchedule   string `pulumi:"backupSchedule,optional"` // unset: cron(0 0 * * ? *)
	// The description of the backup schedule's boundary policy; unset, a Legion sentence. IAM
	// replaces a policy whose description changes, so an adopted deployment passes its own.
	BackupScheduleBoundaryDescription string `pulumi:"backupScheduleBoundaryDescription,optional"`
	// The description of the task's security group; unset, a Legion sentence. EC2 replaces a group
	// whose description changes, so an adopted deployment passes its own.
	TaskSecurityGroupDescription string `pulumi:"taskSecurityGroupDescription,optional"`
	// StartService (unset: true) registers Dispatch's service and the backup's first run. False holds
	// exactly those back, with the start command and the alarms on the service, and registers
	// everything else, the sign-in client included: a deployment whose secrets the operator has not
	// seeded yet, whose tasks would fail to start, applies once with it false, seeds them, and applies
	// again with it true.
	StartService *bool `pulumi:"startService,optional"`
}

// DispatchPeerArgs is one security group Dispatch's task reaches on port: the component adds
// <name>-<key>-ingress-task on the peer's group (or ingressLogicalName) and <name>-task-egress-<key>
// on its own, except on 443, which the task's own egress to any address already allows.
type DispatchPeerArgs struct {
	Key                string             `pulumi:"key"`
	SecurityGroupId    pulumi.StringInput `pulumi:"securityGroupId"`
	Port               int                `pulumi:"port"`
	IngressLogicalName string             `pulumi:"ingressLogicalName,optional"`
}

func (a *DispatchPeerArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchPeer") }

// DispatchDatabaseServerArgs is a PostgreSQL server the operator runs: its endpoint, the secret
// whose whole value is the master password, the master's name, its security group, and the roles
// the bootstrap grants CONNECT on Dispatch's database.
type DispatchDatabaseServerArgs struct {
	Endpoint        pulumi.StringInput      `pulumi:"endpoint"`
	MasterSecretArn pulumi.StringInput      `pulumi:"masterSecretArn"`
	MasterUsername  string                  `pulumi:"masterUsername"`
	SecurityGroupId pulumi.StringInput      `pulumi:"securityGroupId"`
	ConnectRoles    pulumi.StringArrayInput `pulumi:"connectRoles,optional"`
}

func (a *DispatchDatabaseServerArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "DispatchDatabaseServer")
}

// DispatchListenerArgs is an internal load balancer listener Dispatch answers behind on hostname.
type DispatchListenerArgs struct {
	ListenerArn                 pulumi.StringInput `pulumi:"listenerArn"`
	LoadBalancerArnSuffix       pulumi.StringInput `pulumi:"loadBalancerArnSuffix"`
	LoadBalancerDnsName         pulumi.StringInput `pulumi:"loadBalancerDnsName"`
	LoadBalancerSecurityGroupId pulumi.StringInput `pulumi:"loadBalancerSecurityGroupId"`
	RulePriority                int                `pulumi:"rulePriority"`
	Hostname                    string             `pulumi:"hostname"`
}

func (a *DispatchListenerArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchListener") }

// DispatchTailnetArgs serves Dispatch on a tailnet: a Tailscale sidecar in the task joins as
// hostname with tags, by the OAuth client whose secret clientSecretArn holds, and serves HTTPS at
// dnsName, the node's MagicDNS name.
type DispatchTailnetArgs struct {
	Image           string             `pulumi:"image"`
	ClientSecretArn pulumi.StringInput `pulumi:"clientSecretArn"`
	Tags            []string           `pulumi:"tags"`
	Hostname        string             `pulumi:"hostname"`
	DnsName         string             `pulumi:"dnsName"`
}

func (a *DispatchTailnetArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchTailnet") }

// DispatchPrivateDnsArgs registers the listener's hostname, whose first label is the service's
// name, in the Cloud Map namespace namespaceId, aliased to the load balancer.
type DispatchPrivateDnsArgs struct {
	NamespaceId        pulumi.StringInput `pulumi:"namespaceId"`
	ServiceLogicalName string             `pulumi:"serviceLogicalName,optional"` // unset: <name>-internal-cloudmap
}

func (a *DispatchPrivateDnsArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "DispatchPrivateDns")
}

// DispatchSignInArgs is people's sign-in through a Cognito pool: the component makes an app client
// clientName on userPoolId for identityProviderName, and Dispatch admits members of group.
type DispatchSignInArgs struct {
	UserPoolId           pulumi.StringInput `pulumi:"userPoolId"`
	IdentityProviderName pulumi.StringInput `pulumi:"identityProviderName"`
	Issuer               pulumi.StringInput `pulumi:"issuer"`
	Group                string             `pulumi:"group"`
	ClientName           string             `pulumi:"clientName,optional"` // unset: <namePrefix><name>
	ManagedLoginBranding bool               `pulumi:"managedLoginBranding,optional"`
}

func (a *DispatchSignInArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchSignIn") }

// DispatchBrokerArgs adds the broker-caller container: it mints namespace/serviceAccount's token
// for audience on the EKS cluster, which Dispatch presents to the secrets broker at url.
type DispatchBrokerArgs struct {
	Url                string             `pulumi:"url"`
	Namespace          string             `pulumi:"namespace"`
	ServiceAccount     string             `pulumi:"serviceAccount"`
	Audience           string             `pulumi:"audience"`
	EksClusterName     pulumi.StringInput `pulumi:"eksClusterName"`
	EksClusterEndpoint pulumi.StringInput `pulumi:"eksClusterEndpoint"`
	EksClusterCaData   pulumi.StringInput `pulumi:"eksClusterCaData"`
}

func (a *DispatchBrokerArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchBroker") }

// DispatchEventStoreArgs is the event store's ClickHouse, whose event schema Dispatch applies: the
// URL of its HTTP interface, http://<host>:8123, the user the schema's migrations run as, and the
// Secrets Manager secret whose whole value is that user's password, which ECS injects.
type DispatchEventStoreArgs struct {
	Url                     pulumi.StringInput `pulumi:"url"`
	SchemaUser              pulumi.StringInput `pulumi:"schemaUser"`
	SchemaPasswordSecretArn pulumi.StringInput `pulumi:"schemaPasswordSecretArn"`
}

func (a *DispatchEventStoreArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "DispatchEventStore")
}

// Dispatch is native Dispatch on ECS Fargate.
type Dispatch struct {
	pulumi.ResourceState
	Url                          pulumi.StringOutput      `pulumi:"url"`
	Image                        pulumi.StringOutput      `pulumi:"image"`
	ServiceName                  pulumi.StringOutput      `pulumi:"serviceName"`
	ClusterArn                   pulumi.StringOutput      `pulumi:"clusterArn"`
	VpcId                        pulumi.StringOutput      `pulumi:"vpcId"`
	SubnetIds                    pulumi.StringArrayOutput `pulumi:"subnetIds"`
	TaskSecurityGroupId          pulumi.StringOutput      `pulumi:"taskSecurityGroupId"`
	Region                       pulumi.StringOutput      `pulumi:"region"`
	ExecutionRoleArn             pulumi.StringOutput      `pulumi:"executionRoleArn"`
	DatabaseName                 pulumi.StringOutput      `pulumi:"databaseName"`
	DatabaseCredentialsSecretArn pulumi.StringOutput      `pulumi:"databaseCredentialsSecretArn"`
	AlarmTopicArn                pulumi.StringOutput      `pulumi:"alarmTopicArn"`
	FilesBucket                  pulumi.StringOutput      `pulumi:"filesBucket"`
	BackfillTaskDefinitionArn    pulumi.StringOutput      `pulumi:"backfillTaskDefinitionArn"`
	BackfillLogGroupName         pulumi.StringOutput      `pulumi:"backfillLogGroupName"`
	BackfillContainerName        pulumi.StringOutput      `pulumi:"backfillContainerName"`
	RestoreBucket                pulumi.StringOutput      `pulumi:"restoreBucket"`
	RestoreTaskDefinitionArn     pulumi.StringOutput      `pulumi:"restoreTaskDefinitionArn"`
	RestoreLogGroupName          pulumi.StringOutput      `pulumi:"restoreLogGroupName"`
	RestoreContainerName         pulumi.StringOutput      `pulumi:"restoreContainerName"`
	BackupBucket                 pulumi.StringOutput      `pulumi:"backupBucket"`
	BackupTaskDefinitionArn      pulumi.StringOutput      `pulumi:"backupTaskDefinitionArn"`
	BackupLogGroupName           pulumi.StringOutput      `pulumi:"backupLogGroupName"`
	BackupAlarmName              pulumi.StringOutput      `pulumi:"backupAlarmName"`
}

// dispatchSettings are a Dispatch's inputs with each value left out replaced by its default.
type dispatchSettings struct {
	name, prefix, secretPrefix, iamPath    string
	base                                   string // <namePrefix><name>, every physical name's stem
	backupPrefix                           string
	backupBucket                           string // the backup bucket's name, "" for the derived one
	metricNamespace, backupMetricNamespace string
	databaseName, databaseUser, schedule   string
	databaseClientImage                    string // the bootstrap's and the restore's PostgreSQL client
	protect, scheduleBoundary, disposable  bool
	startService                           bool
	runningTaskAlarm                       bool
	encryptAlarmTopic                      bool // makes its alarm topic encrypted under a key it makes
	scheduleBoundaryDescription            string
	taskGroupDescription                   string
	minCapacity, maxCapacity               float64
	publicURL                              string
	signInClientName                       string
}

// physical returns <namePrefix><name>-<part>, or <namePrefix><name> for no part.
func (s dispatchSettings) physical(part string) string {
	if part == "" {
		return s.base
	}
	return s.base + "-" + part
}

// logical returns <name>-<part>.
func (s dispatchSettings) logical(part string) string { return s.name + "-" + part }

var (
	dispatchImageShape  = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	githubAppClientIdRe = regexp.MustCompile(`^(Iv1\.[0-9a-f]{16}|Iv23li[A-Za-z0-9]{14})$`)
	identifierRe        = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	peerKeyRe           = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// resolveDispatch refuses the inputs NewDispatch cannot build a working Dispatch from, each a
// core.InputError naming its input, and returns the settings it builds from.
func resolveDispatch(name string, args *DispatchArgs) (dispatchSettings, error) {
	if err := seededPlainInput(*args); err != nil {
		return dispatchSettings{}, err
	}
	if args.DatabaseTls != "" && args.DatabaseTls != "verify" && args.DatabaseTls != "require" {
		return dispatchSettings{}, core.InputErrorf("databaseTls", "databaseTls must be verify or require")
	}
	if args.DatabaseMasterSecretProtection != "" && args.DatabaseMasterSecretProtection != "key-and-policy" &&
		args.DatabaseMasterSecretProtection != "policy" && args.DatabaseMasterSecretProtection != "none" {
		return dispatchSettings{}, core.InputErrorf("databaseMasterSecretProtection", "databaseMasterSecretProtection must be key-and-policy, policy, or none")
	}
	if args.ExistingDatabaseServer != nil && args.DatabaseMasterSecretProtection != "" {
		return dispatchSettings{}, core.InputErrorf("databaseMasterSecretProtection", "databaseMasterSecretProtection applies only to a database the component makes")
	}
	encryptAlarmTopic, err := alarmTopicEncryption(args.AlarmTopicEncryption, args.AlarmTopicArn != nil)
	if err != nil {
		return dispatchSettings{}, err
	}
	if !dispatchImageShape.MatchString(args.Image) {
		return dispatchSettings{}, core.InputErrorf("image", "image %q is not an image by digest, <repository>@sha256:<64 hex>: a tag can move under a running Dispatch", args.Image)
	}
	for _, in := range []struct {
		input string
		set   bool
	}{{"natsUrl", args.NatsUrl != nil}, {"envoyUrl", args.EnvoyUrl != nil}, {"envoyApiTokenSecretArn", args.EnvoyApiTokenSecretArn != nil}} {
		if !in.set {
			return dispatchSettings{}, core.InputErrorf(in.input, "%s is required: a Dispatch without Envoy delivers nothing", in.input)
		}
	}
	switch {
	case args.Listener == nil && args.Tailnet == nil:
		return dispatchSettings{}, core.InputErrorf("listener", "neither listener nor tailnet is given: Dispatch needs one way in")
	case args.Listener != nil && args.Tailnet != nil:
		return dispatchSettings{}, core.InputErrorf("tailnet", "tailnet is given beside listener: give one way in")
	}
	if args.PrivateDns != nil && args.Listener == nil {
		return dispatchSettings{}, core.InputErrorf("privateDns", "privateDns aliases the listener's load balancer, and listener is not given")
	}
	if l := args.Listener; l != nil {
		if l.RulePriority < 1 || l.RulePriority > 50000 {
			return dispatchSettings{}, core.InputErrorf("listener.rulePriority", "listener.rulePriority %d is not a rule priority, 1 to 50000", l.RulePriority)
		}
		if !strings.Contains(l.Hostname, ".") {
			return dispatchSettings{}, core.InputErrorf("listener.hostname", "listener.hostname %q is not a DNS name", l.Hostname)
		}
	}
	if t := args.Tailnet; t != nil {
		if len(t.Tags) == 0 {
			return dispatchSettings{}, core.InputErrorf("tailnet.tags", "tailnet.tags names no tag: an auth key made from an OAuth client must advertise one")
		}
		if !strings.HasPrefix(t.DnsName, t.Hostname+".") {
			return dispatchSettings{}, core.InputErrorf("tailnet.dnsName", "tailnet.dnsName %q is not tailnet.hostname %q's MagicDNS name, <hostname>.<tailnet>.ts.net", t.DnsName, t.Hostname)
		}
	}
	if args.SubnetIds == nil && args.VpcId != nil {
		return dispatchSettings{}, core.InputErrorf("subnetIds", "vpcId is given without subnetIds: give both, or neither for the component's own network")
	}
	if args.SubnetIds != nil && args.VpcId == nil {
		return dispatchSettings{}, core.InputErrorf("vpcId", "subnetIds is given without vpcId: give both, or neither for the component's own network")
	}
	if args.Tailnet != nil && args.SubnetIds != nil {
		return dispatchSettings{}, core.InputErrorf("tailnet", "tailnet keeps its node's state on EFS, with a mount target in each subnet, and subnetIds is a list the component cannot count before it resolves: serve on the tailnet from the component's own network (leave vpcId and subnetIds unset), or use listener")
	}
	if args.SubnetIds == nil {
		for _, in := range []struct {
			input string
			set   bool
		}{{"listener", args.Listener != nil}, {"existingDatabaseServer", args.ExistingDatabaseServer != nil}, {"peers", len(args.Peers) > 0}} {
			if in.set {
				return dispatchSettings{}, core.InputErrorf(in.input, "%s names a security group in your VPC, and without vpcId and subnetIds the component makes a VPC of its own, which no rule can reach it from: give vpcId and subnetIds", in.input)
			}
		}
	}
	seen := map[string]bool{}
	for i, p := range args.Peers {
		if !peerKeyRe.MatchString(p.Key) || seen[p.Key] || p.Key == "database" || p.Key == "https" {
			return dispatchSettings{}, core.InputErrorf(fmt.Sprintf("peers[%d].key", i), "peers[%d].key %q is not a distinct lowercase key (database is the database's own, and https names the task's own HTTPS egress, <name>-task-egress-https)", i, p.Key)
		}
		seen[p.Key] = true
		if p.Port < 1 || p.Port > 65535 {
			return dispatchSettings{}, core.InputErrorf(fmt.Sprintf("peers[%d].port", i), "peers[%d].port %d is not a port", i, p.Port)
		}
		if p.SecurityGroupId == nil {
			return dispatchSettings{}, core.InputErrorf(fmt.Sprintf("peers[%d].securityGroupId", i), "peers[%d] names no security group", i)
		}
	}
	if args.ExistingDatabaseServer != nil {
		for _, in := range []struct {
			input string
			set   bool
		}{{"databaseMinCapacity", args.DatabaseMinCapacity != nil}, {"databaseMaxCapacity", args.DatabaseMaxCapacity != nil}} {
			if in.set {
				return dispatchSettings{}, core.InputErrorf(in.input, "%s configures the database the component makes, which existingDatabaseServer replaces: unset it, or unset existingDatabaseServer", in.input)
			}
		}
		if !identifierRe.MatchString(args.ExistingDatabaseServer.MasterUsername) {
			return dispatchSettings{}, core.InputErrorf("existingDatabaseServer.masterUsername", "existingDatabaseServer.masterUsername %q is not a PostgreSQL role name", args.ExistingDatabaseServer.MasterUsername)
		}
	}
	if (args.GithubAppPemSecretArn == nil) != (args.GithubAppClientId == "") {
		return dispatchSettings{}, checkBothOrNeither("githubAppPemSecretArn", args.GithubAppPemSecretArn != nil, "githubAppClientId", args.GithubAppClientId != "")
	}
	if args.GithubAppClientId != "" && !githubAppClientIdRe.MatchString(args.GithubAppClientId) {
		return dispatchSettings{}, core.InputErrorf("githubAppClientId", "githubAppClientId %q is not a GitHub App client id, Iv1. and 16 hex digits or Iv23li and 14 letters or digits", args.GithubAppClientId)
	}
	if args.SignInClientSecretArn != nil && args.SignIn == nil {
		return dispatchSettings{}, core.InputErrorf("signInClientSecretArn", "signInClientSecretArn is given without signIn, whose client it belongs to")
	}
	if args.SignIn != nil && args.SignIn.Group == "" {
		return dispatchSettings{}, core.InputErrorf("signIn.group", "signIn.group is empty: Dispatch admits only members of a group, and Cognito cannot limit a client to one")
	}
	if b := args.Broker; b != nil && !strings.HasPrefix(b.Url, "https://") {
		return dispatchSettings{}, core.InputErrorf("broker.url", "broker.url %q is not an https URL", b.Url)
	}
	if es := args.EventStore; es != nil {
		for _, in := range []struct {
			input string
			set   bool
		}{{"eventStore.url", es.Url != nil}, {"eventStore.schemaUser", es.SchemaUser != nil}, {"eventStore.schemaPasswordSecretArn", es.SchemaPasswordSecretArn != nil}} {
			if !in.set {
				return dispatchSettings{}, core.InputErrorf(in.input, "%s is required with eventStore: Dispatch applies the event schema at the URL, as the user, with the password", in.input)
			}
		}
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseServiceTag(args.BaseTags); err != nil {
		return dispatchSettings{}, core.InputErrorf("baseTags", "%v", err)
	}
	s := dispatchSettings{
		name:                  name,
		prefix:                args.NamePrefix,
		base:                  args.NamePrefix + name,
		secretPrefix:          cmp.Or(args.SecretNamePrefix, args.NamePrefix+name+"/"),
		iamPath:               cmp.Or(args.IamPath, "/"+name+"/"),
		backupPrefix:          cmp.Or(args.BackupLogicalNamePrefix, name+"-backup"),
		metricNamespace:       cmp.Or(args.MetricNamespace, "Dispatch/"+name),
		backupMetricNamespace: cmp.Or(args.BackupMetricNamespace, "Dispatch/"+name+"-backup"),
		databaseName:          cmp.Or(args.DatabaseName, "dispatch"),
		databaseUser:          cmp.Or(args.DatabaseUser, "dispatch"),
		schedule:              cmp.Or(args.BackupSchedule, "cron(0 0 * * ? *)"),
		databaseClientImage:   cmp.Or(args.DatabaseClientImage, postgresImage),
		protect:               args.DeletionProtection == nil || *args.DeletionProtection,
		scheduleBoundary:      args.ScheduleRoleBoundary == nil || *args.ScheduleRoleBoundary,
		disposable:            args.Disposable,
		startService:          args.StartService == nil || *args.StartService,
		runningTaskAlarm:      args.RunningTaskAlarm == nil || *args.RunningTaskAlarm,
		encryptAlarmTopic:     encryptAlarmTopic,
		taskGroupDescription:  cmp.Or(args.TaskSecurityGroupDescription, "The Fargate tasks of Dispatch "+args.NamePrefix+name),
		scheduleBoundaryDescription: cmp.Or(args.BackupScheduleBoundaryDescription,
			"The boundary of the role that starts Dispatch's nightly backup: it may run the backup task and pass its two roles, and nothing else."),

		minCapacity: 0.5,
		maxCapacity: 4,
	}
	s.backupBucket = args.BackupBucketName
	if s.prefix == "" {
		longest := "migration"
		if s.backupBucket == "" {
			longest = "pg-backups"
		}
		if len(s.physical(longest))+len(bucketNameSuffixMax) > 63 {
			return dispatchSettings{}, core.InputErrorf("namePrefix", "%q with its account-and-region suffix is longer than the 63 characters a bucket's name takes: shorten the component's name, or set namePrefix", s.physical(longest))
		}
	}
	if args.DatabaseMinCapacity != nil {
		s.minCapacity = *args.DatabaseMinCapacity
	}
	if args.DatabaseMaxCapacity != nil {
		s.maxCapacity = *args.DatabaseMaxCapacity
	}
	if s.minCapacity < 0 || s.maxCapacity < 1 || s.minCapacity > s.maxCapacity || s.maxCapacity > 256 {
		return dispatchSettings{}, core.InputErrorf("databaseMaxCapacity", "the database's capacity %g to %g ACUs is not a range Aurora Serverless v2 takes (0 to 256, max at least 1)", s.minCapacity, s.maxCapacity)
	}
	for _, in := range []struct{ input, v string }{{"databaseName", s.databaseName}, {"databaseUser", s.databaseUser}} {
		if !identifierRe.MatchString(in.v) {
			return dispatchSettings{}, core.InputErrorf(in.input, "%s %q is not a PostgreSQL identifier the bootstrap takes: a lowercase letter or _, then lowercase letters, digits and _", in.input, in.v)
		}
	}
	// The bootstrap signs in as the master and runs ALTER ROLE <databaseUser> ... PASSWORD: on the
	// master's own name it would set the master's password to Dispatch's, or, refused, leave the
	// password in the server's log with the statement that failed.
	master := auroraMasterUsername
	if args.ExistingDatabaseServer != nil {
		master = args.ExistingDatabaseServer.MasterUsername
	}
	if s.databaseUser == master {
		return dispatchSettings{}, core.InputErrorf("databaseUser", "databaseUser %q is the database server's master login, whose password the bootstrap would replace: give Dispatch a login of its own", s.databaseUser)
	}
	if len(args.SecretAdministrators) > 0 && len(args.SecretDeployers) == 0 {
		// The provider reads each secret's value back after writing it, and the policy lets only
		// readers read: with no deployer, the apply that runs as an administrator is refused there.
		return dispatchSettings{}, core.InputErrorf("secretDeployers", "secretAdministrators is given without secretDeployers: each secret's policy then lets no principal that runs pulumi up read the value it writes, and the apply stops there; name that principal in secretDeployers")
	}
	if len(s.physical("tg")) > 32 {
		return dispatchSettings{}, core.InputErrorf("namePrefix", "%q is longer than the 32 characters a target group's name takes: shorten namePrefix or the component's name", s.physical("tg"))
	}
	if len(s.physical("backfill-files-execution-role")) > 64 {
		return dispatchSettings{}, core.InputErrorf("namePrefix", "%q is longer than the 64 characters a role's name takes: shorten namePrefix or the component's name", s.physical("backfill-files-execution-role"))
	}
	if args.Listener != nil {
		s.publicURL = "https://" + args.Listener.Hostname
	} else {
		s.publicURL = "https://" + args.Tailnet.DnsName
	}
	if args.SignIn != nil {
		s.signInClientName = cmp.Or(args.SignIn.ClientName, s.base)
	}
	return s, nil
}

// refuseEventStoreValues refuses eventStore's url, once it resolves, where Dispatch's boot would
// refuse it as DISPATCH_CLICKHOUSE_URL (httpURLSetting and credentialURLRefusal in
// packages/envoy/cmd/dispatch), so the apply fails before it registers the task rather than every
// task failing as it starts: not an http(s) URL with a host, or one holding a user name, a
// password, a query or a fragment. A URL holding a password would also sit in the task definition's
// plain environment. The URL is judged trimmed, as the boot judges it, and never quoted. It refuses
// a schemaUser that is blank, which the boot refuses too, or that holds whitespace or a control
// character, which no login of the store holds.
func refuseEventStoreValues(storeURL, user string) error {
	raw := strings.TrimSpace(storeURL)
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return core.InputErrorf("eventStore.url", "eventStore.url is not an http(s) URL with a host, such as http://<host>:8123, which Dispatch requires of DISPATCH_CLICKHOUSE_URL (not echoed)")
	case u.User != nil || strings.Contains(raw, "@"):
		return core.InputErrorf("eventStore.url", "eventStore.url holds a user name or a password, which Dispatch refuses in DISPATCH_CLICKHOUSE_URL: the schema user and its password are eventStore's own fields (not echoed)")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#"):
		return core.InputErrorf("eventStore.url", "eventStore.url holds a query or a fragment, which Dispatch refuses in DISPATCH_CLICKHOUSE_URL (not echoed)")
	}
	if user == "" || strings.ContainsFunc(user, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return core.InputErrorf("eventStore.schemaUser", "eventStore.schemaUser %q is blank or holds whitespace or a control character: Dispatch refuses DISPATCH_CLICKHOUSE_SCHEMA_USER blank, and no login of the store holds either", user)
	}
	return nil
}

// NewDispatch registers native Dispatch. It resolves its inputs (resolveDispatch), then requires
// an aws, a command and a random provider, and only then registers anything. Each child is named
// from name as the deployment it was cut from names its own from dispatch: <name>-<part>, the
// backup bucket's by backupLogicalNamePrefix. What the consumer names it runs on; what it leaves out
// the component makes.
func NewDispatch(ctx *pulumi.Context, name string, args *DispatchArgs, opts ...pulumi.ResourceOption) (*Dispatch, error) {
	if err := refuseSeededName(dispatchType, name); err != nil {
		return nil, err
	}
	s, err := resolveDispatch(name, args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", dispatchType, name, err)
	}
	for _, pkg := range []string{"aws", "command", "random"} {
		if err := providers.Require(ctx.Context(), dispatchType, pkg, opts...); err != nil {
			return nil, err
		}
	}
	checked := *args
	refuseSeedInputs(&checked, dispatchType+" "+name)
	args = &checked

	comp := &Dispatch{}
	if err := ctx.RegisterComponentResource(dispatchType, name, comp, opts...); err != nil {
		return nil, err
	}
	b := &dispatchBuild{ctx: ctx, s: s, args: args, child: childOptions(comp, args.Adopt), invoke: pulumi.Parent(comp)}
	if err := b.build(); err != nil {
		return nil, err
	}

	comp.Url = pulumi.String(s.publicURL).ToStringOutput()
	comp.Image = pulumi.String(args.Image).ToStringOutput()
	// The service's outputs are "" while startService holds the service back. They stay required
	// outputs: an optional output of a component plans as not known until apply under preview,
	// which a consumer exporting it would see as a change on every preview.
	held := pulumi.String("").ToStringOutput()
	comp.ServiceName = held
	comp.BackupTaskDefinitionArn, comp.BackupLogGroupName, comp.BackupAlarmName = held, held, held
	if s.startService {
		comp.ServiceName = b.service.Name
		comp.BackupTaskDefinitionArn = b.backupTask.Arn
		comp.BackupLogGroupName = b.backupLogs.Name
		comp.BackupAlarmName = b.backupAlarm.Name
	}
	comp.ClusterArn = b.cluster
	comp.VpcId, comp.SubnetIds = b.vpcId, b.subnetIds
	if b.network.made != nil {
		// As NatsService's and WebhookListener's do: a second component given them waits for the
		// made network's egress (taskNetwork.exported).
		comp.VpcId, comp.SubnetIds = b.network.exported()
	}
	comp.TaskSecurityGroupId = b.taskGroup
	comp.Region = b.region
	comp.ExecutionRoleArn = b.roles.execution.Arn
	comp.DatabaseName = pulumi.String(s.databaseName).ToStringOutput()
	comp.DatabaseCredentialsSecretArn = b.credentials.Arn
	comp.AlarmTopicArn = b.alarmTopic
	comp.FilesBucket = b.files.Bucket
	comp.BackfillTaskDefinitionArn = b.backfillTask.Arn
	comp.BackfillLogGroupName = b.backfillLogs.Name
	comp.BackfillContainerName = pulumi.String(s.logical("backfill-files")).ToStringOutput()
	comp.RestoreBucket = b.migration.Bucket
	comp.RestoreTaskDefinitionArn = b.restoreTask.Arn
	comp.RestoreLogGroupName = b.restoreLogs.Name
	comp.RestoreContainerName = pulumi.String(s.logical("restore")).ToStringOutput()
	comp.BackupBucket = b.backupBucket.Bucket
	return comp, nil
}

// withOpts is child plus extra, a fresh slice each time.
func withOpts(child []pulumi.ResourceOption, extra ...pulumi.ResourceOption) []pulumi.ResourceOption {
	return append(slices.Clip(child), extra...)
}
