//go:build clickhouselive

package eventstore_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest/storeshape"
	"github.com/sjawhar/envoy/internal/testwait"
)

const clickhouseRelease = "26.8.34.13"

const (
	backupBucket = "backups"
	backupPrefix = "events/"
)

// This test restores the backup, not Keeper's log after a crash.
const backupTestKeeperSettings = "<coordination_settings><force_sync>false</force_sync><min_time_between_fsyncs_ms>0</min_time_between_fsyncs_ms></coordination_settings>"

func TestABackupRestoresIntoANewStoreOfTwoReplicas(t *testing.T) {
	binary := os.Getenv("EVENTSTORE_CLICKHOUSE")
	wgetBinary := "wget"
	fixture := os.Getenv("EVENTSTORE_STATE")
	if runfile := os.Getenv("EVENTSTORE_CLICKHOUSE_RUNFILE"); runfile != "" {
		root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
		require.NotEmpty(t, root, "runfiles root for the declared ClickHouse and GNU wget")
		binary = filepath.Join(root, filepath.FromSlash(runfile))
		wget := os.Getenv("EVENTSTORE_WGET_RUNFILE")
		require.NotEmpty(t, wget, "runfile for the GNU wget the backup script calls")
		wgetBinary = filepath.Join(root, filepath.FromSlash(wget))
		t.Setenv("PATH", filepath.Dir(wgetBinary)+":"+os.Getenv("PATH"))
		state := os.Getenv("EVENTSTORE_STATE_RUNFILE")
		require.NotEmpty(t, state, "runfile for //bazel/clickhouse:state_migrated, the store both stores start from")
		fixture = filepath.Join(root, filepath.FromSlash(state))
	}
	require.NotEmpty(t, binary, "EVENTSTORE_CLICKHOUSE names the clickhouse %s static binary", clickhouseRelease)
	require.NotEmpty(t, fixture, "EVENTSTORE_STATE names the directory //bazel/clickhouse:state_migrated built")
	version, err := exec.Command(binary, "--version").CombinedOutput()
	require.NoError(t, err, "%s", version)
	require.Contains(t, string(version), "version "+clickhouseRelease+" ", "the binary is the release the store runs")
	wget, err := exec.Command(wgetBinary, "--version").CombinedOutput()
	require.NoError(t, err, "the backup script calls GNU wget, as the server's image ships it")
	require.Contains(t, string(wget), "GNU Wget")
	fixture, err = filepath.EvalSymlinks(fixture)
	require.NoError(t, err)
	migrations, err := telemetry.EmbeddedSchema()
	require.NoError(t, err)
	require.NotEmpty(t, migrations)
	recorded, err := os.ReadFile(filepath.Join(fixture, storeshape.FreshFile))
	require.NoError(t, err, "//bazel/clickhouse:state_migrated records the shape of a fresh migration")
	var fresh map[string]string
	require.NoError(t, json.Unmarshal(recorded, &fresh))

	bucket := newBucket(t)
	endpoint := bucket.URL + "/" + backupBucket + "/" + backupPrefix
	signing := "<access_key_id>test</access_key_id>\n            <secret_access_key>test</secret_access_key>"
	passwords := eventstore.Passwords{Schema: "schema0", BusWriter: "connect0", Reader: "read0", DispatchReader: "dispatch0"}
	const backupPassword = "backup0"
	fixtureBackups := "<backups><allowed_path>" + fixture + "/</allowed_path></backups>"

	t.Logf("DIAG cgroup cpu.max %s; NumCPU %d; %s; %s", diagRead("/sys/fs/cgroup/cpu.max"), runtime.NumCPU(), diagFS(t.TempDir()), diagFS(fixture))
	diagStart := diagTake()
	starting := time.Now()
	source := startServer(t, binary, serverFiles{
		name: "source", replica: "source-0", config: eventstore.ConfigXML(),
		backup: eventstore.BackupEndpointXML(endpoint, signing), passwords: passwords,
		backupUsers: eventstore.BackupUsersXML(backupPassword, endpoint),
		override: "<keeper_server>\n" +
			"        <log_storage_path>{data}/coordination/log</log_storage_path>\n" +
			"        <snapshot_storage_path>{data}/coordination/snapshots</snapshot_storage_path>\n" +
			"        " + backupTestKeeperSettings + "\n" +
			"    </keeper_server>\n    " + fixtureBackups,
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
	startReplica := func(i int, override string) *server {
		name := fmt.Sprintf("replica-%d", i)
		r := startServer(t, binary, serverFiles{
			name: name, replica: name, offset: i,
			config: eventstore.EnsembleConfigXML(members), backup: eventstore.BackupEndpointXML(endpoint, signing),
			passwords: passwords, backupUsers: eventstore.BackupUsersXML(backupPassword, endpoint), override: override,
		})
		r.exec(t, "default", "", createDatabase)
		return r
	}
	writer := startReplica(1, fixtureBackups)
	t.Logf("starting the source, three Keepers and the destination took %s", time.Since(starting))
	diagKeepers := append([]string{"127.0.0.1"}, members...)
	diagStarted := diagTake(source, writer)
	diagReport(t, "start", diagStart, diagStarted)
	diagKeepersReset(diagKeepers)
	// The source and destination use independent servers and Keeper logs.
	if !t.Run("Migrate", func(t *testing.T) {
		t.Run("Source", func(t *testing.T) {
			t.Parallel()
			restoreFixture(t, source, fixture)
			require.Empty(t, migrateBackupStore(t, source, passwords.Schema), "the source holds every migration of this build")
			requireFreshShape(t, source, fresh)
		})
		t.Run("Destination", func(t *testing.T) {
			t.Parallel()
			restoreFixture(t, writer, fixture)
			require.Empty(t, migrateBackupStore(t, writer, passwords.Schema), "the destination holds every migration of this build")
			requireFreshShape(t, writer, fresh)
		})
	}) {
		t.FailNow()
	}
	diagReport(t, "migrate", diagStarted, diagTake(source, writer))
	diagKeepersReport(t, "migrate", diagKeepers)
	diagRestores(t, source)
	diagRestores(t, writer)
	reading := time.Now()
	sourceTables, writerTables := tableUUIDs(t, source), tableUUIDs(t, writer)
	require.Equal(t, slices.Sorted(maps.Keys(sourceTables)), slices.Sorted(maps.Keys(writerTables)), "the source and the destination hold the same tables")
	for name, id := range sourceTables {
		require.NotEqual(t, id, writerTables[name], "the destination's table %s has an identity of its own, as the source's has", name)
	}
	source.exec(t, "default", "", "SYSTEM RELOAD USERS")
	insertRows(t, source, passwords.BusWriter)
	snapshots := source.snapshots(t)
	want := source.counts(t)
	maps.Copy(want, source.snapshotRows(t, snapshots))
	require.Positive(t, want["events.bus"], "the store holds the bus's rows")
	require.Positive(t, want["events.github_rate"], "the store holds a typed table's rows")
	t.Logf("comparing the stores' tables and storing and reading the source's rows took %s", time.Since(reading))

	script := filepath.Join(t.TempDir(), eventstore.BackupScriptFile)
	require.NoError(t, os.WriteFile(script, []byte(eventstore.BackupScript()), 0o644))
	client := filepath.Join(t.TempDir(), "client.xml")
	require.NoError(t, os.WriteFile(client, []byte(eventstore.BackupClientXML(backupPassword)), 0o600))
	diagBackups := diagTake(source, writer)
	backingUp := time.Now()
	var names []string
	for range 3 {
		if len(names) != 0 {
			afterTheSecondOf(t, names[len(names)-1])
		}
		before := bucket.names()
		out, err := runBackup(t, script, source, client, endpoint, bucket.URL)
		require.NoError(t, err, "the backup script: %s", out)
		made := slices.DeleteFunc(bucket.names(), func(n string) bool { return slices.Contains(before, n) })
		require.Len(t, made, 1, "each run writes one object")
		require.Regexp(t, "^"+regexp.QuoteMeta(backupPrefix)+eventstore.BackupObjectPattern+"$", made[0])
		names = append(names, made[0])
	}
	require.Equal(t, names[1:], bucket.names(), "the prefix keeps the newest two backups and deletes the oldest")
	require.Equal(t, 1, bucket.deletes(), "the job deleted one object")

	last := names[len(names)-1]
	for _, page := range []string{`{not valid JSON}`, `{"items": [{"name": "events/2026`, `{"items": [{"name": 7}]}`, ``} {
		afterTheSecondOf(t, last)
		bucket.setLaterPage(page)
		before := bucket.names()
		out, err := runBackup(t, script, source, client, endpoint, bucket.URL)
		require.Error(t, err, "a later page %q fails the run: %s", page, out)
		require.NotContains(t, out, "DELETE", "the run deletes nothing")
		require.Equal(t, 1, bucket.deletes(), "no object was deleted after a later page %q", page)
		made := slices.DeleteFunc(bucket.names(), func(n string) bool { return slices.Contains(before, n) })
		require.Len(t, made, 1, "the run wrote its backup before it read the listing: %s", out)
		last = made[0]
	}
	bucket.clearLaterPage()
	t.Logf("the seven runs of the backup script took %s", time.Since(backingUp))
	diagReport(t, "backups", diagBackups, diagTake(source, writer))
	source.stop(t)

	diagSchema := diagTake(writer)
	diagKeepersReset(members)
	started := time.Now()

	// A joining replica loads the final schema from Keeper rather than running every migration's DDL in lockstep.
	restorer := startReplica(0, "")
	restorer.exec(t, "default", "", "SYSTEM SYNC DATABASE REPLICA events")
	t.Logf("loading the schema on the second replica took %s", time.Since(started))
	diagReport(t, "schema", diagSchema, diagTake(writer, restorer))
	diagKeepersReport(t, "schema", members)
	const later = 5
	writer.exec(t, eventstore.BusWriterUser, passwords.BusWriter, fmt.Sprintf(
		"INSERT INTO events.bus_in (stream, subject, body) SELECT 'ENVOY_NOTIFICATIONS', 'notifications.envoy.backup_test._', concat('{\"later\":', toString(number), '}') FROM numbers(%d)", later))

	newest := endpoint + strings.TrimPrefix(names[2], backupPrefix)
	diagRestore := diagTake(writer, restorer)
	diagKeepersReset(members)
	started = time.Now()
	restorer.exec(t, "default", "", eventstore.RestoreStatement(newest), "s3_allow_server_credentials_in_user_queries", "1")
	t.Logf("restoring the backup took %s", time.Since(started))
	diagReport(t, "restore", diagRestore, diagTake(writer, restorer))
	diagKeepersReport(t, "restore", members)
	diagRestores(t, restorer)
	checking := time.Now()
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
		require.Equal(t, fmt.Sprint(len(migrations)),
			r.query(t, eventstore.ReaderUser, passwords.Reader, "SELECT count() FROM events.legion_schema_versions FINAL"), r.name)
	}
	t.Logf("checking both replicas took %s", time.Since(checking))
}

const createDatabase = "CREATE DATABASE IF NOT EXISTS events ENGINE = Replicated('/clickhouse/databases/events', '{shard}', '{replica}')"

func migrateBackupStore(t *testing.T, s *server, password string) []int {
	t.Helper()
	started := time.Now()
	applied, err := telemetry.Migrate(t.Context(), telemetry.NewClient(s.url, telemetry.Login{User: eventstore.SchemaUser, Password: password}),
		func(ctx context.Context, fn func(context.Context, func(context.Context) error) error) error {
			return fn(ctx, func(context.Context) error { return nil })
		})
	require.NoError(t, err)
	t.Logf("migrating %s took %s", s.name, time.Since(started))
	return applied
}

func restoreFixture(t *testing.T, s *server, fixture string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixture, "startup.json"))
	require.NoError(t, err)
	var boot telemetrytest.FixtureStartup
	require.NoError(t, json.Unmarshal(data, &boot))
	require.Empty(t, boot.Rows, "//bazel/clickhouse:state_migrated holds no rows of a fill")
	started := time.Now()
	for _, statement := range boot.Roles {
		s.exec(t, "default", "", statement)
	}
	grants := map[string][]string{}
	for _, grant := range boot.Grants {
		if strings.Contains(grant+" ", " TO "+eventstore.SchemaUser+" ") {
			continue
		}
		element, grantee, ok := strings.Cut(strings.TrimPrefix(grant, "GRANT "), " TO ")
		require.True(t, ok && strings.HasPrefix(grant, "GRANT ") && strings.Contains(element, " ON ") && !strings.Contains(grantee, " "),
			"each grant of //bazel/clickhouse:state_migrated gives privileges on one object to one role: %q", grant)
		grants[grantee] = append(grants[grantee], element)
	}
	for _, grantee := range slices.Sorted(maps.Keys(grants)) {
		s.exec(t, "default", "", "GRANT "+strings.Join(grants[grantee], ", ")+" TO "+grantee)
	}
	granted := time.Now()
	s.exec(t, "default", "", "RESTORE DATABASE events FROM File('"+filepath.Join(fixture, "backup")+"') SETTINGS allow_different_database_def = true")
	restored := time.Now()
	s.exec(t, "default", "", boot.Versions)
	if boot.TimelineChanges != "" {
		s.exec(t, "default", "", boot.TimelineChanges)
	}
	s.exec(t, "default", "", "SYSTEM START VIEWS")
	for _, view := range boot.Refresh {
		s.exec(t, "default", "", "SYSTEM REFRESH VIEW "+view)
	}
	for _, view := range boot.Refresh {
		s.exec(t, "default", "", "SYSTEM WAIT VIEW "+view)
	}
	t.Logf("restoring //bazel/clickhouse:state_migrated on %s took %s: roles and grants %s, RESTORE %s, versions and views %s",
		s.name, time.Since(started), granted.Sub(started), restored.Sub(granted), time.Since(restored))
}

