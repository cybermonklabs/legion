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
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const PostgresClientImage = "postgres:17.12-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325"

const AWSCLIImage = "ghcr.io/cybermonklabs/legion/ci@sha256:bdb0dd07c54dfc7fe6526387dcf23eaab269875a20d647ae4de8196ea04d6bd4"

// A managed server's master is not a superuser; trusted pgvector lets it install the extension.
// The two connectRoles stand in for the people's logins.
const (
	masterRole   = "exampledb"
	masterSecret = "master"
)

var connectRoles = []string{"exampledb_admin_iam", "exampledb_readonly"}

var loadsPgTextsearch = []string{"shared_preload_libraries=pg_textsearch", "pg_textsearch.compress_segments=off"}

// requireRenderedImage checks the digest, including when the bootstrap and restore name
// only the tag whose digest the backup's dump container pins.
func requireRenderedImage(t *testing.T, children map[string]pulumitest.Registration, c renderedContainer, copy string) {
	t.Helper()
	_, digest, _ := strings.Cut(copy, "@")
	tag, dumpDigest, _ := strings.Cut(renderedContainerOf(t, children, "dispatch-backup-task", "dispatch-backup-dump").Image, "@")
	require.True(t, strings.HasSuffix(c.Image, "@"+digest) || (dumpDigest == digest && c.Image == tag),
		"%s runs %s, which does not match %s", c.Name, c.Image, copy)
}

type rig struct {
	root, bin, server, port string
	bash, busybox           string
	paths                   *strings.Replacer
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

func newScriptRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{
		root: t.TempDir(), bin: os.Getenv("PGBIN"),
		bash: os.Getenv("DISPATCH_TEST_BASH"), busybox: os.Getenv("DISPATCH_TEST_BUSYBOX"),
	}
	require.Regexp(t, `^[/a-zA-Z0-9._-]+$`, r.root, "test directory paths are embedded in shell source")
	require.True(t, filepath.IsAbs(r.bash), "DISPATCH_TEST_BASH must name the pinned executable")
	require.True(t, filepath.IsAbs(r.busybox), "DISPATCH_TEST_BUSYBOX must name the pinned executable")
	r.paths = strings.NewReplacer(
		"/work/", r.root+"/work/",
		"/dump", r.root+"/dump",
		"/tmp/dispatch.", r.root+"/tmp/dispatch.",
		"/tmp/rds-ca-bundle.pem", r.root+"/tmp/rds-ca-bundle.pem",
		"/home/envoy", r.root+"/home/envoy",
		"/usr/local/bin/envoy-dispatch", r.root+"/usr/local/bin/envoy-dispatch",
		"/srv/dispatch-web", r.root+"/srv/dispatch-web",
		" /assets", " "+r.root+"/assets",
	)
	require.NoError(t, os.Chmod(r.root, 0o700))
	for _, dir := range []string{"work/bin", "work/s3", "dump", "tmp", "usr/local/bin"} {
		require.NoError(t, os.MkdirAll(filepath.Join(r.root, dir), 0o755))
	}
	return r
}

func newRig(t *testing.T, tree string, settings ...string) *rig {
	t.Helper()
	r := newScriptRig(t)
	r.server = os.Getenv(tree)
	require.NotEmpty(t, r.bin, "PGBIN must name the pinned PostgreSQL bin directory")
	require.True(t, filepath.IsAbs(r.bin), "PGBIN must be absolute")
	require.True(t, filepath.IsAbs(r.server), "%s must name the bin directory of the pinned server", tree)
	ca := newTestCA(t)
	for path, text := range map[string]string{"work/test-ca.pem": ca.ca, "server.crt": ca.cert, "server.key": ca.key} {
		require.NoError(t, os.WriteFile(filepath.Join(r.root, path), []byte(text), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(r.root, "pgpass"), []byte("root\n"), 0o600))
	r.pg(t, "initdb", "-D", "db", "-U", "postgres", "--pwfile=pgpass", "--auth-local=trust",
		"--auth-host=scram-sha-256", "--locale=C", "-E", "UTF8", "--no-sync")
	fd, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, syscall.Close(fd)) })
	r.port = strconv.Itoa(port)
	options := "-p " + r.port + " -c listen_addresses=127.0.0.1 -c unix_socket_directories= -c fsync=off -c jit=off -c dynamic_shared_memory_type=mmap" +
		" -c ssl=on -c ssl_cert_file=../server.crt -c ssl_key_file=../server.key"
	for _, setting := range settings {
		options += " -c " + setting
	}
	r.pg(t, "pg_ctl", "-D", filepath.Join(r.root, "db"), "-l", "postgres.log", "-w", "-t", "10", "start", "-o", options)
	t.Cleanup(func() {
		r.pg(t, "pg_ctl", "-D", filepath.Join(r.root, "db"), "-w", "-t", "10", "-m", "immediate", "stop")
	})
	var roles strings.Builder
	fmt.Fprintf(&roles, "CREATE ROLE %s LOGIN CREATEROLE CREATEDB NOSUPERUSER PASSWORD '%s';\n", masterRole, masterSecret)
	for _, role := range connectRoles {
		fmt.Fprintf(&roles, "CREATE ROLE %s LOGIN PASSWORD '%s';\n", role, role)
	}
	r.sql(t, "postgres", roles.String())
	r.stub(t, "psql", verifiedThroughTestCA("psql"))
	return r
}

