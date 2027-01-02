package aws

import (
	"cmp"
	_ "embed"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	envoyLoginType        = "envoy-infra:aws:EnvoyLogin"
	envoyLoginContainer   = "login"
	envoyLoginSignInToken = envoyLoginContainer + "-sign-in-token"
	envoyLoginSignInDir   = "/var/run/secrets/envoy-sign-in"
	envoyLoginMigrate     = envoyLoginContainer + "-migrate"
	envoyLoginSeeds       = envoyLoginContainer + "-seeds"
	envoyLoginSeedDir     = "/var/run/secrets/envoy-login"
	envoyLoginSeedGroup   = "10000"

	envoyLoginMaximumPercent = 200
	envoyLoginLevelMinutes   = 5
	envoyLoginCutMinutes     = 10

	envoyLoginServices          = "BROKER_NATS_SERVICES"
	envoyLoginServerNames       = "BROKER_NATS_SERVER_NAMES"
	envoyLoginNativeServerNames = "BROKER_NATIVE_NATS_SERVER_NAMES"
)

//go:embed envoylogin_seeds.sh
var envoyLoginSeedsScript string

//go:embed envoylogin_level.sh
var envoyLoginLevelScript string

var (
	kmsKeyArnShape     = regexp.MustCompile(`^arn:aws(?:-[a-z0-9-]+)?:kms:[a-z0-9-]+:[0-9]{12}:key/[A-Za-z0-9-]+$`)
	rdsResourceIDShape = regexp.MustCompile(`^(?:cluster|db)-[A-Z0-9]+$`)
	envoyLoginDatabase = url.Values{"sslmode": {"verify-full"}, "sslrootcert": {brokerRDSCABundle}}
)

