//go:build natslive

package aws_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The images aws:Dispatch's scripts run in, as the CI package holds them (.github/ci-images.yaml).
// PgvectorImage is PostgreSQL 16.15 with pgvector, the server; PostgresClientImage is
// postgres:16.11-alpine and AWSCLIImage the AWS CLI image, each at the digest the component's
// containers name (requireRenderedImage holds them to it).
const PgvectorImage = "ghcr.io/cybermonklabs/legion/ci@sha256:7b822b0aac60967beb1ea5e576b8602c94c300a157d187f385ae3e0da199b90a"

const PostgresClientImage = "ghcr.io/cybermonklabs/legion/ci@sha256:4327b9fd295502f326f44153a1045a7170ddbfffed1c3829798328556cfd09e2"

const AWSCLIImage = "ghcr.io/cybermonklabs/legion/ci@sha256:bdb0dd07c54dfc7fe6526387dcf23eaab269875a20d647ae4de8196ea04d6bd4"

func dispatchScriptImage(t *testing.T, variable, pin string) string {
	t.Helper()
	tag := os.Getenv(variable)
	if tag == "" && os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "" {
		return pin
	}
	repo, digest, _ := strings.Cut(pin, "@sha256:")
	require.True(t, strings.HasPrefix(tag, repo+":") && strings.HasSuffix(tag, "-"+digest[:8]),
		"%s must name the loaded tag of %s, got %q", variable, pin, tag)
	return tag
}

// imagePath is the PATH each script runs under: the stand-ins of /work/bin first, then the
// image's own directories.
const imagePath = "/work/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// The master and the two people's roles the oracle's server holds: the bootstrap's master
// (masterUsername) and its connectRoles.
const (
	masterRole   = "exampledb"
	masterSecret = "master"
)

var connectRoles = []string{"exampledb_admin_iam", "exampledb_readonly"}

// requireRenderedImage holds the image a rendered container runs to the copy a test runs it in:
// the copy's digest, or the tag the backup's dump container names with that digest (the bootstrap
// and the restore name the client image by its tag alone).
func requireRenderedImage(t *testing.T, children map[string]pulumitest.Registration, c renderedContainer, copy string) {
	t.Helper()
	_, digest, _ := strings.Cut(copy, "@")
	tag, dumpDigest, _ := strings.Cut(renderedContainerOf(t, children, "dispatch-backup-task", "dispatch-backup-dump").Image, "@")
	require.True(t, strings.HasSuffix(c.Image, "@"+digest) || (dumpDigest == digest && c.Image == tag),
		"%s runs %s, which the copy %s is not", c.Name, c.Image, copy)
}

// rig is one PostgreSQL server on a network of its own, serving TLS as host pg under a CA of the
// test's own, and one long-running container of each client image beside it, all sharing the
// volumes /work and /dump; /work/test-ca.pem is the test's CA.
type rig struct {
	server, client, awscli testcontainers.Container
}

// limits is the host configuration every container of the rig runs under: two CPUs and 1 GiB.
func limits(hc *container.HostConfig) {
	hc.NanoCPUs = 2_000_000_000
	hc.Memory = 1 << 30
}

// testCA is a certificate authority of the test's own and the server certificate it issued for
// the host name pg, each as PEM.
type testCA struct{ ca, cert, key string }

