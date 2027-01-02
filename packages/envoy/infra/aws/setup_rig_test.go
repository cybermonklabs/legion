//go:build awssetup

package aws_test

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/natscred"
)

const (
	setupAccount = "111122223333"
	setupSTS     = "sts.example.internal"
	setupRoots   = "/etc/ssl/certs/ca-certificates.crt"
	setupRDS     = "/etc/ssl/rds/global-bundle.pem"

	setupStart = 6 * time.Minute
)

type taskContainer struct {
	Name        string   `json:"name"`
	Image       string   `json:"image"`
	User        string   `json:"user"`
	EntryPoint  []string `json:"entryPoint"`
	Command     []string `json:"command"`
	Environment []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"environment"`
	Secrets []struct {
		Name string `json:"name"`
	} `json:"secrets"`
	MountPoints []struct {
		SourceVolume  string `json:"sourceVolume"`
		ContainerPath string `json:"containerPath"`
		ReadOnly      bool   `json:"readOnly"`
	} `json:"mountPoints"`
	HealthCheck *struct {
		Command     []string `json:"command"`
		StartPeriod int      `json:"startPeriod"`
	} `json:"healthCheck"`
}

// setupTask is one task definition of a component and what ECS, IAM and Secrets Manager add to it. Its first
// container is the program.
type setupTask struct {
	name       string
	role       string
	containers []taskContainer
	hosts      []string
	env        map[string]string
	secrets    map[string]string
	files      map[string]string
	kept       map[string]bool
}

// constructed is the children of one component, whose roles have the ARNs that IAM would give them.
func constructed(t *testing.T, typ, name string, args any) map[string]pulumitest.Registration {
	t.Helper()
	m := newMocks()
	computed := m.Computed
	m.Computed = func(a pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(a)
		switch a.TypeToken {
		case roleType:
			role := a.Name
			if named, ok := a.Inputs["name"]; ok && named.IsString() {
				role = named.StringValue()
			}
			path := "/"
			if in, ok := a.Inputs["path"]; ok && in.IsString() {
				path = in.StringValue()
			}
			out["arn"] = resource.NewProperty("arn:aws:iam::" + setupAccount + ":role" + path + role)
		case ecsServiceType:
			id = "arn:aws:ecs:" + setupRegion + ":" + setupAccount + ":service/example/" + a.Name
		case taskDefinitionType:
			out["arn"] = resource.NewProperty("arn:aws:ecs:" + setupRegion + ":" + setupAccount + ":task-definition/" + a.Name + ":1")
		}
		return id, out
	}
	_, err := pulumitest.Construct(t, m, typ, name, inputs(t, args, fromUpstream), false, map[tokens.Package]p.ProviderReference{
		"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
		"command": {Urn: "urn:pulumi:stack::project::pulumi:providers:command::example-command", ID: "example-command-id"},
	})
	require.NoError(t, err)
	return childrenOf(t, m)
}

// taskOf reads the task definition called definition, without its tailnet container: this network has no tailnet.
func taskOf(t *testing.T, children map[string]pulumitest.Registration, definition string, hosts ...string) *setupTask {
	t.Helper()
	child, ok := children[definition]
	require.True(t, ok, "the component makes no %s", definition)
	task := &setupTask{name: definition, hosts: hosts, env: map[string]string{}, secrets: map[string]string{}, files: map[string]string{}, kept: map[string]bool{}}
	if role, ok := child.Inputs["taskRoleArn"]; ok && role.IsString() {
		task.role = role.StringValue()
	}
	if volumes, ok := child.Inputs["volumes"]; ok && volumes.IsArray() {
		for _, volume := range volumes.ArrayValue() {
			if _, ok := volume.ObjectValue()["efsVolumeConfiguration"]; ok {
				task.kept[volume.ObjectValue()["name"].StringValue()] = true
			}
		}
	}
	require.NoError(t, json.Unmarshal([]byte(child.Inputs["containerDefinitions"].StringValue()), &task.containers))
	task.containers = slices.DeleteFunc(task.containers, func(c taskContainer) bool { return strings.Contains(c.Image, "tailscale") })
	require.NotEmpty(t, task.containers)
	return task
}

type setupRig struct {
	run, network, dir string
	envoy, postgres   string
	evidence          string
	rootKey           *ecdsa.PrivateKey
	root              *x509.Certificate
	rootPEM           string
	accessKeys        map[string]string
	started           []string
}

func randomText(t *testing.T) string {
	t.Helper()
	b := make([]byte, 20)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return hex.EncodeToString(b)
}

func newSetupRig(t *testing.T) *setupRig {
	t.Helper()
	r := &setupRig{
		run: os.Getenv("AWS_SETUP_RUN"), envoy: os.Getenv("AWS_SETUP_ENVOY_IMAGE"), postgres: os.Getenv("AWS_SETUP_POSTGRES_IMAGE"),
		evidence: os.Getenv("AWS_SETUP_EVIDENCE_DIR"), dir: t.TempDir(), accessKeys: map[string]string{},
	}
	require.NotEmpty(t, r.run, "scripts/e2e/aws-setup.sh runs this test and sets AWS_SETUP_RUN")
	require.NotEmpty(t, r.envoy)
	require.NotEmpty(t, r.postgres)
	r.network = r.run
	docker(t, "network", "create", "--label", "aws-setup="+r.run, r.network)
	var err error
	r.rootKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "AWS setup proof"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &r.rootKey.PublicKey, r.rootKey)
	require.NoError(t, err)
	r.root, err = x509.ParseCertificate(der)
	require.NoError(t, err)
	r.rootPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return r
}

// certificate writes a server certificate for hosts, and its key, into a new directory.
func (r *setupRig) certificate(t *testing.T, hosts ...string) (dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts,
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, r.root, &key.PublicKey, r.rootKey)
	require.NoError(t, err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	dir = filepath.Join(r.dir, "tls-"+hosts[0])
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cert.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0o644))
	return dir
}

func tryDocker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := tryDocker(args...)
	require.NoError(t, err, "docker %s: %s", args[0], out)
	return out
}

// file writes content where every user of a container may read it, and answers its path.
func (r *setupRig) file(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(r.dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

func (r *setupRig) name(task, container string) string { return r.run + "-" + task + "-" + container }

// start runs each container of task. ECS gives a container its role's credentials over its network; here they are an
// access key that the stand-in for STS knows the role by.
func (r *setupRig) start(t *testing.T, task *setupTask) {
	t.Helper()
	roots := r.file(t, "roots.pem", r.rootPEM)
	for i, c := range task.containers {
		args := []string{"run", "--detach", "--name", r.name(task.name, c.Name), "--label", "aws-setup=" + r.run, "--network", r.network,
			"--volume", roots + ":" + setupRoots + ":ro", "--volume", roots + ":" + setupRDS + ":ro"}
		if i == 0 {
			for _, host := range task.hosts {
				args = append(args, "--network-alias", host)
			}
			for path, source := range task.files {
				args = append(args, "--volume", source+":"+path+":ro")
			}
		}
		env := map[string]string{}
		if task.role != "" {
			env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"] = r.accessKey(t, task.role), "example-secret-key"
			env["AWS_REGION"], env["AWS_ENDPOINT_URL_STS"] = setupRegion, "https://"+setupSTS
		}
		for _, e := range c.Environment {
			env[e.Name] = e.Value
		}
		for _, s := range c.Secrets {
			value, ok := task.secrets[s.Name]
			require.True(t, ok, "%s/%s reads the secret %s, which the test gives no value", task.name, c.Name, s.Name)
			env[s.Name] = value
		}
		if i == 0 {
			maps.Copy(env, task.env)
		}
		for _, name := range slices.Sorted(maps.Keys(env)) {
			args = append(args, "--env", name+"="+env[name])
		}
		for _, m := range c.MountPoints {
			volume := r.name(task.name, m.SourceVolume) + ":" + m.ContainerPath
			if m.ReadOnly {
				volume += ":ro"
			}
			args = append(args, "--volume", volume)
		}
		if c.User != "" {
			args = append(args, "--user", c.User)
		}
		if c.HealthCheck != nil {
			require.Equal(t, "CMD-SHELL", c.HealthCheck.Command[0])
			args = append(args, "--health-cmd", c.HealthCheck.Command[1], "--health-interval", "5s", "--health-timeout", "5s",
				"--health-start-period", strconv.Itoa(c.HealthCheck.StartPeriod)+"s", "--health-retries", "24")
		}
		image, command := c.Image, append(slices.Clone(c.EntryPoint), c.Command...)
		if strings.Contains(image, "/envoy@sha256:") {
			image = r.envoy
		}
		if len(c.EntryPoint) > 0 {
			args = append(args, "--entrypoint", command[0])
			command = command[1:]
		}
		docker(t, append(append(args, image), command...)...)
		r.started = append(r.started, r.name(task.name, c.Name))
	}
}

func (r *setupRig) accessKey(t *testing.T, role string) string {
	t.Helper()
	key, ok := r.accessKeys[role]
	require.True(t, ok, "the stand-in for STS does not know the role %s", role)
	return key
}

// remove takes the task's containers away, and the volumes that ECS keeps for the life of a task alone.
func (r *setupRig) remove(t *testing.T, task *setupTask) {
	t.Helper()
	mounted := map[string]bool{}
	for i, c := range task.containers {
		name := r.name(task.name, c.Name)
		if i == 0 {
			docker(t, "stop", "--time", "30", name)
		}
		r.discard(t, name)
		for _, m := range c.MountPoints {
			mounted[m.SourceVolume] = true
		}
	}
	for volume := range mounted {
		if !task.kept[volume] {
			docker(t, "volume", "rm", r.name(task.name, volume))
		}
	}
}

func (r *setupRig) discard(t *testing.T, name string) {
	t.Helper()
	r.keepLog(name)
	docker(t, "rm", "--force", name)
	r.started = slices.DeleteFunc(r.started, func(other string) bool { return other == name })
}

func (r *setupRig) keepLog(name string) {
	if r.evidence == "" {
		return
	}
	log, err := tryDocker("logs", "--timestamps", name)
	if err != nil {
		log += "\n" + err.Error()
	}
	file, err := os.OpenFile(filepath.Join(r.evidence, strings.TrimPrefix(name, r.run+"-")+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = file.Close() }()
	_, _ = io.WriteString(file, log+"\n")
}

// keepLogs writes what each container that still stands has logged, for the evidence of the run.
func (r *setupRig) keepLogs() {
	for _, name := range r.started {
		r.keepLog(name)
	}
}

func eventually(t *testing.T, bound time.Duration, what string, try func() error) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		err := try()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s: %v", what, bound, err)
		}
		time.Sleep(2 * time.Second)
	}
}

func tail(text string) string {
	lines := strings.Split(text, "\n")
	return strings.Join(lines[max(0, len(lines)-30):], "\n")
}

// healthy waits until the program passes the health check that its component gives it.
func (r *setupRig) healthy(t *testing.T, task *setupTask) {
	t.Helper()
	name := r.name(task.name, task.containers[0].Name)
	eventually(t, setupStart, name+" is healthy", func() error {
		state, err := tryDocker("inspect", "--format", "{{.State.Status}} {{.State.ExitCode}} {{.State.Health.Status}} {{range .State.Health.Log}}{{.Output}}{{end}}", name)
		switch {
		case err != nil:
			return fmt.Errorf("%s: %w", state, err)
		case strings.HasPrefix(state, "running 0 healthy"):
			return nil
		case strings.HasPrefix(state, "exited"):
			log, _ := tryDocker("logs", name)
			t.Fatalf("%s ended before it was healthy: %s\n%s", name, state, tail(log))
		}
		log, _ := tryDocker("logs", "--tail", "15", name)
		return fmt.Errorf("%s\n%s", cmp.Or(state, "no state"), log)
	})
}

// job runs task until its program ends well, and takes it away.
func (r *setupRig) job(t *testing.T, task *setupTask) string {
	t.Helper()
	r.start(t, task)
	name := r.name(task.name, task.containers[0].Name)
	code := docker(t, "wait", name)
	log := docker(t, "logs", name)
	require.Equal(t, "0", code, "%s ended: %s", name, tail(log))
	r.remove(t, task)
	return log
}

func (r *setupRig) address(t *testing.T, container string) string {
	t.Helper()
	address := docker(t, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", container)
	require.NotEmpty(t, address)
	return address
}

const postgresHost = `#!/bin/sh
set -eu
mkdir -p /tls
cp /certificate/cert.pem /certificate/key.pem /tls
chown -R postgres /tls
chmod 600 /tls/key.pem
exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/tls/cert.pem -c ssl_key_file=/tls/key.pem -c max_connections=300
`

// startPostgres runs one server in the place of both Aurora clusters, with the roles that RDS gives a cluster. RDS checks
// the token of a user with rds_iam; this server lets such a user in over TLS without looking at it.
func (r *setupRig) startPostgres(t *testing.T, masterPassword string, masters map[string]string, hosts ...string) {
	t.Helper()
	statements := []string{
		"CREATE ROLE rds_superuser NOLOGIN;", "CREATE ROLE rds_iam NOLOGIN;",
		"GRANT rds_iam TO rds_superuser WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;",
		"GRANT pg_read_all_data TO rds_superuser WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;",
	}
	for _, master := range slices.Sorted(maps.Keys(masters)) {
		statements = append(statements,
			"CREATE ROLE "+master+" LOGIN NOSUPERUSER INHERIT CREATEDB CREATEROLE PASSWORD '"+masterPassword+"';",
			"GRANT rds_superuser TO "+master+";")
		if database := masters[master]; database != "" {
			statements = append(statements, "CREATE DATABASE "+database+" OWNER "+master+";")
		}
	}
	init := r.file(t, "roles.sql", strings.Join(statements, "\n"))
	access := r.file(t, "access.sh", "sed -i '1i hostssl all +rds_iam all trust' \"$PGDATA/pg_hba.conf\"\n")
	start := r.file(t, "postgres.sh", postgresHost)
	args := []string{"run", "--detach", "--name", r.name("aurora", "postgres"), "--label", "aws-setup=" + r.run, "--network", r.network,
		"--shm-size", "512m", "--env", "POSTGRES_PASSWORD=" + randomText(t), "--volume", r.name("aurora", "data") + ":/var/lib/postgresql",
		"--volume", r.certificate(t, hosts...) + ":/certificate:ro",
		"--volume", init + ":/docker-entrypoint-initdb.d/1-roles.sql:ro", "--volume", access + ":/docker-entrypoint-initdb.d/2-access.sh:ro",
		"--volume", start + ":/start.sh:ro", "--entrypoint", "/bin/sh"}
	for _, host := range hosts {
		args = append(args, "--network-alias", host)
	}
	docker(t, append(args, r.postgres, "/start.sh")...)
	r.started = append(r.started, r.name("aurora", "postgres"))
	eventually(t, setupStart, "PostgreSQL answers over its network", func() error {
		out, err := tryDocker("exec", r.name("aurora", "postgres"), "pg_isready", "--host", hosts[0])
		if err != nil {
			return fmt.Errorf("%s: %w", out, err)
		}
		return nil
	})
}

func (r *setupRig) sql(t *testing.T, database, statement string) string {
	t.Helper()
	return docker(t, "exec", r.name("aurora", "postgres"), "psql", "--username", "postgres", "--dbname", database, "--set", "ON_ERROR_STOP=1", "--tuples-only", "--no-align", "--command", statement)
}

// startSTS runs the stand-in for AWS STS, which is the issuer of the account's tokens too. It knows roles.
func (r *setupRig) startSTS(t *testing.T, name, host string, roles ...string) {
	t.Helper()
	binary := filepath.Join(r.dir, "fakests")
	build := exec.Command("go", "build", "-o", binary, "./internal/fakests")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))
	args := []string{"run", "--detach", "--name", r.name("sts", name), "--label", "aws-setup=" + r.run, "--network", r.network, "--network-alias", host,
		"--user", "0", "--volume", r.certificate(t, host) + ":/certificate:ro", "--volume", binary + ":/fakests:ro", "--entrypoint", "/fakests", r.envoy,
		"--listen", ":443", "--cert", "/certificate/cert.pem", "--key", "/certificate/key.pem", "--issuer", "https://" + host}
	for _, role := range roles {
		if r.accessKeys[role] == "" {
			r.accessKeys[role] = "EXAMPLE" + strings.ToUpper(randomText(t)[:13])
		}
		args = append(args, "--role", r.accessKeys[role]+"="+role)
	}
	docker(t, args...)
	r.started = append(r.started, r.name("sts", name))
}

var mintedToken = regexp.MustCompile(`<WebIdentityToken>([^<]+)</WebIdentityToken>`)

// token is what STS gives role for audience, for the test's own logins.
func (r *setupRig) token(t *testing.T, issuer, role, audience string) string {
	t.Helper()
	form := url.Values{"Action": {"GetWebIdentityToken"}, "Version": {"2011-06-15"}, "Audience.member.1": {audience}, "SigningAlgorithm": {"RS256"}, "DurationSeconds": {"3600"}}
	out := docker(t, "exec", r.name("sts", issuer), "curl", "--silent", "--show-error", "--fail-with-body", "--insecure", "--data", form.Encode(),
		"--header", "Authorization: AWS4-HMAC-SHA256 Credential="+r.accessKey(t, role)+"/20270101/"+setupRegion+"/sts/aws4_request", "https://127.0.0.1/")
	found := mintedToken.FindStringSubmatch(out)
	require.Len(t, found, 2, out)
	return found[1]
}

// dial signs in at the hub as user with token, as a program of the test's own.
func (r *setupRig) dial(t *testing.T, member *setupTask, user, token, inbox string) (*nats.Conn, error) {
	t.Helper()
	conn, err := nats.Connect("nats://"+r.address(t, r.name(member.name, member.containers[0].Name))+":4222",
		nats.UserInfo(cmp.Or(user, natscred.ServiceUser), token), nats.CustomInboxPrefix(inbox), nats.Timeout(10*time.Second), nats.MaxReconnects(-1))
	if err == nil {
		t.Cleanup(conn.Close)
	}
	return conn, err
}

func (r *setupRig) get(t *testing.T, task *setupTask, port int, path string) (int, string, error) {
	t.Helper()
	client := http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://%s:%d%s", r.address(t, r.name(task.name, task.containers[0].Name)), port, path))
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}
