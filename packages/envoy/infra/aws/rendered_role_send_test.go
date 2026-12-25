//go:build aws_scenario

package aws_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	natsconf "github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/render"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const (
	scenarioEnvoyImageVariable    = "AWS_SCENARIO_ENVOY_IMAGE"
	scenarioNatsImageVariable     = "AWS_SCENARIO_NATS_IMAGE"
	scenarioPostgresImageVariable = "AWS_SCENARIO_POSTGRES_IMAGE"

	scenarioRunVariable = "AWS_SCENARIO_RUN"
	scenarioRunLabel    = "legion.e2e.aws-scenario"

	scenarioMachine     = "example-machine"
	scenarioAudience    = "envoy-nats"
	scenarioRegion      = "us-west-2"
	scenarioSTSHost     = "sts"
	scenarioIssuer      = "https://" + scenarioSTSHost
	scenarioPGHost      = "pg"
	scenarioHubURL      = "nats://nats:4222"
	scenarioHubConfig   = "/tmp/nats-server.conf"
	scenarioServiceUser = "example-auth"
	scenarioLifetime    = "1m"

	systemRootsFile          = "/etc/ssl/certs/ca-certificates.crt"
	rdsRootsFile             = "/etc/ssl/rds/global-bundle.pem"
	stubDir                  = "/stub"
	stubRootsFile            = stubDir + "/ca.pem"
	tokenFileVariable        = "NATS_SERVICE_TOKEN_FILE"
	writerName               = rendering.NatsTokenWriterName
	dispatchName             = "dispatch"
	brokerName               = "agent-secrets-broker"
	scenarioKMSKeyArn        = "arn:aws:kms:us-west-2:000000000000:key/example"
	scenarioBucketsSeedArn   = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/buckets"
	scenarioSecretsArn       = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/dispatch/"
	scenarioListenerTokenArn = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/listener/api-token"
)

