package aws

import (
	"cmp"
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const postgresImage = "postgres:17.12-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325"

const postgres18Image = "postgres:18.7-alpine@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5"

var dispatchEngineVersionPattern = regexp.MustCompile(`^([1-9][0-9]*)\.[0-9]+(\.[0-9]+)?$`)

func resolveDispatchDatabaseSettings(args *DispatchArgs) (engineVersion, clientImage string, minCapacity, maxCapacity float64, err error) {
	requiredMajor := 17
	defaultClient := postgresImage
	if external := args.ExistingDatabaseServer; external != nil {
		switch {
		case args.DatabaseEngineVersion != "":
			return "", "", 0, 0, core.InputErrorf("databaseEngineVersion", "databaseEngineVersion applies only to the Aurora cluster the component creates")
		case args.DatabaseStandby:
			return "", "", 0, 0, core.InputErrorf("databaseStandby", "databaseStandby applies only to the Aurora cluster the component creates")
		case args.DatabaseConnectRoles != nil && external.ConnectRoles != nil:
			return "", "", 0, 0, core.InputErrorf("databaseConnectRoles", "set either databaseConnectRoles or existingDatabaseServer.connectRoles")
		}
		defaultClient = postgres18Image
	} else {
		engineVersion = cmp.Or(args.DatabaseEngineVersion, auroraEngineVersion)
		version := dispatchEngineVersionPattern.FindStringSubmatch(engineVersion)
		if version == nil {
			return "", "", 0, 0, core.InputErrorf("databaseEngineVersion", "databaseEngineVersion must be an Aurora PostgreSQL version, such as 17.12 or 18.3")
		}
		major, parseErr := strconv.Atoi(version[1])
		if parseErr != nil || major < 17 {
			return "", "", 0, 0, core.InputErrorf("databaseEngineVersion", "databaseEngineVersion must be PostgreSQL 17 or newer")
		}
		requiredMajor = major
		if major >= 18 {
			defaultClient = postgres18Image
		}
	}
	clientImage = cmp.Or(args.DatabaseClientImage, defaultClient)
	if major := officialPostgresClientMajor(clientImage); major > 0 && major < requiredMajor {
		return "", "", 0, 0, core.InputErrorf("databaseClientImage", "databaseClientImage uses PostgreSQL %d; use an Alpine-based client image of PostgreSQL %d or newer", major, requiredMajor)
	}
	minCapacity, maxCapacity = 0.5, 8
	if args.DatabaseMinCapacity != nil {
		minCapacity = *args.DatabaseMinCapacity
	}
	if args.DatabaseMaxCapacity != nil {
		maxCapacity = *args.DatabaseMaxCapacity
	}
	if !(minCapacity >= 0 && maxCapacity >= 1 && minCapacity <= maxCapacity && maxCapacity <= 256) {
		return "", "", 0, 0, core.InputErrorf("databaseMaxCapacity", "the database's capacity %g to %g ACUs is not a range Aurora Serverless v2 takes (0 to 256, max at least 1)", minCapacity, maxCapacity)
	}
	return engineVersion, clientImage, minCapacity, maxCapacity, nil
}

type databaseServer struct {
	endpoint          pulumi.StringOutput
	masterValueFrom   pulumi.StringOutput
	masterSecretArn   pulumi.StringOutput
	masterUsername    string
	securityGroup     pulumi.StringOutput
	connectRoles      pulumi.StringArrayOutput
	connectRolesInput string
}

func (b *dispatchBuild) resolveDatabaseServer() (databaseServer, error) {
	var db databaseServer
	roles, field := b.args.DatabaseConnectRoles, "databaseConnectRoles"
	if e := b.args.ExistingDatabaseServer; e != nil {
		if e.ConnectRoles != nil {
			roles, field = e.ConnectRoles, "existingDatabaseServer.connectRoles"
		}
		db = databaseServer{
			endpoint:        e.Endpoint.ToStringOutput(),
			masterValueFrom: e.MasterSecretArn.ToStringOutput(),
			masterSecretArn: e.MasterSecretArn.ToStringOutput(),
			masterUsername:  e.MasterUsername,
			securityGroup:   e.SecurityGroupId.ToStringOutput(),
		}
	} else {
		var err error
		db, err = b.newAurora()
		if err != nil {
			return databaseServer{}, err
		}
	}
	if roles == nil {
		roles = pulumi.StringArray{}
	}
	db.connectRoles, db.connectRolesInput = roles.ToStringArrayOutput(), field
	return db, nil
}

func percentEncode(s string) string {
	var out strings.Builder
	for _, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			out.WriteByte(c)
		} else {
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}

const rdsHostSuffix = ".rds.amazonaws.com"

func rdsHostRegion(host string) string {
	labels := strings.Split(strings.TrimSuffix(host, rdsHostSuffix), ".")
	if !strings.HasSuffix(host, rdsHostSuffix) || len(labels) < 3 || strings.HasPrefix(labels[len(labels)-2], "proxy-") ||
		labels[len(labels)-1] == "global" {
		return ""
	}
	return labels[len(labels)-1]
}

//go:embed dispatch_bootstrap.sh.tmpl
var dispatchBootstrapSource string

var dispatchBootstrapTemplate = template.Must(template.New("dispatch_bootstrap.sh.tmpl").Parse(dispatchBootstrapSource))

func bootstrapScript(bundle string, connectRoles []string) string {
	sets, vars, places := "", make([]string, len(connectRoles)), make([]string, len(connectRoles))
	for i, r := range connectRoles {
		name := "connect_role_" + strconv.Itoa(i)
		sets += "  --set=" + name + "=" + r + " \\\n"
		vars[i], places[i] = ":'"+name+"'", "%I"
	}
	grant := ""
	if len(connectRoles) > 0 {
		grant = "SELECT format('GRANT CONNECT ON DATABASE %I TO " + strings.Join(places, ", ") + "', :'dispatch_database', " +
			strings.Join(vars, ", ") + ") \\gexec\n"
	}
	tls := "export PGSSLMODE=require\n"
	if bundle != "" {
		tls = "cat > " + rdsCABundleFile + " <<'PEM'\n" + bundle + "\nPEM\n" +
			"export PGSSLMODE=verify-full PGSSLROOTCERT=" + rdsCABundleFile + "\n"
	}
	var out strings.Builder
	if err := dispatchBootstrapTemplate.Execute(&out, struct{ Bundle, Sets, Grant string }{tls, sets, grant}); err != nil {
		panic(err)
	}
	return out.String()
}

func (b *dispatchBuild) newCredentials() error {
	args := &secretsmanager.SecretArgs{
		Name:        pulumi.String(b.s.secretPrefix + "database-credentials"),
		Description: pulumi.String("Database credentials for native Dispatch; contains the service DATABASE_URL."),
		Tags:        b.tags("-db"),
	}
	if b.s.disposable {
		args.RecoveryWindowInDays = pulumi.Int(0)
	}
	var err error
	b.credentials, err = secretsmanager.NewSecret(b.ctx, b.s.logical("database-credentials"), args, withOpts(b.child, pulumi.Protect(b.s.protect))...)
	return err
}

func (b *dispatchBuild) newBootstrap() error {
	s := b.s
	password, err := random.NewRandomPassword(b.ctx, s.logical("database-password"), &random.RandomPasswordArgs{
		Length: pulumi.Int(40), Special: pulumi.Bool(true), OverrideSpecial: pulumi.String("_-%"),
	}, b.child...)
	if err != nil {
		return err
	}
	value := pulumi.All(b.db.endpoint, password.Result).ApplyT(func(v []any) string {
		host, pw := v[0].(string), v[1].(string)
		tls := "sslmode=require"
		if b.args.DatabaseTls != "require" && rdsHostRegion(host) != "" {
			tls = "sslmode=verify-full&sslrootcert=" + brokerRDSCABundle
		}
		url := func(userinfo string) string {
			return "postgres://" + userinfo + "@" + host + ":5432/" + s.databaseName + "?" + tls
		}
		return core.PyJSON(core.Object{
			{Key: "username", Value: s.databaseUser},
			{Key: "password", Value: pw},
			{Key: "database_url", Value: url(s.databaseUser + ":" + percentEncode(pw))},
			{Key: "database_url_without_password", Value: url(s.databaseUser)},
		}, core.PyJSONOptions{EnsureASCII: true})
	}).(pulumi.StringOutput)
	version, err := secretsmanager.NewSecretVersion(b.ctx, s.logical("database-credentials-value"), &secretsmanager.SecretVersionArgs{
		SecretId: b.credentials.ID(), SecretString: pulumi.ToSecret(value).(pulumi.StringOutput),
	}, b.child...)
	if err != nil {
		return err
	}
	b.credentialsVersion = version
	attachment, err := b.attachExecutionPolicy("bootstrap-execution-policy", b.roles.bootstrap)
	if err != nil {
		return err
	}
	read, err := b.inlinePolicy("bootstrap-secrets-read", b.roles.bootstrap,
		pulumi.All(b.db.masterSecretArn, b.credentials.Arn).ApplyT(func(v []any) string {
			masterARN := v[0].(string)
			if parts := strings.SplitN(masterARN, ":", 8); len(parts) == 8 && parts[0] == "arn" && parts[2] == "secretsmanager" && parts[5] == "secret" {
				masterARN = strings.Join(parts[:7], ":")
			}
			return secretReadPolicy(masterARN, v[1].(string))
		}).(pulumi.StringOutput))
	if err != nil {
		return err
	}
	logs, err := b.logGroup("bootstrap-log-group", s.physical("bootstrap"), 14, "-db")
	if err != nil {
		return err
	}
	container := s.logical("database-bootstrap")
	definitions := pulumi.All(b.db.endpoint, b.db.masterValueFrom, b.credentials.Arn, logs.Name, b.db.connectRoles, b.region).
		ApplyT(func(v []any) (string, error) {
			roles := v[4].([]string)
			for i, r := range roles {
				if !identifierRe.MatchString(r) {
					return "", fmt.Errorf("%s %s: %s[%d] is not a PostgreSQL role name", dispatchType, s.name, b.db.connectRolesInput, i)
				}
			}
			bundle := ""
			if region := rdsHostRegion(v[0].(string)); region != "" {
				var err error
				if bundle, err = regionCABundle(dispatchType, region); err != nil {
					return "", err
				}
			}
			return core.PyJSON([]core.Object{{
				{Key: "name", Value: container},
				{Key: "image", Value: s.databaseClientImage},
				{Key: "essential", Value: true},
				{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
				{Key: "command", Value: []string{bootstrapScript(bundle, roles)}},
				{Key: "environment", Value: []core.Object{
					environment("DISPATCH_DB_HOST", v[0].(string)),
					environment("DISPATCH_DATABASE", s.databaseName),
					environment("DISPATCH_MASTER_USERNAME", b.db.masterUsername),
				}},
				{Key: "secrets", Value: []core.Object{
					secretFrom("DISPATCH_MASTER_PASSWORD", v[1].(string)),
					secretFrom("DISPATCH_DB_USERNAME", v[2].(string)+":username::"),
					secretFrom("DISPATCH_DB_PASSWORD", v[2].(string)+":password::"),
				}},
				{Key: "logConfiguration", Value: awslogs(v[3].(string), v[5].(string), container)},
			}}, core.PyJSONOptions{EnsureASCII: true}), nil
		}).(pulumi.StringOutput)
	task, err := b.fargateDefinition("bootstrap-task", fargateTask{
		family: s.physical("bootstrap"), cpu: "256", memory: "512", executionRoleArn: b.roles.bootstrap.Arn,
		containerDefinitions: definitions, tags: b.tags("-db"),
	}, nil, []pulumi.Resource{attachment, read})
	if err != nil {
		return err
	}
	b.bootstrapTriggers = pulumi.Array{task.Arn, b.db.endpoint, b.db.masterSecretArn, b.credentials.Arn, version.VersionId, pulumi.String(b.args.Image)}
	if s.databaseEngineVersion != "" {
		b.bootstrapTriggers = append(b.bootstrapTriggers, pulumi.String(s.databaseEngineVersion))
	}
	b.bootstrap, err = b.runOnce("database-bootstrap", task, logs,
		onceTask{containerName: container, waitMinutes: databaseTaskWaitMinutes}, databaseTaskTimeout, b.bootstrapTriggers,
		pulumi.DependsOn(append([]pulumi.Resource{task, version}, b.secretPolicies...)), b.keptPolicies())
	return err
}

func (b *dispatchBuild) runOnce(part string, task *ecs.TaskDefinition, logs *cloudwatch.LogGroup, t onceTask,
	timeout string, triggers pulumi.Array, opts ...pulumi.ResourceOption,
) (*local.Command, error) {
	return newRunOnce(b.ctx, b.s.logical(part), onceTaskPlace{
		cluster: b.cluster, securityGroup: b.taskGroup, subnets: b.subnetIds, region: b.region,
		waits: append(slices.Clip(b.network.egress()), b.groupRules...),
	}, task, logs, t, timeout, triggers, withOpts(b.child, opts...)...)
}

type onceTaskPlace struct {
	cluster, securityGroup, region pulumi.StringOutput
	subnets                        pulumi.StringArrayOutput
	waits                          []pulumi.Resource
}

func newRunOnce(ctx *pulumi.Context, logical string, place onceTaskPlace, task *ecs.TaskDefinition,
	logs *cloudwatch.LogGroup, t onceTask, timeout string, triggers pulumi.Array, opts ...pulumi.ResourceOption,
) (*local.Command, error) {
	script := pulumi.All(place.cluster, task.Arn, place.securityGroup, logs.Name, place.subnets, place.region).ApplyT(func(v []any) string {
		t.cluster, t.taskDefinitionArn, t.securityGroup, t.logGroup, t.subnets, t.region =
			v[0].(string), v[1].(string), v[2].(string), v[3].(string), v[4].([]string), v[5].(string)
		return runOnceScript(t)
	}).(pulumi.StringOutput)
	if len(place.waits) > 0 {
		opts = append(opts, pulumi.DependsOn(place.waits))
	}
	if timeout != "" {
		opts = append(opts, pulumi.Timeouts(&pulumi.CustomTimeouts{Create: timeout, Update: timeout}))
	}
	return local.NewCommand(ctx, logical, &local.CommandArgs{
		Create: script, Update: script, Interpreter: pulumi.ToStringArray([]string{"/bin/bash", "-c"}), Triggers: triggers,
	}, opts...)
}

func (b *dispatchBuild) logGroup(part, group string, days int, service string) (*cloudwatch.LogGroup, error) {
	return newLogGroup(b.ctx, b.s.logical(part), "/ecs/"+group, days, b.tags(service), b.child)
}

func secretFrom(name, valueFrom string) core.Object {
	return core.Object{{Key: "name", Value: name}, {Key: "valueFrom", Value: valueFrom}}
}

func awslogs(group, region, prefix string) core.Object {
	return core.Object{{Key: "logDriver", Value: "awslogs"}, {Key: "options", Value: core.Object{
		{Key: "awslogs-group", Value: group}, {Key: "awslogs-region", Value: region}, {Key: "awslogs-stream-prefix", Value: prefix},
	}}}
}

func mountAt(volume, path string, readOnly bool) core.Object {
	return core.Object{{Key: "sourceVolume", Value: volume}, {Key: "containerPath", Value: path}, {Key: "readOnly", Value: readOnly}}
}

func environment(name, value string) core.Object {
	return core.Object{{Key: "name", Value: name}, {Key: "value", Value: value}}
}
