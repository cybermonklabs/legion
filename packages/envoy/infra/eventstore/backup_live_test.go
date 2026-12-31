//go:build clickhouselive

package eventstore_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const clickhouseRelease = "26.8.34.13"

const (
	backupBucket = "backups"
	backupPrefix = "events/"
)

// This test restores the backup, not Keeper's log after a crash.
const backupTestKeeperSettings = "<coordination_settings><force_sync>false</force_sync></coordination_settings>"

func TestABackupRestoresIntoANewStoreOfTwoReplicas(t *testing.T) {
	binary := os.Getenv("EVENTSTORE_CLICKHOUSE")
	wgetBinary := "wget"
	if runfile := os.Getenv("EVENTSTORE_CLICKHOUSE_RUNFILE"); runfile != "" {
		root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
		require.NotEmpty(t, root, "runfiles root for the declared ClickHouse and GNU wget")
		binary = filepath.Join(root, filepath.FromSlash(runfile))
		wget := os.Getenv("EVENTSTORE_WGET_RUNFILE")
		require.NotEmpty(t, wget, "runfile for the GNU wget the backup script calls")
		wgetBinary = filepath.Join(root, filepath.FromSlash(wget))
		t.Setenv("PATH", filepath.Dir(wgetBinary)+":"+os.Getenv("PATH"))
	}
	require.NotEmpty(t, binary, "EVENTSTORE_CLICKHOUSE names the clickhouse %s static binary", clickhouseRelease)
	version, err := exec.Command(binary, "--version").CombinedOutput()
	require.NoError(t, err, "%s", version)
	require.Contains(t, string(version), "version "+clickhouseRelease+" ", "the binary is the release the store runs")
	wget, err := exec.Command(wgetBinary, "--version").CombinedOutput()
	require.NoError(t, err, "the backup script calls GNU wget, as the server's image ships it")
	require.Contains(t, string(wget), "GNU Wget")
	fixture := &server{name: "state_migrated", url: os.Getenv("TELEMETRY_CLICKHOUSE_URL")}
	require.NotEmpty(t, fixture.url, "TELEMETRY_CLICKHOUSE_URL names the server of the clickhouse_migrated service, which restores //bazel/clickhouse:state_migrated")

	bucket := newBucket(t)
	endpoint := bucket.URL + "/" + backupBucket + "/" + backupPrefix
	signing := "<access_key_id>test</access_key_id>\n            <secret_access_key>test</secret_access_key>"
	passwords := eventstore.Passwords{Schema: "schema0", BusWriter: "connect0", Reader: "read0", DispatchReader: "dispatch0"}
	const backupPassword = "backup0"

	source := startServer(t, binary, serverFiles{
		name: "source", replica: "source-0", config: eventstore.ConfigXML(),
		backup: eventstore.BackupEndpointXML(endpoint, signing), passwords: passwords,
		backupUsers: eventstore.BackupUsersXML(backupPassword, endpoint),
		override: "<keeper_server>\n" +
			"        <log_storage_path>{data}/coordination/log</log_storage_path>\n" +
			"        <snapshot_storage_path>{data}/coordination/snapshots</snapshot_storage_path>\n" +
			"        " + backupTestKeeperSettings + "\n" +
			"    </keeper_server>",
	})
	source.exec(t, "default", "", createDatabase)
	members := []string{claimHost(t), claimHost(t), claimHost(t)}
	for i, host := range members {
		startKeeper(t, binary, i+1, host, members)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	wait := exec.CommandContext(waitCtx, eventstore.KeeperWaitCommand(members)[0], eventstore.KeeperWaitCommand(members)[1:]...)
	out, err := wait.CombinedOutput()
	require.NoError(t, err, "a member of the ensemble joins its quorum: %s", out)
	startReplica := func(i int) *server {
		name := fmt.Sprintf("replica-%d", i)
		r := startServer(t, binary, serverFiles{
			name: name, replica: name, offset: i,
			config: eventstore.EnsembleConfigXML(members), backup: eventstore.BackupEndpointXML(endpoint, signing),
			passwords: passwords, backupUsers: eventstore.BackupUsersXML(backupPassword, endpoint),
		})
		r.exec(t, "default", "", createDatabase)
		return r
	}
	writer := startReplica(1)
	// The source and destination use independent servers and Keeper logs.
	var applied []int
	var fixtureShape, freshShape map[string]string
	if !t.Run("Migrate", func(t *testing.T) {
		t.Run("Source", func(t *testing.T) {
			t.Parallel()
			require.NotEmpty(t, migrateBackupStore(t, source, passwords.Schema))
			freshShape = source.storeShape(t, telemetry.Login{User: "default"}, true)
		})
		t.Run("Destination", func(t *testing.T) {
			t.Parallel()
			applied = migrateBackupStore(t, writer, passwords.Schema)
		})
		t.Run("StateMigrated", func(t *testing.T) {
			t.Parallel()
			fixtureShape = fixture.storeShape(t, telemetrytest.Admin, false)
		})
	}) {
		t.FailNow()
	}
	t.Run("TheStateMigratedFixtureEqualsAFreshMigration", func(t *testing.T) {
		requireSameStore(t, fixtureShape, freshShape)
	})
	source.exec(t, "default", "", "SYSTEM RELOAD USERS")
	insertRows(t, source, passwords.BusWriter)
	snapshots := source.snapshots(t)
	want := source.counts(t)
	maps.Copy(want, source.snapshotRows(t, snapshots))
	require.Positive(t, want["events.bus"], "the store holds the bus's rows")
	require.Positive(t, want["events.github_rate"], "the store holds a typed table's rows")

	script := filepath.Join(t.TempDir(), eventstore.BackupScriptFile)
	require.NoError(t, os.WriteFile(script, []byte(eventstore.BackupScript()), 0o644))
	client := filepath.Join(t.TempDir(), "client.xml")
	require.NoError(t, os.WriteFile(client, []byte(eventstore.BackupClientXML(backupPassword)), 0o600))
	var names []string
	for range 3 {
		before := bucket.names()
		out, err := runBackup(t, script, source, client, endpoint, bucket.URL)
		require.NoError(t, err, "the backup script: %s", out)
		made := slices.DeleteFunc(bucket.names(), func(n string) bool { return slices.Contains(before, n) })
		require.Len(t, made, 1, "each run writes one object")
		require.Regexp(t, "^"+regexp.QuoteMeta(backupPrefix)+eventstore.BackupObjectPattern+"$", made[0])
		names = append(names, made[0])
		testwait.Pause(1100 * time.Millisecond)
	}
	require.Equal(t, names[1:], bucket.names(), "the prefix keeps the newest two backups and deletes the oldest")
	require.Equal(t, 1, bucket.deletes(), "the job deleted one object")

	for _, page := range []string{`{not valid JSON}`, `{"items": [{"name": "events/2026`, `{"items": [{"name": 7}]}`, ``} {
		bucket.setLaterPage(page)
		out, err := runBackup(t, script, source, client, endpoint, bucket.URL)
		require.Error(t, err, "a later page %q fails the run: %s", page, out)
		require.NotContains(t, out, "DELETE", "the run deletes nothing")
		require.Equal(t, 1, bucket.deletes(), "no object was deleted after a later page %q", page)
		testwait.Pause(1100 * time.Millisecond)
	}
	bucket.clearLaterPage()
	source.stop(t)

	started := time.Now()

	// A joining replica loads the final schema from Keeper rather than running every migration's DDL in lockstep.
	restorer := startReplica(0)
	restorer.exec(t, "default", "", "SYSTEM SYNC DATABASE REPLICA events")
	t.Logf("loading the schema on the second replica took %s", time.Since(started))
	const later = 5
	writer.exec(t, eventstore.BusWriterUser, passwords.BusWriter, fmt.Sprintf(
		"INSERT INTO events.bus_in (stream, subject, body) SELECT 'ENVOY_NOTIFICATIONS', 'notifications.envoy.backup_test._', concat('{\"later\":', toString(number), '}') FROM numbers(%d)", later))

	newest := endpoint + strings.TrimPrefix(names[2], backupPrefix)
	started = time.Now()
	restorer.exec(t, "default", "", eventstore.RestoreStatement(newest), "s3_allow_server_credentials_in_user_queries", "1")
	t.Logf("restoring the backup took %s", time.Since(started))
	held := maps.Clone(want)
	held["events.bus"] += later
	delete(held, "events.legion_schema_versions")
	for _, r := range []*server{restorer, writer} {
		for _, table := range strings.Fields(r.query(t, "default", "", "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE 'Replicated%'")) {
			r.exec(t, "default", "", "SYSTEM SYNC REPLICA events.`"+table+"`")
		}
		counts := r.counts(t)
		maps.Copy(counts, r.snapshotRows(t, snapshots))
		delete(counts, "events.legion_schema_versions")
		require.Equal(t, held, counts, "replica %s holds every row the store held and every row stored since", r.name)
		roles := strings.Fields(r.query(t, "default", "", "SELECT name FROM system.roles ORDER BY name"))
		require.Equal(t, []string{telemetry.RoleBusWriter, telemetry.RoleDispatchReader, telemetry.RoleReader}, roles, r.name)
		r.exec(t, "default", "", "SYSTEM RELOAD USERS")
		require.Equal(t, fmt.Sprint(len(applied)),
			r.query(t, eventstore.ReaderUser, passwords.Reader, "SELECT count() FROM events.legion_schema_versions FINAL"), r.name)
	}
}

const createDatabase = "CREATE DATABASE IF NOT EXISTS events ENGINE = Replicated('/clickhouse/databases/events', '{shard}', '{replica}')"

func migrateBackupStore(t *testing.T, s *server, password string) []int {
	t.Helper()
	started := time.Now()
	applied, err := telemetry.Migrate(t.Context(), telemetry.NewClient(s.url, telemetry.Login{User: eventstore.SchemaUser, Password: password}),
		telemetry.Unlocked)
	require.NoError(t, err)
	t.Logf("migrating %s took %s", s.name, time.Since(started))
	return applied
}

func insertRows(t *testing.T, s *server, password string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "telemetry", "testdata", "ci_lane_examples", "github_rate.json"))
	require.NoError(t, err)
	var example struct {
		Subject  string          `json:"subject"`
		Envelope json.RawMessage `json:"envelope"`
	}
	require.NoError(t, json.Unmarshal(raw, &example))
	body, err := json.Marshal(string(example.Envelope))
	require.NoError(t, err)
	subject, err := json.Marshal(example.Subject)
	require.NoError(t, err)
	s.exec(t, eventstore.BusWriterUser, password, fmt.Sprintf(
		"INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow {\"stream\": \"ENVOY_NOTIFICATIONS\", \"subject\": %s, \"body\": %s}", subject, body))
	s.exec(t, eventstore.BusWriterUser, password,
		"INSERT INTO events.bus_in (stream, subject, body) SELECT 'ENVOY_NOTIFICATIONS', 'notifications.envoy.backup_test._', concat('{\"n\":', toString(number), '}') FROM numbers(1000)")
}