// TestAwsRenderedRoleSend runs, under Docker beside PostgreSQL, the containers that envoy-infra render prints for the
// AWS components: aws:NatsService's hub from nats-start-script with the auth callout, at the component's default
// image; aws:SecretsBroker's auth service from secrets-broker-containers; aws:RoleService's provisioning job from
// role-service-provision-containers; aws:Dispatch's task from dispatch-containers; and aws:WebhookListener's
// listener with the environment webhook-listener-env prints. Each container runs its rendered image, entry point,
// command, user, environment and mounts; a task's containers start in the order of their dependsOn, each once the
// one it waits for passes its rendered health check, and the services start once the provisioning job has exited 0.
//
// The run differs from ECS where no AWS account is at hand. STS is cmd fakests, which answers GetWebIdentityToken
// as STS does and serves its issuer's keys at the issuer URL the auth service is rendered with. Each task's
// containers get what ECS gives them: the region, and its task role's credentials, here access keys the fake maps
// to that role. Each ECS secret is a variable holding the value the test makes, and no awslogs driver runs. The
// test's CA replaces the Envoy image's system roots and its RDS bundle, so the services verify the fake and the
// database server. The bootstraps run as a stand-in for an RDS master: a member of a role rds_superuser that holds
// what AWS documents for it, and the ADMIN option on pg_read_all_data, which the deployment's own bootstrap needs to
// grant that role. Aurora signs the IAM database users in by token; here the same users sign in with passwords
// the test sets after the rendered bootstraps ran. Postgres is the copy of PostgreSQL with pgvector and pg_textsearch
// that the repository's tests run (testpg.Image), and its superuser makes pg_textsearch in Dispatch's database:
// Dispatch's migrations need it, Aurora PostgreSQL offers no such extension
// (https://docs.aws.amazon.com/AmazonRDS/latest/AuroraPostgreSQLReleaseNotes/AuroraPostgreSQL.Extensions.html), and
// aws:Dispatch's bootstrap makes vector alone. The auth service runs with BROKER_SECRETS_STORE=none in place of
// Secrets Manager, without its KMS key's variable, which that store refuses. Each container has a network
// namespace of its own, where a Fargate task's containers share one. On a case's failure, and at the end of the
// bring-up where a long-running container has stopped, the test prints each container's state and the end of its log.
func TestAwsRenderedRoleSend(t *testing.T) {
	envoyImage, natsImage, postgresImage := scenarioImages(t)
	r := newScenarioRig(t, envoyImage)
	defer func() {
		if t.Failed() && !r.broughtUp {
			r.describe(t)
		}
	}()

	brokerChildren, err := runDefaultBroker(t, natsBrokerArgs())
	require.NoError(t, err)
	brokerURL := onHost(t, renderedTaskOf(t, brokerChildren, "agent-secrets-broker-task").env(brokerName)["BROKER_DATABASE_URL"], scenarioPGHost)
	r.startPostgres(t, postgresImage)
	r.bootstrap(t, containerDefinitions(t, brokerChildren, "agent-secrets-db-bootstrap-task")[0])
	r.bootstrap(t, containerDefinitions(t, brokerChildren, "agent-secrets-authority-bootstrap-task")[0])
	r.setPasswords(t)

	r.startFakeSTS(t)
	authorization := r.hubAuthorization(t)
	r.startHub(t, natsImage, authorization)
	r.startBroker(t, brokerURL)
	r.provision(t)
	r.listener = r.runTask(t, r.listenerTask(t, ""))
	r.dispatch = r.runTask(t, r.dispatchTask(t, ""))
	r.broughtUp = true
	r.reportStopped(t)

	r.run(t, "straight-send", func(t *testing.T) {
		t.Skip("waits for the role service, INFRA-8538's cmd/role-service, which this tree does not build: " +
			"the case needs its rendered container behind the callout and a session whose token outlasts the run")
	})

	r.run(t, "durable-write", func(t *testing.T) {
		code, written := execIn(t, r.hub, nil, "cat", scenarioHubConfig)
		require.Zero(t, code, written)
		require.Equal(t, rendered(t, "nats-config", "--authorization-file", authorization), written,
			"the hub runs the configuration envoy-infra render nats-config prints for its authorization")
		config, err := natsconf.Parse(written)
		require.NoError(t, err)
		jetstream, _ := config["jetstream"].(map[string]any)
		require.Equal(t, "always", jetstream["sync_interval"],
			"the configuration the rendered start script wrote syncs each JetStream write before the hub acknowledges it")
	})

	r.run(t, "running-hub", func(t *testing.T) {
		var varz struct {
			JetStream struct {
				Config struct {
					SyncAlways bool  `json:"sync_always"`
					MaxStore   int64 `json:"max_storage"`
				} `json:"config"`
			} `json:"jetstream"`
		}
		r.monitor(t, "/varz", &varz)
		require.True(t, varz.JetStream.Config.SyncAlways, "the running hub's /varz reports JetStream's sync on every write")
		require.GreaterOrEqual(t, varz.JetStream.Config.MaxStore, reconcile.FileStore(topology.Declared()),
			"the running hub's file store limit holds every store the topology declares")
	})

	r.run(t, "database-user", func(t *testing.T) {
		brokerUser := userOf(t, r.broker.env()["BROKER_DATABASE_URL"])
		provisionUser := userOf(t, r.authorityAddress(t))
		require.Equal(t, "agent_secrets_broker", brokerUser, "the auth service names its own database user")
		require.Equal(t, "role_generation_provision", provisionUser, "the provisioning job names its own database user")
		const roleServiceUser = "role_generation_service"
		require.Len(t, slices.Compact(slices.Sorted(slices.Values([]string{brokerUser, provisionUser, roleServiceUser}))), 3,
			"no two services share a database user")
		authorityDatabase := databaseOf(t, r.authorityAddress(t))
		brokerDatabase := databaseOf(t, r.broker.env()["BROKER_DATABASE_URL"])
		for _, s := range []struct {
			user, own, other string
		}{
			{brokerUser, brokerDatabase, authorityDatabase},
			{provisionUser, authorityDatabase, brokerDatabase},
			{roleServiceUser, authorityDatabase, brokerDatabase},
		} {
			ok, out := r.signIn(t, s.user, s.own, "SELECT current_user")
			require.True(t, ok, "%s signs in to its own database %s: %s", s.user, s.own, out)
			ok, out = r.signIn(t, s.user, s.other, "SELECT current_user")
			require.False(t, ok, "%s signed in to %s, the other service's database: %s", s.user, s.other, out)
			require.Contains(t, out, "permission denied for database", "%s is refused %s for want of CONNECT", s.user, s.other)
		}
		ok, out := r.signIn(t, roleServiceUser, authorityDatabase, "SELECT count(*) FROM role_generation_current")
		require.True(t, ok, "the role service's user reads the authority the provisioning job made: %s", out)
		require.Equal(t, "1", strings.TrimSpace(out))
		require.Equal(t, provisionUser, r.superuserSQL(t, authorityDatabase,
			"SELECT tableowner FROM pg_tables WHERE tablename = 'role_generation_current'"), "the provisioning job made the authority's tables as its own user")
		require.Equal(t, brokerUser, r.superuserSQL(t, "postgres",
			"SELECT string_agg(DISTINCT usename, ',') FROM pg_stat_activity WHERE datname = '"+brokerDatabase+"'"),
			"the running auth service holds its database as its own user alone")
	})

	r.run(t, "callout", func(t *testing.T) {
		listener := r.awaitAdmitted(t, r.listener, rendering.ListenerContainerName, "listener/"+scenarioMachine, time.Time{}, 3*time.Minute)
		dispatch := r.awaitAdmitted(t, r.dispatch, dispatchName, "dispatch/"+scenarioMachine, time.Time{}, 3*time.Minute)
		listenerIP, dispatchIP := listener.IP, dispatch.IP
		connections := r.connections(t)
		for _, c := range connections {
			require.True(t, c.AuthorizedUser == r.servicePublicKey || calloutName.MatchString(c.AuthorizedUser),
				"connection %d from %s is %q: every client but the auth service's own static user comes through the callout", c.CID, c.IP, c.AuthorizedUser)
			if c.IP == listenerIP || c.IP == dispatchIP {
				require.NotEqual(t, r.servicePublicKey, c.AuthorizedUser, "a service connected as the auth service's static user")
			}
		}
	})

	r.run(t, "principal", func(t *testing.T) {
		services := map[string]string{}
		for _, entry := range strings.Fields(r.broker.env()["BROKER_NATS_SERVICES"]) {
			head, role, _ := strings.Cut(entry, "=")
			kind, _, _ := strings.Cut(head, "/")
			services[kind] = role
		}
		require.Equal(t, map[string]string{"listener": listenerRoleArn, "dispatch": dispatchRoleArn, "topology": provisionRoleArn}, services,
			"the auth service admits each service as the task role its own task runs as")
		require.Len(t, slices.Compact(slices.Sorted(maps.Values(services))), len(services), "no two services share a principal")
		for kind, task := range map[string]*ecsTask{"listener": r.listener, "dispatch": r.dispatch} {
			claims := tokenClaims(t, r.token(t, task))
			sts, _ := claims["https://sts.amazonaws.com/"].(map[string]any)
			require.Equal(t, services[kind], sts["principal_id"], "%s's writer holds a token of its own task role", kind)
			require.Equal(t, scenarioAudience, claims["aud"], "%s's writer asks for the auth service's audience", kind)
			require.Equal(t, scenarioIssuer, claims["iss"])
		}
		for _, call := range r.stsCalls(t) {
			require.Equal(t, r.accessKeys[call.Role], call.AccessKey, "each writer called STS with its own task's credentials")
		}
	})

	r.run(t, "Dispatch-credential", func(t *testing.T) {
		dispatch, writer := r.dispatch.container(t, dispatchName), r.dispatch.container(t, writerName)
		file := dispatch.env()[tokenFileVariable]
		reads, ok := dispatch.mount(rendering.NatsTokenVolume)
		require.True(t, ok, "Dispatch mounts its writer's volume")
		require.True(t, reads.ReadOnly)
		require.True(t, strings.HasPrefix(file, reads.ContainerPath+"/"), "%s names %s, outside Dispatch's mount %s", tokenFileVariable, file, reads.ContainerPath)
		writes, ok := writer.mount(rendering.NatsTokenVolume)
		require.True(t, ok, "the writer mounts the task's token volume")
		require.False(t, writes.ReadOnly)
		require.Equal(t, reads.ContainerPath, writes.ContainerPath)
		require.Equal(t, []string{"sts", "--audience", scenarioAudience, "--token-file", file}, writer.Command)
		r.awaitAdmitted(t, r.dispatch, dispatchName, "dispatch/"+scenarioMachine, time.Time{}, 3*time.Minute)
		within(t, 3*time.Minute, "Dispatch's /healthz reporting its publisher connected", func() (string, bool) {
			health := r.dispatchHealth(t, r.dispatch)
			return health, strings.Contains(health, `"nats":true`)
		})

		unmounted := dispatch
		unmounted.MountPoints = slices.DeleteFunc(slices.Clone(dispatch.MountPoints), func(m ecsMount) bool { return m.SourceVolume == rendering.NatsTokenVolume })
		unmounted.DependsOn = nil
		r.requireNeverAdmittedAsDispatch(t, r.dispatch, unmounted, nil, "a Dispatch with no token mount")

		borrowed := dispatch
		borrowed.DependsOn = nil
		r.requireNeverAdmittedAsDispatch(t, r.dispatch, borrowed, map[string]string{rendering.NatsTokenVolume: r.listener.volumes[rendering.NatsTokenVolume]},
			"a Dispatch that reads the listener's token")
	})

	r.run(t, "restore", func(t *testing.T) {
		t.Skip("waits for the role service, INFRA-8538's cmd/role-service, which this tree does not build: " +
			"the case starts it after an older version of the authority is put back beside keys of a newer generation")
	})

	r.run(t, "renewal", func(t *testing.T) {
		r.stopTask(t, r.dispatch)
		r.stopTask(t, r.listener)
		listener := r.runTask(t, r.listenerTask(t, scenarioLifetime))
		dispatch := r.runTask(t, r.dispatchTask(t, scenarioLifetime))
		services := []struct {
			task *ecsTask
			name string
			role string
		}{
			{listener, rendering.ListenerContainerName, "listener/" + scenarioMachine},
			{dispatch, dispatchName, "dispatch/" + scenarioMachine},
		}
		firstEnds := map[string]time.Time{}
		for _, s := range services {
			claims := tokenClaims(t, r.token(t, s.task))
			issued, ends := claimTime(t, claims, "iat"), claimTime(t, claims, "exp")
			require.Equal(t, time.Minute, ends.Sub(issued), "%s's writer asked the fake STS for a token of %s", s.name, scenarioLifetime)
			firstEnds[s.name] = ends
		}
		for _, s := range services {
			ended := firstEnds[s.name]
			r.awaitAdmitted(t, s.task, s.name, s.role, ended, time.Until(ended)+2*time.Minute)
			current := tokenClaims(t, r.token(t, s.task))
			require.True(t, claimTime(t, current, "exp").After(ended), "%s's writer replaced its first token", s.name)
		}
		within(t, 2*time.Minute, "Dispatch's /healthz reporting its publisher still connected", func() (string, bool) {
			health := r.dispatchHealth(t, dispatch)
			return health, strings.Contains(health, `"nats":true`)
		})
		for _, role := range []string{listenerRoleArn, dispatchRoleArn} {
			minute := 0
			for _, call := range r.stsCalls(t) {
				if call.Role == role && call.Seconds == 60 && call.Refused == "" {
					minute++
				}
			}
			require.GreaterOrEqual(t, minute, 2, "%s's writer asked STS for a second 1-minute token", role)
		}
	})
}