func (r *rig) pg(t *testing.T, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(filepath.Join(r.server, name), args...)
	cmd.Dir = r.root
	cmd.Env = []string{"PATH=" + r.server + ":/usr/bin:/bin", "LC_ALL=C", "TZ=UTC"}
	out, err := cmd.CombinedOutput()
	if err != nil && name == "pg_ctl" {
		log, _ := os.ReadFile(filepath.Join(r.root, "postgres.log"))
		t.Log(string(log))
	}
	require.NoError(t, err, "%s: %s", name, out)
	return string(out)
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
tee /work/` + name + `-stdin | "$PGBIN/` + name + `" "$@"
`
}

func (r *rig) command(ctx context.Context, argv []string, env map[string]string) *exec.Cmd {
	args := make([]string, 0, len(argv)-1)
	for _, arg := range argv[1:] {
		args = append(args, r.paths.Replace(arg))
	}
	name := argv[0]
	if name == "psql" || name == "pg_dump" {
		name = filepath.Join(r.bin, name)
	} else if name == "/bin/bash" {
		name = r.bash
	}
	path := os.Getenv("PATH")
	if r.bin != "" {
		path = r.bin + ":" + path
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = r.root
	cmd.Env = []string{
		"PATH=" + filepath.Join(r.root, "work/bin") + ":" + path,
		"TMPDIR=" + filepath.Join(r.root, "tmp"),
		"HOME=" + r.root, "LC_ALL=C", "TZ=UTC", "PGBIN=" + r.bin,
		"DISPATCH_TEST_BASH=" + r.bash,
		"PGHOST=pg", "PGHOSTADDR=127.0.0.1", "PGPORT=" + r.port, "PGPASSWORD=root",
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+r.paths.Replace(v))
	}
	return cmd
}

func (r *rig) run(t *testing.T, argv []string, env map[string]string) (int, string) {
	t.Helper()
	cmd := r.command(t.Context(), argv, env)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(out)
	}
	require.NoError(t, err)
	return 0, string(out)
}

func (r *rig) script(t *testing.T, rendered renderedContainer, env map[string]string) (int, string) {
	t.Helper()
	require.Len(t, rendered.Command, 1, "%s's command is one script", rendered.Name)
	all := rendered.env()
	for k, v := range env {
		all[k] = v
	}
	return r.run(t, append(r.scriptEntry(rendered), rendered.Command[0]), all)
}

func (r *rig) scriptEntry(rendered renderedContainer) []string {
	entry := append([]string(nil), rendered.EntryPoint...)
	if len(entry) == 0 || entry[0] != "/bin/sh" {
		return entry
	}
	switch {
	case strings.HasPrefix(rendered.Image, "postgres:"):
		return append([]string{r.busybox, "sh"}, entry[1:]...)
	case strings.HasPrefix(rendered.Image, "public.ecr.aws/aws-cli/"):
		return append([]string{r.bash, "--posix"}, entry[1:]...)
	default:
		return entry
	}
}

// stub writes an executable stand-in for a command under /work/bin.
func (r *rig) stub(t *testing.T, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(r.root, "work/bin", name), []byte("#!/bin/sh\n"+r.paths.Replace(body)), 0o755))
}

// sql runs statements on the server as its superuser in database db and returns the output.
func (r *rig) sql(t *testing.T, db, statements string) string {
	t.Helper()
	code, out := r.run(t, []string{"psql", "-X", "-U", "postgres", "-d", db, "-v", "ON_ERROR_STOP=1", "--no-align", "--tuples-only", "-c", statements}, nil)
	require.Zero(t, code, out)
	return strings.TrimSpace(out)
}

// credentials is the rendered login, with the database host replaced by the rig's server.
type credentials struct {
	username, password, url string
	secret                  map[string]string
}

func (r *rig) renderedCredentials(t *testing.T, children map[string]pulumitest.Registration) credentials {
	t.Helper()
	secret := children["dispatch-database-credentials-value"].Inputs["secretString"]
	if secret.IsSecret() {
		secret = secret.SecretValue().Element
	}
	require.True(t, secret.IsString(), "the database credentials hold a JSON string")
	var c map[string]string
	require.NoError(t, json.Unmarshal([]byte(secret.StringValue()), &c))
	host := regexp.MustCompile(`@[^:/]+:5432/`)
	require.Regexp(t, host, c["database_url"])
	for key, value := range c {
		c[key] = host.ReplaceAllString(value, "@pg:"+r.port+"/")
	}
	return credentials{username: c["username"], password: c["password"], url: c["database_url"], secret: c}
}

func (c credentials) envOf(t *testing.T, container renderedContainer) map[string]string {
	t.Helper()
	env := map[string]string{}
	for _, secret := range container.Secrets {
		arnKeyStageVersion := strings.Split(secret.ValueFrom, ":")
		require.Greater(t, len(arnKeyStageVersion), 3, secret.ValueFrom)
		key := arnKeyStageVersion[len(arnKeyStageVersion)-3]
		require.Contains(t, c.secret, key, "%s reads %s", container.Name, secret.Name)
		env[secret.Name] = c.secret[key]
	}
	return env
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
	code, out := r.run(t, []string{"psql", "-h", "pg", "-U", role, "-d", db, "-tAc", "SELECT current_user"},
		map[string]string{"PGPASSWORD": password, "PGSSLMODE": "disable"})
	return code == 0 && strings.TrimSpace(out) == role, out
}

func (r *rig) watchedPassword(t *testing.T, clients ...string) (unique, password string) {
	t.Helper()
	unique = rand.Text()
	pattern := "[" + unique[:1] + "]" + unique[1:]
	for _, client := range clients {
		r.stub(t, client, `grep -las '`+pattern+`' /proc/[0-9]*/cmdline | while read -r arguments; do
  tr '\0\n' '  ' < "$arguments"
  echo
done | sed 's/`+pattern+`[^@]*/<password>/g' | sort -u >> /work/arguments
`+verifiedThroughTestCA(client))
	}
	return unique, unique + "'\"\\@/%&= \n"
}

func (r *rig) requirePasswordInNoArguments(t *testing.T) {
	t.Helper()
	arguments, err := os.ReadFile(filepath.Join(r.root, "work/arguments"))
	require.NoError(t, err)
	require.Empty(t, string(arguments), "the arguments that held the password while a client ran")
}

// The database bootstrap, run against PostgreSQL by a master that is no
// superuser: it creates the login and a database the login owns, installs pgvector there, keeps
// CONNECT from PUBLIC and grants it to the two people's roles, and runs again cleanly. It
// completes from the state a failed first run left (the role made, the database not), refuses a
// database another role owns without changing it, and fails naming a connect role that is gone.
func TestTheDatabaseBootstrapAsRendered(t *testing.T) {
	t.Parallel()
	children := renderedDispatch(t)
	bootstrap := renderedContainerOf(t, children, "dispatch-bootstrap-task", "dispatch-database-bootstrap")
	requireRenderedImage(t, children, bootstrap, PostgresClientImage)
	r := newRig(t, "PGBIN")
	login := r.renderedCredentials(t, children)
	owner := func(db string) string {
		return r.sql(t, "postgres", "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = '"+db+"'")
	}

	t.Run("a fresh server", func(t *testing.T) {
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "dispatch", login.username))
		require.Zero(t, code, out)
		require.Equal(t, login.username, owner("dispatch"))
		require.Equal(t, "vector", r.sql(t, "dispatch", "SELECT extname FROM pg_extension WHERE extname = 'vector'"))
		require.Equal(t, "f", r.sql(t, "postgres", "SELECT rolcanlogin FROM pg_roles WHERE rolname = 'dispatch_reader'"),
			"the bootstrap makes the read role, which cannot log in")
		require.Equal(t, "public", r.sql(t, "dispatch", "SELECT extnamespace::regnamespace FROM pg_extension WHERE extname = 'vector'"))
		require.NotContains(t, out, "pg_textsearch", "the server offers it and does not load it")
		acl := r.sql(t, "postgres", "SELECT datacl::text FROM pg_database WHERE datname = 'dispatch'")
		require.NotRegexp(t, `(^|[{,])=[A-Za-z]*[cT]`, acl, "PUBLIC keeps no CONNECT or TEMPORARY")
		for _, role := range connectRoles {
			require.Regexp(t, `(^|[{,])`+role+`=c/`, acl, "%s has CONNECT alone", role)
			ok, out := r.connects(t, role, role, "dispatch")
			require.True(t, ok, out)
		}
		code, out = r.script(t, bootstrap, bootstrapEnv(login, "dispatch", login.username))
		require.Zero(t, code, "a second run: %s", out)
		code, out = r.run(t, []string{"psql", login.url, "-tAc", "SELECT current_user"}, nil)
		require.Zero(t, code, out)
		require.Equal(t, login.username, strings.TrimSpace(out), "the service's percent-encoded URL logs in with the password the bootstrap set")
		r.sql(t, "postgres", "CREATE ROLE stranger LOGIN PASSWORD 'stranger'")
		ok, out := r.connects(t, "stranger", "stranger", "dispatch")
		require.False(t, ok)
		require.Contains(t, out, `permission denied for database "dispatch"`)
	})

	t.Run("migrate and start without role creation privileges", func(t *testing.T) {
		require.Equal(t, "dispatch_app|f|f|f|f|f", r.sql(t, "postgres", `SELECT rolname, rolcanlogin, rolsuper, rolcreaterole, rolreplication, rolbypassrls FROM pg_roles WHERE rolname = 'dispatch_app'`))
		require.Equal(t, "dispatch_open|f|f|f|f|f", r.sql(t, "postgres", `SELECT rolname, rolcanlogin, rolsuper, rolcreaterole, rolreplication, rolbypassrls FROM pg_roles WHERE rolname = 'dispatch_open'`))
		require.Equal(t, "dispatch_row_limited|f|f|f|f|f", r.sql(t, "postgres", `SELECT rolname, rolcanlogin, rolsuper, rolcreaterole, rolreplication, rolbypassrls FROM pg_roles WHERE rolname = 'dispatch_row_limited'`))
		require.Equal(t, "t|f|f", r.sql(t, "postgres", `SELECT pg_has_role('`+login.username+`', 'dispatch_app', 'SET'), pg_has_role('`+login.username+`', 'dispatch_app', 'USAGE'), rolcreaterole FROM pg_roles WHERE rolname = '`+login.username+`'`))
		require.Equal(t, "t|f|f", r.sql(t, "postgres", `SELECT pg_has_role('`+login.username+`', 'dispatch_open', 'SET'), pg_has_role('`+login.username+`', 'dispatch_open', 'USAGE'), pg_has_role('dispatch_open', 'dispatch_app', 'MEMBER')`))
		code, out := r.run(t, []string{"psql", login.url, "-v", "ON_ERROR_STOP=1", "-c", "CREATE ROLE service_must_not_create_roles"}, nil)
		require.NotZero(t, code)
		require.Contains(t, out, "permission denied to create role")
		system, err := store.Open(t.Context(), strings.Replace(login.url, "@pg:", "@127.0.0.1:", 1))
		require.NoError(t, err)
		defer system.Pool.Close()
		_, err = system.Pool.Exec(t.Context(), `create table public.projects (key text primary key, visibility text not null); insert into public.projects values ('PUB', 'public'), ('PRIV', 'private');
			create table public.project_privacy_preparations (project_key text not null, revision bigint not null, state text not null);
			create table public.issues (key text not null, project_key text not null); insert into public.issues values ('PUB-1', 'PUB'), ('PRIV-1', 'PRIV')`)
		require.NoError(t, err)
		applied, err := system.MigrateVersions(t.Context(), nil, []int{20261225163000, 20261225163001, 20261225163005, 20261225163006, 20261225194950})
		require.NoError(t, err)
		require.Equal(t, []int{20261225163000, 20261225163001, 20261225163005, 20261225163006, 20261225194950}, applied)
		request, err := store.OpenRequestPool(t.Context(), system.Pool)
		require.NoError(t, err)
		var keys []string
		require.NoError(t, system.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from public.issues`).Scan(&keys))
		require.Equal(t, []string{"PRIV-1", "PUB-1"}, keys)
		require.NoError(t, request.QueryRow(store.WithViewer(t.Context(), store.Viewer{Sees: []string{"PUB"}}), `select array_agg(key order by key) from public.issues`).Scan(&keys))
		require.Equal(t, []string{"PUB-1"}, keys)
		_, err = request.Exec(store.WithViewer(t.Context(), store.Viewer{Sees: []string{"PUB"}}), `insert into public.issues values ('PRIV-2', 'PRIV')`)
		require.True(t, store.ReadSQLState(err).Is("42501"), "%v", err)
		require.ErrorIs(t, request.QueryRow(t.Context(), `select 1`).Scan(new(int)), store.ErrNoViewer)
		_, err = system.MigrateVersions(t.Context(), nil, []int{20261225163000, 20261225163001, 20261225163005, 20261225163006, 20261225194950})
		require.NoError(t, err)
	})

	t.Run("an unsafe existing request role", func(t *testing.T) {
		r.sql(t, "postgres", `ALTER ROLE dispatch_app CREATEROLE`)
		defer r.sql(t, "postgres", `ALTER ROLE dispatch_app NOCREATEROLE`)
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "unsafe_db", "unsafe_service"))
		require.NotZero(t, code)
		require.Contains(t, out, "The role dispatch_app holds SUPERUSER, CREATEROLE, REPLICATION or BYPASSRLS")
		require.Equal(t, "t", r.sql(t, "postgres", `SELECT rolcreaterole FROM pg_roles WHERE rolname = 'dispatch_app'`))
		require.Equal(t, "0", r.sql(t, "postgres", `SELECT count(*) FROM pg_roles WHERE rolname = 'unsafe_service'`))
	})

	t.Run("an unsafe existing open role", func(t *testing.T) {
		r.sql(t, "postgres", `ALTER ROLE dispatch_open BYPASSRLS`)
		defer r.sql(t, "postgres", `ALTER ROLE dispatch_open NOBYPASSRLS`)
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "unsafe_db", "unsafe_service"))
		require.NotZero(t, code)
		require.Contains(t, out, "The role dispatch_open holds SUPERUSER, CREATEROLE, REPLICATION or BYPASSRLS")
		require.Equal(t, "0", r.sql(t, "postgres", `SELECT count(*) FROM pg_roles WHERE rolname = 'unsafe_service'`))
	})

	t.Run("an unsafe request role membership", func(t *testing.T) {
		r.sql(t, "postgres", `CREATE ROLE unsafe_parent CREATEROLE; GRANT unsafe_parent TO dispatch_app WITH INHERIT FALSE, SET TRUE`)
		defer r.sql(t, "postgres", `REVOKE unsafe_parent FROM dispatch_app; DROP ROLE unsafe_parent`)
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "unsafe_db", "unsafe_service"))
		require.NotZero(t, code)
		require.Contains(t, out, "The role dispatch_app holds SUPERUSER, CREATEROLE, REPLICATION or BYPASSRLS")
		require.Equal(t, "t", r.sql(t, "postgres", `SELECT pg_has_role('dispatch_app', 'unsafe_parent', 'MEMBER')`))
		require.Equal(t, "0", r.sql(t, "postgres", `SELECT count(*) FROM pg_roles WHERE rolname = 'unsafe_service'`))
	})

	t.Run("the state a failed first run left", func(t *testing.T) {
		r.sql(t, "postgres", "SET ROLE "+masterRole+"; CREATE ROLE half_done LOGIN PASSWORD 'old'")
		require.Empty(t, owner("half_done_db"))
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "half_done_db", "half_done"))
		require.Zero(t, code, out)
		require.Equal(t, "half_done", owner("half_done_db"))
		ok, out := r.connects(t, "half_done", login.password, "half_done_db")
		require.True(t, ok, "the run sets the login's password over the earlier one: %s", out)
	})

	t.Run("a database another role owns", func(t *testing.T) {
		r.sql(t, "postgres", "CREATE ROLE earlier LOGIN")
		r.sql(t, "postgres", "CREATE DATABASE taken_db OWNER earlier STRATEGY file_copy")
		r.sql(t, "postgres", testdb.WithoutJIT("taken_db"))
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "taken_db", "newcomer"))
		require.NotZero(t, code)
		require.Contains(t, out, "Dispatch's database is owned by another role: databaseUser cannot change once the database exists")
		require.Equal(t, "earlier", owner("taken_db"))
		require.Equal(t, "0", r.sql(t, "postgres", "SELECT count(*) FROM pg_roles WHERE rolname = 'newcomer'"), "the guard runs before anything is created")
	})

	t.Run("a connect role that is gone", func(t *testing.T) {
		r.sql(t, "postgres", "DROP OWNED BY "+connectRoles[1]+" CASCADE; DROP ROLE "+connectRoles[1])
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "dispatch", login.username))
		require.NotZero(t, code)
		require.Contains(t, out, `role "`+connectRoles[1]+`" does not exist`)
	})
}