func runBackup(t *testing.T, script string, s *server, client, endpoint, api string) (string, error) {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, os.Symlink(s.binary, filepath.Join(bin, "clickhouse")))
	cmd := exec.CommandContext(t.Context(), "bash", script)
	cmd.Env = append(os.Environ(),
		"PATH="+bin+":"+os.Getenv("PATH"),
		eventstore.BackupHostEnv+"=127.0.0.1",
		eventstore.BackupPortEnv+"="+fmt.Sprint(s.nativePort),
		eventstore.BackupClientConfigEnv+"="+client,
		eventstore.BackupURLEnv+"="+endpoint,
		eventstore.BackupStorageAPIEnv+"="+api+"/storage/v1",
		eventstore.BackupTokenURLEnv+"="+api+"/token",
		eventstore.BackupBucketEnv+"="+backupBucket,
		eventstore.BackupPrefixEnv+"="+backupPrefix,
		eventstore.BackupKeepEnv+"=2",
	)
	out, err := cmd.CombinedOutput()
	t.Logf("the backup script: %s", out)
	return string(out), err
}

type serverFiles struct {
	name, replica         string
	offset                int
	config, backup        string
	passwords             eventstore.Passwords
	backupUsers, override string
}

type server struct {
	name, binary, url, log string
	nativePort             int
	cmd                    *exec.Cmd
	stopped                bool
}