func afterTheSecondOf(t *testing.T, name string) {
	t.Helper()
	began, err := time.Parse("20060102T150405Z", strings.TrimSuffix(strings.TrimPrefix(name, backupPrefix), ".tar"))
	require.NoError(t, err, "the object %s is named by the UTC second its run began in", name)
	testwait.Pause(time.Until(began.Add(time.Second)))
}

func tableUUIDs(t *testing.T, s *server) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, line := range strings.Split(s.query(t, "default", "", "SELECT name, toString(uuid) FROM system.tables WHERE database = 'events' FORMAT TSV"), "\n") {
		name, id, ok := strings.Cut(line, "\t")
		require.True(t, ok, "a table and its identity: %q", line)
		ids[name] = id
	}
	return ids
}

func requireFreshShape(t *testing.T, s *server, fresh map[string]string) {
	t.Helper()
	started := time.Now()
	shape, err := storeshape.Read(t.Context(), telemetry.NewClient(s.url, telemetry.Login{User: "default"}))
	require.NoError(t, err, s.name)
	differences := storeshape.Differences(shape, fresh)
	require.Empty(t, differences, "%s, restored from //bazel/clickhouse:state_migrated, has the shape of a fresh migration:\n%s", s.name, strings.Join(differences, "\n"))
	t.Logf("%s has the shape of a fresh migration, %d items, read in %s", s.name, len(shape), time.Since(started))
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
	began := time.Now()
	out, err := cmd.CombinedOutput()
	t.Logf("the backup script, %s: %s", time.Since(began), out)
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
	s := &server{name: f.name, binary: binary, url: fmt.Sprintf("http://127.0.0.1:%d", httpPort), nativePort: nativePort, log: filepath.Join(dir, "stdout.log")}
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

type diagPoint struct {
	at     time.Time
	cpu    map[string]int64
	psi    map[string]int64
	events map[string]map[string]int64
}

func diagTake(servers ...*server) diagPoint {
	p := diagPoint{at: time.Now(), cpu: diagKV(diagRead("/sys/fs/cgroup/cpu.stat")), psi: map[string]int64{}, events: map[string]map[string]int64{}}
	for _, resource := range []string{"cpu", "io", "memory"} {
		for _, line := range strings.Split(diagRead("/sys/fs/cgroup/"+resource+".pressure"), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			for _, f := range fields[1:] {
				if v, ok := strings.CutPrefix(f, "total="); ok {
					n, _ := strconv.ParseInt(v, 10, 64)
					p.psi[resource+"."+fields[0]] = n
				}
			}
		}
	}
	for _, s := range servers {
		p.events[s.name] = diagKV(diagQuery(s, "SELECT event, value FROM system.events WHERE event IN ('ZooKeeperTransactions', 'ZooKeeperWaitMicroseconds', 'OSCPUWaitMicroseconds', 'OSCPUVirtualTimeMicroseconds', 'OSIOWaitMicroseconds', 'UserTimeMicroseconds', 'SystemTimeMicroseconds', 'RealTimeMicroseconds', 'DiskWriteElapsedMicroseconds', 'DiskReadElapsedMicroseconds', 'FileSync', 'FileSyncElapsedMicroseconds', 'WriteBufferFromFileDescriptorWriteElapsedMicroseconds', 'ContextLockWaitMicroseconds', 'KeeperCommits', 'KeeperTotalElapsedMicroseconds', 'KeeperLatency', 'KeeperChangelogWrittenBytes', 'KeeperChangelogFileSyncMicroseconds', 'KeeperWriteBatchCount', 'KeeperRequestTotal', 'OSReadChars', 'OSWriteChars', 'OSReadBytes', 'OSWriteBytes') FORMAT TSV"))
	}
	return p
}

func diagReport(t *testing.T, phase string, a, b diagPoint) {
	t.Helper()
	t.Logf("DIAG phase %s: wall %s; loadavg %s", phase, b.at.Sub(a.at), diagRead("/proc/loadavg"))
	t.Logf("DIAG phase %s cgroup cpu.stat deltas: %s", phase, diagDeltas(a.cpu, b.cpu))
	t.Logf("DIAG phase %s pressure total deltas (us): %s", phase, diagDeltas(a.psi, b.psi))
	for _, name := range slices.Sorted(maps.Keys(b.events)) {
		before, ok := a.events[name]
		t.Logf("DIAG phase %s server %s events (since start %t): %s", phase, name, !ok, diagDeltas(before, b.events[name]))
	}
}

func diagKV(text string) map[string]int64 {
	m := map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if n, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
			m[fields[0]] = n
		}
	}
	if len(m) == 0 {
		m["UNKNOWN: "+strings.Join(strings.Fields(text), " ")] = 0
	}
	return m
}