var calloutName = regexp.MustCompile(`^(listener|dispatch)/` + regexp.QuoteMeta(scenarioMachine) + `$|^topology/arn:aws:iam::`)

func scenarioImages(t *testing.T) (envoy, nats, postgres string) {
	t.Helper()
	envoy = os.Getenv(scenarioEnvoyImageVariable)
	if envoy == "" {
		t.Skipf("%s is unset: build the Envoy image of this checkout (docker build -f packages/envoy/docker/Dockerfile -t <tag> . from the repository root) and name its tag there; scripts/e2e/aws-rendered-role-send.sh does both", scenarioEnvoyImageVariable)
	}
	return envoy, pinnedImage(t, scenarioNatsImageVariable, rendering.DefaultNatsImage), pinnedImage(t, scenarioPostgresImageVariable, testpg.Image)
}

func pinnedImage(t *testing.T, variable, pin string) string {
	t.Helper()
	image := os.Getenv(variable)
	if image == "" {
		return pin
	}
	_, digest, _ := strings.Cut(pin, "@")
	require.True(t, strings.HasSuffix(image, "@"+digest), "%s names %s, which is not the digest of %s", variable, image, pin)
	return image
}

func rendered(t *testing.T, args ...string) string {
	t.Helper()
	var out, stderr bytes.Buffer
	code := render.Command(args, &out, &stderr)
	require.Zero(t, code, "envoy-infra render %s: %s", args[0], stderr.String())
	return out.String()
}

func onHost(t *testing.T, address, host string) string {
	t.Helper()
	u, err := url.Parse(address)
	require.NoError(t, err)
	u.Host = host + ":" + u.Port()
	return u.String()
}

func userOf(t *testing.T, address string) string {
	t.Helper()
	u, err := url.Parse(address)
	require.NoError(t, err)
	_, hasPassword := u.User.Password()
	require.False(t, hasPassword, "the rendered address holds no password: it signs in by RDS IAM token")
	return u.User.Username()
}

func databaseOf(t *testing.T, address string) string {
	t.Helper()
	u, err := url.Parse(address)
	require.NoError(t, err)
	return strings.TrimPrefix(u.Path, "/")
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return hex.EncodeToString(b)
}

type scenarioCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

func pemOf(kind string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
}

func newScenarioCA(t *testing.T) scenarioCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "aws scenario CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return scenarioCA{cert: cert, key: key, pem: pemOf("CERTIFICATE", der)}
}

func (ca scenarioCA) issue(t *testing.T, host string, serial int64) (cert, key string) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca.cert, &private.PublicKey, ca.key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	require.NoError(t, err)
	return pemOf("CERTIFICATE", der), pemOf("PRIVATE KEY", keyDER)
}

type ecsPair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ecsSecret struct {
	Name      string `json:"name"`
	ValueFrom string `json:"valueFrom"`
}

type ecsMount struct {
	SourceVolume  string `json:"sourceVolume"`
	ContainerPath string `json:"containerPath"`
	ReadOnly      bool   `json:"readOnly"`
}

type ecsDependency struct {
	ContainerName string `json:"containerName"`
	Condition     string `json:"condition"`
}

type ecsHealthCheck struct {
	Command []string `json:"command"`
}

type ecsContainer struct {
	Name        string          `json:"name"`
	Image       string          `json:"image"`
	User        string          `json:"user"`
	EntryPoint  []string        `json:"entryPoint"`
	Command     []string        `json:"command"`
	Environment []ecsPair       `json:"environment"`
	Secrets     []ecsSecret     `json:"secrets"`
	MountPoints []ecsMount      `json:"mountPoints"`
	DependsOn   []ecsDependency `json:"dependsOn"`
	HealthCheck *ecsHealthCheck `json:"healthCheck"`
}

func (c ecsContainer) env() map[string]string {
	env := map[string]string{}
	for _, e := range c.Environment {
		env[e.Name] = e.Value
	}
	return env
}

func (c ecsContainer) mount(volume string) (ecsMount, bool) {
	for _, m := range c.MountPoints {
		if m.SourceVolume == volume {
			return m, true
		}
	}
	return ecsMount{}, false
}

func ecsContainers(t *testing.T, definitions string) []ecsContainer {
	t.Helper()
	var containers []ecsContainer
	require.NoError(t, json.Unmarshal([]byte(definitions), &containers))
	return containers
}

type ecsTask struct {
	family     string
	containers []ecsContainer
	env        map[string]string
	secrets    map[string]string
	aliases    map[string]string
	volumes    map[string]string
	running    map[string]testcontainers.Container
}

