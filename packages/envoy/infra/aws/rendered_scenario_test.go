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
	"net"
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
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	scenarioEnvoyImageVariable    = "AWS_SCENARIO_ENVOY_IMAGE"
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
	scenarioHubStore    = "/data"
	scenarioOtherStore  = "/store-outside-the-volume"
	scenarioHubConfig   = "/tmp/nats-server.conf"
	scenarioServiceUser = "example-auth"
	scenarioBrokerURL   = "https://secrets.example.internal"
	scenarioLifetime    = "1m"

	systemRootsFile          = "/etc/ssl/certs/ca-certificates.crt"
	rdsRootsFile             = "/etc/ssl/rds/global-bundle.pem"
	stubDir                  = "/stub"
	stubRootsFile            = stubDir + "/ca.pem"
	writerName               = rendering.NatsTokenWriterName
	dispatchName             = "dispatch"
	brokerName               = "agent-secrets-broker"
	scenarioKMSKeyArn        = "arn:aws:kms:us-west-2:000000000000:key/example"
	scenarioSecretsArn       = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/dispatch/"
	scenarioListenerTokenArn = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/listener/api-token"
	scenarioWebhookSecretArn = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/listener/github-webhook"
	scenarioSlackSecretArn   = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/listener/slack-signing"
)

func scenarioImages(t *testing.T) (envoy, nats, postgres string) {
	t.Helper()
	envoy, postgres = os.Getenv(scenarioEnvoyImageVariable), os.Getenv(scenarioPostgresImageVariable)
	if envoy == "" || postgres == "" {
		t.Fatalf("%s and %s name the images that the run starts, and one is unset: run scripts/e2e/aws-rendered-role-send.sh, which sets both", scenarioEnvoyImageVariable, scenarioPostgresImageVariable)
	}
	return envoy, rendering.DefaultNatsImage, postgres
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
	ctx                   context.Context
	network               string
	suffix                string
	envoyImage, natsImage string
	ca                    scenarioCA
	serials               int64
	tasks                 int
	volumes               []string

	secretKey        string
	accessKeys       map[string]string
	users            map[string]string
	masterPassword   string
	dispatchPassword string
	keys             map[string]string
	seeds            map[string]string
	dispatchSecrets  map[string]string
	listenerToken    string
	webhookSecret    string
	brokerDatabase   string
	authorization    string

	containers           []scenarioContainer
	broughtUp            bool
	hubVolume            string
	pg, sts, hub, issuer testcontainers.Container
	broker, roleService  *ecsTask
	listener, dispatch   *ecsTask
}

type scenarioContainer struct {
	name string
	c    testcontainers.Container
}

func newScenarioRig(t *testing.T, envoyImage, natsImage string) *scenarioRig {
	t.Helper()
	ctx := context.Background()
	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	require.NoError(t, err)
	r := &scenarioRig{
		ctx: ctx, suffix: cmp.Or(os.Getenv(scenarioRunVariable), strconv.FormatInt(time.Now().UnixNano(), 36)), envoyImage: envoyImage, natsImage: natsImage, ca: newScenarioCA(t), serials: 1,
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
	for _, role := range []string{listenerRoleArn, dispatchRoleArn, roleServiceRoleArn, strangerRoleArn} {
		r.accessKeys[role] = "EXAMPLE" + strings.ToUpper(randomHex(t, 8))
	}
	r.users["agent_secrets_broker"] = randomHex(t, 16)
	r.keys, r.seeds = map[string]string{}, map[string]string{}
	for arn, create := range map[string]func() (nkeys.KeyPair, error){
		natsSeedArn: nkeys.CreateUser, natsIssuerArn: nkeys.CreateAccount, natsXkeyArn: nkeys.CreateCurveKeys,
		bucketsSeedArn: nkeys.CreateUser,
	} {
		pair, err := create()
		require.NoError(t, err)
		seed, err := pair.Seed()
		require.NoError(t, err)
		r.seeds[arn] = string(seed)
		r.keys[arn], err = pair.PublicKey()
		require.NoError(t, err)
	}
	r.hubVolume = r.volume("hub", "nats-data")
	r.dispatchSecrets = map[string]string{
		scenarioSecretsArn + "database:database_url::": "postgres://dispatch:" + r.dispatchPassword + "@" + scenarioPGHost +
			":5432/dispatch?sslmode=verify-full&sslrootcert=" + rdsRootsFile,
		scenarioSecretsArn + "signing-key": randomHex(t, 32),
		scenarioSecretsArn + "agent-token": randomHex(t, 32),
		scenarioSecretsArn + "envoy-token": randomHex(t, 32),
	}
	r.listenerToken, r.webhookSecret = randomHex(t, 32), randomHex(t, 32)
	r.authorization = r.hubAuthorization(t)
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
	request := testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true}
	require.NoError(t, testbridge.NoPublish()(&request))
	c, err := testcontainers.GenericContainer(r.ctx, request)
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
	address, err := testbridge.Address(r.ctx, c, r.network)
	require.NoError(t, err)
	return address
}

