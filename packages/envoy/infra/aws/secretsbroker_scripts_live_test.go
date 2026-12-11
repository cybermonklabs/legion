//go:build natslive

package aws_test

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// BrokerPostgresImage is postgres:17.11-alpine as the CI package holds it (.github/ci-images.yaml),
// at the digest aws:SecretsBroker's dump container names (requireBrokerImage holds it to it): the
// client the broker's database bootstrap and dump run in, and the PostgreSQL 17 server they talk to.
const BrokerPostgresImage = "ghcr.io/cybermonklabs/legion/ci@sha256:266d3c257594e195b309ae9d1805e54c788f1d7b375f56bf6c367aac6c917e7b"

// The broker store's master and its password, as the oracle's cluster names its master
// (brokerDatabaseMasterDefault) and RDS would inject the password from the master secret.
const (
	brokerMaster         = "agent_secrets"
	brokerMasterPassword = "master"
	brokerDatabase       = "agent_secrets"
	brokerBackupLogin    = "agent_secrets_backup"
	brokerBackupToken    = "iam-token-for-the-backup"
)

// requireBrokerImage holds the image a rendered broker container runs to the copy a test runs it
// in: the copy's digest, or the tag the dump container names with that digest (the bootstrap names
// the client image by its tag alone).
func requireBrokerImage(t *testing.T, children map[string]pulumitest.Registration, c renderedContainer, copy string) {
	t.Helper()
	_, digest, _ := strings.Cut(copy, "@")
	tag, dumpDigest, _ := strings.Cut(renderedContainerOf(t, children, "agent-secrets-backup-task", "agent-secrets-backup-dump").Image, "@")
	require.True(t, strings.HasSuffix(c.Image, "@"+digest) || (dumpDigest == digest && c.Image == tag),
		"%s runs %s, which the copy %s is not", c.Name, c.Image, copy)
}