func diagDeltas(a, b map[string]int64) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if d := b[k] - a[k]; d != 0 || strings.HasPrefix(k, "UNKNOWN") {
			out = append(out, fmt.Sprintf("%s=%d", k, d))
		}
	}
	return strings.Join(out, " ")
}

func diagRead(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(data))
}

func diagFS(path string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return err.Error()
	}
	return fmt.Sprintf("%s type 0x%x", path, st.Type)
}

func diagFourLetter(host, word string) string {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprint(eventstore.KeeperPort)), 5*time.Second)
	if err != nil {
		return err.Error()
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte(word)); err != nil {
		return err.Error()
	}
	data, err := io.ReadAll(conn)
	if err != nil {
		return string(data) + err.Error()
	}
	return string(data)
}

func diagKeepersReset(hosts []string) {
	for _, host := range hosts {
		diagFourLetter(host, "srst")
	}
}

func diagKeepersReport(t *testing.T, phase string, hosts []string) {
	t.Helper()
	for i, host := range hosts {
		var keep []string
		text := diagFourLetter(host, "mntr")
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "latency") || strings.Contains(line, "packets") || strings.Contains(line, "outstanding") || strings.Contains(line, "server_state") {
				keep = append(keep, strings.Join(strings.Fields(line), "="))
			}
		}
		if len(keep) == 0 {
			keep = []string{"UNKNOWN, mntr said: " + strings.Join(strings.Fields(text), " ")}
		}
		t.Logf("DIAG phase %s Keeper %d at %s: %s", phase, i, host, strings.Join(keep, " "))
	}
}