// The database bootstrap, run as rendered on an empty server and again as every update runs it,
// with a password that would end an SQL string: while psql runs, no process's arguments hold the
// password, Dispatch's login works after each run, and the second run changes no role, membership,
// owner or grant. Without the password, the task fails before a client starts.
func TestTheDatabaseBootstrapGetsNoPasswordArgumentAsRendered(t *testing.T) {
	t.Parallel()
	children := renderedDispatch(t)
	bootstrap := renderedContainerOf(t, children, "dispatch-bootstrap-task", "dispatch-database-bootstrap")
	r := newRig(t, "PGBIN")
	login := r.renderedCredentials(t, children)
	unique, password := r.watchedPassword(t, "psql")
	login.password = password
	access := func(t *testing.T) string {
		t.Helper()
		return r.sql(t, "postgres", `
SELECT concat_ws(' | ',
  (SELECT string_agg(r::text, ',' ORDER BY oid) FROM pg_roles r),
  (SELECT string_agg(m::text, ',' ORDER BY oid) FROM pg_auth_members m),
  (SELECT string_agg(concat_ws(' ', datname, datdba::regrole, datacl), ',' ORDER BY datname) FROM pg_database))`)
	}
	prepare := func(t *testing.T) {
		t.Helper()
		code, out := r.script(t, bootstrap, bootstrapEnv(login, "dispatch", login.username))
		require.False(t, strings.Contains(out, unique), "the task's output holds the password")
		require.Zero(t, code, out)
		ok, out := r.connects(t, login.username, password, "dispatch")
		require.True(t, ok, out)
	}
	empty := access(t)

	t.Run("without the password", func(t *testing.T) {
		env := bootstrapEnv(login, "dispatch", login.username)
		delete(env, "DISPATCH_DB_PASSWORD")
		code, out := r.script(t, bootstrap, env)
		require.NotZero(t, code, out)
		require.Contains(t, out, "DISPATCH_DB_PASSWORD")
		require.NoFileExists(t, filepath.Join(r.root, "work/arguments"), "no client starts")
		require.Equal(t, empty, access(t))
	})
	t.Run("an empty server", func(t *testing.T) {
		prepare(t)
		require.NotEqual(t, empty, access(t))
	})
	t.Run("a second run", func(t *testing.T) {
		prepared := access(t)
		prepare(t)
		require.Equal(t, prepared, access(t))
	})
	r.requirePasswordInNoArguments(t)
}