const baseConfig = `<clickhouse>
    <logger><level>information</level><log>{dir}/server.log</log><errorlog>{dir}/error.log</errorlog></logger>
    <path>{data}/</path>
    <tmp_path>{data}/tmp/</tmp_path>
    <user_files_path>{data}/user_files/</user_files_path>
    <format_schema_path>{data}/format_schemas/</format_schema_path>
    <users_config>users.xml</users_config>
    <default_profile>default</default_profile>
    <default_database>default</default_database>
    <mark_cache_size>67108864</mark_cache_size>
</clickhouse>
`

const baseUsers = `<clickhouse>
    <profiles><default/></profiles>
    <quotas><default/></quotas>
    <users>
        <default>
            <password></password>
            <networks><ip>::/0</ip></networks>
            <profile>default</profile>
            <quota>default</quota>
        </default>
    </users>
</clickhouse>
`

func startServer(t *testing.T, binary string, f serverFiles) *server {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	expand := strings.NewReplacer("{dir}", dir, "{data}", data).Replace
	httpPort, nativePort, interserverPort := eventstore.HTTPPort+f.offset, eventstore.NativePort+f.offset, eventstore.InterserverHTTPPort+f.offset
	files := map[string]string{
		"config.xml":                        expand(baseConfig),
		"users.xml":                         baseUsers,
		"config.d/" + eventstore.ConfigFile: f.config,
		"config.d/" + eventstore.BackupFile: f.backup,
		"config.d/zz-test.xml": expand(fmt.Sprintf("<clickhouse>\n    <listen_host replace=\"replace\">127.0.0.1</listen_host>\n"+
			"    <interserver_listen_host>127.0.0.1</interserver_listen_host>\n"+
			"    <http_port>%d</http_port>\n    <tcp_port>%d</tcp_port>\n    <interserver_http_port>%d</interserver_http_port>\n"+
			"    <path>{data}/</path>\n    %s\n</clickhouse>\n", httpPort, nativePort, interserverPort, f.override)),
		"users.d/" + eventstore.UsersFile:  eventstore.UsersXML(f.passwords),
		"users.d/" + eventstore.BackupFile: f.backupUsers,
	}
	writeFiles(t, dir, files)
	s := &server{name: f.name, binary: binary, url: fmt.Sprintf("http://127.0.0.1:%d", httpPort), nativePort: nativePort, log: filepath.Join(dir, "server.log")}
	s.cmd = exec.Command(binary, "server", "--config-file="+filepath.Join(dir, "config.xml"))
	s.cmd.Dir = dir
	s.cmd.Env = append(os.Environ(), eventstore.ReplicaEnv+"="+f.replica, eventstore.InterserverHostEnv+"=127.0.0.1")
	s.cmd.Stdout, s.cmd.Stderr = logFile(t, dir, "stdout.log"), logFile(t, dir, "stdout.log")
	require.NoError(t, s.cmd.Start())
	t.Cleanup(func() { s.stop(t) })
	testwait.UntilPolling(t, 200*time.Millisecond, "the server "+f.name+" answers /ping", func() (struct{}, bool) {
		response, err := http.Get(s.url + "/ping")
		if err != nil {
			return struct{}{}, false
		}
		response.Body.Close()
		return struct{}{}, response.StatusCode == http.StatusOK
	})
	return s
}