// EnvoyLoginArgs are the inputs of aws:EnvoyLogin. NativeNatsUrls is empty where the hub has one set of servers.
//
// AuthCallout is the hub's own callout, and LoginUser the entry of the hub's users that its serviceUser
// names: give both the same values as the hub. SeedSecretArn holds the seed of LoginUser, IssuerSeedSecretArn
// that of AuthCallout's issuer and XkeySeedSecretArn that of its xkey. SecretKmsKeyArns are the keys of your
// own that encrypt these three secrets. Settings are the program's settings that no other input gives, each by
// its name. ProgramRecords is the text of the program records, which the program needs where
// BROKER_NATS_SERVICES has an entry for Dispatch. With BROKER_NATS_SERVER_NAMES in Settings, the program
// ends connections at the hub whose right has ended, and the component lists the program's task role for
// that. Cpu and Memory are in the units of an ECS task.
//
// DatabaseUrl is the address of the login's database on Amazon RDS, without a password, and DatabaseResourceId
// the resource id of its cluster or instance. DatabaseId is the id that the program gives the database.
//
// RoutesTargetGroupArn is a target group of a load balancer with a certificate, through which an operator's
// command reaches the program's routes. Without it nothing outside a task reaches them.
type EnvoyLoginArgs struct {
	Image                string                        `pulumi:"image"`
	NatsUrls             pulumi.StringArrayInput       `pulumi:"natsUrls"`
	NativeNatsUrls       pulumi.StringArrayInput       `pulumi:"nativeNatsUrls,optional"`
	NatsAudience         string                        `pulumi:"natsAudience"`
	AwsOidcIssuer        string                        `pulumi:"awsOidcIssuer"`
	AuthCallout          nats.AuthCalloutArgs          `pulumi:"authCallout"`
	LoginUser            UserArgs                      `pulumi:"loginUser"`
	SignInService        EnvoyLoginSignInServiceArgs   `pulumi:"signInService"`
	DatabaseUrl          pulumi.StringInput            `pulumi:"databaseUrl"`
	DatabaseResourceId   pulumi.StringInput            `pulumi:"databaseResourceId"`
	DatabaseId           string                        `pulumi:"databaseId,optional"`
	SeedSecretArn        pulumi.StringInput            `pulumi:"seedSecretArn"`
	IssuerSeedSecretArn  pulumi.StringInput            `pulumi:"issuerSeedSecretArn"`
	XkeySeedSecretArn    pulumi.StringInput            `pulumi:"xkeySeedSecretArn"`
	SecretKmsKeyArns     pulumi.StringArrayInput       `pulumi:"secretKmsKeyArns,optional"`
	Settings             map[string]pulumi.StringInput `pulumi:"settings"`
	ProgramRecords       string                        `pulumi:"programRecords,optional"`
	RoutesTargetGroupArn pulumi.StringInput            `pulumi:"routesTargetGroupArn,optional"`
	Replicas             *int                          `pulumi:"replicas,optional"`
	Cpu                  string                        `pulumi:"cpu,optional"`
	Memory               string                        `pulumi:"memory,optional"`
	ClusterArn           pulumi.StringInput            `pulumi:"clusterArn"`
	SubnetIds            pulumi.StringArrayInput       `pulumi:"subnetIds"`
	SecurityGroupId      pulumi.StringInput            `pulumi:"securityGroupId"`
	Region               string                        `pulumi:"region,optional"`
	AlarmTopicArn        pulumi.StringInput            `pulumi:"alarmTopicArn,optional"`

	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`
	BaseTags               map[string]string  `pulumi:"baseTags,optional"`
	LogRetentionDays       *int               `pulumi:"logRetentionDays,optional"`
}

// EnvoyLoginSignInServiceArgs is the service that gives out the sessions' tokens and answers about them.
// Audience is that of the token with which the program asks it.
type EnvoyLoginSignInServiceArgs struct {
	Url      string `pulumi:"url"`
	Audience string `pulumi:"audience"`
}

// Annotate names the type in the schema.
func (s *EnvoyLoginSignInServiceArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "EnvoyLoginSignInService")
}

// EnvoyLogin exposes the service, and the task role that the sign-in service must let ask about tokens.
// RoutesPort is the port of a task at which the program's routes for an operator answer.
type EnvoyLogin struct {
	pulumi.ResourceState
	ServiceArn        pulumi.StringOutput `pulumi:"serviceArn"`
	ServiceName       pulumi.StringOutput `pulumi:"serviceName"`
	TaskDefinitionArn pulumi.StringOutput `pulumi:"taskDefinitionArn"`
	TaskRoleArn       pulumi.StringOutput `pulumi:"taskRoleArn"`
	LogGroupName      pulumi.StringOutput `pulumi:"logGroupName"`
	AlarmTopicArn     pulumi.StringOutput `pulumi:"alarmTopicArn"`
	RoutesPort        pulumi.IntOutput    `pulumi:"routesPort"`
}

func (args EnvoyLoginArgs) config(databaseURL string) core.EnvoyLoginConfig {
	return core.EnvoyLoginConfig{
		Image: args.Image, Replicas: args.Replicas, CPU: cmp.Or(args.Cpu, "2048"), Memory: cmp.Or(args.Memory, "4096"),
		HubTokens:     core.EnvoyLoginHubTokens{AWS: &core.EnvoyLoginAWSTokens{Audience: args.NatsAudience, Issuer: args.AwsOidcIssuer}},
		AuthCallout:   *args.AuthCallout.Core(),
		LoginUser:     core.User{Name: args.LoginUser.Name, NKey: args.LoginUser.NKey},
		SignInService: &core.EnvoyLoginSignInService{URL: args.SignInService.Url, Audience: args.SignInService.Audience},
		DatabaseURL:   databaseURL, DatabaseID: args.DatabaseId,
	}
}

func (args EnvoyLoginArgs) service() (hubService, error) {
	if args.SignInService == (EnvoyLoginSignInServiceArgs{}) {
		return hubService{}, core.InputErrorf("signInService", "signInService is required: the login asks it about each session's token")
	}
	workload, err := args.config("").Workload()
	if err != nil {
		return hubService{}, err
	}
	names := slices.Sorted(maps.Keys(args.Settings))
	for _, name := range names {
		if args.Settings[name] == nil {
			return hubService{}, core.InputErrorf("settings", "settings.%s has no value", name)
		}
	}
	if slices.Contains(names, envoyLoginNativeServerNames) && (!args.cuts() || args.NativeNatsUrls == nil) {
		return hubService{}, core.InputErrorf("settings", "settings.%s needs nativeNatsUrls and settings.%s too: the login does not start with it alone", envoyLoginNativeServerNames, envoyLoginServerNames)
	}
	if err := workload.CheckSettings(names); err != nil {
		return hubService{}, err
	}
	for _, input := range []struct {
		name  string
		given pulumi.StringInput
	}{
		{"databaseUrl", args.DatabaseUrl}, {"databaseResourceId", args.DatabaseResourceId},
		{"seedSecretArn", args.SeedSecretArn}, {"issuerSeedSecretArn", args.IssuerSeedSecretArn}, {"xkeySeedSecretArn", args.XkeySeedSecretArn},
	} {
		if input.given == nil {
			return hubService{}, core.InputErrorf(input.name, "%s is required", input.name)
		}
	}
	if args.ProgramRecords != "" {
		if err := checkProgramRecords(args.ProgramRecords); err != nil {
			return hubService{}, err
		}
	}
	return hubService{
		what: "The hub's login", warning: workload.CutWarning(names, args.NativeNatsUrls != nil), container: envoyLoginContainer, program: workload.Command[0],
		image: args.Image, audience: args.NatsAudience, cpu: workload.CPU, memory: workload.Memory,
		tasks: workload.Replicas, healthPort: workload.HealthPort, routesPort: workload.RoutesPort,
		settleSeconds: workload.SettleSeconds, stopSeconds: workload.GraceSeconds,
		natsUrls: args.NatsUrls, programRecords: args.ProgramRecords, maximumPercent: envoyLoginMaximumPercent,
		user: "envoy:" + envoyLoginSeedGroup, livePath: "/livez",
		moreTokens:           []hubServiceToken{{"signInService.audience", envoyLoginSignInToken, envoyLoginSignInDir, args.SignInService.Audience}},
		volumes:              []string{envoyLoginSeeds},
		routesTargetGroupArn: args.RoutesTargetGroupArn,
		parts:                args.parts, policies: args.policies, alarms: args.alarms,
		clusterArn: args.ClusterArn, securityGroupId: args.SecurityGroupId, subnetIds: args.SubnetIds,
		alarmTopicArn: args.AlarmTopicArn, boundary: args.PermissionsBoundaryArn,
		region: args.Region, iamPath: args.IamPath, namePrefix: args.NamePrefix, baseTags: args.BaseTags, logRetentionDays: args.LogRetentionDays,
	}, nil
}

func (args EnvoyLoginArgs) seedArns() pulumi.StringArrayOutput {
	return pulumi.StringArray{args.SeedSecretArn, args.IssuerSeedSecretArn, args.XkeySeedSecretArn}.ToStringArrayOutput().
		ApplyT(func(arns []string) ([]string, error) {
			for i, input := range []string{"seedSecretArn", "issuerSeedSecretArn", "xkeySeedSecretArn"} {
				if !natsSeedSecretArnShape.MatchString(arns[i]) {
					return nil, core.InputErrorf(input, "%s must be the full Secrets Manager ARN of a secret that holds this seed alone", input)
				}
			}
			return arns, nil
		}).(pulumi.StringArrayOutput)
}

func (args EnvoyLoginArgs) cuts() bool { return args.Settings[envoyLoginServerNames] != nil }

func (args EnvoyLoginArgs) settings(taskRoleArn pulumi.StringOutput) pulumi.StringMapOutput {
	given := pulumi.StringMap(args.Settings).ToStringMapOutput().ApplyT(func(settings map[string]string) (map[string]string, error) {
		cuts := func(entry string) bool { return strings.HasPrefix(entry, natsgrant.KindConnectionCut+"/") }
		if slices.ContainsFunc(strings.Fields(settings[envoyLoginServices]), cuts) {
			return nil, core.InputErrorf("settings", "settings.%s has a %s entry: the component writes that entry for its own task role where settings.%s is given", envoyLoginServices, natsgrant.KindConnectionCut, envoyLoginServerNames)
		}
		return settings, nil
	}).(pulumi.StringMapOutput)
	if !args.cuts() {
		return given
	}
	return pulumi.All(given, taskRoleArn).ApplyT(func(v []any) map[string]string {
		settings := maps.Clone(v[0].(map[string]string))
		settings[envoyLoginServices] = strings.TrimSpace(settings[envoyLoginServices] + " " + natsgrant.KindConnectionCut + "/-/*=" + v[1].(string))
		return settings
	}).(pulumi.StringMapOutput)
}

func (args EnvoyLoginArgs) parts(physical string, region, taskRoleArn pulumi.StringOutput) pulumi.Output {
	return pulumi.All(stringsOrNone(args.NatsUrls), stringsOrNone(args.NativeNatsUrls), args.settings(taskRoleArn),
		args.DatabaseUrl, args.seedArns(), region).ApplyT(func(v []any) (hubServiceParts, error) {
		settings, databaseURL, seedArns, awsRegion := v[2].(map[string]string), v[3].(string), v[4].([]string), environment("AWS_REGION", v[5].(string))
		if _, err := envoyLoginDatabaseUser(databaseURL); err != nil {
			return hubServiceParts{}, err
		}
		workload, err := args.config(databaseURL).Workload()
		if err != nil {
			return hubServiceParts{}, err
		}
		tokenFile := map[string]string{
			args.NatsAudience:           hubServiceTokenFile,
			args.SignInService.Audience: hubServiceToken{dir: envoyLoginSignInDir}.file(),
		}
		files := core.EnvoyLoginFiles{SeedDir: envoyLoginSeedDir, TokenPath: func(token core.EnvoyLoginToken) string { return tokenFile[token.Audience] }}
		if args.ProgramRecords != "" {
			files.ProgramRecords = programRecordsFile
		}
		env, err := workload.Env(v[0].([]string), v[1].([]string), settings, files)
		if err != nil {
			return hubServiceParts{}, err
		}
		command, migration := workload.Migration()
		return hubServiceParts{
			environment: append(envoyLoginEnvironment(env), awsRegion),
			mounts:      []core.Object{mountAt(envoyLoginSeeds, envoyLoginSeedDir, true)},
			first: []hubServiceContainer{
				{envoyLoginSeeds, awsCliImage, core.Object{
					{Key: "entryPoint", Value: []string{"/bin/sh", "-ec", envoyLoginSeedsScript, envoyLoginSeeds}},
					{Key: "command", Value: envoyLoginSeedArguments(seedArns)},
					{Key: "environment", Value: []core.Object{
						awsRegion, environment("LOGIN_SEED_DIR", envoyLoginSeedDir), environment("LOGIN_SEED_GROUP", envoyLoginSeedGroup),
					}},
					{Key: "mountPoints", Value: []core.Object{mountAt(envoyLoginSeeds, envoyLoginSeedDir, false)}},
				}},
				{envoyLoginMigrate, args.Image, core.Object{
					{Key: "entryPoint", Value: append([]string{"/usr/local/bin/" + command[0]}, command[1:]...)},
					{Key: "environment", Value: append(envoyLoginEnvironment(migration), awsRegion)},
				}},
			},
			beside: []hubServiceContainer{{envoyLoginContainer + "-level", args.Image, core.Object{
				{Key: "entryPoint", Value: []string{"/bin/sh", "-ec", envoyLoginLevelScript}},
				{Key: "environment", Value: []core.Object{
					environment("LOGIN_METRICS_URL", fmt.Sprintf("http://127.0.0.1:%d/metrics", workload.HealthPort)),
					environment("LOGIN_SERVICE", physical),
				}},
			}}},
		}, nil
	})
}

func (args EnvoyLoginArgs) policies(ctx *pulumi.Context, region pulumi.StringOutput, invoke pulumi.InvokeOption) []hubServicePolicy {
	account := awssdk.GetCallerIdentityOutput(ctx, awssdk.GetCallerIdentityOutputArgs{}, invoke).AccountId()
	return []hubServicePolicy{
		{"-task-read-seeds", pulumi.All(args.seedArns(), stringsOrNone(args.SecretKmsKeyArns)).ApplyT(func(v []any) (string, error) {
			statements := []core.Object{allow("secretsmanager:GetSecretValue", v[0])}
			if keys := v[1].([]string); len(keys) > 0 {
				for _, key := range keys {
					if !kmsKeyArnShape.MatchString(key) {
						return "", core.InputErrorf("secretKmsKeyArns", "secretKmsKeyArns must hold the full ARNs of KMS keys, each arn:aws:kms:<region>:<account>:key/<id>, and not those of aliases")
					}
				}
				statements = append(statements, allow("kms:Decrypt", keys))
			}
			return policyDocument(statements...), nil
		}).(pulumi.StringOutput)},
		{"-task-database-connect", pulumi.All(account, region, args.DatabaseResourceId, args.DatabaseUrl).ApplyT(func(v []any) (string, error) {
			resourceID := v[2].(string)
			if !rdsResourceIDShape.MatchString(resourceID) {
				return "", core.InputErrorf("databaseResourceId", "databaseResourceId must be the resource id of the database's cluster or instance, cluster-<ID> or db-<ID>, and not its name")
			}
			user, err := envoyLoginDatabaseUser(v[3].(string))
			if err != nil {
				return "", err
			}
			return connectPolicy(brokerIDs{account: v[0].(string), region: v[1].(string)}, resourceID, user), nil
		}).(pulumi.StringOutput)},
	}
}

func (args EnvoyLoginArgs) alarms(physical string, logGroup pulumi.StringOutput) []hubServiceAlarm {
	alarms := []hubServiceAlarm{{"-login-level", &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(physical + "-login-level"),
		AlarmDescription: pulumi.Sprintf("No task of the hub's login has answered sign-ins at the hub for %d minutes, so nothing new can sign in there by token. "+
			"The metric is the login level of the program, -1 while it answers at none. Read the newest lines of %s.", envoyLoginLevelMinutes, logGroup),
		Namespace: pulumi.String("EnvoyLogin"), MetricName: pulumi.String("LoginLevel"), Dimensions: pulumi.StringMap{"Service": pulumi.String(physical)},
		Statistic: pulumi.String("Maximum"), Period: pulumi.Int(60),
		EvaluationPeriods: pulumi.Int(envoyLoginLevelMinutes), DatapointsToAlarm: pulumi.Int(envoyLoginLevelMinutes),
		Threshold: pulumi.Float64(0), ComparisonOperator: pulumi.String("LessThanThreshold"), TreatMissingData: pulumi.String("breaching"),
	}}}
	if !args.cuts() {
		return alarms
	}
	return append(alarms, hubServiceAlarm{"-cut-overdue", &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(physical + "-cut-overdue"),
		AlarmDescription: pulumi.Sprintf("The hub's login could not tell that the connections of an ended right are gone, so an ended session or service may still receive messages. "+
			"The metric is the rise of broker_nats_cut_overdue_total in the last %d minutes. Look in %s for the line that names the servers.", envoyLoginCutMinutes, logGroup),
		Namespace: pulumi.String("EnvoyLogin"), MetricName: pulumi.String("CutsOverdue"), Dimensions: pulumi.StringMap{"Service": pulumi.String(physical)},
		Statistic: pulumi.String("Maximum"), Period: pulumi.Int(60),
		EvaluationPeriods: pulumi.Int(envoyLoginCutMinutes), DatapointsToAlarm: pulumi.Int(1),
		Threshold: pulumi.Float64(0), ComparisonOperator: pulumi.String("GreaterThanThreshold"), TreatMissingData: pulumi.String("notBreaching"),
	}})
}

func envoyLoginDatabaseUser(address string) (string, error) {
	refuse := func(why string) (string, error) {
		return "", core.InputErrorf("databaseUrl", "databaseUrl %s (not echoed): give postgres://<user>@<endpoint>.rds.amazonaws.com:5432/<database>?sslmode=verify-full&sslrootcert=%s", why, brokerRDSCABundle)
	}
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return refuse("is not a postgres:// address")
	}
	if !strings.HasSuffix(parsed.Hostname(), rdsHostSuffix) || strings.Contains(parsed.Host, ",") {
		return refuse("does not name one host of Amazon RDS, where a role can sign in")
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil || !maps.EqualFunc(query, envoyLoginDatabase, slices.Equal) {
		return refuse("must have exactly the two parameters by which the program checks the database's certificate")
	}
	user := parsed.User.Username()
	if !identifierRe.MatchString(user) {
		return refuse("names no user in lowercase letters, digits and _")
	}
	return user, nil
}

func envoyLoginEnvironment(settings []core.EnvoyLoginSetting) []core.Object {
	env := make([]core.Object, len(settings))
	for i, setting := range settings {
		env[i] = environment(setting.Name, setting.Value)
	}
	return env
}

func envoyLoginSeedArguments(arns []string) []string {
	var arguments []string
	for i, file := range core.EnvoyLoginSeedFiles() {
		arguments = append(arguments, file, arns[i])
	}
	return arguments
}

func stringsOrNone(given pulumi.StringArrayInput) pulumi.StringArrayOutput {
	if given == nil {
		return pulumi.StringArray{}.ToStringArrayOutput()
	}
	return given.ToStringArrayOutput()
}

// NewEnvoyLogin runs envoy-login on Fargate, without Cipher. It signs in to the hub, to the sign-in service
// and to its database as its own task role.
func NewEnvoyLogin(ctx *pulumi.Context, name string, args *EnvoyLoginArgs, opts ...pulumi.ResourceOption) (*EnvoyLogin, error) {
	comp := &EnvoyLogin{}
	made, err := newHubService(ctx, envoyLoginType, name, comp, args, EnvoyLoginArgs.service, opts)
	if err != nil {
		return nil, err
	}
	comp.ServiceArn, comp.ServiceName, comp.TaskDefinitionArn = made.serviceArn, made.serviceName, made.taskDefinitionArn
	comp.TaskRoleArn, comp.LogGroupName, comp.AlarmTopicArn = made.taskRoleArn, made.logGroupName, made.alarmTopicArn
	comp.RoutesPort = pulumi.Int(made.routesPort).ToIntOutput()
	return comp, nil
}
