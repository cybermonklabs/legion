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
	"github.com/sjawhar/envoy/internal/testwait"
)

// This test runs the event store's backup and restore on ClickHouse itself. Bazel declares
// ClickHouse and GNU wget, which the backup script calls. Outside Bazel, EVENTSTORE_CLICKHOUSE
// names the binary and GNU wget must be on PATH. A store of one server, on
// ConfigXML, takes Legion's migrations and rows; BackupScript backs it up three times into a
// stand-in of the bucket that keeps two, and then fails, deleting nothing, wherever a later page of
// the listing is not a listing; and the newest backup is restored, by README.md's "Restoring a
// backup", into a new store of two replicas on EnsembleConfigXML and a Keeper ensemble on
// KeeperConfigXML, which Dispatch's migrations reached first: the move README.md's "More than one
// replica" describes. Each server and Keeper server runs the rendered files with one file of the
// test's own beside them, which puts its data in the test's directory and gives the servers of one
// machine ports or addresses of their own.

// clickhouseRelease is the release the store runs, which the binary must be.
const clickhouseRelease = "26.8.34.13"

// The stand-in bucket and the prefix the backups go under.
const (
	backupBucket = "backups"
	backupPrefix = "events/"
)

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

	bucket := newBucket(t)
	endpoint := bucket.URL + "/" + backupBucket + "/" + backupPrefix
	// The stand-in takes any signature; the store's own endpoint is signed by the pod's account.
	signing := "<access_key_id>test</access_key_id>\n            <secret_access_key>test</secret_access_key>"
	passwords := eventstore.Passwords{Schema: "schema0", BusWriter: "connect0", Reader: "read0", DispatchReader: "dispatch0"}
	const backupPassword = "backup0"

	// The store of one server, Keeper inside it as ConfigXML runs it.
	source := startServer(t, binary, serverFiles{
		name: "source", replica: "source-0", config: eventstore.ConfigXML(),
		backup: eventstore.BackupEndpointXML(endpoint, signing), passwords: passwords,
		backupUsers: eventstore.BackupUsersXML(backupPassword, endpoint),
		override: "<keeper_server>\n" +
			"        <log_storage_path>{data}/coordination/log</log_storage_path>\n" +
			"        <snapshot_storage_path>{data}/coordination/snapshots</snapshot_storage_path>\n" +
			"    </keeper_server>",
	})
	source.exec(t, "default", "", createDatabase)
	applied, err := telemetry.Migrate(t.Context(), telemetry.NewClient(source.url, telemetry.Login{User: eventstore.SchemaUser, Password: passwords.Schema}),
		func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	require.NoError(t, err)
	require.NotEmpty(t, applied)
	source.exec(t, "default", "", "SYSTEM RELOAD USERS")
	insertRows(t, source, passwords.BusWriter)
	// A table of snapshots (a column snapshot_id) takes a snapshot from its refreshable view every
	// minute, on this store and on the new one alike, and its migration stores a first one: the
	// rows such a table held are the rows of the snapshots it held whole, found by their IDs.
	snapshots := source.snapshots(t)
	want := source.counts(t)
	maps.Copy(want, source.snapshotRows(t, snapshots))
	require.Positive(t, want["events.bus"], "the store holds the bus's rows")
	require.Positive(t, want["events.github_rate"], "the store holds a typed table's rows")

	// Three runs of the job's script keep the newest two backups.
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
		// Names count seconds: the next run begins in a later one.
		testwait.Pause(1100 * time.Millisecond)
	}
	require.Equal(t, names[1:], bucket.names(), "the prefix keeps the newest two backups and deletes the oldest")
	require.Equal(t, 1, bucket.deletes(), "the job deleted one object")

	// A later page of the listing that is not a listing, answered 200, fails the run, which then
	// deletes nothing, though the store's BACKUP has written its object and the pages read before
	// it list more than the prefix keeps.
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

	// A new store of two replicas and its Keeper ensemble, each server on an address of its own.
	members := []string{claimHost(t), claimHost(t), claimHost(t)}
	for i, host := range members {
		startKeeper(t, binary, i+1, host, members)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	wait := exec.CommandContext(waitCtx, eventstore.KeeperWaitCommand(members)[0], eventstore.KeeperWaitCommand(members)[1:]...)
	out, err := wait.CombinedOutput()
	require.NoError(t, err, "a member of the ensemble joins its quorum: %s", out)
	var replicas []*server
	for i := range 2 {
		replicas = append(replicas, startServer(t, binary, serverFiles{
			name: fmt.Sprintf("replica-%d", i), replica: fmt.Sprintf("replica-%d", i), offset: i,
			config: eventstore.EnsembleConfigXML(members), backup: eventstore.BackupEndpointXML(endpoint, signing),
			passwords: passwords, backupUsers: eventstore.BackupUsersXML(backupPassword, endpoint),
		}))
	}
	for _, r := range replicas {
		r.exec(t, "default", "", createDatabase)
	}
	// Dispatch reaches the new store before the restore, as it does within five minutes of its
	// start, and applies its migrations there; and the reader, started again, stores what its
	// durables held since the backup.
	applied, err = telemetry.Migrate(t.Context(), telemetry.NewClient(replicas[1].url, telemetry.Login{User: eventstore.SchemaUser, Password: passwords.Schema}),
		func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	require.NoError(t, err)
	const later = 5
	replicas[1].exec(t, eventstore.BusWriterUser, passwords.BusWriter, fmt.Sprintf(
		"INSERT INTO events.bus_in (stream, subject, body) SELECT 'ENVOY_NOTIFICATIONS', 'notifications.envoy.backup_test._', concat('{\"later\":', toString(number), '}') FROM numbers(%d)", later))

	// The restore, as README.md's "Restoring a backup" runs it: once, as user default on one
	// replica, beside what the new store holds.
	newest := endpoint + strings.TrimPrefix(names[2], backupPrefix)
	replicas[0].exec(t, "default", "", eventstore.RestoreStatement(newest), "s3_allow_server_credentials_in_user_queries", "1")
	// The version rows are the backup's and the new store's, one of each version, which a merge
	// of the ReplacingMergeTree may fold at any time: they are counted FINAL below.
	held := maps.Clone(want)
	held["events.bus"] += later
	delete(held, "events.legion_schema_versions")
	for _, r := range replicas {
		for _, table := range strings.Fields(r.query(t, "default", "", "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE 'Replicated%'")) {
			r.exec(t, "default", "", "SYSTEM SYNC REPLICA events.`"+table+"`")
		}
		counts := r.counts(t)
		maps.Copy(counts, r.snapshotRows(t, snapshots))
		delete(counts, "events.legion_schema_versions")
		require.Equal(t, held, counts, "replica %s holds every row the store held and every row stored since", r.name)
		roles := strings.Fields(r.query(t, "default", "", "SELECT name FROM system.roles ORDER BY name"))
		require.Equal(t, []string{telemetry.RoleBusWriter, telemetry.RoleDispatchReader, telemetry.RoleReader}, roles, r.name)
		// The read logins take their roles once users.xml is read again, as the access-sync
		// sidecar does; each version reads once.
		r.exec(t, "default", "", "SYSTEM RELOAD USERS")
		require.Equal(t, fmt.Sprint(len(applied)),
			r.query(t, eventstore.ReaderUser, passwords.Reader, "SELECT count() FROM events.legion_schema_versions FINAL"), r.name)
	}
}

// createDatabase is the statement the access-sync sidecar makes the database with.
const createDatabase = "CREATE DATABASE IF NOT EXISTS events ENGINE = Replicated('/clickhouse/databases/events', '{shard}', '{replica}')"

// insertRows has the reader's login insert into events.bus_in what the reader would: an example of
// a github_rate message, which a typed table and its views keep, and a thousand messages of a
// subject no typed table reads, which the bus keeps.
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

// runBackup runs the backup job's script once against s, its endpoint and the stand-in's storage API
// and token, as the job's environment sets them, and answers its output and its exit.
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

// serverFiles are one server's rendered files and what the test puts beside them: offset, added to
// each of the server's ports, so servers on one machine each have ports of their own, and
// override, further elements of the test's own config.d file, where {data} is the data directory.
type serverFiles struct {
	name, replica         string
	offset                int
	config, backup        string
	passwords             eventstore.Passwords
	backupUsers, override string
}

// server is one running ClickHouse server, at url over HTTP and nativePort.
type server struct {
	name, binary, url, log string
	nativePort             int
	cmd                    *exec.Cmd
	stopped                bool
}

// baseConfig and baseUsers stand in for the image's own config.xml and users.xml, which the
// rendered files override: the image's default user and profile, and the paths a server needs.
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

// startServer runs a server on 127.0.0.1, which is its interserver host too: ClickHouse's DDL
// worker takes a host of an ON CLUSTER task as itself only when the host's address is one of the
// machine's interfaces and its port is the server's own, and a loopback address other than
// 127.0.0.1 is no interface's, so the servers of one machine differ by their ports, as pods differ
// by their addresses.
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
		// keeper.xml merges conf.d, as config.xml merges config.d. Keeper's Raft port listens on
		// every address unless interserver_listen_host names one, and three on one machine would
		// each take the others' messages as their own.
		"conf.d/zz-test.xml": "<clickhouse>\n    <listen_host replace=\"replace\">" + host + "</listen_host>\n" +
			"    <interserver_listen_host>" + host + "</interserver_listen_host>\n    <path>" + data + "/</path>\n" +
			"    <keeper_server>\n        <log_storage_path>" + data + "/log</log_storage_path>\n" +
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

// logFile is dir's name, opened once for appending, closed when the test ends.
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

// stop ends the server and waits for its exit, so no server outlives the test.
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

// query answers statement as user, with settings, pairs of a name and a value.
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

// counts are the rows of each table of the database events that keeps rows, by its name.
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

// snapshots are, for each table of the database events that keeps snapshots, the IDs of the
// snapshots it holds whole, as many rows as its header row gives, as an array, by its name.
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

// snapshotRows are the rows of the snapshots of each table in ids, by its name.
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