func startKeeper(t *testing.T, binary string, id int, host string, members []string) {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	writeFiles(t, dir, map[string]string{
		eventstore.KeeperConfigFile: eventstore.KeeperConfigXML(members),
		"conf.d/zz-test.xml": "<clickhouse>\n    <listen_host replace=\"replace\">" + host + "</listen_host>\n" +
			"    <interserver_listen_host>" + host + "</interserver_listen_host>\n    <path>" + data + "/</path>\n" +
			"    <keeper_server>\n        <log_storage_path>" + data + "/log</log_storage_path>\n" +
			"    " + backupTestKeeperSettings + "\n" +
			"        <snapshot_storage_path>" + data + "/snapshots</snapshot_storage_path>\n    </keeper_server>\n</clickhouse>\n",
	})
	cmd := exec.Command(binary, "keeper", "--config-file="+filepath.Join(dir, eventstore.KeeperConfigFile))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", eventstore.KeeperServerIDEnv, id))
	log := filepath.Join(dir, "keeper.log")
	cmd.Stdout, cmd.Stderr = logFile(t, dir, "keeper.log"), logFile(t, dir, "keeper.log")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			if text, err := os.ReadFile(log); err == nil {
				t.Logf("the Keeper server %d's log ends:\n%s", id, tail(string(text), 3000))
			}
		}
	})
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
}

var logFiles sync.Map