func (task *ecsTask) container(t *testing.T, name string) ecsContainer {
	t.Helper()
	for _, c := range task.containers {
		if c.Name == name {
			return c
		}
	}
	require.Failf(t, "no such container", "the task %s has no container %s", task.family, name)
	return ecsContainer{}
}

type stsCall struct {
	AccessKey string   `json:"accessKey"`
	Role      string   `json:"role"`
	Audience  []string `json:"audience"`
	Algorithm string   `json:"algorithm"`
	Seconds   int      `json:"seconds"`
	IssuedAt  int64    `json:"iat"`
	Expires   int64    `json:"exp"`
	Refused   string   `json:"refused"`
}

type hubConnection struct {
	CID            uint64    `json:"cid"`
	IP             string    `json:"ip"`
	Start          time.Time `json:"start"`
	Name           string    `json:"name"`
	AuthorizedUser string    `json:"authorized_user"`
}

func (c hubConnection) String() string {
	return fmt.Sprintf("%d %s %q %q since %s", c.CID, c.IP, c.Name, c.AuthorizedUser, c.Start.Format(time.RFC3339))
}

type scenarioRig struct {
	ctx        context.Context
	network    string
	suffix     string
	envoyImage string
	ca         scenarioCA
	serials    int64
	tasks      int
	volumes    []string

	secretKey        string
	accessKeys       map[string]string
	users            map[string]string
	masterPassword   string
	dispatchPassword string
	servicePublicKey string
	seeds            map[string]string
	dispatchSecrets  map[string]string
	listenerToken    string

	containers   []scenarioContainer
	broughtUp    bool
	pg, sts, hub testcontainers.Container
	broker       ecsContainer
	listener     *ecsTask
	dispatch     *ecsTask
}

type scenarioContainer struct {
	name string
	c    testcontainers.Container
}

func newScenarioRig(t *testing.T, envoyImage string) *scenarioRig {
	t.Helper()
	ctx := context.Background()
	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	require.NoError(t, err)
	r := &scenarioRig{
		ctx: ctx, suffix: cmp.Or(os.Getenv(scenarioRunVariable), strconv.FormatInt(time.Now().UnixNano(), 36)), envoyImage: envoyImage, ca: newScenarioCA(t), serials: 1,
		secretKey: randomHex(t, 20), masterPassword: randomHex(t, 16), dispatchPassword: randomHex(t, 16),
		accessKeys: map[string]string{}, users: map[string]string{},
	}
	t.Cleanup(func() {
		for _, volume := range r.volumes {
			if err := docker.VolumeRemove(ctx, volume, true); err != nil {
				t.Logf("remove the volume %s: %v", volume, err)
			}
		}
		_ = docker.Close()
	})
	net, err := network.New(ctx, network.WithLabels(map[string]string{scenarioRunLabel: r.suffix}))
	testcontainers.CleanupNetwork(t, net)
	require.NoError(t, err)
	r.network = net.Name
	for _, role := range []string{listenerRoleArn, dispatchRoleArn, provisionRoleArn} {
		r.accessKeys[role] = "EXAMPLE" + strings.ToUpper(randomHex(t, 8))
	}
	for _, user := range []string{"agent_secrets_broker", "role_generation_provision", "role_generation_service"} {
		r.users[user] = randomHex(t, 16)
	}
	service, err := nkeys.CreateUser()
	require.NoError(t, err)
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	xkey, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	bucketsUserKey, err := nkeys.CreateUser()
	require.NoError(t, err)
	r.seeds = map[string]string{}
	for arn, key := range map[string]nkeys.KeyPair{natsSeedArn: service, natsIssuerArn: issuer, natsXkeyArn: xkey, scenarioBucketsSeedArn: bucketsUserKey} {
		seed, err := key.Seed()
		require.NoError(t, err)
		r.seeds[arn] = string(seed)
	}
	r.servicePublicKey, err = service.PublicKey()
	require.NoError(t, err)
	r.dispatchSecrets = map[string]string{
		scenarioSecretsArn + "database:database_url::": "postgres://dispatch:" + r.dispatchPassword + "@" + scenarioPGHost +
			":5432/dispatch?sslmode=verify-full&sslrootcert=" + rdsRootsFile,
		scenarioSecretsArn + "signing-key": randomHex(t, 32),
		scenarioSecretsArn + "agent-token": randomHex(t, 32),
		scenarioSecretsArn + "envoy-token": randomHex(t, 32),
	}
	r.listenerToken = randomHex(t, 32)
	return r
}

func limited(cpus float64, memory int64) func(*container.HostConfig) {
	return func(hc *container.HostConfig) {
		hc.NanoCPUs = int64(cpus * 1e9)
		hc.Memory = memory
	}
}

func (r *scenarioRig) start(t *testing.T, name string, req testcontainers.ContainerRequest) testcontainers.Container {
	t.Helper()
	req.Networks = []string{r.network}
	req.Labels = map[string]string{scenarioRunLabel: r.suffix}
	if req.HostConfigModifier == nil {
		req.HostConfigModifier = limited(1, 512<<20)
	}
	c, err := testcontainers.GenericContainer(r.ctx, testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	testcontainers.CleanupContainer(t, c)
	require.NoError(t, err, "start %s from %s", name, req.Image)
	r.containers = append(r.containers, scenarioContainer{name: name, c: c})
	return c
}

func (r *scenarioRig) terminate(t *testing.T, c testcontainers.Container) {
	t.Helper()
	r.containers = slices.DeleteFunc(r.containers, func(s scenarioContainer) bool { return s.c == c })
	require.NoError(t, c.Terminate(r.ctx))
}

func (r *scenarioRig) describe(t *testing.T) {
	t.Helper()
	for _, s := range r.containers {
		state, err := s.c.State(r.ctx)
		if err != nil {
			t.Logf("container %s: Docker answers no state: %v", s.name, err)
			continue
		}
		lines := strings.Split(strings.TrimRight(logsOf(s.c), "\n"), "\n")
		lines = lines[max(0, len(lines)-200):]
		t.Logf("container %s: %s, exit code %d, OOM-killed %t, error %q, started %s, finished %s; the last %d lines of its log:\n%s",
			s.name, state.Status, state.ExitCode, state.OOMKilled, state.Error, state.StartedAt, state.FinishedAt, len(lines), strings.Join(lines, "\n"))
	}
}

func (r *scenarioRig) run(t *testing.T, name string, check func(t *testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Cleanup(func() {
			if t.Failed() {
				r.describe(t)
			}
		})
		check(t)
	})
}

func (r *scenarioRig) reportStopped(t *testing.T) {
	t.Helper()
	var stopped []string
	for _, s := range r.containers {
		state, err := s.c.State(r.ctx)
		require.NoError(t, err, "the state of %s", s.name)
		if !state.Running {
			stopped = append(stopped, fmt.Sprintf("%s (%s, exit code %d)", s.name, state.Status, state.ExitCode))
		}
	}
	if len(stopped) > 0 {
		t.Logf("at the end of the bring-up these long-running containers are not running: %s", strings.Join(stopped, ", "))
		r.describe(t)
	}
}

