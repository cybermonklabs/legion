// Package eventstoretest starts the event stores of eventstore's backup test from the files
// Legion's store runs: the source, one ClickHouse server with a Keeper of its own, and the
// destination, a Keeper ensemble of three and the store's replicas.
//
// Build migrates the source and the destination's first replica, as a fresh store is migrated,
// and stops them: the backup stores' build action (stores.bzl) runs it, again whenever the action's
// inputs change, and archives the data directories it leaves, and the test starts each server again
// from them rather than run both migrations on every run.
package eventstoretest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testport"
)

// Passwords are the passwords of the stores' logins, which the build's migrations and the test
// both sign in with.
var Passwords = eventstore.Passwords{Schema: "schema0", BusWriter: "connect0", Reader: "read0", DispatchReader: "dispatch0"}

// KeeperHosts are the loopback addresses of the destination's Keeper servers. Keeper keeps each
// member's address in its log and refuses a member that comes back at another, so the ensemble
// Build makes runs at these addresses again.
var KeeperHosts = []string{"127.38.0.1", "127.38.0.2", "127.38.0.3"}

// KeeperSettings turns off each Keeper's sync of its log: the test restores a backup, not Keeper's
// log after a crash.
const KeeperSettings = "<coordination_settings><force_sync>false</force_sync></coordination_settings>"

// CreateDatabase makes the store's database on a server that lacks it.
const CreateDatabase = "CREATE DATABASE IF NOT EXISTS events ENGINE = Replicated('/clickhouse/databases/events', '{shard}', '{replica}')"

// SourceDir is the source's directory under the stores' root. Each server's directory holds its
// files and its data directory, data.
const SourceDir = "source"

// AppliedFile, under the stores' root, holds what Build applied and recorded (Applied).
const AppliedFile = "applied.json"

// KeeperDir is the directory of Keeper server id under the stores' root.
func KeeperDir(id int) string { return fmt.Sprintf("keeper-%d", id) }

// ReplicaDir is the directory of the destination's replica i under the stores' root.
func ReplicaDir(i int) string { return fmt.Sprintf("replica-%d", i) }

// Applied is the versions each migration of Build applied, and the snapshots the source held whole
// just before Build stopped it for the last time (WholeSnapshots).
type Applied struct {
	Source, Destination []int
	Snapshots           map[string]map[string]int
}

// ServerFiles is what one ClickHouse server of the test reads, beside the store's own files: its
// name, its replica's name, the offset of its ports from the store's, its backups' endpoint and
// login, and the test's overrides.
type ServerFiles struct {
	Name, Replica       string
	Offset              int
	Config              string
	Backup, BackupUsers string
	Override            string
}

// SourceFiles is the source's files: the store's file of one server, whose Keeper keeps its data
// under the server's data directory.
func SourceFiles(backup, backupUsers string) ServerFiles {
	return ServerFiles{
		Name: "source", Replica: "source-0", Config: eventstore.ConfigXML(), Backup: backup, BackupUsers: backupUsers,
		Override: "<keeper_server>\n" +
			"        <log_storage_path>{data}/coordination/log</log_storage_path>\n" +
			"        <snapshot_storage_path>{data}/coordination/snapshots</snapshot_storage_path>\n" +
			"        " + KeeperSettings + "\n" +
			"    </keeper_server>",
	}
}

// ReplicaFiles is the files of the destination's replica i, on the store's file of a replica of
// the ensemble at KeeperHosts.
func ReplicaFiles(i int, backup, backupUsers string) ServerFiles {
	name := ReplicaDir(i)
	return ServerFiles{Name: name, Replica: name, Offset: i, Config: eventstore.EnsembleConfigXML(KeeperHosts), Backup: backup, BackupUsers: backupUsers}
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

// URL is the server's HTTP endpoint.
func (f ServerFiles) URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", eventstore.HTTPPort+f.Offset)
}

// NativePort is the server's native port.
func (f ServerFiles) NativePort() int { return eventstore.NativePort + f.Offset }

