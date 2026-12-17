package aws

import (
	_ "embed"
	"fmt"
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

// postgresImage is the client every Dispatch database task runs, by digest so a tag pushed again
// changes nothing a task runs; it matches the server's major version, 16, so a dump the backup
// writes restores as built. databaseClientImage replaces it for the bootstrap and the restore,
// never for the backup's dump.
const postgresImage = "postgres:16.11-alpine@sha256:4327b9fd295502f326f44153a1045a7170ddbfffed1c3829798328556cfd09e2"

// databaseServer is the PostgreSQL server Dispatch's database lives on: its endpoint, the
// valueFrom of the master password, the secret the bootstrap's execution role reads it from, the
// master's name, the server's security group, and the roles granted CONNECT.
type databaseServer struct {
	endpoint        pulumi.StringOutput
	masterValueFrom pulumi.StringOutput
	masterSecretArn pulumi.StringOutput
	masterUsername  string
	securityGroup   pulumi.StringOutput
	connectRoles    pulumi.StringArrayOutput
}

// resolveDatabaseServer returns the server existingDatabaseServer names, whose master secret's
// whole value is the password, or makes one (newAurora).
func (b *dispatchBuild) resolveDatabaseServer() (databaseServer, error) {
	if e := b.args.ExistingDatabaseServer; e != nil {
		roles := pulumi.StringArray{}.ToStringArrayOutput()
		if e.ConnectRoles != nil {
			roles = e.ConnectRoles.ToStringArrayOutput()
		}
		return databaseServer{
			endpoint:        e.Endpoint.ToStringOutput(),
			masterValueFrom: e.MasterSecretArn.ToStringOutput(),
			masterSecretArn: e.MasterSecretArn.ToStringOutput(),
			masterUsername:  e.MasterUsername,
			securityGroup:   e.SecurityGroupId.ToStringOutput(),
			connectRoles:    roles,
		}, nil
	}
	return b.newAurora()
}

// percentEncode is Python's urllib.parse.quote(s, safe=""): every byte but A-Za-z0-9-._~ as %XX.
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

// rdsHostSuffix is the domain every RDS endpoint is under.
const rdsHostSuffix = ".rds.amazonaws.com"

// rdsHostRegion is the region of host when the RDS CA bundle holds a root for its certificate, an
// RDS instance's or cluster's endpoint, <name>.<id>.<region>.rds.amazonaws.com, and "" for any other
// host. An RDS Proxy's endpoint (<name>.proxy-<id>.<region>...) serves a certificate from AWS
// Certificate Manager, whose roots the bundle does not hold; an Aurora global database's writer
// endpoint (<name>.global-<id>.global...) names no region whose roots to take; and a host outside
// RDS has no root the component holds. The region is the host's own, which may differ from the
// provider's.
func rdsHostRegion(host string) string {
	labels := strings.Split(strings.TrimSuffix(host, rdsHostSuffix), ".")
	if !strings.HasSuffix(host, rdsHostSuffix) || len(labels) < 3 || strings.HasPrefix(labels[len(labels)-2], "proxy-") ||
		labels[len(labels)-1] == "global" {
		return ""
	}
	return labels[len(labels)-1]
}

// dispatchBootstrapTemplate is the bootstrap task's shell, kept in a file of its own: it is
// production's database bootstrap, not a Go test's database, so the module's textcheck rules for
// a database a Go test creates do not read it.
//
//go:embed dispatch_bootstrap.sh.tmpl
var dispatchBootstrapSource string

var dispatchBootstrapTemplate = template.Must(template.New("dispatch_bootstrap.sh.tmpl").Parse(dispatchBootstrapSource))

// bootstrapScript is the bootstrap task's shell: psql as the master, creating Dispatch's login role
// and database, refusing the database to PUBLIC, making the read role dispatch_reader, granting
// CONNECT to each of connectRoles, and enabling pgvector in it. Dispatch's login cannot make a role
// (NOCREATEROLE), and its migration 20261216054103_dispatch_reader_columns grants the read role its
// columns, so the role exists before Dispatch boots, as pgvector does. Each role is a psql variable
// named by its index, never by the role's own
// name: a role named dispatch_password, dispatch_username or dispatch_database would otherwise take
// the variable the template sets after it, and the GRANT would name the login's password as a role,
// which PostgreSQL prints back in the error the bootstrap's log keeps. bundle, the RDS roots of the
// host's region, is empty for a host outside RDS, which the component holds no CA for: the session
// is then encrypted and unverified rather than refused.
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
	// psql's default, sslmode=prefer, falls back to plain text, and this session sends the login's
	// password in its CREATE and ALTER ROLE: it is encrypted on every server, and verified on one
	// whose roots the component holds.
	tls := "export PGSSLMODE=require\n"
	if bundle != "" {
		tls = "cat > " + rdsCABundleFile + " <<'PEM'\n" + bundle + "\nPEM\n" +
			"export PGSSLMODE=verify-full PGSSLROOTCERT=" + rdsCABundleFile + "\n"
	}
	var out strings.Builder
	if err := dispatchBootstrapTemplate.Execute(&out, struct{ Bundle, Sets, Grant string }{tls, sets, grant}); err != nil {
		panic(err) // the template takes three strings and calls nothing, so it cannot fail
	}
	return out.String()
}