func within[T any](t *testing.T, bound time.Duration, what string, read func() (T, bool)) T {
	t.Helper()
	var value T
	if testwait.Holds(bound, time.Second, func() bool {
		var holds bool
		value, holds = read()
		return holds
	}) {
		return value
	}
	t.Fatalf("%s did not hold within %s; the last read: %v", what, bound, value)
	return value
}

func (r *scenarioRig) trust() []testcontainers.ContainerFile {
	return []testcontainers.ContainerFile{
		{Reader: strings.NewReader(r.ca.pem), ContainerFilePath: systemRootsFile, FileMode: 0o644},
		{Reader: strings.NewReader(r.ca.pem), ContainerFilePath: rdsRootsFile, FileMode: 0o644},
	}
}

func (r *scenarioRig) issue(t *testing.T, host string) (cert, key string) {
	t.Helper()
	r.serials++
	return r.ca.issue(t, host, r.serials)
}

func execIn(t *testing.T, c testcontainers.Container, env []string, argv ...string) (int, string) {
	t.Helper()
	options := []tcexec.ProcessOption{tcexec.Multiplexed()}
	if env != nil {
		options = append(options, tcexec.WithEnv(env))
	}
	code, out, err := c.Exec(context.Background(), argv, options...)
	require.NoError(t, err)
	text, err := io.ReadAll(out)
	require.NoError(t, err)
	return code, string(text)
}

func logsOf(c testcontainers.Container) string {
	logs, err := c.Logs(context.Background())
	if err != nil {
		return "(no logs: " + err.Error() + ")"
	}
	defer func() { _ = logs.Close() }()
	text, _ := io.ReadAll(logs)
	return string(text)
}

func (r *scenarioRig) requireRunning(t *testing.T, c testcontainers.Container, what string) {
	t.Helper()
	state, err := c.State(r.ctx)
	require.NoError(t, err)
	if !state.Running {
		r.describe(t)
		t.Fatalf("%s is not running: %s, exit code %d", what, state.Status, state.ExitCode)
	}
}

func (r *scenarioRig) ip(t *testing.T, c testcontainers.Container) string {
	t.Helper()
	info, err := c.Inspect(r.ctx)
	require.NoError(t, err)
	settings, ok := info.NetworkSettings.Networks[r.network]
	require.True(t, ok, "the container is on the scenario's network")
	return settings.IPAddress
}

func (r *scenarioRig) startPostgres(t *testing.T, image string) {
	t.Helper()
	cert, key := r.issue(t, scenarioPGHost)
	tls := "/var/lib/postgresql/tls"
	init := strings.Join([]string{
		"CREATE ROLE rds_superuser NOLOGIN;",
		"CREATE ROLE rds_password NOLOGIN;",
		"CREATE ROLE rds_replication NOLOGIN;",
		"CREATE ROLE rds_iam NOLOGIN;",
		"GRANT rds_password TO rds_superuser WITH ADMIN TRUE;",
		"GRANT rds_replication TO rds_superuser WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;",
		"GRANT pg_use_reserved_connections TO rds_superuser;",
		"GRANT rds_iam TO rds_superuser WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;",
		"GRANT pg_read_all_data TO rds_superuser WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;",
		"CREATE ROLE agent_secrets LOGIN NOSUPERUSER INHERIT CREATEDB CREATEROLE NOREPLICATION PASSWORD '" + r.masterPassword + "';",
		"GRANT rds_superuser TO agent_secrets;",
		"CREATE DATABASE agent_secrets OWNER agent_secrets;",
		"CREATE ROLE dispatch LOGIN PASSWORD '" + r.dispatchPassword + "';",
		"CREATE DATABASE dispatch OWNER dispatch;",
		`\connect dispatch`,
		"CREATE EXTENSION vector;",
		"CREATE EXTENSION pg_textsearch;",
	}, "\n")
	stub := "#!/bin/sh\nfor a do\n  case $a in *sslrootcert=*) a=\"${a%sslrootcert=*}sslrootcert=" + stubRootsFile + "\" ;; esac\n" +
		"  set -- \"$@\" \"$a\"\n  shift\ndone\nPATH=${PATH#" + stubDir + ":} exec psql \"$@\"\n"
	r.pg = r.start(t, "postgres", testcontainers.ContainerRequest{
		Image:          image,
		NetworkAliases: map[string][]string{r.network: {scenarioPGHost}},
		Env:            map[string]string{"POSTGRES_PASSWORD": randomHex(t, 16)},
		Tmpfs:          map[string]string{"/var/lib/postgresql": "rw"},
		Entrypoint: []string{"/bin/sh", "-ec", "mkdir -p " + tls + " && cp /certs/server.crt /certs/server.key " + tls +
			" && chown -R postgres " + tls + " && chmod 600 " + tls + "/server.key && exec docker-entrypoint.sh postgres" +
			" -c ssl=on -c ssl_cert_file=" + tls + "/server.crt -c ssl_key_file=" + tls + "/server.key"},
		Files: []testcontainers.ContainerFile{
			{Reader: strings.NewReader(cert), ContainerFilePath: "/certs/server.crt", FileMode: 0o644},
			{Reader: strings.NewReader(key), ContainerFilePath: "/certs/server.key", FileMode: 0o600},
			{Reader: strings.NewReader(init), ContainerFilePath: "/docker-entrypoint-initdb.d/init.sql", FileMode: 0o644},
			{Reader: strings.NewReader(r.ca.pem), ContainerFilePath: stubRootsFile, FileMode: 0o644},
			{Reader: strings.NewReader(stub), ContainerFilePath: stubDir + "/psql", FileMode: 0o755},
		},
		WaitingFor: wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(3 * time.Minute),
		HostConfigModifier: func(hc *container.HostConfig) {
			limited(2, 2<<30)(hc)
			hc.ShmSize = 1 << 30
		},
	})
}

func (r *scenarioRig) imagePath(t *testing.T, c testcontainers.Container) string {
	t.Helper()
	info, err := c.Inspect(r.ctx)
	require.NoError(t, err)
	for _, e := range info.Config.Env {
		if path, ok := strings.CutPrefix(e, "PATH="); ok {
			return path
		}
	}
	return "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
}

func (r *scenarioRig) bootstrap(t *testing.T, definition map[string]any) {
	t.Helper()
	argv := append(toStrings(definition["entryPoint"]), toStrings(definition["command"])...)
	code, out := execIn(t, r.pg, []string{
		"PATH=" + stubDir + ":" + r.imagePath(t, r.pg), "AGENT_SECRETS_DB_HOST=" + scenarioPGHost, "PGPASSWORD=" + r.masterPassword,
	}, argv...)
	require.Zero(t, code, "the rendered %s, run as the cluster's master: %s", definition["name"], out)
}