// renderedSecretNames are the names of the secrets ECS injects into the task's container name.
func renderedSecretNames(t *testing.T, children map[string]pulumitest.Registration, task, name string) []string {
	t.Helper()
	var containers []struct {
		Name    string `json:"name"`
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	require.NoError(t, json.Unmarshal([]byte(children[task].Inputs["containerDefinitions"].StringValue()), &containers))
	for _, c := range containers {
		if c.Name == name {
			names := []string{}
			for _, s := range c.Secrets {
				names = append(names, s.Name)
			}
			return names
		}
	}
	t.Fatalf("%s has no container %s", task, name)
	return nil
}

// newBrokerRig starts aws:SecretsBroker's rig: PostgreSQL 17 in the broker's client image. The server
// holds the broker's database, owned by its master, which is NOSUPERUSER CREATEROLE CREATEDB as a
// managed server's master is, and RDS's rds_iam role, which the master may grant and does not act as.
func newBrokerRig(t *testing.T) *rig {
	t.Helper()
	r := newRigOn(t, BrokerPostgresImage, BrokerPostgresImage, "", "")
	r.sql(t, "postgres", "CREATE ROLE rds_iam NOLOGIN")
	r.sql(t, "postgres", "CREATE ROLE "+brokerMaster+" LOGIN CREATEROLE CREATEDB NOSUPERUSER PASSWORD '"+brokerMasterPassword+"'")
	r.sql(t, "postgres", "GRANT rds_iam, pg_read_all_data TO "+brokerMaster+" WITH ADMIN TRUE, INHERIT FALSE, SET FALSE")
	r.sql(t, "postgres", "CREATE DATABASE "+brokerDatabase+" OWNER "+brokerMaster+" STRATEGY file_copy")
	r.sql(t, "postgres", testdb.WithoutJIT(brokerDatabase))
	return r
}

// defaultBootstrapSQL clears the oracle's bootstrapSql, so the component renders the bootstrap
// with its own SQL, secretsbroker_bootstrap.sql.
func defaultBootstrapSQL(a *envoyaws.SecretsBrokerArgs) { a.BootstrapSql = "" }

// The database bootstrap, run as rendered with the component's own bootstrapSql
// (secretsbroker_bootstrap.sql) against PostgreSQL 17 by a master that is no superuser: it writes
// the region's RDS roots, exactly as the component holds them, to the file its conninfo names,
// connects as the master to the broker's database with sslmode=verify-full against that file alone,
// and so refuses a server whose certificate those roots do not sign. Given a root the server chains
// to, still under verify-full, it runs the SQL whole: the broker owns the database, both logins
// reach rds_iam, and a second run is clean.
func TestTheBrokerBootstrapAsRendered(t *testing.T) {
	children := renderedBroker(t, defaultBootstrapSQL)
	bootstrap := renderedContainerOf(t, children, "agent-secrets-db-bootstrap-task", "agent-secrets-db-bootstrap")
	requireBrokerImage(t, children, bootstrap, BrokerPostgresImage)
	require.Equal(t, []string{"PGPASSWORD"}, renderedSecretNames(t, children, "agent-secrets-db-bootstrap-task", "agent-secrets-db-bootstrap"),
		"the master's password reaches psql as the one variable it reads")
	bundle, err := envoyaws.RegionCABundle(secretsBrokerType, oracleRegion)
	require.NoError(t, err)
	_, heredoc, ok := strings.Cut(bootstrap.Command[0], "<<'SQL'\n")
	require.True(t, ok, "the bootstrap feeds psql a here-document")
	sql, ok := strings.CutSuffix(heredoc, "\nSQL")
	require.True(t, ok, "the here-document ends the script")
	require.True(t, strings.HasPrefix(sql, "BEGIN;") && strings.HasSuffix(sql, "COMMIT;"), "the component's own SQL is one transaction")
	require.Contains(t, sql, "GRANT rds_iam TO agent_secrets_broker, agent_secrets_backup;")
	r := newBrokerRig(t)
	env := map[string]string{"AGENT_SECRETS_DB_HOST": "pg", "PGPASSWORD": brokerMasterPassword}

	t.Run("a server the region's roots do not sign", func(t *testing.T) {
		code, out := r.script(t, r.client, bootstrap, env)
		require.NotZero(t, code, out)
		require.Contains(t, out, "certificate verify failed", out)
		require.Equal(t, bundle+"\n", r.read(t, r.client, "/tmp/rds-ca-bundle.pem"), "the bootstrap writes the region's roots alone")
		require.Equal(t, "", r.sql(t, "postgres", "SELECT rolname FROM pg_roles WHERE rolname LIKE 'agent_secrets_b%'"), "no SQL ran")
	})

	r.stub(t, "psql", verifiedThroughTestCA("psql"))
	for _, run := range []string{"the first run", "a second run"} {
		t.Run(run, func(t *testing.T) {
			code, out := r.script(t, r.client, bootstrap, env)
			require.Zero(t, code, out)
			require.Contains(t, out, "the master owns nothing in public and keeps no default privileges")
			require.Equal(t, "-v\nON_ERROR_STOP=1\nhost=pg port=5432 dbname="+brokerDatabase+" user="+brokerMaster+
				" sslmode=verify-full sslrootcert=/tmp/rds-ca-bundle.pem\n", r.read(t, r.client, "/work/psql-args"))
			require.Equal(t, bundle+"\n", r.read(t, r.client, "/work/psql-rootcert"), "the conninfo's root file holds the region's roots")
			require.Equal(t, sql+"\n", r.read(t, r.client, "/work/psql-stdin"), "psql is given the component's bootstrapSql whole")
			require.Equal(t, "agent_secrets_broker", r.sql(t, "postgres",
				"SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = '"+brokerDatabase+"'"))
			require.Equal(t, "agent_secrets_backup|t\nagent_secrets_broker|t", r.sql(t, "postgres",
				"SELECT rolname, pg_has_role(rolname, 'rds_iam', 'MEMBER') FROM pg_roles WHERE rolname LIKE 'agent_secrets_b%' ORDER BY 1"))
		})
	}
}

// The bootstrap as the oracle renders it, with the oracle's own bootstrapSql, run against
// PostgreSQL 17 by a master modelled as Aurora's: a SUPERUSER login with CREATEDB that is not the
// bootstrap superuser, a member of an rds_superuser stand-in, and of nothing that reaches the
// NOLOGIN rds_iam stand-in. A superuser's CREATE ROLE leaves it no creator membership, so the SQL's
// check that the master does not reach rds_iam passes, and the run completes twice. A master that
// is a member of rds_iam is refused, and the run leaves nothing behind.
func TestTheBrokerBootstrapWithTheOraclesSQLOnAnAuroraMaster(t *testing.T) {
	children := renderedBroker(t, nil)
	bootstrap := renderedContainerOf(t, children, "agent-secrets-db-bootstrap-task", "agent-secrets-db-bootstrap")
	oracle, _ := brokerArgsFromValues(t)
	require.Contains(t, bootstrap.Command[0], strings.TrimRight(oracle.BootstrapSql, "\n"), "the bootstrap runs the oracle's bootstrapSql")
	start := func(t *testing.T, inRdsIam bool) *rig {
		t.Helper()
		r := newRigOn(t, BrokerPostgresImage, BrokerPostgresImage, "", "")
		r.sql(t, "postgres", "CREATE ROLE rds_iam NOLOGIN")
		r.sql(t, "postgres", "CREATE ROLE rds_superuser NOLOGIN")
		r.sql(t, "postgres", "CREATE ROLE "+brokerMaster+" LOGIN SUPERUSER CREATEDB PASSWORD '"+brokerMasterPassword+"' IN ROLE rds_superuser")
		if inRdsIam {
			r.sql(t, "postgres", "GRANT rds_iam TO "+brokerMaster)
		}
		r.sql(t, "postgres", "CREATE DATABASE "+brokerDatabase+" OWNER "+brokerMaster+" STRATEGY file_copy")
		r.sql(t, "postgres", testdb.WithoutJIT(brokerDatabase))
		r.stub(t, "psql", verifiedThroughTestCA("psql"))
		return r
	}
	env := map[string]string{"AGENT_SECRETS_DB_HOST": "pg", "PGPASSWORD": brokerMasterPassword}

	t.Run("an Aurora master", func(t *testing.T) {
		r := start(t, false)
		for _, run := range []string{"first", "second"} {
			code, out := r.script(t, r.client, bootstrap, env)
			require.Zero(t, code, "the %s run: %s", run, out)
			require.Equal(t, strings.TrimRight(oracle.BootstrapSql, "\n")+"\n", r.read(t, r.client, "/work/psql-stdin"))
		}
		require.Equal(t, "agent_secrets_backup|t\nagent_secrets_broker|t", r.sql(t, "postgres",
			"SELECT rolname, pg_has_role(rolname, 'rds_iam', 'MEMBER') FROM pg_roles WHERE rolname LIKE 'agent_secrets_b%' ORDER BY 1"))
		require.Equal(t, "0", r.sql(t, "postgres", "SELECT count(*) FROM pg_auth_members WHERE member = '"+brokerMaster+"'::regrole AND roleid <> 'rds_superuser'::regrole"),
			"the master holds no membership but rds_superuser (pg_has_role answers true for any superuser)")
	})

	t.Run("a master that is a member of rds_iam", func(t *testing.T) {
		r := start(t, true)
		code, out := r.script(t, r.client, bootstrap, env)
		require.NotZero(t, code, out)
		require.Contains(t, out, "the master would reach rds_iam; refusing")
		require.Equal(t, "", r.sql(t, "postgres", "SELECT rolname FROM pg_roles WHERE rolname LIKE 'agent_secrets_b%'"),
			"the refused run leaves nothing behind")
	})
}

// brokerDataRig is a rig whose server the rendered bootstrap prepared, and the backup's three
// rendered containers: the token mint, the dump and the upload.
type brokerDataRig struct {
	*rig
	token, dump, upload renderedContainer
	bundle              string
}

func newBrokerDataRig(t *testing.T) *brokerDataRig {
	t.Helper()
	children := renderedBroker(t, defaultBootstrapSQL)
	bundle, err := envoyaws.RegionCABundle(secretsBrokerType, oracleRegion)
	require.NoError(t, err)
	d := &brokerDataRig{
		rig:    newBrokerRig(t),
		token:  renderedContainerOf(t, children, "agent-secrets-backup-task", "agent-secrets-backup-token"),
		dump:   renderedContainerOf(t, children, "agent-secrets-backup-task", "agent-secrets-backup-dump"),
		upload: renderedContainerOf(t, children, "agent-secrets-backup-task", "agent-secrets-backup"),
		bundle: bundle,
	}
	requireBrokerImage(t, children, d.dump, BrokerPostgresImage)
	_, awsDigest, _ := strings.Cut(AWSCLIImage, "@")
	require.True(t, strings.HasSuffix(d.token.Image, "@"+awsDigest), "%s runs %s", d.token.Name, d.token.Image)
	require.True(t, strings.HasSuffix(d.upload.Image, "@"+awsDigest), "%s runs %s", d.upload.Name, d.upload.Image)
	bootstrap := renderedContainerOf(t, children, "agent-secrets-db-bootstrap-task", "agent-secrets-db-bootstrap")
	d.stub(t, "psql", verifiedThroughTestCA("psql"))
	code, out := d.script(t, d.client, bootstrap, map[string]string{"AGENT_SECRETS_DB_HOST": "pg", "PGPASSWORD": brokerMasterPassword})
	require.Zero(t, code, out)
	d.run(t, d.client, []string{"rm", "/work/bin/psql"}, nil)
	// The backup's login signs in with the token the stand-in aws mints, as RDS takes its IAM token.
	d.sql(t, "postgres", "ALTER ROLE "+brokerBackupLogin+" PASSWORD '"+brokerBackupToken+"'")
	// The stand-in aws records each call's arguments; it answers `rds generate-db-auth-token` with
	// /work/token, and `s3 cp` by copying between the volume and /work/s3, failing when
	// /work/s3-fails exists.
	d.stub(t, "aws", `printf '%s\n' "$*" >> /work/aws-calls
case "$1 $2" in
"rds generate-db-auth-token") cat /work/token 2>/dev/null ;;
"s3 cp")
  [ -e /work/s3-fails ] && { echo "upload failed: AccessDenied" >&2; exit 1; }
  dst=/work/s3/${4#s3://}
  mkdir -p "$(dirname "$dst")" && cp "$3" "$dst" ;;
esac
`)
	d.setToken(t, brokerBackupToken)
	return d
}

// setToken makes the stand-in aws mint token, which may be empty.
func (d *brokerDataRig) setToken(t *testing.T, token string) {
	t.Helper()
	require.NoError(t, d.client.CopyToContainer(context.Background(), []byte(token), "/work/token", 0o644))
}

// awsCalls are the stand-in aws's calls since the last call, which clears them.
func (d *brokerDataRig) awsCalls(t *testing.T) []string {
	t.Helper()
	_, out := d.run(t, d.client, []string{"/bin/sh", "-c", "cat /work/aws-calls 2>/dev/null; rm -f /work/aws-calls"}, nil)
	if strings.TrimSpace(out) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(out), "\n")
}

