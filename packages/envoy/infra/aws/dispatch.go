package aws

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/distribution/reference"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/natsgrant"
)

const dispatchType = "envoy-infra:aws:Dispatch"

type DispatchArgs struct {
	Image                string `pulumi:"image"`
	WebDist              string `pulumi:"webDist,optional"`
	ProjectOwnerFallback string `pulumi:"projectOwnerFallback,optional"`

	NatsUrl                pulumi.StringInput `pulumi:"natsUrl"`
	NativeNatsUrls         []string           `pulumi:"nativeNatsUrls,optional"`
	NatsSeedSecretArn      pulumi.StringInput `pulumi:"natsSeedSecretArn,optional"`
	NatsAudience           string             `pulumi:"natsAudience,optional"`
	EnvoyUrl               pulumi.StringInput `pulumi:"envoyUrl"`
	EnvoyApiTokenSecretArn pulumi.StringInput `pulumi:"envoyApiTokenSecretArn"`
	OwnReplyInbox          bool               `pulumi:"ownReplyInbox,optional"`

	EventStore *DispatchEventStoreArgs `pulumi:"eventStore,optional"`

	NamePrefix              string            `pulumi:"namePrefix,optional"`
	SecretNamePrefix        string            `pulumi:"secretNamePrefix,optional"`
	IamPath                 string            `pulumi:"iamPath,optional"`
	BaseTags                map[string]string `pulumi:"baseTags,optional"`
	BackupLogicalNamePrefix string            `pulumi:"backupLogicalNamePrefix,optional"`
	BackupBucketName        string            `pulumi:"backupBucketName,optional"`
	MetricNamespace         string            `pulumi:"metricNamespace,optional"`
	BackupMetricNamespace   string            `pulumi:"backupMetricNamespace,optional"`
	Adopt                   bool              `pulumi:"adopt,optional"`

	Environment        string `pulumi:"environment,optional"`
	DeletionProtection *bool  `pulumi:"deletionProtection,optional"`
	Disposable         bool   `pulumi:"disposable,optional"`

	PermissionsBoundaryArn pulumi.StringInput      `pulumi:"permissionsBoundaryArn,optional"`
	ScheduleRoleBoundary   *bool                   `pulumi:"scheduleRoleBoundary,optional"`
	SecretDeployers        []string                `pulumi:"secretDeployers,optional"`
	SecretAdministrators   []string                `pulumi:"secretAdministrators,optional"`
	SecretPolicies         pulumi.StringArrayInput `pulumi:"secretPolicies,optional"`

	VpcId     pulumi.StringInput   `pulumi:"vpcId,optional"`
	SubnetIds []pulumi.StringInput `pulumi:"subnetIds,optional"`
	Peers     []DispatchPeerArgs   `pulumi:"peers,optional"`

	ClusterArn pulumi.StringInput `pulumi:"clusterArn,optional"`

	EcsExec bool `pulumi:"ecsExec,optional"`

	ExistingDatabaseServer         *DispatchDatabaseServerArgs `pulumi:"existingDatabaseServer,optional"`
	DatabaseName                   string                      `pulumi:"databaseName,optional"`
	DatabaseUser                   string                      `pulumi:"databaseUser,optional"`
	DatabaseMinCapacity            *float64                    `pulumi:"databaseMinCapacity,optional"`
	DatabaseMaxCapacity            *float64                    `pulumi:"databaseMaxCapacity,optional"`
	DatabaseTls                    string                      `pulumi:"databaseTls,optional"`
	DatabaseMasterSecretProtection string                      `pulumi:"databaseMasterSecretProtection,optional"`
	DatabaseClientImage            string                      `pulumi:"databaseClientImage,optional"`

	Listener   *DispatchListenerArgs   `pulumi:"listener,optional"`
	Tailnet    *DispatchTailnetArgs    `pulumi:"tailnet,optional"`
	PrivateDns *DispatchPrivateDnsArgs `pulumi:"privateDns,optional"`

	AgentTokenSecretArn               pulumi.StringInput   `pulumi:"agentTokenSecretArn,optional"`
	SigningKeySecretArn               pulumi.StringInput   `pulumi:"signingKeySecretArn,optional"`
	GithubAppPemSecretArn             pulumi.StringInput   `pulumi:"githubAppPemSecretArn,optional"`
	GithubAppClientId                 string               `pulumi:"githubAppClientId,optional"`
	SignInClientSecretArn             pulumi.StringInput   `pulumi:"signInClientSecretArn,optional"`
	SignIn                            *DispatchSignInArgs  `pulumi:"signIn,optional"`
	Broker                            *DispatchBrokerArgs  `pulumi:"broker,optional"`
	Airlock                           *DispatchAirlockArgs `pulumi:"airlock,optional"`
	AlarmTopicArn                     pulumi.StringInput   `pulumi:"alarmTopicArn,optional"`
	AlarmTopicEncryption              string               `pulumi:"alarmTopicEncryption,optional"`
	RunningTaskAlarm                  *bool                `pulumi:"runningTaskAlarm,optional"`
	BackupSchedule                    string               `pulumi:"backupSchedule,optional"`
	BackupScheduleBoundaryDescription string               `pulumi:"backupScheduleBoundaryDescription,optional"`
	TaskSecurityGroupDescription      string               `pulumi:"taskSecurityGroupDescription,optional"`
	StartService                      *bool                `pulumi:"startService,optional"`
}