func newTestCA(t *testing.T) testCA {
	t.Helper()
	pemOf := func(kind string, der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "script tests CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	serverDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "pg"}, DNSNames: []string{"pg"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, caTemplate, &serverKey.PublicKey, caKey)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	require.NoError(t, err)
	return testCA{ca: pemOf("CERTIFICATE", caDER), cert: pemOf("CERTIFICATE", serverDER), key: pemOf("PRIVATE KEY", keyDER)}
}

// newRigOn starts a rig whose server runs serverImage, after the shell commands prepare when they
// are not empty and with initSQL run at its first start, and whose client runs clientImage.
func newRigOn(t *testing.T, serverImage, clientImage, prepare, initSQL string) *rig {
	t.Helper()
	ctx := context.Background()
	net, err := network.New(ctx)
	testcontainers.CleanupNetwork(t, net)
	require.NoError(t, err)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	work, dump := "scripts-work-"+suffix, "scripts-dump-"+suffix
	mounts := testcontainers.ContainerMounts{
		testcontainers.VolumeMount(work, "/work"),
		testcontainers.VolumeMount(dump, "/dump"),
	}
	ca := newTestCA(t)
	start := func(req testcontainers.ContainerRequest, removeVolumes bool) testcontainers.Container {
		t.Helper()
		req.Networks = []string{net.Name}
		req.HostConfigModifier = limits
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
		if removeVolumes {
			testcontainers.CleanupContainer(t, c, testcontainers.RemoveVolumes(work, dump))
		} else {
			testcontainers.CleanupContainer(t, c)
		}
		require.NoError(t, err)
		return c
	}
	idle := []string{"/bin/sh", "-c", "trap 'exit 0' TERM; while :; do sleep 1; done"}
	tls := "/var/lib/postgresql/tls"
	files := []testcontainers.ContainerFile{
		{Reader: strings.NewReader(ca.cert), ContainerFilePath: "/certs/server.crt", FileMode: 0o644},
		{Reader: strings.NewReader(ca.key), ContainerFilePath: "/certs/server.key", FileMode: 0o600},
	}
	if initSQL != "" {
		files = append(files, testcontainers.ContainerFile{
			Reader: strings.NewReader(initSQL), ContainerFilePath: "/docker-entrypoint-initdb.d/init.sql", FileMode: 0o644,
		})
	}
	if prepare != "" {
		prepare += " && "
	}
	r := &rig{}
	r.server = start(testcontainers.ContainerRequest{
		Image:          serverImage,
		NetworkAliases: map[string][]string{net.Name: {"pg"}},
		Env:            map[string]string{"POSTGRES_PASSWORD": "root"},
		Tmpfs:          map[string]string{"/var/lib/postgresql/data": "rw"},
		Entrypoint: []string{"/bin/sh", "-ec", prepare + "mkdir -p " + tls + " && cp /certs/server.crt /certs/server.key " + tls +
			" && chown -R postgres " + tls + " && chmod 600 " + tls + "/server.key && exec docker-entrypoint.sh postgres" +
			" -c ssl=on -c ssl_cert_file=" + tls + "/server.crt -c ssl_key_file=" + tls + "/server.key"},
		Files:      files,
		WaitingFor: wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(3 * time.Minute),
	}, false)
	// Cleanups run last first, so the client started first is removed after the other and removes
	// the volumes once no container mounts them.
	r.awscli = start(testcontainers.ContainerRequest{
		Image: dispatchScriptImage(t, "DISPATCH_TEST_AWS_CLI_IMAGE", AWSCLIImage), Entrypoint: idle, Mounts: mounts,
	}, true)
	r.client = start(testcontainers.ContainerRequest{Image: clientImage, Entrypoint: idle, Mounts: mounts}, false)
	r.run(t, r.client, []string{"/bin/sh", "-ec", "mkdir -p /work/bin /work/s3"}, nil)
	require.NoError(t, r.client.CopyToContainer(ctx, []byte(ca.ca), "/work/test-ca.pem", 0o644))
	return r
}

// newRig starts aws:Dispatch's rig: PostgreSQL 16 with pgvector. The server's master is
// NOSUPERUSER CREATEROLE CREATEDB, as a managed server's master is, so it cannot SET ROLE to a role
// it creates until the bootstrap's GRANT; pgvector is marked trusted, which lets that master create
// the extension, as a managed server's master may; and the two people's roles exist. The client's
// psql verifies the server through the test's CA (verifiedThroughTestCA), since the oracle's host is
// an RDS host and the bootstrap verifies it against the region's RDS roots.
func newRig(t *testing.T) *rig {
	t.Helper()
	var roles strings.Builder
	fmt.Fprintf(&roles, "CREATE ROLE %s LOGIN CREATEROLE CREATEDB NOSUPERUSER PASSWORD '%s';\n", masterRole, masterSecret)
	for _, r := range connectRoles {
		fmt.Fprintf(&roles, "CREATE ROLE %s LOGIN PASSWORD '%s';\n", r, r)
	}
	r := newRigOn(t,
		dispatchScriptImage(t, "DISPATCH_TEST_PGVECTOR_IMAGE", PgvectorImage),
		dispatchScriptImage(t, "DISPATCH_TEST_POSTGRES_CLIENT_IMAGE", PostgresClientImage),
		"echo 'trusted = true' >> /usr/share/postgresql/16/extension/vector.control", roles.String())
	r.stub(t, "psql", verifiedThroughTestCA("psql"))
	return r
}

// verifiedThroughTestCA is a stand-in for name, a client the rendered script runs, that records
// how the script asked it to verify the server (its PGSSLMODE, and a copy of the root certificate
// file PGSSLROOTCERT or the conninfo names) and then runs the real client with every argument and
// variable as the script gave them but that root file, which it points at the test's CA: the
// server is still verified, against a root the test's server chains to.
func verifiedThroughTestCA(name string) string {
	return `printf '%s\n' "$@" > /work/` + name + `-args
printf '%s' "${PGSSLMODE-}" > /work/` + name + `-sslmode
[ -n "${PGSSLROOTCERT-}" ] && cp "$PGSSLROOTCERT" /work/` + name + `-rootcert
first=1
for a do
  if [ "$first" = 1 ]; then set --; first=0; fi
  case $a in *sslrootcert=*) cp "${a##*sslrootcert=}" /work/` + name + `-rootcert; a="${a%sslrootcert=*}sslrootcert=/work/test-ca.pem" ;; esac
  set -- "$@" "$a"
done
[ -n "${PGSSLROOTCERT-}" ] && export PGSSLROOTCERT=/work/test-ca.pem
tee /work/` + name + `-stdin | /usr/local/bin/` + name + ` "$@"
`
}

// read is the file at path in c, or "" when there is none.
func (r *rig) read(t *testing.T, c testcontainers.Container, path string) string {
	t.Helper()
	_, out := r.run(t, c, []string{"/bin/sh", "-c", "cat " + shellQuote(path) + " 2>/dev/null"}, nil)
	return out
}

// run runs argv in c with env added and returns its exit code and its combined output.
func (r *rig) run(t *testing.T, c testcontainers.Container, argv []string, env map[string]string) (int, string) {
	t.Helper()
	pairs := []string{"PATH=" + imagePath}
	for k, v := range env {
		pairs = append(pairs, k+"="+v)
	}
	code, out, err := c.Exec(context.Background(), argv, tcexec.WithEnv(pairs), tcexec.Multiplexed())
	require.NoError(t, err)
	text, err := io.ReadAll(out)
	require.NoError(t, err)
	return code, string(text)
}

// script runs a rendered container's command in c exactly as ECS runs it, its entry point and its
// one command argument, with the container's rendered environment and the secrets ECS would add.
func (r *rig) script(t *testing.T, c testcontainers.Container, rendered renderedContainer, env map[string]string) (int, string) {
	t.Helper()
	require.Len(t, rendered.Command, 1, "%s's command is one script", rendered.Name)
	all := rendered.env()
	for k, v := range env {
		all[k] = v
	}
	return r.run(t, c, append(append([]string{}, rendered.EntryPoint...), rendered.Command[0]), all)
}

// stub writes an executable stand-in for a command under /work/bin.
func (r *rig) stub(t *testing.T, name, body string) {
	t.Helper()
	require.NoError(t, r.client.CopyToContainer(context.Background(), []byte("#!/bin/sh\n"+body), "/work/bin/"+name, 0o755))
}

// sql runs statements on the server as its superuser in database db and returns the output.
func (r *rig) sql(t *testing.T, db, statements string) string {
	t.Helper()
	code, out := r.run(t, r.server, []string{"psql", "-U", "postgres", "-d", db, "-v", "ON_ERROR_STOP=1", "--no-align", "--tuples-only", "-c", statements}, nil)
	require.Zero(t, code, out)
	return strings.TrimSpace(out)
}

// credentials is the rendered login, with the database host replaced by the rig's server.
type credentials struct{ username, password, url string }

func renderedCredentials(t *testing.T, children map[string]pulumitest.Registration) credentials {
	t.Helper()
	secret := children["dispatch-database-credentials-value"].Inputs["secretString"]
	if secret.IsSecret() {
		secret = secret.SecretValue().Element
	}
	require.True(t, secret.IsString(), "the database credentials hold a JSON string")
	var c struct {
		Username, Password string
		URL                string `json:"database_url"`
	}
	require.NoError(t, json.Unmarshal([]byte(secret.StringValue()), &c))
	host := regexp.MustCompile(`@[^:/]+:5432/`)
	require.Regexp(t, host, c.URL)
	url := host.ReplaceAllString(c.URL, "@pg:5432/")
	return credentials{username: c.Username, password: c.Password, url: url}
}

// bootstrapEnv is the bootstrap container's secrets for login, database db and user user, its
// host the rig's server.
func bootstrapEnv(login credentials, db, user string) map[string]string {
	return map[string]string{
		"DISPATCH_DB_HOST": "pg", "DISPATCH_MASTER_PASSWORD": masterSecret,
		"DISPATCH_DATABASE": db, "DISPATCH_DB_USERNAME": user, "DISPATCH_DB_PASSWORD": login.password,
	}
}

// connects reports whether role, with password, can run a query on database db.
func (r *rig) connects(t *testing.T, role, password, db string) (bool, string) {
	t.Helper()
	code, out := r.run(t, r.client, []string{"psql", "-h", "pg", "-U", role, "-d", db, "-tAc", "SELECT current_user"},
		map[string]string{"PGPASSWORD": password, "PGSSLMODE": "disable"})
	return code == 0 && strings.TrimSpace(out) == role, out
}

// The database bootstrap, run as rendered against PostgreSQL 16 by a master that is no
// superuser: it creates the login, the read role dispatch_reader that the login cannot create and
// Dispatch's migrations grant, and a database the login owns, installs pgvector there, keeps
// CONNECT from PUBLIC and grants it to the two people's roles, and runs again cleanly. It
// completes from the state a failed first run left (the role made, the database not), refuses a
// database another role owns without changing it, and fails naming a connect role that is gone.
func TestTheDatabaseBootstrapAsRendered(t *testing.T) {
	children := renderedDispatch(t)
	bootstrap := renderedContainerOf(t, children, "dispatch-bootstrap-task", "dispatch-database-bootstrap")
	requireRenderedImage(t, children, bootstrap, PostgresClientImage)
	login := renderedCredentials(t, children)
	r := newRig(t)
	owner := func(db string) string {
		return r.sql(t, "postgres", "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = '"+db+"'")
	}

	t.Run("a fresh server", func(t *testing.T) {
		code, out := r.script(t, r.client, bootstrap, bootstrapEnv(login, "dispatch", login.username))
		require.Zero(t, code, out)
		require.Equal(t, login.username, owner("dispatch"))
		require.Equal(t, "vector", r.sql(t, "dispatch", "SELECT extname FROM pg_extension WHERE extname = 'vector'"))
		require.Equal(t, "f", r.sql(t, "postgres", "SELECT rolcanlogin FROM pg_roles WHERE rolname = 'dispatch_reader'"),
			"the bootstrap makes the read role, which cannot log in")
		acl := r.sql(t, "postgres", "SELECT datacl::text FROM pg_database WHERE datname = 'dispatch'")
		require.NotRegexp(t, `(^|[{,])=[A-Za-z]*[cT]`, acl, "PUBLIC keeps no CONNECT or TEMPORARY")
		for _, role := range connectRoles {
			require.Regexp(t, `(^|[{,])`+role+`=c/`, acl, "%s has CONNECT alone", role)
			ok, out := r.connects(t, role, role, "dispatch")
			require.True(t, ok, out)
		}
		code, out = r.script(t, r.client, bootstrap, bootstrapEnv(login, "dispatch", login.username))
		require.Zero(t, code, "a second run: %s", out)
		code, out = r.run(t, r.client, []string{"psql", login.url, "-tAc", "SELECT current_user"}, nil)
		require.Zero(t, code, out)
		require.Equal(t, login.username, strings.TrimSpace(out), "the service's percent-encoded URL logs in with the password the bootstrap set")
		r.sql(t, "postgres", "CREATE ROLE stranger LOGIN PASSWORD 'stranger'")
		ok, out := r.connects(t, "stranger", "stranger", "dispatch")
		require.False(t, ok)
		require.Contains(t, out, `permission denied for database "dispatch"`)
	})

	t.Run("the state a failed first run left", func(t *testing.T) {
		r.sql(t, "postgres", "SET ROLE "+masterRole+"; CREATE ROLE half_done LOGIN PASSWORD 'old'")
		require.Empty(t, owner("half_done_db"))
		code, out := r.script(t, r.client, bootstrap, bootstrapEnv(login, "half_done_db", "half_done"))
		require.Zero(t, code, out)
		require.Equal(t, "half_done", owner("half_done_db"))
		ok, out := r.connects(t, "half_done", login.password, "half_done_db")
		require.True(t, ok, "the run sets the login's password over the earlier one: %s", out)
	})

	t.Run("a database another role owns", func(t *testing.T) {
		r.sql(t, "postgres", "CREATE ROLE earlier LOGIN")
		r.sql(t, "postgres", "CREATE DATABASE taken_db OWNER earlier STRATEGY file_copy")
		r.sql(t, "postgres", testdb.WithoutJIT("taken_db"))
		code, out := r.script(t, r.client, bootstrap, bootstrapEnv(login, "taken_db", "newcomer"))
		require.NotZero(t, code)
		require.Contains(t, out, "Dispatch's database is owned by another role: databaseUser cannot change once the database exists")
		require.Equal(t, "earlier", owner("taken_db"))
		require.Equal(t, "0", r.sql(t, "postgres", "SELECT count(*) FROM pg_roles WHERE rolname = 'newcomer'"), "the guard runs before anything is created")
	})

	t.Run("a connect role that is gone", func(t *testing.T) {
		r.sql(t, "postgres", "DROP OWNED BY "+connectRoles[1]+" CASCADE; DROP ROLE "+connectRoles[1])
		code, out := r.script(t, r.client, bootstrap, bootstrapEnv(login, "dispatch", login.username))
		require.NotZero(t, code)
		require.Contains(t, out, `role "`+connectRoles[1]+`" does not exist`)
	})
}

// The schema an earlier release wrote, which a later release's migrations then change in ways a
// plain drop-and-restore cannot undo, and the read of everything either leaves behind.
const (
	beforeTheHop = `
CREATE TABLE issues (id bigserial PRIMARY KEY, title text NOT NULL, embedding vector(3));
CREATE INDEX issues_title ON issues (title);
CREATE TABLE schema_migrations (version text PRIMARY KEY);
INSERT INTO schema_migrations VALUES ('0114');
INSERT INTO issues (title, embedding) VALUES ('before the dump', '[1,2,3]');
SELECT lo_from_bytea(0, 'kept');`
	theHop = `
CREATE SCHEMA audit;
CREATE TABLE audit.log (id bigserial PRIMARY KEY);
CREATE TABLE comments (id bigserial PRIMARY KEY, issue_id bigint NOT NULL REFERENCES issues (id));
ALTER TABLE issues ADD COLUMN assignee text;
CREATE TYPE mood AS ENUM ('calm');
INSERT INTO schema_migrations VALUES ('20261105152945');
INSERT INTO issues (title) VALUES ('after the dump');
INSERT INTO comments (issue_id) VALUES (1);
SELECT lo_from_bytea(0, 'written after the dump');`
	stateQuery = `
SELECT concat_ws(' | ',
  (SELECT string_agg(schemaname || '.' || tablename, ',' ORDER BY schemaname, tablename)
     FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')),
  (SELECT string_agg(column_name, ',' ORDER BY column_name) FROM information_schema.columns
     WHERE table_schema = 'public' AND table_name = 'issues'),
  (SELECT string_agg(title || coalesce(' ' || embedding::text, ''), ',' ORDER BY id) FROM issues),
  (SELECT string_agg(version, ',' ORDER BY version) FROM schema_migrations),
  (SELECT string_agg(typname, ',') FROM pg_type WHERE typname = 'mood'),
  (SELECT string_agg(indexname, ',' ORDER BY indexname) FROM pg_indexes WHERE schemaname = 'public'),
  (SELECT string_agg(convert_from(lo_get(oid), 'UTF8'), ',' ORDER BY oid) FROM pg_largeobject_metadata),
  (SELECT extowner::regrole::text FROM pg_extension WHERE extname = 'vector'),
  (SELECT datacl::text FROM pg_database WHERE datname = current_database()))`
)

// dataRig is a rig whose server the rendered bootstrap prepared, and the rendered containers that
// read and write Dispatch's data.
type dataRig struct {
	*rig
	login                     credentials
	dump, upload, restore     renderedContainer
	assetSource, assetUpload  renderedContainer
	assetBucket, backupBucket string
}

func newDataRig(t *testing.T) *dataRig {
	t.Helper()
	children := renderedDispatch(t)
	d := &dataRig{
		rig:         newRig(t),
		login:       renderedCredentials(t, children),
		dump:        renderedContainerOf(t, children, "dispatch-backup-task", "dispatch-backup-dump"),
		upload:      renderedContainerOf(t, children, "dispatch-backup-task", "dispatch-backup"),
		restore:     renderedContainerOf(t, children, "dispatch-restore-task", "dispatch-restore"),
		assetSource: renderedContainerOf(t, children, "dispatch-asset-copy-task", "dispatch-asset-source"),
		assetUpload: renderedContainerOf(t, children, "dispatch-asset-copy-task", "dispatch-asset-copy"),
		assetBucket: children["dispatch-asset-store-bucket"].Inputs["bucket"].StringValue(),
	}
	requireRenderedImage(t, children, d.dump, PostgresClientImage)
	requireRenderedImage(t, children, d.restore, PostgresClientImage)
	requireRenderedImage(t, children, d.upload, AWSCLIImage)
	requireRenderedImage(t, children, d.assetUpload, AWSCLIImage)
	bootstrap := renderedContainerOf(t, children, "dispatch-bootstrap-task", "dispatch-database-bootstrap")
	code, out := d.script(t, d.client, bootstrap, bootstrapEnv(d.login, "dispatch", d.login.username))
	require.Zero(t, code, out)
	// The stand-in aws records each call's arguments and answers `s3 cp` by copying between the
	// volume and /work/s3, failing when /work/s3-fails exists; apk installs nothing.
	d.stub(t, "aws", `printf '%s\n' "$*" >> /work/aws-calls
[ -e /work/s3-fails ] && { echo "upload failed: AccessDenied" >&2; exit 1; }
case "$1 $2" in
"s3 cp")
  shift 2
  recursive=; while [ "$1" = --recursive ]; do recursive=1; shift; done
  src=$1 dst=$2
  case "$src" in s3://*) src=/work/s3/${src#s3://} ;; esac
  case "$dst" in s3://*) dst=/work/s3/${dst#s3://} ;; esac
  mkdir -p "$(dirname "$dst")"
  if [ -n "$recursive" ]; then mkdir -p "$dst" && cp -a "$src/." "$dst"; else cp "$src" "$dst"; fi ;;
esac
`)
	d.stub(t, "apk", "exit 0\n")
	return d
}

// state is everything stateQuery reads of Dispatch's database.
func (d *dataRig) state(t *testing.T) string { return d.sql(t, "dispatch", stateQuery) }

// asService runs statements as Dispatch's login.
func (d *dataRig) asService(t *testing.T, statements string) {
	t.Helper()
	code, out := d.run(t, d.client, []string{"psql", d.login.url, "-v", "ON_ERROR_STOP=1", "-c", statements}, nil)
	require.Zero(t, code, out)
}

// awsCalls are the stand-in aws's calls since the last reset, and reset clears them.
func (d *dataRig) awsCalls(t *testing.T) []string {
	t.Helper()
	_, out := d.run(t, d.client, []string{"/bin/sh", "-c", "cat /work/aws-calls 2>/dev/null; rm -f /work/aws-calls"}, nil)
	if strings.TrimSpace(out) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(out), "\n")
}

