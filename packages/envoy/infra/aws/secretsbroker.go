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
	"github.com/sjawhar/envoy/infra/internal/providers"
)

// secretsBrokerType is the component's token.
const secretsBrokerType = "envoy-infra:aws:SecretsBroker"

// defaultBrokerBootstrapSQL is the SQL the database bootstrap runs as the master unless the
// operator passes bootstrapSql: it makes the broker's and the backup's login roles, which sign in
// by IAM token alone, gives the broker role the database, its public schema and everything in it,
// and refuses to commit while the master would reach rds_iam or still owns anything in public.
//
//go:embed secretsbroker_bootstrap.sql
var defaultBrokerBootstrapSQL string

// SecretsBrokerArgs are the inputs of an envoy-infra:aws:SecretsBroker: the secrets broker
// (envoy-broker) on ECS Fargate with its own Aurora PostgreSQL store, its customer-managed key, its
// nightly dump and its alarms. Only the image and one way in are required; every other input names
// an existing piece or sets a value, and left out the component makes the piece or derives the
// value from its name and namePrefix (resolveSecretsBroker).
type SecretsBrokerArgs struct {
	// The image the broker runs, by digest.
	Image string `pulumi:"image"`

	// Naming: physical names are <namePrefix><name>[-<part>]; roles sit under iamPath, /<name>/
	// unset; the agent secrets the broker serves are named <secretsPrefix><name>,
	// <namePrefix><name>/ unset.
	NamePrefix    string            `pulumi:"namePrefix,optional"`
	IamPath       string            `pulumi:"iamPath,optional"`
	SecretsPrefix string            `pulumi:"secretsPrefix,optional"`
	BaseTags      map[string]string `pulumi:"baseTags,optional"` // the component adds `service`
	// Environment names the key in its description and is the backup metric's Environment
	// dimension; unset: <namePrefix><name>.
	Environment string `pulumi:"environment,optional"`
	// The CloudWatch namespaces of the broker's and the backup's metrics; unset:
	// SecretsBroker/<name> and SecretsBroker/<name>-backup.
	MetricNamespace       string `pulumi:"metricNamespace,optional"`
	BackupMetricNamespace string `pulumi:"backupMetricNamespace,optional"`
	// Each child takes over the root-level resource of its own name and type.
	Adopt bool `pulumi:"adopt,optional"`

	// Protection: deletionProtection (unset: true) protects the database the component makes, both
	// keys and their aliases, and the backup bucket; disposable lets a destroy empty the bucket,
	// skips the database's final snapshot and gives the agent secrets' key the shortest deletion
	// window, and retains that key on removal only when unset.
	DeletionProtection *bool `pulumi:"deletionProtection,optional"`
	Disposable         bool  `pulumi:"disposable,optional"`

	// IAM: the boundary every role takes but the backup schedule's, which with
	// scheduleRoleBoundary (unset: true) takes a boundary policy the component makes, limiting it to
	// running the backup task; retainRolesOnDelete keeps the broker's roles when they leave the
	// program, so nobody re-creates one under its name and is trusted as the broker.
	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	ScheduleRoleBoundary   *bool              `pulumi:"scheduleRoleBoundary,optional"`
	RetainRolesOnDelete    bool               `pulumi:"retainRolesOnDelete,optional"`
	// Who administers the keys, the backup bucket and the master secret, as aws:PrincipalArn
	// patterns; unset, the identity applying the stack. Every principal but these and the ones a key
	// grants is refused every use and change of that key.
	Administrators []string `pulumi:"administrators,optional"`
	// Who may read the metadata (describe, policy, rotation status, tags) of the keys it makes and
	// nothing else, under the statement id kmsMetadataReadsSid (unset: MetadataReads).
	MetadataReaders     []string `pulumi:"metadataReaders,optional"`
	KmsMetadataReadsSid string   `pulumi:"kmsMetadataReadsSid,optional"`
	// Roles outside the component the agent secrets' key admits, as aws:PrincipalArn patterns: while
	// their session carries keyUserAccessTag (unset: AgentSecretsAccess = manage), they may create and
	// update agent secrets through Secrets Manager under the key, and describe it.
	KeyUserRoleArns  []string                    `pulumi:"keyUserRoleArns,optional"`
	KeyUserAccessTag *SecretsBrokerAccessTagArgs `pulumi:"keyUserAccessTag,optional"`
	// SecretPolicies are the resource policies the operator keeps on the secrets it passes by ARN;
	// the broker's task definition is registered only after them.
	SecretPolicies pulumi.StringArrayInput `pulumi:"secretPolicies,optional"`

	// Network: vpcId with subnetIds names it; neither, the component makes its own. vpcCidr is the
	// range the load balancer admits on 443; unset, the VPC's. peers are the groups the broker's
	// task reaches.
	VpcId     pulumi.StringInput      `pulumi:"vpcId,optional"`
	SubnetIds pulumi.StringArrayInput `pulumi:"subnetIds,optional"`
	VpcCidr   pulumi.StringInput      `pulumi:"vpcCidr,optional"`
	Peers     []DispatchPeerArgs      `pulumi:"peers,optional"`

	ClusterArn pulumi.StringInput `pulumi:"clusterArn,optional"`

	// Database: a PostgreSQL server the operator runs, holding the agent_secrets database, in which
	// the bootstrap makes the broker's roles; unset, the component makes <name>-aurora, an Aurora
	// PostgreSQL Serverless v2 cluster of databaseMaxCapacity ACUs (unset: 2), its storage encrypted
	// under the agent secrets' key unless databaseStorageAwsManagedKey: the adopt path for a store
	// already encrypted under the AWS-managed aws/rds key, since changing a cluster's key replaces it.
	ExistingDatabase             *SecretsBrokerDatabaseArgs `pulumi:"existingDatabase,optional"`
	DatabaseMaxCapacity          *float64                   `pulumi:"databaseMaxCapacity,optional"`
	DatabaseStorageAwsManagedKey bool                       `pulumi:"databaseStorageAwsManagedKey,optional"`
	// The whole SQL the bootstrap runs as the master; a change to it reruns the bootstrap.
	BootstrapSql string `pulumi:"bootstrapSql,optional"`
	// DatabaseClientImage is the PostgreSQL client the bootstrap runs; unset, brokerPostgresImage,
	// by digest. A tag is taken too: postgres:17.11-alpine keeps the image earlier versions ran,
	// whatever the tag names when the task starts.
	DatabaseClientImage string `pulumi:"databaseClientImage,optional"`
	// The descriptions of the task's and the database's security groups and of the backup
	// schedule's boundary policy, each of which replaces its resource when it changes; unset, the
	// component's own words.
	TaskSecurityGroupDescription      string `pulumi:"taskSecurityGroupDescription,optional"`
	DatabaseSecurityGroupDescription  string `pulumi:"databaseSecurityGroupDescription,optional"`
	BackupScheduleBoundaryDescription string `pulumi:"backupScheduleBoundaryDescription,optional"`

	// The way in, exactly one: certificateArn, a certificate for hostname, on which the component's
	// own internal load balancer serves the broker under the listener rule of rulePriority (unset:
	// 1); or tailnet.
	CertificateArn pulumi.StringInput        `pulumi:"certificateArn,optional"`
	Hostname       string                    `pulumi:"hostname,optional"`
	RulePriority   int                       `pulumi:"rulePriority,optional"`
	Tailnet        *SecretsBrokerTailnetArgs `pulumi:"tailnet,optional"`
	// The load balancer's security group description, which replaces the group when it changes;
	// unset: "Internal load balancer of the secrets broker <namePrefix><name>".
	AlbSecurityGroupDescription string                       `pulumi:"albSecurityGroupDescription,optional"`
	AccessLogs                  *SecretsBrokerAccessLogsArgs `pulumi:"accessLogs,optional"`
	PrivateDns                  *SecretsBrokerPrivateDnsArgs `pulumi:"privateDns,optional"`

	// Callers: apiAccounts maps each caller of the broker's named-caller routes to the Kubernetes
	// ServiceAccount subject it calls as; services each registered service to the subject its pods
	// prove; serviceLogins each subject that logs in with its own token to its service. All need
	// eksOidcIssuerUrl, the issuer of those tokens, which podTokenAudience (unset: agent-secrets)
	// scopes. machineLoginUrl is Dispatch's page where a person types a machine login's code.
	ApiAccounts      map[string]string  `pulumi:"apiAccounts,optional"`
	Services         map[string]string  `pulumi:"services,optional"`
	ServiceLogins    map[string]string  `pulumi:"serviceLogins,optional"`
	EksOidcIssuerUrl pulumi.StringInput `pulumi:"eksOidcIssuerUrl,optional"`
	PodTokenAudience string             `pulumi:"podTokenAudience,optional"`
	MachineLoginUrl  string             `pulumi:"machineLoginUrl,optional"`

	// Sign-in: the OAuth client a person approves requests through, its secret by ARN, and the
	// Workspace domain admitted, all three or none; signInIssuer is unset Google's. None: the
	// broker runs with sign-in off.
	SignInClientId        string             `pulumi:"signInClientId,optional"`
	SignInClientSecretArn pulumi.StringInput `pulumi:"signInClientSecretArn,optional"`
	SignInDomain          string             `pulumi:"signInDomain,optional"`
	SignInIssuer          string             `pulumi:"signInIssuer,optional"`

	AlarmTopicArn pulumi.StringInput `pulumi:"alarmTopicArn,optional"`
	// AlarmTopicEncryption is how the topic the component makes is encrypted: key (unset) under
	// <N>-alarms-key, which the component makes and lets CloudWatch alarms of the account publish
	// under; none keeps it unencrypted. Refused beside alarmTopicArn.
	AlarmTopicEncryption string `pulumi:"alarmTopicEncryption,optional"`
	// RunningTaskAlarm (unset: true) registers <N>-no-running-task on a tailnet, where nothing else
	// watches the broker's one task. False keeps the earlier alarms; behind the load balancer,
	// broker-no-healthy-targets watches it.
	RunningTaskAlarm *bool  `pulumi:"runningTaskAlarm,optional"`
	BackupSchedule   string `pulumi:"backupSchedule,optional"` // unset: cron(30 0 * * ? *)
}