func (r *scenarioRig) superuserSQL(t *testing.T, database, statements string) string {
	t.Helper()
	code, out := execIn(t, r.pg, nil, "psql", "-U", "postgres", "-d", database, "-v", "ON_ERROR_STOP=1", "-tAc", statements)
	require.Zero(t, code, out)
	return strings.TrimSpace(out)
}

func (r *scenarioRig) setPasswords(t *testing.T) {
	t.Helper()
	for _, user := range slices.Sorted(maps.Keys(r.users)) {
		r.superuserSQL(t, "postgres", "ALTER ROLE "+user+" PASSWORD '"+r.users[user]+"'")
	}
}

func (r *scenarioRig) signIn(t *testing.T, user, database, query string) (bool, string) {
	t.Helper()
	code, out := execIn(t, r.pg, []string{"PGPASSWORD=" + r.users[user]}, "psql",
		"host="+scenarioPGHost+" port=5432 dbname="+database+" user="+user+" sslmode=verify-full sslrootcert="+stubRootsFile,
		"-v", "ON_ERROR_STOP=1", "-tAc", query)
	return code == 0, strings.TrimSpace(out)
}

func fakeSTSBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "fakests")
	build := exec.Command("go", "build", "-o", binary, "./internal/fakests")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	out, err := build.CombinedOutput()
	require.NoError(t, err, "build the fake STS: %s", out)
	return binary
}

func (r *scenarioRig) startFakeSTS(t *testing.T) {
	t.Helper()
	cert, key := r.issue(t, scenarioSTSHost)
	args := []string{"--listen", ":443", "--cert", "/fakests/cert.pem", "--key", "/fakests/key.pem", "--issuer", scenarioIssuer}
	for _, role := range slices.Sorted(maps.Keys(r.accessKeys)) {
		args = append(args, "--role", r.accessKeys[role]+"="+role)
	}
	r.sts = r.start(t, "fake-sts", testcontainers.ContainerRequest{
		Image:          r.envoyImage,
		ConfigModifier: func(c *container.Config) { c.User = "0" },
		Entrypoint:     []string{"/fakests/fakests"},
		Cmd:            args,
		NetworkAliases: map[string][]string{r.network: {scenarioSTSHost}},
		Files: []testcontainers.ContainerFile{
			{HostFilePath: fakeSTSBinary(t), ContainerFilePath: "/fakests/fakests", FileMode: 0o755},
			{Reader: strings.NewReader(cert), ContainerFilePath: "/fakests/cert.pem", FileMode: 0o644},
			{Reader: strings.NewReader(key), ContainerFilePath: "/fakests/key.pem", FileMode: 0o600},
		},
		WaitingFor:         wait.ForLog("fakests: serving").WithStartupTimeout(time.Minute),
		HostConfigModifier: limited(0.5, 256<<20),
	})
}

func (r *scenarioRig) stsCalls(t *testing.T) []stsCall {
	t.Helper()
	var calls []stsCall
	for _, line := range strings.Split(logsOf(r.sts), "\n") {
		if !strings.HasPrefix(line, `{"accessKey"`) {
			continue
		}
		var call stsCall
		require.NoError(t, json.Unmarshal([]byte(line), &call), line)
		calls = append(calls, call)
	}
	return calls
}

func (r *scenarioRig) hubAuthorization(t *testing.T) string {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(r.seeds[natsIssuerArn]))
	require.NoError(t, err)
	issuerKey, err := issuer.PublicKey()
	require.NoError(t, err)
	xkey, err := nkeys.FromCurveSeed([]byte(r.seeds[natsXkeyArn]))
	require.NoError(t, err)
	xkeyKey, err := xkey.PublicKey()
	require.NoError(t, err)
	bucketsSeed, err := nkeys.FromSeed([]byte(r.seeds[scenarioBucketsSeedArn]))
	require.NoError(t, err)
	bucketsKey, err := bucketsSeed.PublicKey()
	require.NoError(t, err)
	bucketsUser := buckets.HubUser(bucketsKey)
	bucketsUser.HasSeed = true
	authorization, err := json.Marshal(core.Authorization{
		Users: []core.User{{
			Name:      scenarioServiceUser,
			NKey:      r.servicePublicKey,
			Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			HasSeed:   true,
		}, bucketsUser},
		Callout: &core.AuthCallout{Issuer: issuerKey, XKey: xkeyKey, ServiceUser: scenarioServiceUser},
	})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "authorization.json")
	require.NoError(t, os.WriteFile(file, authorization, 0o600))
	return file
}

func (r *scenarioRig) startHub(t *testing.T, image, authorization string) {
	t.Helper()
	args := []string{"nats-start-script", "--authorization-file", authorization, "--config-path", scenarioHubConfig}
	for _, arg := range envoyaws.DefaultNatsServerArgs {
		args = append(args, "--server-arg", arg)
	}
	volume := r.volume("hub", "nats-data")
	r.hub = r.start(t, "hub", testcontainers.ContainerRequest{
		Image:          image,
		Entrypoint:     []string{"/bin/sh", "-c"},
		Cmd:            []string{rendered(t, args...)},
		NetworkAliases: map[string][]string{r.network: {"nats"}},
		Mounts:         testcontainers.ContainerMounts{testcontainers.VolumeMount(volume, "/data")},
	})
	within(t, 2*time.Minute, "the hub's monitor answering /healthz", func() (string, bool) {
		r.requireRunning(t, r.hub, "the hub")
		code, out := execIn(t, r.hub, nil, "wget", "-qO-", "http://127.0.0.1:8222/healthz")
		return out, code == 0
	})
}

func (r *scenarioRig) monitor(t *testing.T, path string, into any) {
	t.Helper()
	code, out := execIn(t, r.hub, nil, "wget", "-qO-", "http://127.0.0.1:8222"+path)
	require.Zero(t, code, out)
	require.NoError(t, json.Unmarshal([]byte(out), into), out)
}

func (r *scenarioRig) connections(t *testing.T) []hubConnection {
	t.Helper()
	var connz struct {
		Connections []hubConnection `json:"connections"`
	}
	r.monitor(t, "/connz?auth=true&limit=1024", &connz)
	return connz.Connections
}

func (r *scenarioRig) volume(family, source string) string {
	r.tasks++
	name := fmt.Sprintf("aws-scenario-%s-%s-%s-%d", family, source, r.suffix, r.tasks)
	r.volumes = append(r.volumes, name)
	return name
}

func (r *scenarioRig) taskEnv(role string) map[string]string {
	return map[string]string{
		"AWS_REGION": scenarioRegion, "AWS_DEFAULT_REGION": scenarioRegion,
		"AWS_ACCESS_KEY_ID": r.accessKeys[role], "AWS_SECRET_ACCESS_KEY": r.secretKey,
		"AWS_ENDPOINT_URL_STS": scenarioIssuer,
	}
}