// noMerges stops each server's selection of merges and mutations. The stores are migrated at build
// time, and Bazel keeps the archive while the build's inputs stay the same, so a test may start
// from rows the migrations stored hours or days before. Three of the migrations' tables expire a row
// an hour after its snapshot_at (tree_fact_rows, issue_blocker_wait_rows,
// issue_blocked_by_edge_rows: TTL 1 HOUR), and any merge of a part with an expired row drops that
// row, a TTL merge or an ordinary one (ClickHouse MergeTask.cpp, need_remove_expired_values). At
// main the migrations ran in the test, so no row was an hour old while it ran. Every MergeTree
// table of the store is replicated (the ingestion tables are ENGINE = Null and hold no rows), and a
// replicated table selects no merge or mutation while its queue holds max_replicated_merges_in_queue
// of them (StorageReplicatedMergeTree::mergeSelectingTask), so with 0 it selects none. A merge or
// mutation already in a table's queue still runs (StorageReplicatedMergeTree::processQueueEntry), so
// Build archives the stores only once none is queued (settle). No check of the test needs a merge:
// after the restore it compares the rows each replica of the destination counts in each table, and
// in each whole snapshot, with the rows it counted on the source and those it wrote since, not with
// a number of keys, and it reads legion_schema_versions, which those counts leave out, with FINAL,
// which replaces rows as it reads them.
const noMerges = "<merge_tree><max_replicated_merges_in_queue>0</max_replicated_merges_in_queue></merge_tree>"

// WithoutMerges is f with noMerges, for a server on stores an archive holds: Build's last start of
// each store it makes for an archive, and each server the test starts from one.
func (f ServerFiles) WithoutMerges() ServerFiles {
	f.Override += "\n    " + noMerges
	return f
}

// Write writes the server's files under dir, whose data directory is dir/data. A server with no
// backups' endpoint takes no backup file.
func (f ServerFiles) Write(dir string) error {
	data := filepath.Join(dir, "data")
	expand := strings.NewReplacer("{dir}", dir, "{data}", data).Replace
	files := map[string]string{
		"config.xml":                        expand(baseConfig),
		"users.xml":                         baseUsers,
		"config.d/" + eventstore.ConfigFile: f.Config,
		"config.d/zz-test.xml": expand(fmt.Sprintf("<clickhouse>\n    <listen_host replace=\"replace\">127.0.0.1</listen_host>\n"+
			"    <interserver_listen_host>127.0.0.1</interserver_listen_host>\n"+
			"    <http_port>%d</http_port>\n    <tcp_port>%d</tcp_port>\n    <interserver_http_port>%d</interserver_http_port>\n"+
			"    <path>{data}/</path>\n    %s\n</clickhouse>\n",
			eventstore.HTTPPort+f.Offset, f.NativePort(), eventstore.InterserverHTTPPort+f.Offset, f.Override)),
		"users.d/" + eventstore.UsersFile: eventstore.UsersXML(Passwords),
	}
	if f.Backup != "" {
		files["config.d/"+eventstore.BackupFile] = f.Backup
		files["users.d/"+eventstore.BackupFile] = f.BackupUsers
	}
	return writeFiles(dir, files)
}

// Command runs the server from the files Write wrote under dir.
func (f ServerFiles) Command(binary, dir string) *exec.Cmd {
	cmd := dieWithParent(exec.Command(binary, "server", "--config-file="+filepath.Join(dir, "config.xml")))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), eventstore.ReplicaEnv+"="+f.Replica, eventstore.InterserverHostEnv+"=127.0.0.1")
	return cmd
}

// WriteKeeper writes the files of Keeper server id of the ensemble at KeeperHosts under dir, whose
// data directory is dir/data.
func WriteKeeper(dir string, id int) error {
	host, data := KeeperHosts[id-1], filepath.Join(dir, "data")
	return writeFiles(dir, map[string]string{
		eventstore.KeeperConfigFile: eventstore.KeeperConfigXML(KeeperHosts),
		"conf.d/zz-test.xml": "<clickhouse>\n    <listen_host replace=\"replace\">" + host + "</listen_host>\n" +
			"    <interserver_listen_host>" + host + "</interserver_listen_host>\n    <path>" + data + "/</path>\n" +
			"    <keeper_server>\n        <log_storage_path>" + data + "/log</log_storage_path>\n" +
			"    " + KeeperSettings + "\n" +
			"        <snapshot_storage_path>" + data + "/snapshots</snapshot_storage_path>\n    </keeper_server>\n</clickhouse>\n",
	})
}