func diagQuery(s *server, statement string) string {
	response, err := http.Post(s.url+"/?wait_end_of_query=1", "text/plain", strings.NewReader(statement))
	if err != nil {
		return err.Error()
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(body))
}

func diagRestores(t *testing.T, s *server) {
	t.Helper()
	t.Logf("DIAG %s restores (status, start, end, ZooKeeperTransactions, ZooKeeperWaitMicroseconds, OSCPUWaitMicroseconds, OSCPUVirtualTimeMicroseconds, OSIOWaitMicroseconds, RealTimeMicroseconds, UserTimeMicroseconds, SystemTimeMicroseconds, DiskWriteElapsedMicroseconds, FileSyncElapsedMicroseconds):\n%s", s.name, diagQuery(s,
		"SELECT status, toString(start_time), toString(end_time), ProfileEvents['ZooKeeperTransactions'], ProfileEvents['ZooKeeperWaitMicroseconds'], ProfileEvents['OSCPUWaitMicroseconds'], ProfileEvents['OSCPUVirtualTimeMicroseconds'], ProfileEvents['OSIOWaitMicroseconds'], ProfileEvents['RealTimeMicroseconds'], ProfileEvents['UserTimeMicroseconds'], ProfileEvents['SystemTimeMicroseconds'], ProfileEvents['DiskWriteElapsedMicroseconds'], ProfileEvents['FileSyncElapsedMicroseconds'] FROM system.backups WHERE status = 'RESTORED' ORDER BY start_time FORMAT TSV"))
}