type DispatchPeerArgs struct {
	Key                string             `pulumi:"key"`
	SecurityGroupId    pulumi.StringInput `pulumi:"securityGroupId"`
	Port               int                `pulumi:"port"`
	IngressLogicalName string             `pulumi:"ingressLogicalName,optional"`
}

func (a *DispatchPeerArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchPeer") }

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

type DispatchListenerArgs struct {
	ListenerArn                 pulumi.StringInput `pulumi:"listenerArn"`
	LoadBalancerArnSuffix       pulumi.StringInput `pulumi:"loadBalancerArnSuffix"`
	LoadBalancerDnsName         pulumi.StringInput `pulumi:"loadBalancerDnsName"`
	LoadBalancerSecurityGroupId pulumi.StringInput `pulumi:"loadBalancerSecurityGroupId"`
	RulePriority                int                `pulumi:"rulePriority"`
	Hostname                    string             `pulumi:"hostname"`
}

func (a *DispatchListenerArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchListener") }

type DispatchTailnetArgs struct {
	Image           string             `pulumi:"image"`
	ClientSecretArn pulumi.StringInput `pulumi:"clientSecretArn"`
	Tags            []string           `pulumi:"tags"`
	Hostname        string             `pulumi:"hostname"`
	DnsName         string             `pulumi:"dnsName"`
}

func (a *DispatchTailnetArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchTailnet") }

type DispatchPrivateDnsArgs struct {
	NamespaceId        pulumi.StringInput `pulumi:"namespaceId"`
	ServiceLogicalName string             `pulumi:"serviceLogicalName,optional"`
}

func (a *DispatchPrivateDnsArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "DispatchPrivateDns")
}

type DispatchSignInArgs struct {
	UserPoolId           pulumi.StringInput `pulumi:"userPoolId"`
	IdentityProviderName pulumi.StringInput `pulumi:"identityProviderName"`
	Issuer               pulumi.StringInput `pulumi:"issuer"`
	Group                string             `pulumi:"group"`
	ClientName           string             `pulumi:"clientName,optional"`
	ManagedLoginBranding bool               `pulumi:"managedLoginBranding,optional"`
}

func (a *DispatchSignInArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchSignIn") }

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

type DispatchAirlockArgs struct {
	BrokerUrl              pulumi.StringInput `pulumi:"brokerUrl"`
	ProxyUrl               pulumi.StringInput `pulumi:"proxyUrl"`
	ProxySecurityGroupId   pulumi.StringInput `pulumi:"proxySecurityGroupId,optional"`
	CaCertificateSecretArn pulumi.StringInput `pulumi:"caCertificateSecretArn"`
	CaCertificateKmsKeyArn pulumi.StringInput `pulumi:"caCertificateKmsKeyArn,optional"`
	Audience               string             `pulumi:"audience"`
}

func (a *DispatchAirlockArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "DispatchAirlock") }

type DispatchEventStoreArgs struct {
	Url                     pulumi.StringInput `pulumi:"url"`
	SchemaUser              pulumi.StringInput `pulumi:"schemaUser"`
	SchemaPasswordSecretArn pulumi.StringInput `pulumi:"schemaPasswordSecretArn"`
	ReadUser                pulumi.StringInput `pulumi:"readUser,optional"`
	ReadPasswordSecretArn   pulumi.StringInput `pulumi:"readPasswordSecretArn,optional"`
}

func (a *DispatchEventStoreArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "DispatchEventStore")
}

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
	TaskRoleArn                  pulumi.StringOutput      `pulumi:"taskRoleArn"`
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

type dispatchSettings struct {
	name, prefix, secretPrefix, iamPath    string
	base                                   string
	backupPrefix                           string
	backupBucket                           string
	metricNamespace, backupMetricNamespace string
	databaseName, databaseUser, schedule   string
	databaseClientImage                    string
	protect, scheduleBoundary, disposable  bool
	startService                           bool
	runningTaskAlarm                       bool
	encryptAlarmTopic                      bool
	scheduleBoundaryDescription            string
	taskGroupDescription                   string
	minCapacity, maxCapacity               float64
	publicURL, nativeNATSURLs              string
	signInClientName                       string
}

func (s dispatchSettings) physical(part string) string {
	if part == "" {
		return s.base
	}
	return s.base + "-" + part
}

func (s dispatchSettings) logical(part string) string { return s.name + "-" + part }

var (
	dispatchImageShape    = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	githubAppClientIdRe   = regexp.MustCompile(`^(Iv1\.[0-9a-f]{16}|Iv23li[A-Za-z0-9]{14})$`)
	identifierRe          = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	peerKeyRe             = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	leadingMajorRe        = regexp.MustCompile(`^[0-9]+`)
	dispatchAirlockKeyArn = regexp.MustCompile(`^arn:aws(-[a-z0-9-]+)?:kms:[a-z0-9-]+:[0-9]{12}:key/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|mrk-[0-9a-f]{32})$`)
)

func officialPostgresBelow17(image string) bool {
	ref, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return false
	}
	tagged, ok := ref.(reference.Tagged)
	if !ok {
		return false
	}
	host, port, explicit := strings.Cut(strings.ToLower(reference.Domain(ref)), ":")
	if number, err := strconv.Atoi(port); explicit && (err != nil || number != 443) {
		return false
	}
	path := reference.Path(ref)
	switch host {
	case "docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		if path != "postgres" && path != "library/postgres" {
			return false
		}
	case "public.ecr.aws":
		if path != "docker/library/postgres" {
			return false
		}
	default:
		return false
	}
	major, err := strconv.Atoi(leadingMajorRe.FindString(tagged.Tag()))
	return err == nil && major < 17
}