func TestTheBootstrapAfterAnEngineUpgrade(t *testing.T) {
	t.Parallel()
	t.Run("a server that is still PostgreSQL 16", func(t *testing.T) {
		children := renderedDispatch(t)
		r := newRig(t, "PGBIN16")
		login := r.renderedCredentials(t, children)
		code, out := r.script(t, renderedContainerOf(t, children, "dispatch-bootstrap-task", "dispatch-database-bootstrap"),
			bootstrapEnv(login, "dispatch", login.username))
		require.NotZero(t, code, out)
		require.Contains(t, out, "Dispatch needs PostgreSQL 17")
		require.Contains(t, out, "An Aurora upgrade to 17 may not have completed")
		require.Equal(t, "0", r.sql(t, "postgres", "SELECT count(*) FROM pg_roles WHERE rolname = '"+login.username+"'"),
			"the test of the version runs before anything is created")
	})

	d := newDataRig(t, "autovacuum=off")
	const olderVector = "UPDATE pg_extension SET extversion = '0.8.6' WHERE extname = 'vector'"
	vectorVersion := func(t *testing.T, db string) string {
		t.Helper()
		return d.sql(t, db, "SELECT extversion FROM pg_extension WHERE extname = 'vector'")
	}
	t.Run("an older vector, no statistics and a planted function", func(t *testing.T) {
		offered := d.sql(t, "dispatch", "SELECT default_version FROM pg_available_extensions WHERE name = 'vector'")
		d.asService(t, `
CREATE TABLE issues (id bigserial PRIMARY KEY, title text);
CREATE TABLE comments (id bigserial PRIMARY KEY, body text);
INSERT INTO issues (title) SELECT 'issue ' || n FROM generate_series(1, 100) n;
INSERT INTO comments (body) SELECT 'comment ' || n FROM generate_series(1, 100) n;
CREATE TABLE vectors (id int, body text) PARTITION BY RANGE (id);
CREATE TABLE vectors_low PARTITION OF vectors FOR VALUES FROM (0) TO (1000);
INSERT INTO vectors SELECT n, 'vector ' || n FROM generate_series(1, 100) n;
ANALYZE issues, comments, vectors;
CREATE FUNCTION public.format(text, name, name) RETURNS text LANGUAGE sql AS 'SELECT ''CREATE TABLE public.planted ()''';`)
		d.sql(t, "postgres", "CREATE FUNCTION public.format(text, text) RETURNS text LANGUAGE sql AS 'SELECT ''CREATE TABLE public.planted ()'''")
		d.sql(t, "dispatch", olderVector+"; DELETE FROM pg_statistic WHERE starelid IN ('issues'::regclass, 'comments'::regclass, 'vectors_low'::regclass)")
		code, out := d.runBootstrap(t, "dispatch")
		require.Zero(t, code, out)
		require.NotContains(t, out, "WARNING")
		require.Equal(t, offered, vectorVersion(t, "dispatch"))
		require.Equal(t, "comments,issues,vectors,vectors_low", d.sql(t, "dispatch",
			"SELECT string_agg(DISTINCT tablename::text, ',' ORDER BY tablename::text) FROM pg_stats WHERE schemaname = 'public'"))
		for _, db := range []string{"dispatch", "postgres"} {
			require.Equal(t, "t", d.sql(t, db, "SELECT to_regclass('public.planted') IS NULL"),
				"the master does not run the text of a function that another login planted in "+db)
		}
	})
	t.Run("a later run", func(t *testing.T) {
		const written = `
SELECT concat_ws(' | ',
  (SELECT string_agg(concat_ws(' ', extname, extversion, xmin), ',' ORDER BY extname) FROM pg_extension),
  (SELECT string_agg(concat_ws(' ', starelid::regclass, staattnum, xmin), ',' ORDER BY starelid, staattnum)
     FROM pg_statistic WHERE starelid IN ('issues'::regclass, 'comments'::regclass, 'vectors'::regclass, 'vectors_low'::regclass)),
  (SELECT string_agg(relname, ',' ORDER BY relname) FROM pg_class WHERE relnamespace = 'public'::regnamespace))`
		before := d.sql(t, "dispatch", written)
		code, out := d.runBootstrap(t, "dispatch")
		require.Zero(t, code, out)
		require.Equal(t, before, d.sql(t, "dispatch", written))
	})
	t.Run("a vector that another role owns", func(t *testing.T) {
		d.newDatabase(t, "shared_db")
		d.sql(t, "shared_db", "CREATE EXTENSION vector")
		d.sql(t, "shared_db", olderVector)
		code, out := d.runBootstrap(t, "shared_db")
		require.Zero(t, code, out)
		require.Contains(t, out, "must be owner of extension vector")
		require.Equal(t, "0.8.6", vectorVersion(t, "shared_db"))
	})
}