// KeeperCommand runs Keeper server id from the files WriteKeeper wrote under dir.
func KeeperCommand(binary, dir string, id int) *exec.Cmd {
	cmd := dieWithParent(exec.Command(binary, "keeper", "--config-file="+filepath.Join(dir, eventstore.KeeperConfigFile)))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", eventstore.KeeperServerIDEnv, id))
	return cmd
}

// ClaimKeeperHosts claims KeeperHosts in dir, the loopback claims of the machine's tests
// (testport.ClaimDir), for owner, a process ID. While another live process holds one of them it
// waits, telling waiting once which process it waits for, and it fails naming that process when
// ctx ends first. It reads a claim file only once testport.ClaimFrom has refused the address as
// held, so never in a folder ClaimFrom refuses: in another user's folder that file could be a pipe
// that never ends. release gives back the claims it made.
func ClaimKeeperHosts(ctx context.Context, dir string, owner int, waiting func(host string, holder int)) (release func(), err error) {
	var claimed []string
	release = func() {
		for _, host := range claimed {
			_ = testport.Release(dir, host, owner)
		}
	}
	told := false
	for _, host := range KeeperHosts {
		ip := net.ParseIP(host).To4()
		unheld := 0
		for {
			_, err := testport.ClaimFrom(dir, owner, func() net.IP { return ip })
			if err == nil {
				break
			}
			holder := 0
			if strings.Contains(err.Error(), "a live process held each one drawn") {
				holder = holderOf(dir, host)
			}
			if holder == 0 {
				if unheld++; unheld > 1 {
					release()
					return nil, fmt.Errorf("claim the Keeper address %s, which the built destination's ensemble runs at: %w", host, err)
				}
				continue
			}
			unheld = 0
			if !told && waiting != nil {
				waiting(host, holder)
				told = true
			}
			select {
			case <-ctx.Done():
				release()
				return nil, fmt.Errorf("the Keeper address %s, which the built destination's ensemble runs at, is still held by process %d: %w", host, holder, ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
		claimed = append(claimed, host)
	}
	return release, nil
}

// PortsFree fails, naming the address, when a process listens at a Keeper port of KeeperHosts or at
// the HTTP or native port of the server at one of offsets. A run calls it before it starts a server:
// a process already at a server's port would answer the run's /ping and take its statements. It
// binds each server's port on every address as well as at 127.0.0.1, because gVisor lets 127.0.0.1
// be bound while another process listens on every address. The claim does not see a Keeper's port: a
// server of a run whose process was killed outlives its claim where the kernel does not kill it with
// its parent (dieWithParent).
func PortsFree(offsets ...int) error {
	var addresses []string
	for _, host := range KeeperHosts {
		for _, port := range []int{eventstore.KeeperPort, eventstore.KeeperRaftPort} {
			addresses = append(addresses, net.JoinHostPort(host, strconv.Itoa(port)))
		}
	}
	for _, offset := range offsets {
		for _, port := range []int{eventstore.HTTPPort, eventstore.NativePort} {
			number := strconv.Itoa(port + offset)
			addresses = append(addresses, net.JoinHostPort("127.0.0.1", number), net.JoinHostPort("", number))
		}
	}
	for _, address := range addresses {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			return fmt.Errorf("a process this run did not start listens at %s, a port of this run's servers (a server of a run that was killed, or another ClickHouse?): %w", address, err)
		}
		_ = listener.Close()
	}
	return nil
}

// InQuorum reports whether the ensemble this run started under root holds KeeperHosts and has a
// quorum: a member answers mntr as its leader or a follower, as eventstore.KeeperWaitCommand asks,
// without the host's shell tools, and each address answers envi as the Keeper whose working
// directory is KeeperDir(id) under root (KeeperCommand). A Keeper of another run at an address is an
// error, so a run never takes another ensemble's quorum for its own.
//
// envi goes on a connection made before mntr's and is answered after mntr is, so the Keeper that
// answers it held the address while mntr was answered: it accepted that connection there and still
// ran, and a Keeper opens its listener once, at its start, without SO_REUSEPORT, and closes it only
// in its shutdown, which closes each Keeper connection right after (ClickHouse
// programs/keeper/Keeper.cpp: socketBindListen, createServer, the shutdown's server.stop() and
// KeeperTCPHandler::closeAllConnections). Neither caller stops a Keeper while it waits.
func InQuorum(ctx context.Context, root string) (bool, error) {
	addresses := make([]string, len(KeeperHosts))
	for i, host := range KeeperHosts {
		addresses[i] = net.JoinHostPort(host, strconv.Itoa(eventstore.KeeperPort))
	}
	return inQuorumAt(ctx, root, addresses)
}

// inQuorumAt is InQuorum with Keeper server i+1 at addresses[i].
func inQuorumAt(ctx context.Context, root string, addresses []string) (bool, error) {
	quorum := false
	for i, address := range addresses {
		want, err := filepath.EvalSymlinks(filepath.Join(root, KeeperDir(i+1)))
		if err != nil {
			return false, err
		}
		held, err := dialKeeper(ctx, address)
		if err != nil {
			return false, nil
		}
		mntr, mntrErr := fourLetters(ctx, address, "mntr")
		envi, err := ask(ctx, held, "envi")
		if err != nil || !bytes.Contains(envi, []byte("\nuser.dir=")) {
			return false, nil
		}
		// envi writes user.dir, the working directory with a slash after it, and then user.tmp
		// (ClickHouse src/Coordination/FourLetterCommand.cpp, EnviCommand::run), so the line is
		// matched whole, a newline in the directory's name included.
		if !bytes.Contains(envi, []byte("\nuser.dir="+want+"/\nuser.tmp=")) {
			return false, fmt.Errorf("the Keeper at %s does not run from %s, where this run started it, and answers envi with %q: a Keeper of another run holds the address", address, want, envi)
		}
		if mntrErr == nil && inQuorum.Match(mntr) {
			quorum = true
		}
	}
	return quorum && ctx.Err() == nil, nil
}

// fourLetters sends Keeper's four-letter command to address and returns its answer, within ctx.
func fourLetters(ctx context.Context, address, command string) ([]byte, error) {
	conn, err := dialKeeper(ctx, address)
	if err != nil {
		return nil, err
	}
	return ask(ctx, conn, command)
}

func dialKeeper(ctx context.Context, address string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	return dialer.DialContext(ctx, "tcp", address)
}

// ask sends Keeper's four-letter command on conn and returns its answer, within ctx. It closes conn.
func ask(ctx context.Context, conn net.Conn, command string) ([]byte, error) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(conn, command); err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(conn)
	if err == nil {
		err = ctx.Err()
	}
	return answer, err
}

var inQuorum = regexp.MustCompile(`(?m)^zk_server_state[[:space:]]+(leader|follower)$`)

func holderOf(dir, host string) int {
	text, err := os.ReadFile(filepath.Join(dir, host))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func writeFiles(dir string, files map[string]string) error {
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

type process struct {
	name, log string
	cmd       *exec.Cmd
	// ended closes once the process has exited, and err is then what its Wait returned.
	ended chan struct{}
	err   error
}

func start(name, dir string, cmd *exec.Cmd) (*process, error) {
	log, err := os.OpenFile(filepath.Join(dir, "stdout.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	p := &process{name: name, log: log.Name(), cmd: cmd, ended: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		_ = log.Close()
		close(p.ended)
	}()
	return p, nil
}

func (p *process) stop() error {
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop %s: %w", p.name, err)
	}
	select {
	case <-p.ended:
		if p.err != nil {
			return fmt.Errorf("%s exited with %w after SIGTERM; its log ends: %s", p.name, p.err, p.logTail())
		}
		return nil
	case <-time.After(2 * time.Minute):
		_ = p.cmd.Process.Kill()
		<-p.ended
		return fmt.Errorf("%s did not stop within 2 minutes of SIGTERM", p.name)
	}
}

func (p *process) kill() {
	_ = p.cmd.Process.Kill()
	<-p.ended
}

func (p *process) logTail() string {
	text, err := os.ReadFile(p.log)
	if err != nil {
		return err.Error()
	}
	if len(text) > 3000 {
		text = text[len(text)-3000:]
	}
	return string(text)
}

func await(ctx context.Context, p *process, fact string, holds func(context.Context) bool) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for !holds(ctx) {
		select {
		case <-p.ended:
			return fmt.Errorf("%s ended while waiting for %s: %v; its log ends: %s", p.name, fact, p.err, p.logTail())
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: %w; its log ends: %s", fact, ctx.Err(), p.logTail())
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

func answers(ctx context.Context, endpoint string) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/ping", nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func execAsDefault(ctx context.Context, endpoint, statement string) error {
	_, err := queryAsDefault(ctx, endpoint, statement)
	return err
}

// queryAsDefault runs statement as the default login at endpoint and returns its answer, trimmed.
func queryAsDefault(ctx context.Context, endpoint, statement string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/?"+url.Values{"wait_end_of_query": {"1"}}.Encode(), strings.NewReader(statement))
	if err != nil {
		return "", err
	}
	request.Header.Set("X-ClickHouse-User", "default")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: %s", statement, body)
	}
	return strings.TrimSpace(string(body)), nil
}

// TakesDDL reports whether the events database at endpoint takes DDL. A server started again from a
// store's data directory reads its database's log from Keeper first, and until it has, it refuses
// DDL with code 159 or 529, as a store started from telemetry's prebuilt state does
// (telemetrytest.PrebuiltStoreReady).
func TakesDDL(ctx context.Context, endpoint string) (bool, error) {
	for _, statement := range []string{
		"SYSTEM SYNC DATABASE REPLICA events",
		"CREATE TABLE IF NOT EXISTS events.legion_schema_versions (version UInt64) ENGINE = ReplicatedReplacingMergeTree ORDER BY version",
	} {
		err := execAsDefault(ctx, endpoint, statement)
		if err != nil && (strings.Contains(err.Error(), "Code: 159. ") || strings.Contains(err.Error(), "Code: 529. ")) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

// Build makes the stores under root: it starts the source and the destination's Keeper servers
// and first replica from the store's files and migrates the source and that replica at once. With
// forArchive, for stores a test may start from long after (noMerges), it then stops each server
// with SIGTERM, so Keeper holds no session of a server that is gone, and starts it again
// WithoutMerges until none of its tables' queues holds a merge or mutation (settle). It records the
// source's whole snapshots, stops each server with SIGTERM, and writes what it applied and
// recorded to AppliedFile.
func Build(ctx context.Context, binary, root string, forArchive bool) (Applied, error) {
	var applied Applied
	release, err := ClaimKeeperHosts(ctx, testport.ClaimDir(), os.Getpid(), nil)
	if err != nil {
		return applied, err
	}
	defer release()
	source, writer := SourceFiles("", ""), ReplicaFiles(1, "", "")
	if err := PortsFree(source.Offset, writer.Offset); err != nil {
		return applied, err
	}
	var started []*process
	stopped := false
	defer func() {
		if !stopped {
			for _, p := range started {
				p.kill()
			}
		}
	}()
	for id := 1; id <= eventstore.KeeperReplicas; id++ {
		dir := filepath.Join(root, KeeperDir(id))
		if err := WriteKeeper(dir, id); err != nil {
			return applied, err
		}
		p, err := start(KeeperDir(id), dir, KeeperCommand(binary, dir, id))
		if err != nil {
			return applied, err
		}
		started = append(started, p)
	}
	startServer := func(dir string, files ServerFiles) (*process, error) {
		if err := files.Write(dir); err != nil {
			return nil, err
		}
		p, err := start(files.Name, dir, files.Command(binary, dir))
		if err != nil {
			return nil, err
		}
		started = append(started, p)
		if err := await(ctx, p, files.Name+" to answer /ping", func(ctx context.Context) bool { return answers(ctx, files.URL()) }); err != nil {
			return nil, err
		}
		return p, execAsDefault(ctx, files.URL(), CreateDatabase)
	}
	sourceProcess, err := startServer(filepath.Join(root, SourceDir), source)
	if err != nil {
		return applied, err
	}
	var foreign error
	if err := await(ctx, started[0], "a member of the Keeper ensemble to join its quorum", func(ctx context.Context) bool {
		quorum, err := InQuorum(ctx, root)
		foreign = err
		return quorum || err != nil
	}); err != nil {
		return applied, err
	}
	if foreign != nil {
		return applied, foreign
	}
	writerProcess, err := startServer(filepath.Join(root, ReplicaDir(1)), writer)
	if err != nil {
		return applied, err
	}
	var group sync.WaitGroup
	errs := make([]error, 2)
	for i, s := range []struct {
		files   ServerFiles
		process *process
		applied *[]int
	}{{source, sourceProcess, &applied.Source}, {writer, writerProcess, &applied.Destination}} {
		group.Go(func() {
			versions, err := telemetry.Migrate(ctx, telemetry.NewClient(s.files.URL(), telemetry.Login{User: eventstore.SchemaUser, Password: Passwords.Schema}),
				func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
			if err == nil && len(versions) == 0 {
				err = errors.New("applied no migration to a new store")
			}
			if err != nil {
				errs[i] = fmt.Errorf("migrate %s: %w; its log ends: %s", s.files.Name, err, s.process.logTail())
			}
			*s.applied = versions
		})
	}
	group.Wait()
	if err := errors.Join(errs...); err != nil {
		return applied, err
	}
	ddl := func(files ServerFiles, p *process) error {
		var failed error
		if err := await(ctx, p, files.Name+"'s events database to take DDL", func(ctx context.Context) bool {
			ready, err := TakesDDL(ctx, files.URL())
			failed = err
			return ready || err != nil
		}); err != nil {
			return err
		}
		if failed != nil {
			return fmt.Errorf("%s's events database: %w", files.Name, failed)
		}
		return nil
	}
	for _, s := range []struct {
		files   ServerFiles
		process *process
	}{{source, sourceProcess}, {writer, writerProcess}} {
		if err := ddl(s.files, s.process); err != nil {
			return applied, err
		}
	}
	if forArchive {
		// Each store starts once more, with merges off, and is archived once none of its tables'
		// queues holds a merge or mutation (noMerges, settle).
		var tables [][]string
		for _, files := range []ServerFiles{source, writer} {
			names, err := queryAsDefault(ctx, files.URL(), "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE 'Replicated%' ORDER BY name")
			if err != nil {
				return applied, err
			}
			tables = append(tables, strings.Fields(names))
		}
		keepers := started[:eventstore.KeeperReplicas]
		for _, p := range started[eventstore.KeeperReplicas:] {
			if err := p.stop(); err != nil {
				return applied, err
			}
		}
		started = keepers
		for i, s := range []struct {
			dir   string
			files ServerFiles
		}{{filepath.Join(root, SourceDir), source.WithoutMerges()}, {filepath.Join(root, ReplicaDir(1)), writer.WithoutMerges()}} {
			p, err := startServer(s.dir, s.files)
			if err != nil {
				return applied, err
			}
			if err := ddl(s.files, p); err != nil {
				return applied, err
			}
			if err := settle(ctx, p, s.files.URL(), tables[i]); err != nil {
				return applied, err
			}
		}
	}
	snapshots, err := WholeSnapshots(ctx, source.URL())
	if err != nil {
		return applied, fmt.Errorf("the source's snapshots: %w", err)
	}
	if len(snapshots) == 0 {
		return applied, errors.New("the source holds no table of snapshots")
	}
	for table, whole := range snapshots {
		if len(whole) == 0 {
			return applied, fmt.Errorf("the source's %s holds no whole snapshot, though its migration stores a first one", table)
		}
	}
	applied.Snapshots = snapshots
	stopped = true
	var stopErrs error
	for _, p := range slices.Concat(started[eventstore.KeeperReplicas:], started[:eventstore.KeeperReplicas]) {
		stopErrs = errors.Join(stopErrs, p.stop())
	}
	if stopErrs != nil {
		return applied, stopErrs
	}
	encoded, err := json.Marshal(applied)
	if err != nil {
		return applied, err
	}
	return applied, os.WriteFile(filepath.Join(root, AppliedFile), encoded, 0o644)
}

// WholeSnapshots reads, for each table of the events database at endpoint with a snapshot_id
// column, the snapshots it holds whole, those with as many rows as their header row gives
// (snapshot_rows), with the rows of each, by snapshot ID. A table with no whole snapshot maps to an
// empty map.
func WholeSnapshots(ctx context.Context, endpoint string) (map[string]map[string]int, error) {
	tables, err := queryAsDefault(ctx, endpoint, "SELECT table FROM system.columns WHERE database = 'events' AND name = 'snapshot_id' "+
		"AND table IN (SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree') ORDER BY table")
	if err != nil {
		return nil, err
	}
	snapshots := map[string]map[string]int{}
	for _, table := range strings.Fields(tables) {
		answer, err := queryAsDefault(ctx, endpoint, "SELECT toString(snapshot_id), count() FROM events.`"+table+"` GROUP BY snapshot_id HAVING count() = max(snapshot_rows) FORMAT TSV")
		if err != nil {
			return nil, err
		}
		whole := map[string]int{}
		for line := range strings.Lines(answer) {
			id, counted, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
			rows, err := strconv.Atoi(counted)
			if !ok || err != nil {
				return nil, fmt.Errorf("events.%s's whole snapshots: a line that is not an ID and a count: %q", table, line)
			}
			whole[id] = rows
		}
		snapshots["events."+table] = whole
	}
	return snapshots, nil
}

// settle waits, at most two minutes, until each of tables, the replicated tables of the events
// database at endpoint, is active, none holds a merge or mutation in its queue, and no mutation is
// unfinished. The server runs WithoutMerges, so it adds no merge or mutation to a queue
// (mergeSelectingTask) and runs those its queues hold, and each table has this one replica, so no
// other server adds one. Each poll first pulls each table's log into its queue (SYSTEM SYNC REPLICA
// ... PULL), so an entry an earlier start left in the log is counted too.
func settle(ctx context.Context, p *process, endpoint string, tables []string) error {
	if len(tables) == 0 {
		return errors.New("the events database holds no replicated table")
	}
	const left = "SELECT (SELECT count() FROM system.replicas WHERE database = 'events' AND NOT is_readonly), " +
		"(SELECT count() FROM system.replication_queue WHERE database = 'events' AND type IN ('MERGE_PARTS', 'MUTATE_PART')), " +
		"(SELECT count() FROM system.mutations WHERE database = 'events' AND NOT is_done) FORMAT TSV"
	settled := fmt.Sprintf("%d\t0\t0", len(tables))
	last := ""
	if err := await(ctx, p, "no queued merge or mutation in "+p.name+"'s events database", func(ctx context.Context) bool {
		for _, table := range tables {
			if err := execAsDefault(ctx, endpoint, "SYSTEM SYNC REPLICA events.`"+table+"` PULL"); err != nil {
				last = err.Error()
				return false
			}
		}
		answer, err := queryAsDefault(ctx, endpoint, left)
		if err != nil {
			answer = err.Error()
		}
		last = answer
		return answer == settled
	}); err != nil {
		diagnose, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		queue, queueErr := queryAsDefault(diagnose, endpoint, "SELECT table, type, new_part_name, postpone_reason FROM system.replication_queue WHERE database = 'events' FORMAT TSV")
		return fmt.Errorf("%w; of %d replicated tables, active, queued merges and mutations, unfinished mutations: %s; the queues: %s %v", err, len(tables), last, queue, queueErr)
	}
	return nil
}

// ReadApplied reads what Build applied and recorded from the stores under root.
func ReadApplied(root string) (Applied, error) {
	var applied Applied
	encoded, err := os.ReadFile(filepath.Join(root, AppliedFile))
	if err != nil {
		return applied, err
	}
	return applied, json.Unmarshal(encoded, &applied)
}