func resolveDispatch(name string, args *DispatchArgs) (dispatchSettings, error) {
	if refusal := natsgrant.DispatchMachineIDRefusal(name); args.OwnReplyInbox && refusal != "" {
		return dispatchSettings{}, core.InputErrorf("name", "name %q %s: with ownReplyInbox, Dispatch runs as the machine id <name> (ENVOY_MACHINE_ID), "+
			"and a Dispatch that reads the setting refuses such an id at startup", name, refusal)
	}
	if err := seededPlainInput(*args); err != nil {
		return dispatchSettings{}, err
	}
	if args.NatsAudience != "" {
		if args.NatsSeedSecretArn != nil {
			return dispatchSettings{}, core.InputErrorf("natsSeedSecretArn", "natsSeedSecretArn and natsAudience both configure Dispatch's identity at NATS")
		}
		if err := checkListenerAudience("natsAudience", args.NatsAudience); err != nil {
			return dispatchSettings{}, err
		}
	}
	if err := core.RefuseDispatchProjectOwnerFallback(args.ProjectOwnerFallback); err != nil {
		return dispatchSettings{}, err
	}
	nativeNATSURLs, err := core.DispatchNativeNATSURLs(args.NativeNatsUrls)
	if err != nil {
		return dispatchSettings{}, err
	}
	if args.NatsAudience != "" {
		for i, u := range args.NativeNatsUrls {
			if err := core.RefuseNATSURLLogin("nativeNatsUrls", fmt.Sprintf("nativeNatsUrls[%d]", i), u); err != nil {
				return dispatchSettings{}, err
			}
		}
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
	if officialPostgresBelow17(args.DatabaseClientImage) {
		return dispatchSettings{}, core.InputErrorf("databaseClientImage", "databaseClientImage %q is a PostgreSQL client below 17, whose pg_restore cannot read the dumps that the backup writes: name an Alpine-based image of PostgreSQL 17 or later, such as postgres:17.12-alpine, or leave databaseClientImage unset", args.DatabaseClientImage)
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
	if args.SubnetIds != nil && len(args.SubnetIds) == 0 {
		return dispatchSettings{}, core.InputErrorf("subnetIds", "subnetIds names no subnet: give one entry per subnet with vpcId, or leave both unset for the component's own network")
	}
	if args.SubnetIds == nil && args.VpcId != nil {
		return dispatchSettings{}, core.InputErrorf("subnetIds", "vpcId is given without subnetIds: give both, or neither for the component's own network")
	}
	if len(args.SubnetIds) > 0 && args.VpcId == nil {
		return dispatchSettings{}, core.InputErrorf("vpcId", "subnetIds is given without vpcId: give both, or neither for the component's own network")
	}
	if len(args.SubnetIds) == 0 {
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
	if a := args.Airlock; a != nil {
		for _, field := range []struct {
			name  string
			value pulumi.StringInput
		}{
			{"airlock.brokerUrl", a.BrokerUrl},
			{"airlock.proxyUrl", a.ProxyUrl},
			{"airlock.caCertificateSecretArn", a.CaCertificateSecretArn},
		} {
			if field.value == nil {
				return dispatchSettings{}, core.InputErrorf(field.name, "%s is required with airlock", field.name)
			}
		}
		if err := core.CheckAWSRoleTokenAudience("airlock.audience", strings.TrimSpace(a.Audience)); err != nil {
			return dispatchSettings{}, err
		}
		if a.ProxySecurityGroupId != nil && args.VpcId == nil {
			return dispatchSettings{}, core.InputErrorf("airlock.proxySecurityGroupId", "airlock.proxySecurityGroupId requires vpcId and subnetIds in the Airlock's VPC")
		}
		if err := checkDispatchAirlockInputs(a); err != nil {
			return dispatchSettings{}, err
		}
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
		if err := core.PairRefusal("eventStore.readUser", es.ReadUser != nil, "eventStore.readPasswordSecretArn", es.ReadPasswordSecretArn != nil,
			"Dispatch reads the store's views as eventStore.readUser with the password in eventStore.readPasswordSecretArn; set both, or neither, and Dispatch reads none of them and says telemetry not configured"); err != nil {
			return dispatchSettings{}, err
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
		nativeNATSURLs:        nativeNATSURLs,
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
	master := auroraMasterUsername
	if args.ExistingDatabaseServer != nil {
		master = args.ExistingDatabaseServer.MasterUsername
	}
	if s.databaseUser == master {
		return dispatchSettings{}, core.InputErrorf("databaseUser", "databaseUser %q is the database server's master login, whose password the bootstrap would replace: give Dispatch a login of its own", s.databaseUser)
	}
	if err := core.RefuseDispatchRoleAsLogin("databaseUser", s.databaseUser); err != nil {
		return dispatchSettings{}, err
	}
	if len(args.SecretAdministrators) > 0 && len(args.SecretDeployers) == 0 {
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

func dispatchAirlockOrigin(field, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return "", core.InputErrorf(field, "%s must be an HTTPS origin without credentials, a path, a query, or a fragment", field)
	}
	return strings.TrimSuffix(raw, "/"), nil
}

func refuseEventStoreValues(storeURL, schemaUser string, readUser *string) error {
	raw := strings.TrimSpace(storeURL)
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return core.InputErrorf("eventStore.url", "eventStore.url is not an http(s) URL with a host, such as http://<host>:8123, which Dispatch requires of DISPATCH_CLICKHOUSE_URL (not echoed)")
	case u.User != nil || strings.Contains(raw, "@"):
		return core.InputErrorf("eventStore.url", "eventStore.url holds a user name or a password, which Dispatch refuses in DISPATCH_CLICKHOUSE_URL: the logins and their passwords are eventStore's own fields (not echoed)")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#"):
		return core.InputErrorf("eventStore.url", "eventStore.url holds a query or a fragment, which Dispatch refuses in DISPATCH_CLICKHOUSE_URL (not echoed)")
	}
	logins := []struct{ input, user, blank string }{
		{"eventStore.schemaUser", schemaUser, "Dispatch refuses DISPATCH_CLICKHOUSE_SCHEMA_USER blank"},
	}
	if readUser != nil {
		logins = append(logins, struct{ input, user, blank string }{
			"eventStore.readUser", *readUser, "Dispatch reads none of the store's views with DISPATCH_CLICKHOUSE_READ_USER blank",
		})
	}
	for _, login := range logins {
		if login.user == "" || strings.ContainsFunc(login.user, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return core.InputErrorf(login.input, "%s %q is blank or holds whitespace or a control character: %s, and no login of the store holds either", login.input, login.user, login.blank)
		}
	}
	return nil
}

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
	if checked.NatsSeedSecretArn != nil {
		checked.NatsSeedSecretArn = checked.NatsSeedSecretArn.ToStringOutput().ApplyT(func(arn string) (string, error) {
			if !natsSeedSecretArnShape.MatchString(arn) {
				return "", core.InputErrorf("natsSeedSecretArn", "natsSeedSecretArn must be the full Secrets Manager ARN of Dispatch's NATS seed secret")
			}
			return arn, nil
		}).(pulumi.StringOutput)
	}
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
	held := pulumi.String("").ToStringOutput()
	comp.ServiceName, comp.TaskRoleArn = held, held
	comp.BackupTaskDefinitionArn, comp.BackupLogGroupName, comp.BackupAlarmName = held, held, held
	if s.startService {
		comp.ServiceName, comp.TaskRoleArn = b.service.Name, b.roles.task.Arn
		comp.BackupTaskDefinitionArn = b.backupTask.Arn
		comp.BackupLogGroupName = b.backupLogs.Name
		comp.BackupAlarmName = b.backupAlarm.Name
	}
	comp.ClusterArn = b.cluster
	comp.VpcId, comp.SubnetIds = b.network.exported()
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

func withOpts(child []pulumi.ResourceOption, extra ...pulumi.ResourceOption) []pulumi.ResourceOption {
	return append(slices.Clip(child), extra...)
}