func logFile(t *testing.T, dir, name string) *os.File {
	t.Helper()
	path := filepath.Join(dir, name)
	if f, ok := logFiles.Load(path); ok {
		return f.(*os.File)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	logFiles.Store(path, f)
	t.Cleanup(func() { f.Close() })
	return f
}

func (s *server) stop(t *testing.T) {
	t.Helper()
	if s.stopped {
		return
	}
	s.stopped = true
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
	if t.Failed() {
		if log, err := os.ReadFile(s.log); err == nil {
			t.Logf("the server %s's log ends:\n%s", s.name, tail(string(log), 4000))
		}
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func (s *server) query(t *testing.T, user, password, statement string, settings ...string) string {
	t.Helper()
	params := url.Values{"wait_end_of_query": {"1"}}
	for i := 0; i+1 < len(settings); i += 2 {
		params.Set(settings[i], settings[i+1])
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.url+"/?"+params.Encode(), strings.NewReader(statement))
	require.NoError(t, err)
	request.Header.Set("X-ClickHouse-User", user)
	if password != "" {
		request.Header.Set("X-ClickHouse-Key", password)
	}
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	var body strings.Builder
	_, err = io.Copy(&body, response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, "%s on %s as %s: %s", statement, s.name, user, body.String())
	return strings.TrimSpace(body.String())
}

func (s *server) exec(t *testing.T, user, password, statement string, settings ...string) {
	t.Helper()
	s.query(t, user, password, statement, settings...)
}

func (s *server) counts(t *testing.T) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, table := range strings.Fields(s.query(t, "default", "", "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' ORDER BY name")) {
		var n int
		_, err := fmt.Sscan(s.query(t, "default", "", "SELECT count() FROM events.`"+table+"`"), &n)
		require.NoError(t, err)
		counts["events."+table] = n
	}
	require.NotEmpty(t, counts)
	return counts
}

func (s *server) snapshots(t *testing.T) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, table := range strings.Fields(s.query(t, "default", "", "SELECT table FROM system.columns WHERE database = 'events' AND name = 'snapshot_id' "+
		"AND table IN (SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree') ORDER BY table")) {
		ids["events."+table] = s.query(t, "default", "", "SELECT groupArray(toString(snapshot_id)) FROM (SELECT snapshot_id FROM events.`"+table+"` GROUP BY snapshot_id HAVING count() = max(snapshot_rows))")
		require.NotEqual(t, "[]", ids["events."+table], "the migration stores a first snapshot in events.%s", table)
	}
	return ids
}

func (s *server) snapshotRows(t *testing.T, ids map[string]string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for table, in := range ids {
		var n int
		_, err := fmt.Sscan(s.query(t, "default", "", "SELECT count() FROM "+table+" WHERE has("+in+", toString(snapshot_id))"), &n)
		require.NoError(t, err)
		counts[table] = n
	}
	return counts
}

var anyUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

var fixtureSyncSettings = []string{"fsync_after_insert", "fsync_part_directory"}

func (s *server) storeShape(t *testing.T, login telemetry.Login, attribute bool) map[string]string {
	t.Helper()
	started := time.Now()
	q := func(statement string) string { return s.query(t, login.User, login.Password, statement) }
	for _, view := range strings.Fields(q("SELECT view FROM system.view_refreshes WHERE database = 'events' ORDER BY view")) {
		s.exec(t, login.User, login.Password, "SYSTEM WAIT VIEW events.`"+view+"`")
	}
	shape := map[string]string{"database": q("SELECT engine FROM system.databases WHERE name = 'events'")}
	snapshotTables := strings.Fields(q("SELECT table FROM system.columns WHERE database = 'events' AND name IN ('snapshot_at', 'snapshot_id', 'snapshot_rows') GROUP BY table HAVING count() = 3 ORDER BY table"))
	require.NotEmpty(t, snapshotTables, "%s has tables of snapshots", s.name)
	for _, line := range strings.Split(q("SELECT name, engine, ifNull(total_rows, 0), replaceRegexpAll(create_table_query, '[[:space:]]+', ' ') FROM system.tables WHERE database = 'events' ORDER BY name FORMAT TSVRaw"), "\n") {
		fields := strings.SplitN(line, "\t", 4)
		require.Len(t, fields, 4, "a row of system.tables on %s: %q", s.name, line)
		name, engine, rows, create := fields[0], fields[1], fields[2], fields[3]
		shape["table "+name] = engine + "\t" + withoutSyncSettings(anyUUID.ReplaceAllString(create, "<uuid>"))
		table := "events.`" + name + "`"
		switch {
		case rows == "0":
		case name == "legion_schema_versions":
			shape["rows "+name] = sortedLines(q("SELECT * EXCEPT applied_at FROM " + table + " FINAL"))
		case slices.Contains(snapshotTables, name):
			shape["rows "+name] = snapshotContents(q("SELECT toString(snapshot_id), * EXCEPT (snapshot_at, snapshot_id) FROM " + table))
		default:
			shape["rows "+name] = sortedLines(q("SELECT * FROM " + table))
		}
	}
	for _, role := range strings.Fields(q("SELECT name FROM system.roles ORDER BY name")) {
		shape["role "+role] = q("SHOW CREATE ROLE `" + role + "`")
		shape["grants "+role] = sortedLines(q("SHOW GRANTS FOR `" + role + "`"))
	}
	type version struct {
		name string
		at   int64
	}
	var versions []version
	if attribute {
		for _, line := range strings.Split(q("SELECT version, toUnixTimestamp64Milli(applied_at) FROM events.legion_schema_versions FINAL ORDER BY applied_at, version"), "\n") {
			var v version
			_, err := fmt.Sscan(line, &v.name, &v.at)
			require.NoError(t, err, "a version row on %s: %q", s.name, line)
			versions = append(versions, v)
		}
	}
	for _, table := range snapshotTables {
		var snapshots []string
		for _, line := range strings.Split(q("SELECT toUnixTimestamp64Milli(snapshot_at), toString(snapshot_at), count() FROM events.`"+table+"` GROUP BY snapshot_id, snapshot_at ORDER BY snapshot_at"), "\n") {
			if line == "" {
				continue
			}
			var at int64
			var when string
			var rows int
			_, err := fmt.Sscan(strings.ReplaceAll(line, " ", "T"), &at, &when, &rows)
			require.NoError(t, err, "a snapshot of events.%s on %s: %q", table, s.name, line)
			during := ""
			if attribute {
				during = " after the last migration"
				if i := slices.IndexFunc(versions, func(v version) bool { return v.at >= at }); i >= 0 {
					during = " while " + versions[i].name + " applied"
				}
			}
			snapshots = append(snapshots, fmt.Sprintf("%s (%d rows)%s", when, rows, during))
		}
		t.Logf("%s holds %d snapshots in events.%s: %s", s.name, len(snapshots), table, strings.Join(snapshots, "; "))
	}
	t.Logf("reading %d items of %s took %s", len(shape), s.name, time.Since(started))
	return shape
}

func withoutSyncSettings(create string) string {
	at := strings.LastIndex(create, " SETTINGS ")
	if at < 0 {
		return create
	}
	head, tail, comment := create[:at], create[at+len(" SETTINGS "):], ""
	if i := strings.Index(tail, " COMMENT "); i >= 0 {
		tail, comment = tail[:i], tail[i:]
	}
	kept := slices.DeleteFunc(strings.Split(tail, ", "), func(setting string) bool {
		name, _, _ := strings.Cut(setting, " = ")
		return slices.Contains(fixtureSyncSettings, name)
	})
	if len(kept) == 0 {
		return head + comment
	}
	return head + " SETTINGS " + strings.Join(kept, ", ") + comment
}

func sortedLines(text string) string {
	lines := strings.Split(text, "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func snapshotContents(text string) string {
	snapshots := map[string][]string{}
	for _, line := range strings.Split(text, "\n") {
		id, row, _ := strings.Cut(line, "\t")
		snapshots[id] = append(snapshots[id], row)
	}
	var contents []string
	for _, rows := range snapshots {
		slices.Sort(rows)
		contents = append(contents, strings.Join(rows, "\n"))
	}
	slices.Sort(contents)
	return strings.Join(slices.Compact(contents), "\n--\n")
}

func requireSameStore(t *testing.T, fixture, fresh map[string]string) {
	t.Helper()
	for _, shape := range []map[string]string{fixture, fresh} {
		require.Contains(t, shape, "rows legion_schema_versions", "the shape holds the versions the migrations recorded")
		require.Contains(t, shape, "grants "+telemetry.RoleReader, "the shape holds the roles the migrations made")
	}
	keys := slices.Sorted(maps.Keys(fresh))
	for key := range fixture {
		if _, ok := fresh[key]; !ok {
			keys = append(keys, key)
		}
	}
	differ := 0
	for _, key := range keys {
		got, inFixture := fixture[key]
		want, inFresh := fresh[key]
		if inFixture && inFresh && got == want {
			continue
		}
		differ++
		t.Errorf("%s differs (in state_migrated: %t, in the fresh migration: %t):\n  //bazel/clickhouse:state_migrated: %.1000s\n  a fresh migration:                  %.1000s", key, inFixture, inFresh, got, want)
	}
	t.Logf("%d of %d items differ between //bazel/clickhouse:state_migrated and a fresh migration", differ, len(keys))
}