func (r *scenarioRig) address(t *testing.T, c testcontainers.Container, port int) string {
	t.Helper()
	return net.JoinHostPort(r.ip(t, c), strconv.Itoa(port))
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

func fakeSTSBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "fakests")
	build := exec.Command("go", "build", "-o", binary, "./internal/fakests")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	out, err := build.CombinedOutput()
	require.NoError(t, err, "build the fake STS: %s", out)
	return binary
}

func (r *scenarioRig) startFakeSTS(t *testing.T, host string) testcontainers.Container {
	t.Helper()
	cert, key := r.issue(t, host)
	args := []string{"--listen", ":443", "--cert", "/fakests/cert.pem", "--key", "/fakests/key.pem", "--issuer", "https://" + host}
	for _, role := range slices.Sorted(maps.Keys(r.accessKeys)) {
		args = append(args, "--role", r.accessKeys[role]+"="+role)
	}
	return r.start(t, host, testcontainers.ContainerRequest{
		Image:          r.envoyImage,
		ConfigModifier: func(c *container.Config) { c.User = "0" },
		Entrypoint:     []string{"/fakests/fakests"},
		Cmd:            args,
		NetworkAliases: map[string][]string{r.network: {host}},
		Files: []testcontainers.ContainerFile{
			{HostFilePath: fakeSTSBinary(t), ContainerFilePath: "/fakests/fakests", FileMode: 0o755},
			{Reader: strings.NewReader(cert), ContainerFilePath: "/fakests/cert.pem", FileMode: 0o644},
			{Reader: strings.NewReader(key), ContainerFilePath: "/fakests/key.pem", FileMode: 0o600},
		},
		WaitingFor:         wait.ForLog("fakests: serving").WithStartupTimeout(time.Minute),
		HostConfigModifier: limited(0.5, 256<<20),
	})
}

var mintedToken = regexp.MustCompile(`<WebIdentityToken>([^<]+)</WebIdentityToken>`)

func (r *scenarioRig) mint(t *testing.T, sts testcontainers.Container, role, audience string, lifetime time.Duration) string {
	t.Helper()
	form := url.Values{
		"Action": {"GetWebIdentityToken"}, "Version": {"2011-06-15"}, "Audience.member.1": {audience},
		"SigningAlgorithm": {"RS256"}, "DurationSeconds": {strconv.Itoa(int(lifetime.Seconds()))},
	}
	code, out := execIn(t, sts, nil, "curl", "-sS", "--fail-with-body", "--insecure", "-d", form.Encode(),
		"-H", "Authorization: AWS4-HMAC-SHA256 Credential="+r.accessKeys[role]+"/20260101/"+scenarioRegion+"/sts/aws4_request", "https://127.0.0.1/")
	require.Zero(t, code, out)
	found := mintedToken.FindStringSubmatch(out)
	require.Len(t, found, 2, out)
	return found[1]
}

func (r *scenarioRig) hubAuthorization(t *testing.T) string {
	t.Helper()
	bucketsUser := buckets.HubUser(r.keys[bucketsSeedArn])
	bucketsUser.HasSeed = true
	authorization := core.Authorization{
		Users: []core.User{bucketsUser, {
			Name: scenarioServiceUser, NKey: r.keys[natsSeedArn], HasSeed: true,
			Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		}},
		Callout: &core.AuthCallout{Issuer: r.keys[natsIssuerArn], XKey: r.keys[natsXkeyArn], ServiceUser: scenarioServiceUser},
	}
	text, err := json.Marshal(authorization)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "authorization.json")
	require.NoError(t, os.WriteFile(file, text, 0o600))
	return file
}