// SecretsBrokerAccessTagArgs is the session tag a key user's role must carry.
type SecretsBrokerAccessTagArgs struct {
	Key   string `pulumi:"key"`
	Value string `pulumi:"value"`
}

func (a *SecretsBrokerAccessTagArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerAccessTag")
}

// SecretsBrokerDatabaseArgs is a PostgreSQL server the operator runs: its endpoint, the RDS-managed
// master secret (JSON holding password), the master's name, the server's security group, and its
// resource id, which the broker's and the backup's rds-db:connect grants name.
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

// SecretsBrokerTailnetArgs serves the broker on a tailnet: a Tailscale sidecar joins as hostname
// with tags, by the OAuth client whose secret clientSecretArn holds, and serves HTTPS at dnsName.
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

// SecretsBrokerAccessLogsArgs sends the load balancer's access logs to bucket under prefix.
type SecretsBrokerAccessLogsArgs struct {
	Bucket pulumi.StringInput `pulumi:"bucket"`
	Prefix string             `pulumi:"prefix,optional"`
}

func (a *SecretsBrokerAccessLogsArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerAccessLogs")
}

// SecretsBrokerPrivateDnsArgs registers hostname, whose first label is the service's name, in the
// Cloud Map namespace namespaceId, aliased to the load balancer.
type SecretsBrokerPrivateDnsArgs struct {
	NamespaceId pulumi.StringInput `pulumi:"namespaceId"`
}

func (a *SecretsBrokerPrivateDnsArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "SecretsBrokerPrivateDns")
}

// SecretsBroker is the secrets broker on ECS Fargate. The load balancer's outputs are empty on a
// tailnet.
type SecretsBroker struct {
	pulumi.ResourceState
	BrokerUrl          pulumi.StringOutput `pulumi:"brokerUrl"`
	SecretsPrefix      pulumi.StringOutput `pulumi:"secretsPrefix"`
	KmsKeyArn          pulumi.StringOutput `pulumi:"kmsKeyArn"`
	ExecutionRoleArn   pulumi.StringOutput `pulumi:"executionRoleArn"`
	TaskRoleArn        pulumi.StringOutput `pulumi:"taskRoleArn"`
	LogGroupName       pulumi.StringOutput `pulumi:"logGroupName"`
	ServiceName        pulumi.StringOutput `pulumi:"serviceName"`
	ClusterArn         pulumi.StringOutput `pulumi:"clusterArn"`
	AlbArn             pulumi.StringOutput `pulumi:"albArn"`
	AlbListenerArn     pulumi.StringOutput `pulumi:"albListenerArn"`
	TargetGroupArn     pulumi.StringOutput `pulumi:"targetGroupArn"`
	ListenerRuleArn    pulumi.StringOutput `pulumi:"listenerRuleArn"`
	CertificateArn     pulumi.StringOutput `pulumi:"certificateArn"`
	CloudmapServiceArn pulumi.StringOutput `pulumi:"cloudmapServiceArn"`
}

// brokerSettings are a SecretsBroker's inputs with each value left out replaced by its default.
type brokerSettings struct {
	name, iamPath, base, secretsPrefix, environment  string
	metricNamespace, backupMetricNamespace, schedule string
	metadataSid, bootstrapSQL, albDescription        string
	databaseClientImage                              string // the bootstrap's PostgreSQL client
	taskGroupDescription, dbGroupDescription         string
	scheduleBoundaryDescription                      string
	storageAwsManagedKey                             bool
	runningTaskAlarm                                 bool
	encryptAlarmTopic                                bool // makes its alarm topic encrypted under a key it makes
	publicURL, hostname                              string
	rulePriority                                     int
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
	subjectRe     = regexp.MustCompile(`^system:serviceaccount:[a-z0-9]([-a-z0-9]*[a-z0-9])?:[a-z0-9]([-.a-z0-9]*[a-z0-9])?$`)
	brokerNameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	secretsPathRe = regexp.MustCompile(`^[A-Za-z0-9/_+=.@-]+/$`)
)

