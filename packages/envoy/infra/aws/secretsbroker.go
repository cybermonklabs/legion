package aws

import (
	"cmp"
	_ "embed"
	"fmt"
	"regexp"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/core/brokersettings"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const secretsBrokerType = "envoy-infra:aws:SecretsBroker"

//go:embed secretsbroker_bootstrap.sql
var defaultBrokerBootstrapSQL string

type SecretsBrokerArgs struct {
	Image string `pulumi:"image"`

	NamePrefix            string            `pulumi:"namePrefix,optional"`
	IamPath               string            `pulumi:"iamPath,optional"`
	SecretsPrefix         string            `pulumi:"secretsPrefix,optional"`
	BaseTags              map[string]string `pulumi:"baseTags,optional"`
	Environment           string            `pulumi:"environment,optional"`
	MetricNamespace       string            `pulumi:"metricNamespace,optional"`
	BackupMetricNamespace string            `pulumi:"backupMetricNamespace,optional"`
	Adopt                 bool              `pulumi:"adopt,optional"`

	DeletionProtection *bool `pulumi:"deletionProtection,optional"`
	Disposable         bool  `pulumi:"disposable,optional"`

	PermissionsBoundaryArn pulumi.StringInput          `pulumi:"permissionsBoundaryArn,optional"`
	ScheduleRoleBoundary   *bool                       `pulumi:"scheduleRoleBoundary,optional"`
	RetainRolesOnDelete    bool                        `pulumi:"retainRolesOnDelete,optional"`
	Administrators         []string                    `pulumi:"administrators,optional"`
	MetadataReaders        []string                    `pulumi:"metadataReaders,optional"`
	KmsMetadataReadsSid    string                      `pulumi:"kmsMetadataReadsSid,optional"`
	KeyUserRoleArns        []string                    `pulumi:"keyUserRoleArns,optional"`
	KeyUserAccessTag       *SecretsBrokerAccessTagArgs `pulumi:"keyUserAccessTag,optional"`
	SecretPolicies         pulumi.StringArrayInput     `pulumi:"secretPolicies,optional"`

	VpcId     pulumi.StringInput   `pulumi:"vpcId,optional"`
	SubnetIds []pulumi.StringInput `pulumi:"subnetIds,optional"`
	VpcCidr   pulumi.StringInput   `pulumi:"vpcCidr,optional"`
	Peers     []DispatchPeerArgs   `pulumi:"peers,optional"`

	ClusterArn pulumi.StringInput `pulumi:"clusterArn,optional"`

	ExistingDatabase                  *SecretsBrokerDatabaseArgs `pulumi:"existingDatabase,optional"`
	DatabaseMaxCapacity               *float64                   `pulumi:"databaseMaxCapacity,optional"`
	DatabaseStorageAwsManagedKey      bool                       `pulumi:"databaseStorageAwsManagedKey,optional"`
	AuroraMonitoringRolePath          string                     `pulumi:"auroraMonitoringRolePath,optional"`
	BootstrapSql                      string                     `pulumi:"bootstrapSql,optional"`
	DatabaseClientImage               string                     `pulumi:"databaseClientImage,optional"`
	BackupClientImage                 string                     `pulumi:"backupClientImage,optional"`
	TaskSecurityGroupDescription      string                     `pulumi:"taskSecurityGroupDescription,optional"`
	DatabaseSecurityGroupDescription  string                     `pulumi:"databaseSecurityGroupDescription,optional"`
	BackupScheduleBoundaryDescription string                     `pulumi:"backupScheduleBoundaryDescription,optional"`

	CertificateArn              pulumi.StringInput           `pulumi:"certificateArn,optional"`
	Hostname                    string                       `pulumi:"hostname,optional"`
	RulePriority                int                          `pulumi:"rulePriority,optional"`
	Tailnet                     *SecretsBrokerTailnetArgs    `pulumi:"tailnet,optional"`
	AlbSecurityGroupDescription string                       `pulumi:"albSecurityGroupDescription,optional"`
	AccessLogs                  *SecretsBrokerAccessLogsArgs `pulumi:"accessLogs,optional"`
	PrivateDns                  *SecretsBrokerPrivateDnsArgs `pulumi:"privateDns,optional"`
	Replicas                    *int                         `pulumi:"replicas,optional"`

	ApiAccounts             map[string]string                          `pulumi:"apiAccounts,optional"`
	Services                map[string]string                          `pulumi:"services,optional"`
	ServiceBindings         []brokersettings.BrokerServiceBindingArgs  `pulumi:"serviceBindings,optional"`
	ServiceLogins           map[string]string                          `pulumi:"serviceLogins,optional"`
	EksOidcIssuerUrl        pulumi.StringInput                         `pulumi:"eksOidcIssuerUrl,optional"`
	PodTokenAudience        string                                     `pulumi:"podTokenAudience,optional"`
	MachineLoginUrl         string                                     `pulumi:"machineLoginUrl,optional"`
	ApiAccountBindings      []brokersettings.BrokerAccountBindingArgs  `pulumi:"apiAccountBindings,optional"`
	Exchange                *brokersettings.BrokerExchangeArgs         `pulumi:"exchange,optional"`
	PodRegistrars           []brokersettings.BrokerPodRegistrarArgs    `pulumi:"podRegistrars,optional"`
	PodRegistrationAudience string                                     `pulumi:"podRegistrationAudience,optional"`
	ServiceEnrollers        []brokersettings.BrokerServiceEnrollerArgs `pulumi:"serviceEnrollers,optional"`
	DispatchSignIn          bool                                       `pulumi:"dispatchSignIn,optional"`

	GoogleOidcIssuer   pulumi.StringInput                         `pulumi:"googleOidcIssuer,optional"`
	GoogleOidcAudience string                                     `pulumi:"googleOidcAudience,optional"`
	GoogleVMServices   []brokersettings.BrokerGoogleVMServiceArgs `pulumi:"googleVmServices,optional"`
	AwsOidcIssuer      pulumi.StringInput                         `pulumi:"awsOidcIssuer,optional"`
	AwsOidcAudience    string                                     `pulumi:"awsOidcAudience,optional"`
	AwsMachineRoles    []SecretsBrokerMachineRoleArgs             `pulumi:"awsMachineRoles,optional"`

	ProjectAccessUrl      pulumi.StringInput `pulumi:"projectAccessUrl,optional"`
	ProjectAccessAudience string             `pulumi:"projectAccessAudience,optional"`
	EnvoyUrl              pulumi.StringInput `pulumi:"envoyUrl,optional"`
	EnvoyAudience         string             `pulumi:"envoyAudience,optional"`

	ProfilesSecretArn        pulumi.StringInput                 `pulumi:"profilesSecretArn,optional"`
	ProfilesSecretVersionId  pulumi.StringInput                 `pulumi:"profilesSecretVersionId,optional"`
	PolicyActivation         *SecretsBrokerPolicyActivationArgs `pulumi:"policyActivation,optional"`
	RollbackPolicySecretArns []pulumi.StringInput               `pulumi:"rollbackPolicySecretArns,optional"`
	FileKmsKeyArns           []pulumi.StringInput               `pulumi:"fileKmsKeyArns,optional"`
	Airlock                  *SecretsBrokerAirlockArgs          `pulumi:"airlock,optional"`
	Nats                     *SecretsBrokerNatsArgs             `pulumi:"nats,optional"`

	SignInClientId              string             `pulumi:"signInClientId,optional"`
	SignInClientSecretArn       pulumi.StringInput `pulumi:"signInClientSecretArn,optional"`
	SignInClientSecretVersionId pulumi.StringInput `pulumi:"signInClientSecretVersionId,optional"`
	SignInDomain                string             `pulumi:"signInDomain,optional"`
	SignInIssuer                string             `pulumi:"signInIssuer,optional"`
	SignInDeviceAudience        string             `pulumi:"signInDeviceAudience,optional"`
	SignInWorkspaceDomains      []string           `pulumi:"signInWorkspaceDomains,optional"`
	SignInSessionSeconds        *int               `pulumi:"signInSessionSeconds,optional"`

	AlarmTopicArn        pulumi.StringInput `pulumi:"alarmTopicArn,optional"`
	AlarmTopicEncryption string             `pulumi:"alarmTopicEncryption,optional"`
	RunningTaskAlarm     *bool              `pulumi:"runningTaskAlarm,optional"`
	BackupSchedule       string             `pulumi:"backupSchedule,optional"`
}

type SecretsBrokerAccessTagArgs struct {
	Key   string `pulumi:"key"`
	Value string `pulumi:"value"`
}

func (a *SecretsBrokerAccessTagArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerAccessTag")
}

type SecretsBrokerDatabaseArgs struct {
	Endpoint          pulumi.StringInput `pulumi:"endpoint"`
	MasterSecretArn   pulumi.StringInput `pulumi:"masterSecretArn"`
	MasterUsername    string             `pulumi:"masterUsername"`
	SecurityGroupId   pulumi.StringInput `pulumi:"securityGroupId"`
	ClusterResourceId pulumi.StringInput `pulumi:"clusterResourceId"`
}

func (a *SecretsBrokerDatabaseArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerDatabase")
}

type SecretsBrokerTailnetArgs struct {
	Image           string             `pulumi:"image"`
	ClientSecretArn pulumi.StringInput `pulumi:"clientSecretArn"`
	Tags            []string           `pulumi:"tags"`
	Hostname        string             `pulumi:"hostname"`
	DnsName         string             `pulumi:"dnsName"`
}

func (a *SecretsBrokerTailnetArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerTailnet")
}

type SecretsBrokerAccessLogsArgs struct {
	Bucket pulumi.StringInput `pulumi:"bucket"`
	Prefix string             `pulumi:"prefix,optional"`
}

func (a *SecretsBrokerAccessLogsArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerAccessLogs")
}

type SecretsBrokerPrivateDnsArgs struct {
	NamespaceId pulumi.StringInput `pulumi:"namespaceId"`
}

func (a *SecretsBrokerPrivateDnsArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerPrivateDns")
}

type SecretsBroker struct {
	pulumi.ResourceState
	BrokerUrl                     pulumi.StringOutput `pulumi:"brokerUrl"`
	AirlockProxyUrl               pulumi.StringOutput `pulumi:"airlockProxyUrl"`
	AirlockCaCertificateSecretArn pulumi.StringOutput `pulumi:"airlockCaCertificateSecretArn"`
	AirlockSecurityGroupId        pulumi.StringOutput `pulumi:"airlockSecurityGroupId"`
	SecretsPrefix                 pulumi.StringOutput `pulumi:"secretsPrefix"`
	KmsKeyArn                     pulumi.StringOutput `pulumi:"kmsKeyArn"`
	ExecutionRoleArn              pulumi.StringOutput `pulumi:"executionRoleArn"`
	TaskRoleArn                   pulumi.StringOutput `pulumi:"taskRoleArn"`
	LogGroupName                  pulumi.StringOutput `pulumi:"logGroupName"`
	ServiceName                   pulumi.StringOutput `pulumi:"serviceName"`
	ClusterArn                    pulumi.StringOutput `pulumi:"clusterArn"`
	AlbArn                        pulumi.StringOutput `pulumi:"albArn"`
	AlbListenerArn                pulumi.StringOutput `pulumi:"albListenerArn"`
	TargetGroupArn                pulumi.StringOutput `pulumi:"targetGroupArn"`
	ListenerRuleArn               pulumi.StringOutput `pulumi:"listenerRuleArn"`
	CertificateArn                pulumi.StringOutput `pulumi:"certificateArn"`
	CloudmapServiceArn            pulumi.StringOutput `pulumi:"cloudmapServiceArn"`
}

type brokerSettings struct {
	name, iamPath, base, secretsPrefix, environment  string
	metricNamespace, backupMetricNamespace, schedule string
	metadataSid, bootstrapSQL, albDescription        string
	databaseClientImage, backupClientImage           string
	taskGroupDescription, dbGroupDescription         string
	scheduleBoundaryDescription                      string
	storageAwsManagedKey                             bool
	runningTaskAlarm                                 bool
	encryptAlarmTopic                                bool
	publicURL, hostname                              string
	rulePriority                                     int
	replicas                                         int
	maxCapacity                                      float64
	protect, scheduleBoundary, disposable, retain    bool
	accessTag                                        SecretsBrokerAccessTagArgs
}

func (s brokerSettings) physical(part string) string {
	if part == "" {
		return s.base
	}
	return s.base + "-" + part
}

func (s brokerSettings) logical(part string) string { return s.name + "-" + part }

var (
	secretsPathRe              = regexp.MustCompile(`^[A-Za-z0-9/_+=.@-]+/$`)
	auroraMonitoringRolePathRe = regexp.MustCompile(`^/([\x21-\x7e]+/)?$`)
)

func resolveSecretsBroker(name string, args *SecretsBrokerArgs) (brokerSettings, error) {
	fail := func(input, format string, a ...any) (brokerSettings, error) {
		return brokerSettings{}, core.InputErrorf(input, format, a...)
	}
	if err := seededPlainInput(*args); err != nil {
		return brokerSettings{}, err
	}
	if !dispatchImageShape.MatchString(args.Image) {
		return fail("image", "image %q is not an image by digest, <repository>@sha256:<64 hex>: a tag can move under a running broker", args.Image)
	}
	if args.BackupClientImage != "" && !dispatchImageShape.MatchString(args.BackupClientImage) {
		return fail("backupClientImage", "backupClientImage must be pinned by digest as <repository>@sha256:<64 lowercase hex digits>")
	}
	encryptAlarmTopic, err := alarmTopicEncryption(args.AlarmTopicEncryption, args.AlarmTopicArn != nil)
	if err != nil {
		return brokerSettings{}, err
	}
	switch {
	case args.CertificateArn == nil && args.Tailnet == nil:
		return fail("certificateArn", "neither certificateArn nor tailnet is given: the broker needs one way in")
	case args.CertificateArn != nil && args.Tailnet != nil:
		return fail("tailnet", "tailnet is given beside certificateArn: give one way in")
	}
	if args.CertificateArn != nil {
		if !strings.Contains(args.Hostname, ".") {
			return fail("hostname", "hostname %q is not a DNS name: certificateArn serves the broker at it", args.Hostname)
		}
		if args.RulePriority < 0 || args.RulePriority > 50000 {
			return fail("rulePriority", "rulePriority %d is not a rule priority, 1 to 50000", args.RulePriority)
		}
	} else {
		for _, in := range []struct {
			input string
			set   bool
		}{
			{"hostname", args.Hostname != ""}, {"rulePriority", args.RulePriority != 0}, {"privateDns", args.PrivateDns != nil},
			{"accessLogs", args.AccessLogs != nil}, {"vpcCidr", args.VpcCidr != nil},
			{"albSecurityGroupDescription", args.AlbSecurityGroupDescription != ""},
		} {
			if in.set {
				return fail(in.input, "%s configures the load balancer certificateArn makes, and the broker is on a tailnet", in.input)
			}
		}
		t := args.Tailnet
		if len(t.Tags) == 0 {
			return fail("tailnet.tags", "tailnet.tags names no tag: an auth key made from an OAuth client must advertise one")
		}
		if !strings.HasPrefix(t.DnsName, t.Hostname+".") {
			return fail("tailnet.dnsName", "tailnet.dnsName %q is not tailnet.hostname %q's MagicDNS name, <hostname>.<tailnet>.ts.net", t.DnsName, t.Hostname)
		}
	}
	if args.SubnetIds != nil && len(args.SubnetIds) == 0 {
		return fail("subnetIds", "subnetIds names no subnet: give one entry per subnet with vpcId, or leave both unset for the component's own network")
	}
	if args.SubnetIds == nil && args.VpcId != nil {
		return fail("subnetIds", "vpcId is given without subnetIds: give both, or neither for the component's own network")
	}
	if len(args.SubnetIds) > 0 && args.VpcId == nil {
		return fail("vpcId", "subnetIds is given without vpcId: give both, or neither for the component's own network")
	}
	seen := map[string]bool{}
	for i, p := range args.Peers {
		if !peerKeyRe.MatchString(p.Key) || seen[p.Key] || p.Key == "database" || p.Key == "https" {
			return fail(fmt.Sprintf("peers[%d].key", i), "peers[%d].key %q is not a distinct lowercase key (database is the database's own, and https names the task's own HTTPS egress, <name>-task-egress-https)", i, p.Key)
		}
		seen[p.Key] = true
		if p.Port < 1 || p.Port > 65535 {
			return fail(fmt.Sprintf("peers[%d].port", i), "peers[%d].port %d is not a port", i, p.Port)
		}
		if p.SecurityGroupId == nil {
			return fail(fmt.Sprintf("peers[%d].securityGroupId", i), "peers[%d] names no security group", i)
		}
	}
	if e := args.ExistingDatabase; e != nil {
		for _, in := range []struct {
			input string
			set   bool
		}{
			{"existingDatabase.endpoint", e.Endpoint != nil}, {"existingDatabase.masterSecretArn", e.MasterSecretArn != nil},
			{"existingDatabase.securityGroupId", e.SecurityGroupId != nil}, {"existingDatabase.clusterResourceId", e.ClusterResourceId != nil},
		} {
			if !in.set {
				return fail(in.input, "%s is missing: existingDatabase names a server by its endpoint, master secret, security group and cluster resource id", in.input)
			}
		}
		for _, in := range []struct {
			input string
			set   bool
		}{{"databaseMaxCapacity", args.DatabaseMaxCapacity != nil}, {"databaseStorageAwsManagedKey", args.DatabaseStorageAwsManagedKey},
			{"databaseSecurityGroupDescription", args.DatabaseSecurityGroupDescription != ""},
			{"auroraMonitoringRolePath", args.AuroraMonitoringRolePath != ""}} {
			if in.set {
				return fail(in.input, "%s configures the database the component makes, which existingDatabase replaces: unset it, or unset existingDatabase", in.input)
			}
		}
		if !identifierRe.MatchString(e.MasterUsername) {
			return fail("existingDatabase.masterUsername", "existingDatabase.masterUsername %q is not a PostgreSQL role name", e.MasterUsername)
		}
	}
	if path := args.AuroraMonitoringRolePath; path != "" && (len(path) > 512 || !auroraMonitoringRolePathRe.MatchString(path)) {
		return fail("auroraMonitoringRolePath", "auroraMonitoringRolePath must be a slash or a path that starts and ends with a slash, uses printable ASCII excluding spaces, and is at most 512 characters")
	}
	if len(args.SubnetIds) == 0 {
		for _, in := range []struct {
			input string
			set   bool
		}{{"existingDatabase", args.ExistingDatabase != nil}, {"peers", len(args.Peers) > 0}} {
			if in.set {
				return fail(in.input, "%s names a security group in your VPC, and without vpcId and subnetIds the component makes a VPC of its own, which no rule can reach it from: give vpcId and subnetIds", in.input)
			}
		}
	}
	if args.BackupScheduleBoundaryDescription != "" && args.ScheduleRoleBoundary != nil && !*args.ScheduleRoleBoundary {
		return fail("backupScheduleBoundaryDescription", "backupScheduleBoundaryDescription describes the boundary the component makes for the backup schedule role, and scheduleRoleBoundary false makes none: unset one of them")
	}
	if args.KmsMetadataReadsSid != "" && len(args.MetadataReaders) == 0 {
		return fail("kmsMetadataReadsSid", "kmsMetadataReadsSid names the keys' statement for metadataReaders, and no metadataReaders are given: give them, or unset kmsMetadataReadsSid")
	}
	if args.SignInClientSecretVersionId != nil && args.SignInClientSecretArn == nil {
		return fail("signInClientSecretArn", "signInClientSecretVersionId requires signInClientSecretArn")
	}
	signIn := []bool{args.SignInClientId != "", args.SignInClientSecretArn != nil, args.SignInDomain != ""}
	if signIn[0] != signIn[1] || signIn[1] != signIn[2] {
		for i, input := range []string{"signInClientId", "signInClientSecretArn", "signInDomain"} {
			if !signIn[i] {
				return fail(input, "%s is missing: signInClientId, signInClientSecretArn and signInDomain come together, or none for a broker with sign-in off", input)
			}
		}
	}
	if args.SignInIssuer != "" && !signIn[0] {
		return fail("signInIssuer", "signInIssuer is given without signInClientId, whose issuer it is")
	}
	if !signIn[0] {
		for _, field := range []struct {
			name string
			set  bool
		}{
			{"signInDeviceAudience", args.SignInDeviceAudience != ""},
			{"signInWorkspaceDomains", len(args.SignInWorkspaceDomains) != 0},
			{"signInSessionSeconds", args.SignInSessionSeconds != nil},
		} {
			if field.set {
				return fail(field.name, "%s needs browser sign-in", field.name)
			}
		}
	}
	if signIn := args.browserSignIn(); signIn != nil {
		if err := signIn.Check(); err != nil {
			return brokerSettings{}, err
		}
	}
	if err := checkBrokerRuntimeArgs(args); err != nil {
		return brokerSettings{}, err
	}
	if args.KeyUserAccessTag != nil && len(args.KeyUserRoleArns) == 0 {
		return fail("keyUserAccessTag", "keyUserAccessTag is given without keyUserRoleArns, the roles that carry it")
	}
	if t := args.KeyUserAccessTag; t != nil && (t.Key == "" || t.Value == "") {
		return fail("keyUserAccessTag", "keyUserAccessTag needs both a key and a value")
	}
	if args.SecretsPrefix != "" && !secretsPathRe.MatchString(args.SecretsPrefix) {
		return fail("secretsPrefix", "secretsPrefix %q is not a Secrets Manager name prefix ending in /", args.SecretsPrefix)
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return brokerSettings{}, err
	}
	if err := refuseServiceTag(args.BaseTags); err != nil {
		return fail("baseTags", "%v", err)
	}
	base := args.NamePrefix + name
	s := brokerSettings{
		name:                  name,
		base:                  base,
		iamPath:               cmp.Or(args.IamPath, "/"+name+"/"),
		secretsPrefix:         cmp.Or(args.SecretsPrefix, base+"/"),
		environment:           cmp.Or(args.Environment, base),
		metricNamespace:       cmp.Or(args.MetricNamespace, "SecretsBroker/"+name),
		backupMetricNamespace: cmp.Or(args.BackupMetricNamespace, "SecretsBroker/"+name+"-backup"),
		schedule:              cmp.Or(args.BackupSchedule, "cron(30 0 * * ? *)"),
		metadataSid:           cmp.Or(args.KmsMetadataReadsSid, "MetadataReads"),
		bootstrapSQL:          cmp.Or(args.BootstrapSql, defaultBrokerBootstrapSQL),
		databaseClientImage:   cmp.Or(args.DatabaseClientImage, brokerPostgresImage),
		backupClientImage:     cmp.Or(args.BackupClientImage, brokerPostgresImage),
		albDescription:        cmp.Or(args.AlbSecurityGroupDescription, "Internal load balancer of the secrets broker "+base),
		taskGroupDescription:  cmp.Or(args.TaskSecurityGroupDescription, "The task of the secrets broker "+base),
		dbGroupDescription:    cmp.Or(args.DatabaseSecurityGroupDescription, "The database of the secrets broker "+base+": admits its task alone"),
		scheduleBoundaryDescription: cmp.Or(args.BackupScheduleBoundaryDescription,
			"The boundary of the backup schedule role of the secrets broker "+base+": RunTask of its backup task and PassRole of its two roles only"),

		storageAwsManagedKey: args.DatabaseStorageAwsManagedKey,
		rulePriority:         args.RulePriority,
		maxCapacity:          2,
		protect:              args.DeletionProtection == nil || *args.DeletionProtection,
		scheduleBoundary:     args.ScheduleRoleBoundary == nil || *args.ScheduleRoleBoundary,
		disposable:           args.Disposable,
		runningTaskAlarm:     args.RunningTaskAlarm == nil || *args.RunningTaskAlarm,
		encryptAlarmTopic:    encryptAlarmTopic,
		retain:               args.RetainRolesOnDelete,
		accessTag:            SecretsBrokerAccessTagArgs{Key: "AgentSecretsAccess", Value: "manage"},
	}
	s.replicas = 1
	if args.Replicas != nil {
		s.replicas = *args.Replicas
		if s.replicas < 1 || args.Tailnet != nil && s.replicas != 1 {
			return fail("replicas", "replicas must be positive, and a tailnet node requires exactly one replica")
		}
	}
	if args.KeyUserAccessTag != nil {
		s.accessTag = *args.KeyUserAccessTag
	}
	if s.rulePriority == 0 {
		s.rulePriority = 1
	}
	if args.DatabaseMaxCapacity != nil {
		s.maxCapacity = *args.DatabaseMaxCapacity
	}
	if s.maxCapacity < 1 || s.maxCapacity > 256 {
		return fail("databaseMaxCapacity", "databaseMaxCapacity %g is not a ceiling Aurora Serverless v2 takes over a 0.5 ACU floor (1 to 256)", s.maxCapacity)
	}
	if !strings.HasPrefix(s.bootstrapSQL, "BEGIN;") || !strings.HasSuffix(strings.TrimRight(s.bootstrapSQL, "\n"), "COMMIT;") {
		return fail("bootstrapSql", "bootstrapSql is not one transaction, BEGIN; to COMMIT;: a failed run must leave nothing behind")
	}
	if strings.Contains(s.bootstrapSQL, "\nSQL\n") {
		return fail("bootstrapSql", "bootstrapSql holds a line SQL, which ends the script's here-document early")
	}
	for part, limit := range map[string]int{"tg": 32, "alb": 32, "db-bootstrap-exec": 64, "aurora-monitoring": 64} {
		if len(s.physical(part)) > limit {
			return fail("namePrefix", "%q is longer than the %d characters its name takes: shorten namePrefix or the component's name", s.physical(part), limit)
		}
	}
	if args.NamePrefix == "" && len(s.physical("pg-backups"))+len(bucketNameSuffixMax) > 63 {
		return fail("namePrefix", "%q with its account-and-region suffix is longer than the 63 characters a bucket's name takes: shorten the component's name, or set namePrefix", s.physical("pg-backups"))
	}
	if args.Tailnet != nil {
		s.hostname = args.Tailnet.DnsName
	} else {
		s.hostname = args.Hostname
	}
	s.publicURL = "https://" + s.hostname
	return s, nil
}

func NewSecretsBroker(ctx *pulumi.Context, name string, args *SecretsBrokerArgs, opts ...pulumi.ResourceOption) (*SecretsBroker, error) {
	if err := refuseSeededName(secretsBrokerType, name); err != nil {
		return nil, err
	}
	s, err := resolveSecretsBroker(name, args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", secretsBrokerType, name, err)
	}
	for _, pkg := range []string{"aws", "command"} {
		if err := providers.Require(ctx.Context(), secretsBrokerType, pkg, opts...); err != nil {
			return nil, err
		}
	}
	checked := *args
	refuseSeedInputs(&checked, secretsBrokerType+" "+name)
	args = &checked

	comp := &SecretsBroker{}
	if err := ctx.RegisterComponentResource(secretsBrokerType, name, comp, opts...); err != nil {
		return nil, err
	}
	b := &brokerBuild{ctx: ctx, s: s, args: args, child: childOptions(comp, args.Adopt), invoke: pulumi.Parent(comp)}
	if err := b.build(); err != nil {
		return nil, err
	}
	empty := pulumi.String("").ToStringOutput()
	comp.BrokerUrl = pulumi.String(s.publicURL).ToStringOutput()
	comp.AirlockProxyUrl, comp.AirlockCaCertificateSecretArn = empty, empty
	comp.AirlockSecurityGroupId = empty
	if a := args.Airlock; a != nil {
		comp.AirlockProxyUrl = b.airlockURL
		comp.AirlockCaCertificateSecretArn = a.CaCertificateSecretArn.ToStringOutput()
		comp.AirlockSecurityGroupId = b.airlockGroup
	}
	comp.SecretsPrefix = pulumi.String(s.secretsPrefix).ToStringOutput()
	comp.KmsKeyArn = b.key.Arn
	comp.ExecutionRoleArn = b.roles.execution.Arn
	comp.TaskRoleArn = b.roles.task.Arn
	comp.LogGroupName = b.logs.Name
	comp.ServiceName = b.service.Name
	comp.ClusterArn = b.cluster
	comp.AlbArn, comp.AlbListenerArn, comp.TargetGroupArn, comp.ListenerRuleArn, comp.CertificateArn, comp.CloudmapServiceArn =
		empty, empty, empty, empty, empty, empty
	if lb := b.lb; lb != nil {
		comp.AlbArn, comp.AlbListenerArn = lb.alb.Arn, lb.listener.Arn
		comp.TargetGroupArn, comp.ListenerRuleArn = lb.targetGroup.Arn, lb.rule.Arn
		comp.CertificateArn = args.CertificateArn.ToStringOutput()
	}
	if b.cloudmap != nil {
		comp.CloudmapServiceArn = b.cloudmap.Arn
	}
	return comp, nil
}