// backupDump runs the backup's dump container as rendered and leaves its dump in /work as name.
func (d *dataRig) backupDump(t *testing.T, name string) (int, string) {
	t.Helper()
	code, out := d.script(t, d.client, d.dump, map[string]string{"DATABASE_URL": d.login.url})
	if code == 0 {
		d.run(t, d.client, []string{"cp", "/dump/dispatch.dump", "/work/s3/" + name}, nil)
	}
	return code, out
}

// restoreFrom runs the restore container as rendered, its RESTORE_S3_URI naming name.
func (d *dataRig) restoreFrom(t *testing.T, name string) (int, string) {
	t.Helper()
	return d.script(t, d.client, d.restore, map[string]string{"DATABASE_URL": d.login.url, "RESTORE_S3_URI": "s3://" + name})
}

// The backup, run as rendered: the dump container dumps Dispatch's database and refuses a database
// with no issues table; the upload container uploads the dump under a timestamped key and then
// publishes its size, and refuses an empty dump, uploading and publishing nothing.
func TestTheBackupAsRendered(t *testing.T) {
	d := newDataRig(t)

	t.Run("a database with no issues table", func(t *testing.T) {
		code, out := d.backupDump(t, "empty.dump")
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing to upload a dump with no issues table")
	})

	d.asService(t, beforeTheHop)
	t.Run("a migrated database", func(t *testing.T) {
		code, out := d.backupDump(t, "nightly.dump")
		require.Zero(t, code, out)
		match := regexp.MustCompile(`dumped (\d+) bytes`).FindStringSubmatch(out)
		require.NotNil(t, match, out)
		bytes := match[1]

		d.awsCalls(t)
		code, out = d.script(t, d.awscli, d.upload, nil)
		require.Zero(t, code, out)
		env := d.upload.env()
		calls := d.awsCalls(t)
		require.Len(t, calls, 2, "one upload, then one metric")
		key := regexp.MustCompile(`^s3 cp /dump/dispatch\.dump s3://` + regexp.QuoteMeta(env["DISPATCH_BACKUP_BUCKET"]+"/"+env["DISPATCH_BACKUP_PREFIX"]) +
			`/dispatch_(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)\.dump$`).FindStringSubmatch(calls[0])
		require.NotNil(t, key, calls[0])
		stamp, err := time.Parse("2006-01-02T15:04:05", key[1])
		require.NoError(t, err)
		require.WithinDuration(t, time.Now().UTC(), stamp, 10*time.Minute, "the key is stamped with the upload's UTC time")
		require.Equal(t, "cloudwatch put-metric-data --namespace "+env["DISPATCH_BACKUP_METRIC_NAMESPACE"]+
			" --metric-name DumpBytes --unit Bytes --value "+bytes+" --dimensions Environment="+env["DISPATCH_ENV"], calls[1])
		require.Contains(t, out, "uploaded s3://"+env["DISPATCH_BACKUP_BUCKET"]+"/")
	})

	t.Run("an empty dump", func(t *testing.T) {
		d.run(t, d.client, []string{"/bin/sh", "-c", ": > /dump/dispatch.dump"}, nil)
		code, out := d.script(t, d.awscli, d.upload, nil)
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing to upload an empty dump")
		require.Empty(t, d.awsCalls(t), "nothing is uploaded or published")
	})

	t.Run("an upload that fails", func(t *testing.T) {
		d.backupDump(t, "again.dump")
		d.run(t, d.client, []string{"touch", "/work/s3-fails"}, nil)
		defer d.run(t, d.client, []string{"rm", "-f", "/work/s3-fails"}, nil)
		code, out := d.script(t, d.awscli, d.upload, nil)
		require.NotZero(t, code, out)
		calls := d.awsCalls(t)
		require.Len(t, calls, 1, "no metric follows a failed upload")
		require.True(t, strings.HasPrefix(calls[0], "s3 cp "), calls[0])
	})
}