// resolveSecretsBroker refuses the inputs NewSecretsBroker cannot build a working broker from, each
// a core.InputError naming its input, and returns the settings it builds from.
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
	if args.SubnetIds == nil && args.VpcId != nil {
		return fail("subnetIds", "vpcId is given without subnetIds: give both, or neither for the component's own network")
	}
	if args.SubnetIds != nil && args.VpcId == nil {
		return fail("vpcId", "subnetIds is given without vpcId: give both, or neither for the component's own network")
	}
	if args.Tailnet != nil && args.SubnetIds != nil {
		return fail("tailnet", "tailnet keeps its node's state on EFS, with a mount target in each subnet, and subnetIds is a list the component cannot count before it resolves: serve on the tailnet from the component's own network (leave vpcId and subnetIds unset), or use certificateArn")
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
			{"databaseSecurityGroupDescription", args.DatabaseSecurityGroupDescription != ""}} {
			if in.set {
				return fail(in.input, "%s configures the database the component makes, which existingDatabase replaces: unset it, or unset existingDatabase", in.input)
			}
		}
		if !identifierRe.MatchString(e.MasterUsername) {
			return fail("existingDatabase.masterUsername", "existingDatabase.masterUsername %q is not a PostgreSQL role name", e.MasterUsername)
		}
	}
	if args.SubnetIds == nil {
		// As aws:Dispatch refuses them: a rule between the component's own VPC and a group in yours
		// is one AWS refuses in the middle of an apply, after the VPC, the keys and the store exist.
		for _, in := range []struct {
			input string
			set   bool
		}{{"existingDatabase", args.ExistingDatabase != nil}, {"peers", len(args.Peers) > 0}} {
			if in.set {
				return fail(in.input, "%s names a security group in your VPC, and without vpcId and subnetIds the component makes a VPC of its own, which no rule can reach it from: give vpcId and subnetIds, which certificateArn serves on", in.input)
			}
		}
	}
	// Each of these sets a piece only another input makes, so given alone it would be dropped.
	if args.BackupScheduleBoundaryDescription != "" && args.ScheduleRoleBoundary != nil && !*args.ScheduleRoleBoundary {
		return fail("backupScheduleBoundaryDescription", "backupScheduleBoundaryDescription describes the boundary the component makes for the backup schedule role, and scheduleRoleBoundary false makes none: unset one of them")
	}
	if args.KmsMetadataReadsSid != "" && len(args.MetadataReaders) == 0 {
		return fail("kmsMetadataReadsSid", "kmsMetadataReadsSid names the keys' statement for metadataReaders, and no metadataReaders are given: give them, or unset kmsMetadataReadsSid")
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
	if args.SignInIssuer != "" && !strings.HasPrefix(args.SignInIssuer, "https://") {
		return fail("signInIssuer", "signInIssuer %q is not an https URL", args.SignInIssuer)
	}
	if args.EksOidcIssuerUrl == nil {
		for _, in := range []struct {
			input string
			set   bool
		}{{"apiAccounts", len(args.ApiAccounts) > 0}, {"services", len(args.Services) > 0}, {"serviceLogins", len(args.ServiceLogins) > 0}, {"podTokenAudience", args.PodTokenAudience != ""}} {
			if in.set {
				return fail(in.input, "%s names Kubernetes service accounts, whose tokens the broker verifies against eksOidcIssuerUrl, which is not given", in.input)
			}
		}
	}
	for _, m := range []struct {
		input       string
		entries     map[string]string
		subjectKeys bool
	}{{"apiAccounts", args.ApiAccounts, false}, {"services", args.Services, false}, {"serviceLogins", args.ServiceLogins, true}} {
		for k, v := range m.entries {
			subject, label := v, k
			if m.subjectKeys {
				subject, label = k, v
			}
			if !subjectRe.MatchString(subject) {
				return fail(m.input, "%s holds %q, which is not a Kubernetes service account subject, system:serviceaccount:<namespace>:<name>", m.input, subject)
			}
			if !brokerNameRe.MatchString(label) {
				return fail(m.input, "%s holds %q, which is not a lowercase name of letters, digits and hyphens", m.input, label)
			}
		}
	}
	if u := args.MachineLoginUrl; u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return fail("machineLoginUrl", "machineLoginUrl %q is not an http or https URL", u)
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
	// S3 refuses a bucket name over 63 characters in the middle of an apply. With no namePrefix the
	// dump bucket's name carries the account and the region (uniqueBucketName), as long as
	// bucketNameSuffixMax at most, which aws:Dispatch bounds the same way.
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

// NewSecretsBroker registers the secrets broker. It resolves its inputs (resolveSecretsBroker), then
// requires an aws and a command provider, and only then registers anything. Each child is named
// <name>-<part>, as the deployment it was cut from names its own from agent-secrets.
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