// mint runs the token container as rendered, its database host the rig's server.
func (d *brokerDataRig) mint(t *testing.T) (int, string) {
	t.Helper()
	return d.script(t, d.awscli, d.token, map[string]string{"PGHOST": "pg"})
}

// dumpIt runs the dump container as rendered, its database host the rig's server, with pg_dump
// verified through the test's CA when verified is set.
func (d *brokerDataRig) dumpIt(t *testing.T, verified bool) (int, string) {
	t.Helper()
	d.run(t, d.client, []string{"/bin/sh", "-c", "rm -f /work/bin/pg_dump /work/pg_dump-*"}, nil)
	if verified {
		d.stub(t, "pg_dump", verifiedThroughTestCA("pg_dump"))
	}
	return d.script(t, d.client, d.dump, map[string]string{"PGHOST": "pg"})
}

// The backup, run as rendered: the token container mints the backup login's IAM token for the
// rendered host, port, region and user into a file only its owner reads; the dump container signs
// in with it and removes it, verifies the server under sslmode=verify-full against the region's RDS
// roots alone, refuses an empty token and a database with no audit table, and dumps the broker's
// database; the upload container uploads the dump under a timestamped key and then publishes its
// size, and refuses an empty dump, uploading and publishing nothing.
func TestTheBrokerBackupAsRendered(t *testing.T) {
	d := newBrokerDataRig(t)
	tokenEnv, dumpEnv, uploadEnv := d.token.env(), d.dump.env(), d.upload.env()
	require.Equal(t, "verify-full", dumpEnv["PGSSLMODE"])

	t.Run("the token", func(t *testing.T) {
		d.awsCalls(t)
		code, out := d.mint(t)
		require.Zero(t, code, out)
		require.Equal(t, []string{"rds generate-db-auth-token --hostname pg --port " + tokenEnv["PGPORT"] + " --region " + tokenEnv["AWS_REGION"] +
			" --username " + brokerBackupLogin}, d.awsCalls(t))
		require.Equal(t, "5432", tokenEnv["PGPORT"])
		require.Equal(t, oracleRegion, tokenEnv["AWS_REGION"])
		require.Equal(t, brokerBackupLogin, tokenEnv["PGUSER"])
		_, mode := d.run(t, d.client, []string{"stat", "-c", "%a", "/dump/pgpassword"}, nil)
		require.Equal(t, "600", strings.TrimSpace(mode), "only the token's owner reads it")
	})

	t.Run("a database with no audit table", func(t *testing.T) {
		code, out := d.mint(t)
		require.Zero(t, code, out)
		code, out = d.dumpIt(t, true)
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing to upload a dump with no audit table")
		require.Equal(t, "", d.read(t, d.client, "/dump/pgpassword"), "the token is removed")
	})

	d.sql(t, brokerDatabase, "SET ROLE agent_secrets_broker; CREATE TABLE public.audit (id bigint PRIMARY KEY, kind text NOT NULL); INSERT INTO public.audit VALUES (1, 'grant.created')")

	t.Run("a server the region's roots do not sign", func(t *testing.T) {
		code, out := d.mint(t)
		require.Zero(t, code, out)
		code, out = d.dumpIt(t, false)
		require.NotZero(t, code, out)
		require.Contains(t, out, "certificate verify failed", out)
		require.Equal(t, d.bundle+"\n", d.read(t, d.client, dumpEnv["PGSSLROOTCERT"]), "the dump writes the region's roots alone")
		require.Equal(t, "", d.read(t, d.client, "/dump/pgpassword"), "the token is removed")
	})

	t.Run("an empty token", func(t *testing.T) {
		d.setToken(t, "")
		defer d.setToken(t, brokerBackupToken)
		code, out := d.mint(t)
		require.Zero(t, code, out)
		code, out = d.dumpIt(t, true)
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing to dump without a database token")
		require.Equal(t, "", d.read(t, d.client, "/work/pg_dump-args"), "pg_dump never ran")
	})

	t.Run("a migrated database", func(t *testing.T) {
		code, out := d.mint(t)
		require.Zero(t, code, out)
		code, out = d.dumpIt(t, true)
		require.Zero(t, code, out)
		require.Equal(t, "verify-full", d.read(t, d.client, "/work/pg_dump-sslmode"))
		require.Equal(t, d.bundle+"\n", d.read(t, d.client, "/work/pg_dump-rootcert"), "pg_dump verifies against the region's roots")
		require.Equal(t, "", d.read(t, d.client, "/dump/pgpassword"), "the token is removed")
		match := regexp.MustCompile(`dumped (\d+) bytes`).FindStringSubmatch(out)
		require.NotNil(t, match, out)
		bytes := match[1]
		_, toc := d.run(t, d.client, []string{"pg_restore", "--list", "/dump/agent_secrets.dump"}, nil)
		require.Contains(t, toc, " TABLE DATA public audit ", "the dump holds the audit table's rows")

		d.awsCalls(t)
		code, out = d.script(t, d.awscli, d.upload, nil)
		require.Zero(t, code, out)
		calls := d.awsCalls(t)
		require.Len(t, calls, 2, "one upload, then one metric")
		key := regexp.MustCompile(`^s3 cp /dump/agent_secrets\.dump s3://` + regexp.QuoteMeta(uploadEnv["AGENT_SECRETS_BACKUP_BUCKET"]+"/"+uploadEnv["AGENT_SECRETS_BACKUP_PREFIX"]) +
			`/agent_secrets_(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)\.dump$`).FindStringSubmatch(calls[0])
		require.NotNil(t, key, calls[0])
		stamp, err := time.Parse("2006-01-02T15:04:05", key[1])
		require.NoError(t, err)
		require.WithinDuration(t, time.Now().UTC(), stamp, 10*time.Minute, "the key is stamped with the upload's UTC time")
		require.Equal(t, "cloudwatch put-metric-data --namespace "+uploadEnv["AGENT_SECRETS_BACKUP_METRIC_NAMESPACE"]+
			" --metric-name DumpBytes --unit Bytes --value "+bytes+" --dimensions Environment="+uploadEnv["AGENT_SECRETS_ENV"], calls[1])
		require.Contains(t, out, "uploaded s3://"+uploadEnv["AGENT_SECRETS_BACKUP_BUCKET"]+"/")
	})

	t.Run("an empty dump", func(t *testing.T) {
		d.run(t, d.client, []string{"/bin/sh", "-c", ": > /dump/agent_secrets.dump"}, nil)
		code, out := d.script(t, d.awscli, d.upload, nil)
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "refusing to upload an empty dump")
		require.Empty(t, d.awsCalls(t), "nothing is uploaded or published")
	})

	t.Run("an upload that fails", func(t *testing.T) {
		code, out := d.mint(t)
		require.Zero(t, code, out)
		code, out = d.dumpIt(t, true)
		require.Zero(t, code, out)
		d.awsCalls(t)
		d.run(t, d.client, []string{"touch", "/work/s3-fails"}, nil)
		defer d.run(t, d.client, []string{"rm", "-f", "/work/s3-fails"}, nil)
		code, out = d.script(t, d.awscli, d.upload, nil)
		require.NotZero(t, code, out)
		calls := d.awsCalls(t)
		require.Len(t, calls, 1, "no metric follows a failed upload")
		require.True(t, strings.HasPrefix(calls[0], "s3 cp "), calls[0])
	})
}

