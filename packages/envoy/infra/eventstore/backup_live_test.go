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
	"github.com/sjawhar/envoy/infra/eventstore/eventstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const clickhouseRelease = "26.8.34.13"

const (
	backupBucket = "backups"
	backupPrefix = "events/"
)

func TestABackupRestoresIntoANewStoreOfTwoReplicas(t *testing.T) {
	binary := os.Getenv("EVENTSTORE_CLICKHOUSE")
	wgetBinary := "wget"
	storesArchive := os.Getenv("EVENTSTORE_STORES")
	if runfile := os.Getenv("EVENTSTORE_CLICKHOUSE_RUNFILE"); runfile != "" {
		root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
		require.NotEmpty(t, root, "runfiles root for the declared ClickHouse and GNU wget")
		binary = filepath.Join(root, filepath.FromSlash(runfile))
		wget := os.Getenv("EVENTSTORE_WGET_RUNFILE")
		require.NotEmpty(t, wget, "runfile for the GNU wget the backup script calls")
		wgetBinary = filepath.Join(root, filepath.FromSlash(wget))
		t.Setenv("PATH", filepath.Dir(wgetBinary)+":"+os.Getenv("PATH"))
		stores := os.Getenv("EVENTSTORE_STORES_RUNFILE")
		require.NotEmpty(t, stores, "runfile for the stores the backup stores action migrated")
		storesArchive = filepath.Join(root, filepath.FromSlash(stores))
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
	signing := "<access_key_id>test</access_key_id>\n            <secret_access_key>test</secret_access_key>"
	passwords := eventstoretest.Passwords
	const backupPassword = "backup0"
	backup, backupUsers := eventstore.BackupEndpointXML(endpoint, signing), eventstore.BackupUsersXML(backupPassword, endpoint)

	stores := t.TempDir()
	built := takeStores(t, binary, storesArchive, stores)
	// The servers this test starts on the archived stores select no merge (WithoutMerges). replica-0
	// starts with an empty directory, but it joins the archived ensemble: a merge that any replica of
	// a table selects goes into the table's log in Keeper, and the writer runs it too
	// (StorageReplicatedMergeTree::createLogEntryToMergeParts), and the RESTORE puts the archived
	// source's rows into replica-0's parts. Stores that Build makes in place (no archive) hold rows
	// stored a minute before, which no TTL has expired, so Build and the servers here keep merges on
	// them.
	onStores := func(f eventstoretest.ServerFiles) eventstoretest.ServerFiles {
		if storesArchive == "" {
			return f
		}
		return f.WithoutMerges()
	}
	claimKeeperHosts(t)
	for id := 1; id <= eventstore.KeeperReplicas; id++ {
		startKeeper(t, binary, filepath.Join(stores, eventstoretest.KeeperDir(id)), id)
	}
	// The Keeper checks start with the Keepers, beside the independent source's start, and share two
	// minutes, as main's wait did: the store's wait first, then, once it succeeds, the check that each
	// Keeper at the addresses is the one this test started there, not one of another run.
	quorumCtx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	type waited struct {
		out           []byte
		err, identity error
	}
	keeperWaited := make(chan waited, 1)
	go func() {
		keeperWait := eventstore.KeeperWaitCommand(eventstoretest.KeeperHosts)
		out, err := exec.CommandContext(quorumCtx, keeperWait[0], keeperWait[1:]...).CombinedOutput()
		if err != nil {
			keeperWaited <- waited{out: out, err: err}
			return
		}
		for {
			quorum, err := eventstoretest.InQuorum(quorumCtx, stores)
			if quorum || err != nil {
				keeperWaited <- waited{out: out, identity: err}
				return
			}
			select {
			case <-quorumCtx.Done():
				keeperWaited <- waited{out: out, identity: quorumCtx.Err()}
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	source := launchServer(t, binary, filepath.Join(stores, eventstoretest.SourceDir), onStores(eventstoretest.SourceFiles(backup, backupUsers)))
	source.ready(t)
	source.exec(t, "default", "", eventstoretest.CreateDatabase)
	caughtUp(t, source)
	keeperWait := <-keeperWaited
	require.NoError(t, keeperWait.err, "a member of the ensemble joins its quorum: %s", keeperWait.out)
	require.NoError(t, keeperWait.identity, "each Keeper address answers as the Keeper this test started there, within two minutes")
	// A replica's server exits when no Keeper answers it at start (its replicated access storage), so
	// each replica starts after the quorum.
	writer := launchServer(t, binary, filepath.Join(stores, eventstoretest.ReplicaDir(1)), onStores(eventstoretest.ReplicaFiles(1, backup, backupUsers)))
	writer.ready(t)
	writer.exec(t, "default", "", eventstoretest.CreateDatabase)
	caughtUp(t, writer)
	if !t.Run("Migrate", func(t *testing.T) {
		t.Run("Source", func(t *testing.T) {
			t.Parallel()
			require.NotEmpty(t, built.Source, "the source's build applied every migration")
			require.Empty(t, migrateBackupStore(t, source, passwords.Schema), "the source holds every migration of this build")
		})
		t.Run("Destination", func(t *testing.T) {
			t.Parallel()
			require.NotEmpty(t, built.Destination, "the destination's build applied every migration")
			require.Empty(t, migrateBackupStore(t, writer, passwords.Schema), "the destination holds every migration of this build")
		})
	}) {
		t.FailNow()
	}
	applied := built.Destination
	// The second replica starts now and joins the destination while the backups run on the source.
	// It keeps its name, replica-0, and takes the ports at offset 2, since the source, at offset 0,
	// still runs (main started it at offset 0 once the source had stopped).
	restorerFiles := onStores(eventstoretest.ReplicaFiles(0, backup, backupUsers))
	restorerFiles.Offset = 2
	restorer := launchServer(t, binary, filepath.Join(stores, eventstoretest.ReplicaDir(0)), restorerFiles)
	source.exec(t, "default", "", "SYSTEM RELOAD USERS")
	insertRows(t, source, passwords.BusWriter)
	// Each snapshot the build recorded as whole when it last stopped the source is whole here, with
	// as many rows, so the archive kept it as the build left it.
	whole, err := eventstoretest.WholeSnapshots(t.Context(), source.url)
	require.NoError(t, err)
	for table, recorded := range built.Snapshots {
		for id, rows := range recorded {
			require.Equal(t, rows, whole[table][id], "the source holds whole snapshot %s of %s, which its build stored", id, table)
		}
	}
	require.Equal(t, slices.Sorted(maps.Keys(built.Snapshots)), slices.Sorted(maps.Keys(whole)), "the build recorded whole snapshots of each table of snapshots, and of no other table")
	snapshots := source.snapshots(t)
	want := source.counts(t)
	maps.Copy(want, source.snapshotRows(t, snapshots))
	require.Positive(t, want["events.bus"], "the store holds the bus's rows")
	require.Positive(t, want["events.github_rate"], "the store holds a typed table's rows")

	script := filepath.Join(t.TempDir(), eventstore.BackupScriptFile)
	require.NoError(t, os.WriteFile(script, []byte(eventstore.BackupScript()), 0o644))
	client := filepath.Join(t.TempDir(), "client.xml")
	require.NoError(t, os.WriteFile(client, []byte(eventstore.BackupClientXML(backupPassword)), 0o600))
	// A joining replica loads the final schema from Keeper rather than running every migration's DDL in lockstep.
	joining := time.Now()
	restorer.ready(t)
	restorer.exec(t, "default", "", eventstoretest.CreateDatabase)
	var names []string
	for range 3 {
		if len(names) != 0 {
			afterTheSecondOf(t, names[len(names)-1])
		}
		before := bucket.names()
		out, err := runBackup(t, backupCommand(t, script, source, client, endpoint, bucket.URL, backupPrefix, 2))
		require.NoError(t, err, "the backup script: %s", out)
		made := slices.DeleteFunc(bucket.names(), func(n string) bool { return slices.Contains(before, n) })
		require.Len(t, made, 1, "each run writes one object")
		require.Regexp(t, "^"+regexp.QuoteMeta(backupPrefix)+eventstore.BackupObjectPattern+"$", made[0])
		names = append(names, made[0])
	}
	require.Equal(t, names[1:], bucket.names(), "the prefix keeps the newest two backups and deletes the oldest")
	require.Equal(t, 1, bucket.deletes(), "the job deleted one object")

	type failing struct {
		page, prefix, out string
		cmd               *exec.Cmd
		err               error
	}
	var runs []*failing
	for i, page := range []string{`{not valid JSON}`, `{"items": [{"name": "events/2026`, `{"items": [{"name": 7}]}`, ``} {
		run := &failing{page: page, prefix: fmt.Sprintf("%slater-page-%d/", backupPrefix, i)}
		for day := 1; day <= 3; day++ {
			bucket.copyObject(names[2], fmt.Sprintf("%s2000010%dT000000Z.tar", run.prefix, day))
		}
		bucket.setLaterPage(run.prefix, page)
		run.cmd = backupCommand(t, script, source, client, endpoint+strings.TrimPrefix(run.prefix, backupPrefix), bucket.URL, run.prefix, 1+i/3)
		runs = append(runs, run)
	}
	before := bucket.names()
	backupsBefore := strings.Fields(source.query(t, "default", "", "SELECT id FROM system.backups"))
	var running sync.WaitGroup
	for _, run := range runs {
		running.Go(func() { run.out, run.err = runBackup(t, run.cmd) })
	}
	running.Wait()
	made := slices.DeleteFunc(bucket.names(), func(n string) bool { return slices.Contains(before, n) })
	backups := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(source.query(t, "default", "", "SELECT id, name FROM system.backups")), "\n") {
		if id, name, _ := strings.Cut(line, "\t"); !slices.Contains(backupsBefore, id) {
			backups[id] = name
		}
	}
	reported := regexp.MustCompile(`(?m)^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\tBACKUP_CREATED$`)
	for _, run := range runs {
		require.Error(t, run.err, "a later page %q fails the run: %s", run.page, run.out)
		require.NotContains(t, run.out, "DELETE", "the run deletes nothing, whether the first page lists more backups than it keeps or just as many")
		mine := slices.DeleteFunc(slices.Clone(made), func(n string) bool { return !strings.HasPrefix(n, run.prefix) })
		require.Len(t, mine, 1, "the run wrote its backup before it read the listing")
		ids := reported.FindAllStringSubmatch(run.out, -1)
		require.Len(t, ids, 1, "the run reports one backup: %s", run.out)
		require.Contains(t, backups[ids[0][1]], "/"+mine[0], "the backup the run reports is the object under its own prefix: %v", backups)
	}
	require.Len(t, made, len(runs), "the failing runs wrote one object each, and no other object")
	require.Equal(t, 1, bucket.deletes(), "no object was deleted after a later page: %v", bucket.names())
	bucket.clearLaterPages()
	source.stop(t)

	synced := time.Now()
	restorer.exec(t, "default", "", "SYSTEM SYNC DATABASE REPLICA events")
	t.Logf("SYSTEM SYNC DATABASE REPLICA waited %s on the second replica, %s after its readiness wait began before the backups", time.Since(synced), time.Since(joining))
	const later = 5
	writer.exec(t, eventstore.BusWriterUser, passwords.BusWriter, fmt.Sprintf(
		"INSERT INTO events.bus_in (stream, subject, body) SELECT 'ENVOY_NOTIFICATIONS', 'notifications.envoy.backup_test._', concat('{\"later\":', toString(number), '}') FROM numbers(%d)", later))

	newest := endpoint + strings.TrimPrefix(names[2], backupPrefix)
	started := time.Now()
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

func takeStores(t *testing.T, binary, archive, root string) eventstoretest.Applied {
	t.Helper()
	started := time.Now()
	if archive == "" {
		built, err := eventstoretest.Build(testwait.Context(t), binary, root, false)
		require.NoError(t, err)
		t.Logf("migrating the source and the destination took %s", time.Since(started))
		return built
	}
	file, err := os.Open(archive)
	require.NoError(t, err)
	defer file.Close()
	require.NoError(t, eventstoretest.Extract(file, root))
	built, err := eventstoretest.ReadApplied(root)
	require.NoError(t, err)
	t.Logf("taking the migrated stores from %s took %s", filepath.Base(archive), time.Since(started))
	return built
}

func caughtUp(t *testing.T, s *server) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, s.name+"'s events database to take DDL", func() (struct{}, bool) {
		ready, err := eventstoretest.TakesDDL(t.Context(), s.url)
		require.NoError(t, err, s.name)
		return struct{}{}, ready
	})
	t.Logf("%s's events database took DDL after %s", s.name, time.Since(started))
}

func claimKeeperHosts(t *testing.T) {
	t.Helper()
	release, err := eventstoretest.ClaimKeeperHosts(testwait.Context(t), testport.ClaimDir(), os.Getpid(), func(host string, holder int) {
		t.Logf("waiting for process %d to give back the Keeper address %s", holder, host)
	})
	require.NoError(t, err)
	t.Cleanup(release)
	require.NoError(t, eventstoretest.PortsFree(0, 1, 2))
}

func afterTheSecondOf(t *testing.T, name string) {
	t.Helper()
	began, err := time.Parse("20060102T150405Z", strings.TrimSuffix(strings.TrimPrefix(name, backupPrefix), ".tar"))
	require.NoError(t, err, "the object %s is named by the UTC second its run began in", name)
	testwait.Pause(time.Until(began.Add(time.Second)))
}

func migrateBackupStore(t *testing.T, s *server, password string) []int {
	t.Helper()
	started := time.Now()
	applied, err := telemetry.Migrate(t.Context(), telemetry.NewClient(s.url, telemetry.Login{User: eventstore.SchemaUser, Password: password}),
		func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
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

func backupCommand(t *testing.T, script string, s *server, client, url, api, prefix string, keep int) *exec.Cmd {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, os.Symlink(s.binary, filepath.Join(bin, "clickhouse")))
	cmd := exec.CommandContext(t.Context(), "bash", script)
	cmd.Env = append(os.Environ(),
		"PATH="+bin+":"+os.Getenv("PATH"),
		eventstore.BackupHostEnv+"=127.0.0.1",
		eventstore.BackupPortEnv+"="+fmt.Sprint(s.nativePort),
		eventstore.BackupClientConfigEnv+"="+client,
		eventstore.BackupURLEnv+"="+url,
		eventstore.BackupStorageAPIEnv+"="+api+"/storage/v1",
		eventstore.BackupTokenURLEnv+"="+api+"/token",
		eventstore.BackupBucketEnv+"="+backupBucket,
		eventstore.BackupPrefixEnv+"="+prefix,
		eventstore.BackupKeepEnv+"="+fmt.Sprint(keep),
	)
	return cmd
}

func runBackup(t *testing.T, cmd *exec.Cmd) (string, error) {
	t.Helper()
	out, err := cmd.CombinedOutput()
	t.Logf("the backup script: %s", out)
	return string(out), err
}

type server struct {
	name, binary, url, log string
	nativePort             int
	cmd                    *exec.Cmd
	exited                 chan struct{}
	stopped                bool
}

// launchServer starts a server and returns at once; ready waits until it answers.
func launchServer(t *testing.T, binary, dir string, files eventstoretest.ServerFiles) *server {
	t.Helper()
	require.NoError(t, files.Write(dir))
	s := &server{name: files.Name, binary: binary, url: files.URL(), nativePort: files.NativePort(), log: filepath.Join(dir, "server.log")}
	s.cmd = files.Command(binary, dir)
	s.cmd.Stdout, s.cmd.Stderr = logFile(t, dir, "stdout.log"), logFile(t, dir, "stdout.log")
	require.NoError(t, s.cmd.Start())
	s.exited = make(chan struct{})
	go func() {
		_ = s.cmd.Wait()
		close(s.exited)
	}()
	t.Cleanup(func() { s.stop(t) })
	return s
}

func (s *server) ready(t *testing.T) {
	t.Helper()
	testwait.UntilPolling(t, 200*time.Millisecond, "the server "+s.name+" answers /ping", func() (struct{}, bool) {
		select {
		case <-s.exited:
			log, _ := os.ReadFile(s.log)
			stdout, _ := os.ReadFile(filepath.Join(filepath.Dir(s.log), "stdout.log"))
			require.FailNowf(t, "the server exited before it answered /ping", "%s exited (%s); its log ends:\n%s\nits output ends:\n%s",
				s.name, s.cmd.ProcessState, tail(string(log), 3000), tail(string(stdout), 3000))
		default:
		}
		response, err := http.Get(s.url + "/ping")
		if err != nil {
			return struct{}{}, false
		}
		response.Body.Close()
		return struct{}{}, response.StatusCode == http.StatusOK
	})
}

func startKeeper(t *testing.T, binary, dir string, id int) {
	t.Helper()
	require.NoError(t, eventstoretest.WriteKeeper(dir, id))
	cmd := eventstoretest.KeeperCommand(binary, dir, id)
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
	<-s.exited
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
	status, body := s.post(t, user, password, statement, settings...)
	require.Equal(t, http.StatusOK, status, "%s on %s as %s: %s", statement, s.name, user, body)
	return body
}

func (s *server) post(t *testing.T, user, password, statement string, settings ...string) (int, string) {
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
	return response.StatusCode, strings.TrimSpace(body.String())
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