// newCredentials registers <name>-database-credentials, the secret holding Dispatch's login and
// DATABASE_URL, protected under deletionProtection.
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

// newBootstrap registers the login's password and its credentials version, then the bootstrap task
// and the Command that runs it once per change of its task, server or secrets.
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
		return core.PyJSON(core.Object{
			{Key: "username", Value: s.databaseUser},
			{Key: "password", Value: pw},
			{Key: "database_url", Value: "postgres://" + s.databaseUser + ":" + percentEncode(pw) + "@" + host + ":5432/" + s.databaseName + "?" + tls},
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
			return secretReadPolicy(v[0].(string), v[1].(string))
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
			for _, r := range roles {
				if !identifierRe.MatchString(r) {
					return "", fmt.Errorf("%s %s: existingDatabaseServer.connectRoles holds %q, which is not a PostgreSQL role name", dispatchType, s.name, r)
				}
			}
			// The bootstrap signs in as the master, so its session carries that password: on an RDS
			// host it verifies the server with that region's roots, which this task's image, a
			// plain postgres image, does not ship.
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
	// The task definition names the credentials' secret, never its value, so a new password leaves
	// every input of this task as it was: the secret's version is what tells the bootstrap to run
	// again and set it on the login, and <name>-roll-on-new-login then starts the service's tasks
	// again so they read it. A changed databaseUser the bootstrap refuses (the template's first
	// statement), since the database and every object in it belong to the first login.
	b.bootstrap, err = b.runOnce("database-bootstrap", task, logs, onceTask{containerName: container}, "15m",
		pulumi.Array{task.Arn, b.db.endpoint, b.db.masterSecretArn, b.credentials.Arn, version.VersionId},
		pulumi.DependsOn(append([]pulumi.Resource{task, version}, b.secretPolicies...)), b.keptPolicies())
	return err
}

// runOnce registers <name>-<part>, the Command that runs task once (runOnceScript, t's cluster,
// task, network, log group and region filled in) whenever triggers change, within timeout. The
// task it runs pulls a public image and reads a secret, so it waits for the same way out as the
// service does: the egress of a network the component made, and the rules of a group it made.
func (b *dispatchBuild) runOnce(part string, task *ecs.TaskDefinition, logs *cloudwatch.LogGroup, t onceTask,
	timeout string, triggers pulumi.Array, opts ...pulumi.ResourceOption,
) (*local.Command, error) {
	return newRunOnce(b.ctx, b.s.logical(part), onceTaskPlace{
		cluster: b.cluster, securityGroup: b.taskGroup, subnets: b.subnetIds, region: b.region,
		waits: append(slices.Clip(b.network.egress()), b.groupRules...),
	}, task, logs, t, timeout, triggers, withOpts(b.child, opts...)...)
}

// onceTaskPlace is where a run-once task runs: its cluster, security group, subnets and region,
// and what the task waits for before it starts: the egress of a network the component made and
// the rules of a group it made, which the provider leaves the group without until they exist.
type onceTaskPlace struct {
	cluster, securityGroup, region pulumi.StringOutput
	subnets                        pulumi.StringArrayOutput
	waits                          []pulumi.Resource
}

// newRunOnce registers logical, the Command that runs task once at place (runOnceScript) whenever
// triggers change, within timeout.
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

// logGroup registers <name>-<part>, the log group /ecs/<group> kept days days.
func (b *dispatchBuild) logGroup(part, group string, days int, service string) (*cloudwatch.LogGroup, error) {
	return newLogGroup(b.ctx, b.s.logical(part), "/ecs/"+group, days, b.tags(service), b.child)
}

// environment, secretFrom, awslogs and mountAt are a container definition's parts, as json.dumps
// writes them.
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