// The broker's start command, run as rendered. With a sign-in client secret it writes the secret ECS
// injects to the file BROKER_SIGNIN_CLIENT_SECRET_FILE names, byte for byte and readable by its owner
// alone, unsets the variable ECS injected it under, and execs the broker, which therefore sees the
// file and not the variable; a write that fails starts no broker. Without one it execs the broker
// and writes nothing.
func TestTheBrokerStartCommandAsRendered(t *testing.T) {
	children := renderedBroker(t, nil)
	start := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker")
	require.Equal(t, []string{"AGENT_SECRETS_SIGNIN_CLIENT_SECRET"}, renderedSecretNames(t, children, "agent-secrets-broker-task", "agent-secrets-broker"))
	file := start.env()["BROKER_SIGNIN_CLIENT_SECRET_FILE"]
	require.NotEmpty(t, file)
	r := newRig(t)
	// The broker stands in for envoy-broker: it prints the file's mode and contents, and whether
	// the variable ECS injected the secret under reached it.
	r.run(t, r.client, []string{"/bin/sh", "-ec", `mkdir -p /usr/local/bin && cat > /usr/local/bin/envoy-broker <<'EOF'
#!/bin/sh
echo started
if [ -e "$BROKER_SIGNIN_CLIENT_SECRET_FILE" ]; then stat -c %a "$BROKER_SIGNIN_CLIENT_SECRET_FILE"; cat "$BROKER_SIGNIN_CLIENT_SECRET_FILE"; echo; fi
echo "injected=${AGENT_SECRETS_SIGNIN_CLIENT_SECRET-unset}"
EOF
chmod +x /usr/local/bin/envoy-broker && rm -rf /home/envoy && mkdir -p /home/envoy`}, nil)
	secret := "s3cr3t 'quoted' \"double\" $NOT_EXPANDED \\n%s"

	t.Run("with a sign-in client secret", func(t *testing.T) {
		code, out := r.script(t, r.client, start, map[string]string{"AGENT_SECRETS_SIGNIN_CLIENT_SECRET": secret})
		require.Zero(t, code, out)
		require.Equal(t, "started\n600\n"+secret+"\ninjected=unset\n", out)
		require.Equal(t, secret, r.read(t, r.client, file), "the file holds the secret and nothing more")
	})

	t.Run("a write that fails", func(t *testing.T) {
		r.run(t, r.client, []string{"/bin/sh", "-ec", "rm -rf " + file + " && mkdir -p " + file}, nil)
		defer r.run(t, r.client, []string{"rm", "-rf", file}, nil)
		code, out := r.script(t, r.client, start, map[string]string{"AGENT_SECRETS_SIGNIN_CLIENT_SECRET": secret})
		require.NotZero(t, code)
		require.NotContains(t, out, "started")
	})

	t.Run("without a sign-in client secret", func(t *testing.T) {
		plain := renderedBroker(t, func(a *envoyaws.SecretsBrokerArgs) {
			a.SignInClientId, a.SignInClientSecretArn, a.SignInDomain = "", nil, ""
		})
		start := renderedContainerOf(t, plain, "agent-secrets-broker-task", "agent-secrets-broker")
		require.Empty(t, renderedSecretNames(t, plain, "agent-secrets-broker-task", "agent-secrets-broker"))
		code, out := r.script(t, r.client, start, nil)
		require.Zero(t, code, out)
		require.Equal(t, "started\ninjected=unset\n", out)
		require.Equal(t, "", r.read(t, r.client, file), "nothing is written")
	})
}