func (r *scenarioRig) newTask(family string, containers []ecsContainer, env, secrets, aliases map[string]string) *ecsTask {
	task := &ecsTask{family: family, containers: containers, env: env, secrets: secrets, aliases: aliases,
		volumes: map[string]string{}, running: map[string]testcontainers.Container{}}
	for _, c := range containers {
		for _, m := range c.MountPoints {
			if _, made := task.volumes[m.SourceVolume]; !made {
				task.volumes[m.SourceVolume] = r.volume(family, m.SourceVolume)
			}
		}
	}
	return task
}

func (r *scenarioRig) startContainer(t *testing.T, task *ecsTask, c ecsContainer, volumes map[string]string) testcontainers.Container {
	t.Helper()
	env := maps.Clone(task.env)
	maps.Copy(env, c.env())
	for _, s := range c.Secrets {
		value, ok := task.secrets[s.ValueFrom]
		require.True(t, ok, "%s/%s reads the secret %s, which the test gives no value", task.family, c.Name, s.ValueFrom)
		env[s.Name] = value
	}
	var mounts testcontainers.ContainerMounts
	for _, m := range c.MountPoints {
		volume, ok := volumes[m.SourceVolume]
		require.True(t, ok, "%s/%s mounts %s, which its task does not hold", task.family, c.Name, m.SourceVolume)
		mount := testcontainers.VolumeMount(volume, testcontainers.ContainerMountTarget(m.ContainerPath))
		mount.ReadOnly = m.ReadOnly
		mounts = append(mounts, mount)
	}
	req := testcontainers.ContainerRequest{Image: c.Image, Entrypoint: c.EntryPoint, Cmd: c.Command, Env: env, Mounts: mounts}
	if c.User != "" {
		user := c.User
		req.ConfigModifier = func(config *container.Config) { config.User = user }
	}
	if alias := task.aliases[c.Name]; alias != "" {
		req.NetworkAliases = map[string][]string{r.network: {alias}}
	}
	if c.Image == r.envoyImage {
		req.Files = r.trust()
	}
	return r.start(t, task.family+"/"+c.Name, req)
}

func (r *scenarioRig) runTask(t *testing.T, task *ecsTask) *ecsTask {
	t.Helper()
	for _, c := range task.containers {
		if len(c.DependsOn) == 0 {
			task.running[c.Name] = r.startContainer(t, task, c, task.volumes)
		}
	}
	for _, c := range task.containers {
		if len(c.DependsOn) == 0 {
			continue
		}
		for _, d := range c.DependsOn {
			require.Equal(t, "HEALTHY", d.Condition, "%s/%s waits on %s", task.family, c.Name, d.ContainerName)
			r.awaitHealthy(t, task, d.ContainerName, 2*time.Minute)
		}
		task.running[c.Name] = r.startContainer(t, task, c, task.volumes)
	}
	return task
}

func (r *scenarioRig) awaitHealthy(t *testing.T, task *ecsTask, name string, bound time.Duration) {
	t.Helper()
	c, definition := task.running[name], task.container(t, name)
	require.NotNil(t, definition.HealthCheck, "%s/%s has a health check", task.family, name)
	require.Equal(t, "CMD-SHELL", definition.HealthCheck.Command[0])
	within(t, bound, task.family+"/"+name+" passing its rendered health check", func() (string, bool) {
		r.requireRunning(t, c, task.family+"/"+name)
		code, out := execIn(t, c, nil, "/bin/sh", "-c", definition.HealthCheck.Command[1])
		return out, code == 0
	})
}

func (r *scenarioRig) stopTask(t *testing.T, task *ecsTask) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(task.running)) {
		r.terminate(t, task.running[name])
	}
}

func (r *scenarioRig) startBroker(t *testing.T, databaseURL string) {
	t.Helper()
	args := []string{"secrets-broker-containers", "--name", "agent-secrets", "--image", r.envoyImage,
		"--public-url", "https://secrets.example.internal", "--secrets-prefix", "agent-secrets/", "--kms-key-arn", scenarioKMSKeyArn,
		"--database-url", databaseURL, "--region", scenarioRegion, "--log-group", "/ecs/agent-secrets-broker",
		"--nats-url", scenarioHubURL, "--nats-seed-secret-arn", natsSeedArn, "--nats-issuer-seed-secret-arn", natsIssuerArn,
		"--nats-xkey-seed-secret-arn", natsXkeyArn, "--sts-issuer", scenarioIssuer, "--nats-audience", scenarioAudience,
		"--nats-service", "listener/" + scenarioMachine + "=" + listenerRoleArn,
		"--nats-service", "dispatch/" + scenarioMachine + "=" + dispatchRoleArn,
		"--nats-service", "topology/-=" + provisionRoleArn,
	}
	containers := ecsContainers(t, rendered(t, args...))
	require.Len(t, containers, 1, "the auth service's task, with no tailnet, is its one container")
	r.broker = containers[0]
	require.Equal(t, brokerName, r.broker.Name)
	storeless := r.broker
	storeless.Environment = slices.DeleteFunc(slices.Clone(r.broker.Environment), func(e ecsPair) bool { return e.Name == "BROKER_SECRETS_KMS_KEY_ARN" })
	task := r.newTask("broker", []ecsContainer{storeless},
		map[string]string{"BROKER_SECRETS_STORE": "none", "PGPASSWORD": r.users[userOf(t, databaseURL)]},
		r.seeds, map[string]string{brokerName: "broker"})
	r.runTask(t, task)
	r.awaitHealthy(t, task, brokerName, 3*time.Minute)
}

func (r *scenarioRig) authorityAddress(t *testing.T) string {
	t.Helper()
	return rendering.AuthorityAddress(scenarioPGHost)
}

func (r *scenarioRig) provision(t *testing.T) {
	t.Helper()
	address := r.authorityAddress(t)
	containers := ecsContainers(t, rendered(t, "role-service-provision-containers", "--image", r.envoyImage,
		"--nats-url", scenarioHubURL, "--nats-audience", scenarioAudience, "--authority-address", address,
		"--buckets-seed-secret-arn", scenarioBucketsSeedArn, "--region", scenarioRegion, "--log-group", "/ecs/example-roles-provision"))
	env := r.taskEnv(provisionRoleArn)
	env["PGPASSWORD"] = r.users[userOf(t, address)]
	task := r.runTask(t, r.newTask("provision", containers, env, map[string]string{scenarioBucketsSeedArn: r.seeds[scenarioBucketsSeedArn]}, nil))
	job := task.running[rendering.ProvisionContainerName]
	state := within(t, 5*time.Minute, "the provisioning job ending", func() (*container.State, bool) {
		state, err := job.State(r.ctx)
		require.NoError(t, err)
		return state, !state.Running
	})
	require.Zero(t, state.ExitCode, "the provisioning job ran as rendered:\n%s", logsOf(job))
	r.stopTask(t, task)
}