func (r *scenarioRig) startHub(t *testing.T, store string) {
	t.Helper()
	args := []string{"nats-start-script", "--authorization-file", r.authorization, "--config-path", scenarioHubConfig}
	for _, arg := range envoyaws.DefaultNatsServerArgs {
		if arg == scenarioHubStore {
			arg = store
		}
		args = append(args, "--server-arg", arg)
	}
	r.hub = r.start(t, "hub", testcontainers.ContainerRequest{
		Image:          r.natsImage,
		Entrypoint:     []string{"/bin/sh", "-c"},
		Cmd:            []string{rendered(t, args...)},
		NetworkAliases: map[string][]string{r.network: {"nats"}},
		Mounts:         testcontainers.ContainerMounts{testcontainers.VolumeMount(r.hubVolume, scenarioHubStore)},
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
	env := map[string]string{}
	maps.Copy(env, task.env)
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
	for _, dependent := range []bool{true, false} {
		for _, c := range task.containers {
			if (len(c.DependsOn) > 0) == dependent && task.running[c.Name] != nil {
				r.terminate(t, task.running[c.Name])
			}
		}
	}
}

func (r *scenarioRig) brokerTask(t *testing.T, listener string) *ecsTask {
	t.Helper()
	args := []string{"secrets-broker-containers", "--name", "agent-secrets", "--image", r.envoyImage,
		"--public-url", scenarioBrokerURL, "--secrets-prefix", "agent-secrets/", "--kms-key-arn", scenarioKMSKeyArn,
		"--database-url", r.brokerDatabase, "--region", scenarioRegion, "--log-group", "/ecs/agent-secrets-broker",
		"--nats-url", scenarioHubURL, "--nats-seed-secret-arn", natsSeedArn, "--nats-issuer-seed-secret-arn", natsIssuerArn,
		"--nats-xkey-seed-secret-arn", natsXkeyArn, "--sts-issuer", scenarioIssuer, "--nats-audience", scenarioAudience,
		"--nats-service", listener + "=" + listenerRoleArn,
		"--nats-service", dispatchEntry + "=" + dispatchRoleArn,
		"--nats-service", "role-service/-=" + roleServiceRoleArn,
	}
	containers := ecsContainers(t, rendered(t, args...))
	require.Len(t, containers, 1, "the auth service's task, with no tailnet, is its one container")
	require.Equal(t, brokerName, containers[0].Name)
	containers[0].Environment = slices.DeleteFunc(containers[0].Environment, func(e ecsPair) bool { return e.Name == "BROKER_SECRETS_KMS_KEY_ARN" })
	env := sessionIssuerSettings()
	env["BROKER_SECRETS_STORE"], env["PGPASSWORD"] = "none", r.users[userOf(t, r.brokerDatabase)]
	return r.newTask("broker", containers, env, r.seeds, map[string]string{brokerName: "broker"})
}

func (r *scenarioRig) provision(t *testing.T) {
	t.Helper()
	containers := ecsContainers(t, rendered(t, "role-service-provision-containers", "--image", r.envoyImage,
		"--nats-url", scenarioHubURL, "--buckets-seed-secret-arn", bucketsSeedArn, "--region", scenarioRegion, "--log-group", "/ecs/example-roles-provision"))
	task := r.runTask(t, r.newTask("provision", containers, nil, r.seeds, nil))
	job := task.running[rendering.ProvisionContainerName]
	state := within(t, 5*time.Minute, "the provisioning job ending", func() (*container.State, bool) {
		state, err := job.State(r.ctx)
		require.NoError(t, err)
		return state, !state.Running
	})
	require.Zero(t, state.ExitCode, "the provisioning job ran as rendered:\n%s", logsOf(job))
	r.stopTask(t, task)
}

func (r *scenarioRig) roleServiceTask(t *testing.T, lifetime string) *ecsTask {
	t.Helper()
	containers := ecsContainers(t, rendered(t, "role-service-containers", "--image", r.envoyImage, "--nats-url", scenarioHubURL,
		"--nats-audience", scenarioAudience, "--nats-service-name", listenerEntry, "--nats-service-name", dispatchEntry, "--nats-service-name", "role-service/-",
		"--region", scenarioRegion, "--log-group", "/ecs/example-roles"))
	require.Len(t, containers, 2, "the role service's task is the service and its token writer")
	return r.newTask("role-service", []ecsContainer{containers[0], withLifetime(containers[1], lifetime)}, r.taskEnv(roleServiceRoleArn), nil, nil)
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
		"--nats-url", scenarioHubURL, "--webhook", "github", "--webhook", "slack", "--reviewer-app-id", "1234567", "--mention-trigger", "@legion",
		"--listen-host", "0.0.0.0", "--nats-replicas", "1", "--nats-audience", scenarioAudience), "\n"), "\n") {
		name, value, ok := strings.Cut(line, "=")
		require.True(t, ok, line)
		printed[name] = value
	}
	reviewer, trigger := "1234567", "@legion"
	definitions, err := rendering.ListenerContainerDefinitions(rendering.ListenerContainer{
		Image: r.envoyImage, ApiTokenSecretArn: scenarioListenerTokenArn, LogGroup: "/ecs/example-listener", Region: scenarioRegion,
		WebhookSecretArns: map[string]string{"github": scenarioWebhookSecretArn, "slack": scenarioSlackSecretArn},
		Env: rendering.ListenerEnv{
			MachineID: scenarioMachine, NatsUrls: []string{scenarioHubURL}, ListenHost: "0.0.0.0", NatsReplicas: 1, NatsAudience: scenarioAudience,
			Webhooks: []string{"github", "slack"}, ReviewerAppId: &reviewer, MentionTrigger: &trigger,
		},
	})
	require.NoError(t, err)
	containers := ecsContainers(t, definitions)
	require.Len(t, containers, 2, "the listener's task is the listener and its token writer")
	require.Equal(t, printed, containers[0].env(), "the listener's container runs the environment webhook-listener-env prints")
	env := r.taskEnv(listenerRoleArn)
	maps.Copy(env, dispatchRouteSettings())
	secrets := map[string]string{scenarioListenerTokenArn: r.listenerToken, scenarioWebhookSecretArn: r.webhookSecret, scenarioSlackSecretArn: randomHex(t, 32)}
	return r.newTask("listener", []ecsContainer{containers[0], withLifetime(containers[1], lifetime)}, env, secrets,
		map[string]string{rendering.ListenerContainerName: "listener"})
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