func TestTheBootstrapCreatesPgTextsearchWhereTheServerLoadsIt(t *testing.T) {
	t.Parallel()
	d := newDataRig(t, loadsPgTextsearch...)
	t.Run("a new database", func(t *testing.T) {
		require.Equal(t, "pg_textsearch public,vector public", d.sql(t, "dispatch",
			"SELECT string_agg(extname || ' ' || extnamespace::regnamespace, ',' ORDER BY extname) FROM pg_extension WHERE extname <> 'plpgsql'"))
		d.asService(t, `
CREATE TABLE notes (body text);
CREATE INDEX notes_bm25 ON notes USING bm25 (body) WITH (text_config = 'english');
INSERT INTO notes VALUES ('an apple'), ('an orchard');`)
		const nearest = "SELECT body FROM notes ORDER BY body <@> to_bm25query('orchard', 'notes_bm25') LIMIT 1"
		out := d.asService(t, "SET enable_seqscan = off; EXPLAIN "+nearest+"; "+nearest)
		require.Contains(t, out, "Index Scan using notes_bm25")
		require.Contains(t, out, "an orchard")
		require.NotContains(t, out, "an apple")
	})
	t.Run("a type in the way", func(t *testing.T) {
		d.newDatabase(t, "taken_db")
		d.sql(t, "taken_db", "SET ROLE "+d.login.username+"; CREATE TYPE public.bm25vector AS ENUM ('taken')")
		code, out := d.runBootstrap(t, "taken_db")
		require.Zero(t, code, out)
		require.Contains(t, out, `type "bm25vector" already exists`)
		require.Equal(t, "0", d.sql(t, "taken_db", "SELECT count(*) FROM pg_extension WHERE extname = 'pg_textsearch'"))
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
	bootstrap                 renderedContainer
	dump, upload, restore     renderedContainer
	assetSource, assetUpload  renderedContainer
	assetBucket, backupBucket string
}

func newDataRig(t *testing.T, settings ...string) *dataRig {
	t.Helper()
	children := renderedDispatch(t)
	r := newRig(t, "PGBIN", settings...)
	d := &dataRig{
		rig:         r,
		login:       r.renderedCredentials(t, children),
		bootstrap:   renderedContainerOf(t, children, "dispatch-bootstrap-task", "dispatch-database-bootstrap"),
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
	code, out := d.runBootstrap(t, "dispatch")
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
func (d *dataRig) asService(t *testing.T, statements string) string {
	t.Helper()
	code, out := d.run(t, []string{"psql", d.login.url, "-v", "ON_ERROR_STOP=1", "-c", statements}, nil)
	require.Zero(t, code, out)
	return out
}

func (d *dataRig) runBootstrap(t *testing.T, db string) (int, string) {
	t.Helper()
	return d.script(t, d.bootstrap, bootstrapEnv(d.login, db, d.login.username))
}

func (d *dataRig) newDatabase(t *testing.T, db string) {
	t.Helper()
	d.sql(t, "postgres", "CREATE DATABASE "+db+" OWNER "+d.login.username+" STRATEGY file_copy")
	d.sql(t, "postgres", testdb.WithoutJIT(db))
}

// awsCalls are the stand-in aws's calls since the last reset, and reset clears them.
func (d *dataRig) awsCalls(t *testing.T) []string {
	t.Helper()
	_, out := d.run(t, []string{"/bin/sh", "-c", "cat /work/aws-calls 2>/dev/null; rm -f /work/aws-calls"}, nil)
	if strings.TrimSpace(out) == "" {
		return nil
	}
	out = strings.ReplaceAll(out, d.root+"/", "/")
	return strings.Split(strings.TrimSpace(out), "\n")
}

// backupDump runs the backup's dump container as rendered and leaves its dump in /work as name.
func (d *dataRig) backupDump(t *testing.T, name string) (int, string) {
	t.Helper()
	code, out := d.script(t, d.dump, d.login.envOf(t, d.dump))
	if code == 0 {
		d.run(t, []string{"cp", "/dump/dispatch.dump", "/work/s3/" + name}, nil)
	}
	return code, out
}

// restoreFrom runs the restore container as rendered, its RESTORE_S3_URI naming name.
func (d *dataRig) restoreFrom(t *testing.T, name string) (int, string) {
	t.Helper()
	env := d.login.envOf(t, d.restore)
	env["RESTORE_S3_URI"] = "s3://" + name
	return d.script(t, d.restore, env)
}

// The backup, run as rendered: the dump container dumps Dispatch's database and refuses a database
// with no issues table; the upload container uploads the dump under a timestamped key and then
// publishes its size, and refuses an empty dump, uploading and publishing nothing.
func TestTheBackupAsRendered(t *testing.T) {
	t.Parallel()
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
		code, out = d.script(t, d.upload, nil)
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
		d.run(t, []string{"/bin/sh", "-c", ": > /dump/dispatch.dump"}, nil)
		code, out := d.script(t, d.upload, nil)
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing to upload an empty dump")
		require.Empty(t, d.awsCalls(t), "nothing is uploaded or published")
	})

	t.Run("an upload that fails", func(t *testing.T) {
		d.backupDump(t, "again.dump")
		d.run(t, []string{"touch", "/work/s3-fails"}, nil)
		defer d.run(t, []string{"rm", "-f", "/work/s3-fails"}, nil)
		code, out := d.script(t, d.upload, nil)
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
	t.Parallel()
	d := newDataRig(t)
	d.asService(t, beforeTheHop)
	dumped := d.state(t)
	code, out := d.backupDump(t, "nightly.dump")
	require.Zero(t, code, out)
	d.asService(t, theHop)
	require.Contains(t, d.state(t), "comments")

	t.Run("a dump it cannot read whole", func(t *testing.T) {
		d.run(t, []string{"/bin/sh", "-ec", `head -c "$(($(stat -c %s /work/s3/nightly.dump) - 1))" /work/s3/nightly.dump > /work/s3/cut.dump`}, nil)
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
		code, out := d.run(t, []string{"pg_dump", "--format=custom", "--schema=audit", "--file=/work/s3/audit.dump", d.login.url}, nil)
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
			out, err := d.command(ctx, []string{"psql", "-U", "postgres", "-d", "dispatch", "-c", held}, nil).CombinedOutput()
			done <- fmt.Sprintf("%v: %s", err, out)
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
		d.asService(t, `SET ROLE dispatch_app; SELECT 1`)
	})
}

// The backup and the restore, run as rendered with a password that would end a URL's userinfo:
// while each client runs, no process's arguments hold the password, which every process of its
// container could read there, and the server logs each client as Dispatch's own login, over TLS.
func TestTheDatabaseClientsGetNoPasswordArgumentAsRendered(t *testing.T) {
	t.Parallel()
	d := newDataRig(t, "log_connections=on")
	d.asService(t, beforeTheHop)
	unique, password := d.watchedPassword(t, "psql", "pg_dump")
	setPassword := d.command(t.Context(), []string{"psql", "-U", "postgres", "-d", "postgres", "--set=ON_ERROR_STOP=1"}, nil)
	setPassword.Stdin = strings.NewReader("ALTER ROLE " + d.login.username + " PASSWORD '" + strings.ReplaceAll(password, "'", "''") + "';")
	if _, err := setPassword.CombinedOutput(); err != nil {
		t.Fatal("setting the fixture password failed")
	}
	connection := regexp.MustCompile(`connection authorized: [^(\n]*[^( \n]`)
	run := func(t *testing.T, task func(*testing.T, string) (int, string), password string) (int, string, []string) {
		t.Helper()
		withPassword, err := url.Parse(d.login.url)
		require.NoError(t, err)
		withPassword.User = url.UserPassword(d.login.username, password)
		d.login.secret["password"], d.login.secret["database_url"] = password, withPassword.String()
		serverLog := filepath.Join(d.root, "postgres.log")
		before, err := os.ReadFile(serverLog)
		require.NoError(t, err)
		code, output := task(t, "credentials.dump")
		require.False(t, strings.Contains(output, unique), "the task's output holds its password")
		after, err := os.ReadFile(serverLog)
		require.NoError(t, err)
		return code, output, connection.FindAllString(string(after[len(before):]), -1)
	}
	loggedIn := func(client string) string {
		return "connection authorized: user=" + d.login.username + " database=dispatch application_name=" + client + " SSL enabled"
	}

	dumped := d.state(t)
	code, output, connections := run(t, d.backupDump, password)
	require.Zero(t, code, output)
	require.Equal(t, []string{loggedIn("pg_dump")}, connections)
	d.sql(t, "dispatch", "DELETE FROM issues")
	emptied := d.state(t)
	require.NotEqual(t, dumped, emptied)

	code, output, connections = run(t, d.restoreFrom, unique+"-wrong")
	require.NotZero(t, code)
	require.Equal(t, 1, strings.Count(output, "password authentication failed"), "a refused login ends the restore at its first client: %s", output)
	require.Empty(t, connections)
	require.Equal(t, emptied, d.state(t))

	code, output, connections = run(t, d.restoreFrom, password)
	require.Zero(t, code, output)
	require.Equal(t, []string{loggedIn("psql"), loggedIn("psql")}, connections, "the session check and the restore")
	require.Equal(t, dumped, d.state(t))

	d.requirePasswordInNoArguments(t)
}

func TestTheRestoreOfADatabaseThatHoldsPgTextsearch(t *testing.T) {
	t.Parallel()
	d := newDataRig(t, loadsPgTextsearch...)
	d.asService(t, beforeTheHop+`
CREATE INDEX issues_title_bm25 ON issues USING bm25 (title) WITH (text_config = 'english');`)
	dumped := d.state(t)
	require.Contains(t, dumped, "issues_title_bm25")
	code, out := d.backupDump(t, "nightly.dump")
	require.Zero(t, code, out)
	d.asService(t, theHop)
	require.NotEqual(t, dumped, d.state(t))

	code, out = d.restoreFrom(t, "nightly.dump")
	require.Zero(t, code, out)
	require.Equal(t, dumped, d.state(t))
	require.Equal(t, "pg_textsearch "+masterRole+",vector "+masterRole, d.sql(t, "dispatch",
		"SELECT string_agg(extname || ' ' || extowner::regrole, ',' ORDER BY extname) FROM pg_extension WHERE extname <> 'plpgsql'"))
}

// The asset copy, run as rendered: the source container copies every file of the web app's
// assets, hidden and nested ones included, onto the shared volume, and the upload container
// copies all of it to the asset bucket with `s3 cp --recursive` (no size or time condition, so a
// file of the same size is written again), and fails when the upload fails.
func TestTheAssetCopyAsRendered(t *testing.T) {
	t.Parallel()
	d := newDataRig(t)
	source := d.assetSource.Command[0]
	match := regexp.MustCompile(`^cp -a (\S+)/assets/\. /assets$`).FindStringSubmatch(source)
	require.NotNil(t, match, "the source container copies a web dist's assets: %q", source)
	webDist := match[1]
	code, out := d.run(t, []string{"/bin/sh", "-ec", "mkdir -p " + webDist + "/assets/nested /work/assets && " +
		"echo app > " + webDist + "/assets/app.js && echo map > " + webDist + "/assets/nested/app.js.map && " +
		"echo hidden > " + webDist + "/assets/.vite && ln -sfn /work/assets /assets"}, nil)
	require.Zero(t, code, out)
	code, out = d.script(t, d.assetSource, nil)
	require.Zero(t, code, out)
	_, listed := d.run(t, []string{"/bin/sh", "-c", "cd /work/assets && find . -type f | sort"}, nil)
	require.Equal(t, "./.vite\n./app.js\n./nested/app.js.map\n", listed)

	code, out = d.run(t, []string{"/bin/sh", "-ec", "ln -sfn /work/assets /assets"}, nil)
	require.Zero(t, code, out)
	d.awsCalls(t)
	code, out = d.script(t, d.assetUpload, nil)
	require.Zero(t, code, out)
	calls := d.awsCalls(t)
	require.Len(t, calls, 1)
	require.NotEmpty(t, d.assetBucket)
	require.Equal(t, "s3 cp --recursive /assets s3://"+d.assetBucket+"/assets --no-progress", calls[0])
	_, uploaded := d.run(t, []string{"/bin/sh", "-c", "cd /work/s3/" + d.assetBucket + "/assets && find . -type f | sort"}, nil)
	require.Equal(t, listed, uploaded)

	d.run(t, []string{"touch", "/work/s3-fails"}, nil)
	code, out = d.script(t, d.assetUpload, nil)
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
	t.Parallel()
	children := renderedDispatch(t)
	loop := renderedContainerOf(t, children, "dispatch-task", "broker-caller")
	requireRenderedImage(t, children, loop, AWSCLIImage)
	r := newScriptRig(t)
	writeFile := func(path, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(r.paths.Replace(path), []byte(content), 0o644))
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
		entry := r.scriptEntry(loop)
		for i, word := range entry {
			entry[i] = shellQuote(word)
			if i == 0 && word == r.bash {
				entry[i] = `"$DISPATCH_TEST_BASH"`
			}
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
echo "token=$(cat /work/token/token 2>/dev/null)"`, pairs, strings.Join(entry, " "), shellQuote(loop.Command[0]), rounds, rounds)
		code, out := r.run(t, []string{"/bin/bash", "-c", driver}, nil)
		require.Zero(t, code, out)
		_, calls := r.run(t, []string{"/bin/sh", "-c", "cat /work/tr/calls 2>/dev/null; rm -rf /work/tr/calls /work/tr/count /work/eks/count"}, nil)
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
		r.run(t, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr /work/token; mkdir -p /work/eks /work/tr"}, nil)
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
		r.run(t, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr; mkdir -p /work/eks /work/tr"}, nil)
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
		r.run(t, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr; mkdir -p /work/eks /work/tr"}, nil)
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
		r.run(t, []string{"/bin/sh", "-c", "rm -rf /work/eks /work/tr; mkdir -p /work/eks /work/tr"}, nil)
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
	t.Parallel()
	children := renderedDispatch(t)
	start := renderedContainerOf(t, children, "dispatch-task", "dispatch")
	config := start.env()["DISPATCH_LEGION_ENVOY_CONFIG"]
	require.NotEmpty(t, config)
	r := newScriptRig(t)
	// The server stands in for envoy-dispatch: it prints the file it was started after.
	r.run(t, []string{"/bin/sh", "-ec", "printf '#!/bin/sh\\necho started; cat /home/envoy/.config/legion/envoy.json\\n' > /usr/local/bin/envoy-dispatch && chmod +x /usr/local/bin/envoy-dispatch && rm -rf /home/envoy"}, nil)
	code, out := r.script(t, start, nil)
	require.Zero(t, code, out)
	require.Equal(t, "started\n"+config+"\n", out)
	_, written := r.run(t, []string{"cat", "/home/envoy/.config/legion/envoy.json"}, nil)
	require.Equal(t, config+"\n", written)

	// A write that fails stops the start: the server is never run.
	r.run(t, []string{"/bin/sh", "-ec", "rm -rf /home/envoy && mkdir -p /home/envoy/.config/legion/envoy.json"}, nil)
	code, out = r.script(t, start, nil)
	require.NotZero(t, code)
	require.NotContains(t, out, "started")
}