func withLifetime(writer ecsContainer, lifetime string) ecsContainer {
	if lifetime != "" {
		writer.Command = append(slices.Clone(writer.Command), "--lifetime", lifetime)
	}
	return writer
}

func (r *scenarioRig) listenerTask(t *testing.T, lifetime string) *ecsTask {
	t.Helper()
	printed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(rendered(t, "webhook-listener-env", "--machine-id", scenarioMachine,
		"--nats-url", scenarioHubURL, "--listen-host", "0.0.0.0", "--nats-replicas", "1", "--nats-audience", scenarioAudience), "\n"), "\n") {
		name, value, ok := strings.Cut(line, "=")
		require.True(t, ok, line)
		printed[name] = value
	}
	definitions, err := rendering.ListenerContainerDefinitions(rendering.ListenerContainer{
		Image: r.envoyImage,
		Env: rendering.ListenerEnv{
			MachineID: scenarioMachine, NatsUrls: []string{scenarioHubURL}, ListenHost: "0.0.0.0", NatsReplicas: 1, NatsAudience: scenarioAudience,
		},
		ApiTokenSecretArn: scenarioListenerTokenArn, LogGroup: "/ecs/example-listener", Region: scenarioRegion,
	})
	require.NoError(t, err)
	containers := ecsContainers(t, definitions)
	require.Len(t, containers, 2, "the listener's task is the listener and its token writer")
	listener, writer := containers[0], containers[1]
	require.Equal(t, rendering.ListenerContainerName, listener.Name)
	require.Equal(t, writerName, writer.Name)
	require.Equal(t, printed, listener.env(), "the listener's container runs the environment webhook-listener-env prints")
	return r.newTask("listener", []ecsContainer{listener, withLifetime(writer, lifetime)}, r.taskEnv(listenerRoleArn),
		map[string]string{scenarioListenerTokenArn: r.listenerToken}, map[string]string{rendering.ListenerContainerName: "listener"})
}

func (r *scenarioRig) dispatchDefinitions(t *testing.T) []ecsContainer {
	t.Helper()
	containers := ecsContainers(t, rendered(t, "dispatch-containers", "--name", dispatchName, "--image", r.envoyImage,
		"--public-url", "https://dispatch.example.internal", "--nats-url", scenarioHubURL,
		"--envoy-url", "http://listener:"+strconv.Itoa(rendering.ListenerPort), "--files-bucket", "example-dispatch-files",
		"--region", scenarioRegion, "--log-group", "/ecs/dispatch",
		"--credentials-secret-arn", scenarioSecretsArn+"database", "--signing-key-secret-arn", scenarioSecretsArn+"signing-key",
		"--agent-token-secret-arn", scenarioSecretsArn+"agent-token", "--envoy-api-token-secret-arn", scenarioSecretsArn+"envoy-token",
		"--nats-audience", scenarioAudience))
	require.Len(t, containers, 2, "Dispatch's task is Dispatch and its token writer")
	return containers
}

func (r *scenarioRig) dispatchTask(t *testing.T, lifetime string) *ecsTask {
	t.Helper()
	dispatch := r.dispatchDefinitions(t)[0]
	require.Equal(t, dispatchName, dispatch.Name)
	return r.newTask("dispatch", []ecsContainer{dispatch, withLifetime(r.dispatchDefinitions(t)[1], lifetime)}, r.taskEnv(dispatchRoleArn), r.dispatchSecrets,
		map[string]string{dispatchName: "dispatch"})
}

func (r *scenarioRig) token(t *testing.T, task *ecsTask) string {
	t.Helper()
	code, out := execIn(t, task.running[writerName], nil, "cat", rendering.NatsTokenFile)
	require.Zero(t, code, out)
	return strings.TrimSpace(out)
}

func tokenClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3, "the token file holds a JWT")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var claims map[string]any
	require.NoError(t, json.Unmarshal(payload, &claims))
	return claims
}

func claimTime(t *testing.T, claims map[string]any, name string) time.Time {
	t.Helper()
	seconds, ok := claims[name].(float64)
	require.True(t, ok, "the token's %s is a number", name)
	return time.Unix(int64(seconds), 0)
}

func (r *scenarioRig) dispatchHealth(t *testing.T, task *ecsTask) string {
	t.Helper()
	_, out := execIn(t, task.running[dispatchName], nil, "curl", "-s", "http://127.0.0.1:"+strconv.Itoa(rendering.DispatchPort)+"/healthz")
	return out
}

func (r *scenarioRig) awaitAdmitted(t *testing.T, task *ecsTask, name, entry string, after time.Time, bound time.Duration) hubConnection {
	t.Helper()
	c := task.running[name]
	r.requireRunning(t, c, task.family+"/"+name)
	ip := r.ip(t, c)
	return within(t, bound, fmt.Sprintf("%s/%s connected through the callout as %s after %s", task.family, name, entry, after.Format(time.RFC3339)),
		func() (hubConnection, bool) {
			r.requireRunning(t, c, task.family+"/"+name)
			for _, connection := range r.connections(t) {
				if connection.IP == ip && connection.AuthorizedUser == entry && connection.Start.After(after) {
					return connection, true
				}
			}
			return hubConnection{}, false
		})
}

func (r *scenarioRig) requireNeverAdmittedAsDispatch(t *testing.T, task *ecsTask, c ecsContainer, volumes map[string]string, what string) {
	t.Helper()
	control := r.startContainer(t, task, c, volumes)
	ip := ""
	seen := map[uint64]hubConnection{}
	within(t, 3*time.Minute, what+" ending or reaching the hub", func() (string, bool) {
		state, err := control.State(r.ctx)
		require.NoError(t, err)
		if info, err := control.Inspect(r.ctx); ip == "" && err == nil {
			if settings, ok := info.NetworkSettings.Networks[r.network]; ok {
				ip = settings.IPAddress
			}
		}
		for _, connection := range r.connections(t) {
			if ip != "" && connection.IP == ip {
				seen[connection.CID] = connection
			}
		}
		return fmt.Sprintf("its connections so far: %v", slices.Collect(maps.Values(seen))), !state.Running || len(seen) > 0
	})
	for _, connection := range seen {
		require.NotEqual(t, "dispatch/"+scenarioMachine, connection.AuthorizedUser, "%s connected as Dispatch:\n%s", what, logsOf(control))
	}
	state, err := control.State(r.ctx)
	require.NoError(t, err)
	require.True(t, len(seen) > 0 || state.ExitCode != 0, "%s ended with exit code 0 without connecting:\n%s", what, logsOf(control))
	r.terminate(t, control)
}