// The restore, run as rendered: it puts a database a later release migrated back to the dump in
// one transaction, keeping the master's pgvector and the CONNECT grants; a dump it cannot read
// whole, a restore that fails after the large objects, a dump with no issues table and another
// role's session on the database each leave the database as it was.
func TestTheRestoreAsRendered(t *testing.T) {
	d := newDataRig(t)
	d.asService(t, beforeTheHop)
	dumped := d.state(t)
	code, out := d.backupDump(t, "nightly.dump")
	require.Zero(t, code, out)
	d.asService(t, theHop)
	require.Contains(t, d.state(t), "comments")

	t.Run("a dump it cannot read whole", func(t *testing.T) {
		d.run(t, d.client, []string{"/bin/sh", "-ec", `head -c "$(($(stat -c %s /work/s3/nightly.dump) - 1))" /work/s3/nightly.dump > /work/s3/cut.dump`}, nil)
		migrated := d.state(t)
		code, out := d.restoreFrom(t, "cut.dump")
		require.NotZero(t, code)
		require.Contains(t, out, "end of file")
		require.Equal(t, migrated, d.state(t))
	})

	t.Run("a restore that fails after the large objects", func(t *testing.T) {
		d.sql(t, "dispatch", "DROP INDEX issues_title; CREATE TABLE blocker (x int); CREATE INDEX issues_title ON blocker (x); ALTER TABLE blocker OWNER TO "+masterRole)
		migrated := d.state(t)
		code, out := d.restoreFrom(t, "nightly.dump")
		require.NotZero(t, code)
		require.Contains(t, out, `relation "issues_title" already exists`)
		require.Equal(t, migrated, d.state(t))
		d.sql(t, "dispatch", "DROP TABLE blocker; CREATE INDEX issues_title ON issues (title)")
	})

	t.Run("a dump with no issues table", func(t *testing.T) {
		code, out := d.run(t, d.client, []string{"pg_dump", "--format=custom", "--schema=audit", "--file=/work/s3/audit.dump", d.login.url}, nil)
		require.Zero(t, code, out)
		migrated := d.state(t)
		code, out = d.restoreFrom(t, "audit.dump")
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing restore: the dump has no issues table")
		require.Equal(t, migrated, d.state(t))
	})

	t.Run("another role's session", func(t *testing.T) {
		const held = "SELECT pg_sleep(120)"
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		done := make(chan string, 1)
		go func() {
			code, _, err := d.server.Exec(ctx, []string{"psql", "-U", "postgres", "-d", "dispatch", "-c", held})
			done <- fmt.Sprintf("exit %d, error %v", code, err)
		}()
		testwait.UntilBeforeAnswer(t, "the other role's session in pg_stat_activity", "psql", done, func() (string, bool) {
			count := d.sql(t, "dispatch", "SELECT count(*) FROM pg_stat_activity WHERE query = '"+held+"'")
			return count, count == "1"
		})
		migrated := d.state(t)
		code, out := d.restoreFrom(t, "nightly.dump")
		d.sql(t, "dispatch", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query = '"+held+"'")
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing: Dispatch database has 1 live client connection(s)")
		require.Equal(t, migrated, d.state(t))
	})

	t.Run("a later release's database", func(t *testing.T) {
		code, out := d.restoreFrom(t, "nightly.dump")
		require.Zero(t, code, out)
		require.Contains(t, out, "restored the dump's 2 tables")
		require.Equal(t, dumped, d.state(t))
		require.Contains(t, dumped, "before the dump [1,2,3]")
		require.Contains(t, dumped, "| "+masterRole+" |", "the master keeps pgvector")
	})
}

// The asset copy, run as rendered: the source container copies every file of the web app's
// assets, hidden and nested ones included, onto the shared volume, and the upload container
// copies all of it to the asset bucket with `s3 cp --recursive` (no size or time condition, so a
// file of the same size is written again), and fails when the upload fails.
func TestTheAssetCopyAsRendered(t *testing.T) {
	d := newDataRig(t)
	source := d.assetSource.Command[0]
	match := regexp.MustCompile(`^cp -a (\S+)/assets/\. /assets$`).FindStringSubmatch(source)
	require.NotNil(t, match, "the source container copies a web dist's assets: %q", source)
	webDist := match[1]
	// The source runs in Dispatch's image; its shell and cp are the client image's busybox here,
	// which /assets mounts as the task's shared volume does.
	code, out := d.run(t, d.client, []string{"/bin/sh", "-ec", "mkdir -p " + webDist + "/assets/nested /work/assets && " +
		"echo app > " + webDist + "/assets/app.js && echo map > " + webDist + "/assets/nested/app.js.map && " +
		"echo hidden > " + webDist + "/assets/.vite && ln -sfn /work/assets /assets"}, nil)
	require.Zero(t, code, out)
	code, out = d.script(t, d.client, d.assetSource, nil)
	require.Zero(t, code, out)
	_, listed := d.run(t, d.client, []string{"/bin/sh", "-c", "cd /work/assets && find . -type f | sort"}, nil)
	require.Equal(t, "./.vite\n./app.js\n./nested/app.js.map\n", listed)

	code, out = d.run(t, d.awscli, []string{"/bin/sh", "-ec", "ln -sfn /work/assets /assets"}, nil)
	require.Zero(t, code, out)
	d.awsCalls(t)
	code, out = d.script(t, d.awscli, d.assetUpload, nil)
	require.Zero(t, code, out)
	calls := d.awsCalls(t)
	require.Len(t, calls, 1)
	require.NotEmpty(t, d.assetBucket)
	require.Equal(t, "s3 cp --recursive /assets s3://"+d.assetBucket+"/assets --no-progress", calls[0])
	_, uploaded := d.run(t, d.client, []string{"/bin/sh", "-c", "cd /work/s3/" + d.assetBucket + "/assets && find . -type f | sort"}, nil)
	require.Equal(t, listed, uploaded)

	d.run(t, d.client, []string{"touch", "/work/s3-fails"}, nil)
	code, out = d.script(t, d.awscli, d.assetUpload, nil)
	require.NotZero(t, code, "a failed upload fails the copy: %s", out)
}

// brokerStubs are the stand-ins the broker-caller loop meets: aws answers `eks get-token` with
// /work/eks/<n>.json for its nth call (the last one again past the end), or fails when that file
// is absent; curl answers the TokenRequest with /work/tr/<n>.json and the status in
// /work/tr/<n>.status, and records each call's arguments.
const brokerStubs = `n=$(( $(cat /work/eks/count 2>/dev/null || echo 0) + 1 )); echo "$n" > /work/eks/count
file=/work/eks/$n.json; [ -e "$file" ] || file=$(ls /work/eks/*.json 2>/dev/null | sort -V | tail -1)
[ "$1 $2" = "eks get-token" ] || { echo "unexpected aws $*" >&2; exit 2; }
[ -e /work/eks/fail-$n ] && { echo "Unable to locate credentials" >&2; exit 255; }
cat "$file"
`

const curlStub = `n=$(( $(cat /work/tr/count 2>/dev/null || echo 0) + 1 )); echo "$n" > /work/tr/count
printf '%s\n' "$*" >> /work/tr/calls
out=; header=; prev=
for a in "$@"; do
  if [ "$prev" = -o ]; then out=$a; fi
  if [ "$prev" = -H ] && [ "${a#@}" != "$a" ]; then header=${a#@}; fi
  prev=$a
done
[ -n "$header" ] && [ "$(cat "$header")" = "Authorization: Bearer eks-bearer" ] ||
  { echo "the TokenRequest has the wrong bearer" >&2; exit 22; }
file=/work/tr/$n.json; [ -e "$file" ] || file=$(ls /work/tr/*.json | sort -V | tail -1)
cp "$file" "$out"; status=${file%.json}.status
cat "$status"
`

// The broker-caller loop, run as rendered: it mints a token with the EKS token aws gives it and
// writes it where Dispatch reads it, readable by Dispatch; a mint that fails keeps the last token
// and retries after RETRY_SECONDS, not REFRESH_SECONDS; an EKS answer whose token is null is no
// token and sends no TokenRequest; a setup step that fails (the cluster CA does not decode) is
// retried rather than ending the loop; and a TERM ends it with 0.
func TestTheBrokerCallerLoopAsRendered(t *testing.T) {
	children := renderedDispatch(t)
	loop := renderedContainerOf(t, children, "dispatch-task", "broker-caller")
	requireRenderedImage(t, children, loop, AWSCLIImage)
	r := newRig(t)
	writeFile := func(path, content string) {
		t.Helper()
		require.NoError(t, r.client.CopyToContainer(context.Background(), []byte(content), path, 0o644))
	}
	r.stub(t, "aws", brokerStubs)
	r.stub(t, "curl", curlStub)
	r.stub(t, "sleep", "printf '%s\\n' \"$1\" >&3\nIFS= read -r permit <&4\n")
	token := func(v string) string { return `{"status":{"token":` + v + `}}` }

	// Each reported sleep marks a completed attempt. Release it to run another
	// attempt, or send TERM while the loop is waiting, without waiting on a clock.
	run := func(t *testing.T, env map[string]string, rounds int, wantPause string) (string, string, string, []string) {
		t.Helper()
		all := loop.env()
		all["REFRESH_SECONDS"], all["RETRY_SECONDS"] = "60", "1"
		all["TOKEN_DIR"] = "/work/token"
		for k, v := range env {
			all[k] = v
		}
		pairs := ""
		for k, v := range all {
			pairs += k + "=" + shellQuote(v) + " "
		}
		driver := fmt.Sprintf(`set -eu
mkdir -p /work/token
chmod 0700 /work/token
mkfifo /work/sleep-called /work/sleep-release
exec 3<>/work/sleep-called 4<>/work/sleep-release
env %s %s %s &
pid=$!
trap 'if [[ -n $pid ]]; then kill -TERM "$pid" 2>/dev/null || :; fi; printf "\n" >&4; rm -f /work/sleep-called /work/sleep-release' EXIT
for ((attempt=1; attempt<=%d; attempt++)); do
  if ! IFS= read -r -t 20 pause <&3; then
    echo "broker loop did not request its sleep on attempt $attempt" >&2
    exit 1
  fi
  echo "pause=$pause"
  if [[ $attempt -eq 1 && -f /work/token/token ]]; then
    exec 5</work/token/token
    first=$(cat /work/token/token)
    echo "first-token=$first"
  fi
  if [[ $attempt -eq 2 && -n ${first-} ]]; then
    retained=$(cat <&5)
    [[ $retained == "$first" ]] || { echo "refresh overwrote the old token inode" >&2; exit 1; }
  fi
  if [[ $attempt -lt %d ]]; then printf '\n' >&4; fi
done
kill -TERM "$pid"
status=0
wait "$pid" || status=$?
pid=
echo "exit=$status"
echo "mode=$(stat -c %%a /work/token) $(stat -c %%a /work/token/token 2>/dev/null)"
echo "token=$(cat /work/token/token 2>/dev/null)"`, pairs, shellQuote(loop.EntryPoint[0]), shellQuote(loop.EntryPoint[1])+" "+shellQuote(loop.Command[0]), rounds, rounds)
		code, out := r.run(t, r.awscli, []string{"/bin/bash", "-c", driver}, nil)
		require.Zero(t, code, out)
		_, calls := r.run(t, r.client, []string{"/bin/sh", "-c", "cat /work/tr/calls 2>/dev/null; rm -rf /work/tr/calls /work/tr/count /work/eks/count"}, nil)
		var exitCode, tokenLine string
		var pauses []string
		for _, line := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(line, "token="); ok {
				tokenLine = v
			}
			if v, ok := strings.CutPrefix(line, "pause="); ok {
				pauses = append(pauses, v)
			}
			if v, ok := strings.CutPrefix(line, "exit="); ok {
				exitCode = v
			}
		}
		require.Len(t, pauses, rounds, out)
		for _, pause := range pauses {
			require.Equal(t, wantPause, pause, out)
		}
		var requests []string
		for _, c := range strings.Split(strings.TrimSpace(calls), "\n") {
			if c != "" {
				requests = append(requests, c)
			}
		}
		return out, exitCode, tokenLine, requests
	}
	ca := "Q0EgQlVORExF"

	t.Run("a mint", func(t *testing.T) {
		r.run(t, r.client, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr /work/token; mkdir -p /work/eks /work/tr"}, nil)
		writeFile("/work/eks/1.json", token(`"eks-bearer"`))
		writeFile("/work/tr/1.json", token(`"sa-token-initial"`))
		writeFile("/work/tr/1.status", "201")
		writeFile("/work/tr/2.json", token(`"sa-token-1"`))
		writeFile("/work/tr/2.status", "201")
		out, code, got, requests := run(t, map[string]string{"EKS_CLUSTER_CA_DATA": ca}, 2, "60")
		require.Equal(t, "0", code, out)
		require.Equal(t, "sa-token-1", got, out)
		require.Contains(t, out, "first-token=sa-token-initial\n")
		require.Contains(t, out, "mode=755 644", "Dispatch's user reads the token")
		require.Contains(t, out, "dispatch-broker-caller: token written")
		pattern := dispatchFilter(t, children, "broker-caller-token-written-filter")
		var counted []string
		for _, line := range strings.Split(out, "\n") {
			if cloudWatchMatches(t, pattern, line) {
				counted = append(counted, line)
			}
		}
		require.Equal(t, []string{"dispatch-broker-caller: token written", "dispatch-broker-caller: token written"}, counted)
		require.Len(t, requests, 2, "one mint for each released REFRESH_SECONDS wait: %s", out)
		require.Contains(t, requests[0], "-H @/")
		require.Contains(t, requests[0], `"audiences":["`+loop.env()["TOKEN_AUDIENCE"]+`"],"expirationSeconds":`+loop.env()["TOKEN_SECONDS"])
		require.Contains(t, requests[0], loop.env()["EKS_CLUSTER_ENDPOINT"]+"/api/v1/namespaces/"+loop.env()["TOKEN_NAMESPACE"]+
			"/serviceaccounts/"+loop.env()["TOKEN_SERVICE_ACCOUNT"]+"/token")
	})

	t.Run("a mint that fails keeps the last token", func(t *testing.T) {
		r.run(t, r.client, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr; mkdir -p /work/eks /work/tr"}, nil)
		writeFile("/work/eks/1.json", token(`"eks-bearer"`))
		writeFile("/work/tr/1.json", `{"kind":"Status","message":"forbidden"}`)
		writeFile("/work/tr/1.status", "403")
		out, code, got, requests := run(t, map[string]string{"EKS_CLUSTER_CA_DATA": ca}, 2, "1")
		require.Equal(t, "0", code, out)
		require.Equal(t, "sa-token-1", got, "the token of the earlier mint stays")
		require.Contains(t, out, "dispatch-broker-caller: the TokenRequest answered HTTP 403; retrying in 1 s")
		require.GreaterOrEqual(t, len(requests), 2, "a failure retries after RETRY_SECONDS: %s", out)
		require.NotContains(t, out, "token written")
		pattern := dispatchFilter(t, children, "broker-caller-token-written-filter")
		for _, line := range strings.Split(out, "\n") {
			require.False(t, cloudWatchMatches(t, pattern, line), "a failed attempt must not count: %s", line)
		}
	})

	t.Run("a null EKS token", func(t *testing.T) {
		r.run(t, r.client, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr; mkdir -p /work/eks /work/tr"}, nil)
		writeFile("/work/eks/1.json", token("null"))
		writeFile("/work/tr/1.json", token(`"never"`))
		writeFile("/work/tr/1.status", "201")
		out, code, got, requests := run(t, map[string]string{"EKS_CLUSTER_CA_DATA": ca}, 2, "1")
		require.Equal(t, "0", code, out)
		require.Contains(t, out, "dispatch-broker-caller: aws eks get-token returned no token; retrying in 1 s")
		require.Empty(t, requests, "no TokenRequest is sent without a token")
		require.Equal(t, "sa-token-1", got)
	})

	t.Run("a setup that fails, then recovers", func(t *testing.T) {
		r.run(t, r.client, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr; mkdir -p /work/eks /work/tr"}, nil)
		writeFile("/work/eks/1.json", token(`"eks-bearer"`))
		writeFile("/work/tr/1.json", token(`"sa-token-2"`))
		writeFile("/work/tr/1.status", "201")
		out, code, got, _ := run(t, map[string]string{"EKS_CLUSTER_CA_DATA": "not base64!"}, 2, "1")
		require.Equal(t, "0", code, out)
		require.Contains(t, out, "dispatch-broker-caller: the cluster CA did not decode; retrying in 1 s")
		require.GreaterOrEqual(t, strings.Count(out, "the cluster CA did not decode"), 2, "the loop retries rather than exit: %s", out)
		require.Equal(t, "sa-token-1", got)
		out, code, got, _ = run(t, map[string]string{"EKS_CLUSTER_CA_DATA": ca}, 1, "60")
		require.Equal(t, "0", code, out)
		require.Equal(t, "sa-token-2", got)
	})
}

// shellQuote is s as one single-quoted sh word.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Dispatch's start command, run as rendered: it writes DISPATCH_LEGION_ENVOY_CONFIG to the
// envoy.json Dispatch reads, followed by one newline, and runs nothing between that write and the
// exec of the server, so a failed write stops the start rather than starting a server without it.
func TestTheStartCommandAsRendered(t *testing.T) {
	children := renderedDispatch(t)
	start := renderedContainerOf(t, children, "dispatch-task", "dispatch")
	config := start.env()["DISPATCH_LEGION_ENVOY_CONFIG"]
	require.NotEmpty(t, config)
	r := newRig(t)
	// The server stands in for envoy-dispatch: it prints the file it was started after.
	r.run(t, r.client, []string{"/bin/sh", "-ec", "mkdir -p /usr/local/bin && printf '#!/bin/sh\\necho started; cat /home/envoy/.config/legion/envoy.json\\n' > /usr/local/bin/envoy-dispatch && chmod +x /usr/local/bin/envoy-dispatch && rm -rf /home/envoy"}, nil)
	code, out := r.script(t, r.client, start, nil)
	require.Zero(t, code, out)
	require.Equal(t, "started\n"+config+"\n", out)
	_, written := r.run(t, r.client, []string{"cat", "/home/envoy/.config/legion/envoy.json"}, nil)
	require.Equal(t, config+"\n", written)

	// A write that fails stops the start: the server is never run.
	r.run(t, r.client, []string{"/bin/sh", "-ec", "rm -rf /home/envoy && mkdir -p /home/envoy/.config/legion/envoy.json"}, nil)
	code, out = r.script(t, r.client, start, nil)
	require.NotZero(t, code)
	require.NotContains(t, out, "started")
}
