package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// goHomeKeys are the homes `go` derives its caches and its configuration from where GOPATH,
// GOMODCACHE, GOCACHE and GOENV are unset, as on a CI runner: the module cache under $HOME/go, the
// build cache under the cache home and the configuration under the config home.
var goHomeKeys = []string{"HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME"}

// goHomes is each of goHomeKeys the test process held as it began, before any test set its own on
// the process, as KEY=value entries. The idle rig sets the home of its workspaces on the process
// (idleRigWorkspaces, fixtureenv.Home), and a `go build` under that home finds a cold module cache
// in the test's temporary directory: it downloads every module there, and the read-only files
// it leaves fail t.TempDir's removal.
var goHomes = func() []string {
	var homes []string
	for _, key := range goHomeKeys {
		if value, ok := os.LookupEnv(key); ok {
			homes = append(homes, key+"="+value)
		}
	}
	return homes
}()

// legionBuild is this test binary's one build of `legion`, which every buildLegion of the process
// answers. One build serves every test that runs the command: a build takes about a minute in an
// issue pod, and each race leg runs its group of this package's tests under one deadline. The
// binary goes into the directory testbuild builds into
// (testbuild.Dir), which testbuild.Main removes once the tests are done, since a test's own
// temporary directory is gone before the next test runs; by is the test whose call built it, and
// took is how long its `go build` ran.
var legionBuild struct {
	once   sync.Once
	binary string
	by     string
	took   time.Duration
	err    error
}

func buildLegion(t *testing.T) string {
	t.Helper()
	built := false
	legionBuild.once.Do(func() {
		built = true
		legionBuild.by = t.Name()
		dir, err := testbuild.Dir()
		if err != nil {
			legionBuild.err = fmt.Errorf("find the directory to build legion into: %w", err)
			return
		}
		legionBuild.binary = filepath.Join(dir, "legion")
		legionBuild.took, legionBuild.err = compileLegion(legionBuild.binary)
	})
	if legionBuild.err != nil {
		t.Fatal(legionBuild.err)
	}
	if built {
		t.Logf("built legion in %s", legionBuild.took.Round(time.Millisecond))
	} else {
		t.Logf("reused the legion built by %s (its build took %s): %s", legionBuild.by, legionBuild.took.Round(time.Millisecond), legionBuild.binary)
	}
	return legionBuild.binary
}

// goProxyEnv names the variable under which daemon_test declares the module tree of the workspace
// (@go_module_proxy, bazel/go/module_proxy.bzl), relative to TEST_SRCDIR.
const goProxyEnv = "LEGION_TEST_GO_PROXY"

// moduleSource is the module source of a `go build` of legion under Bazel: the declared tree
// (goProxyEnv) behind the module cache, and nothing past it, whatever proxy, private paths or
// checksum database the job's environment names. The job's cache (a CI leg's restored GOMODCACHE)
// still serves each module it holds; a module it lacks, such as one a change adds that main's cache
// fill has not downloaded yet, comes from the tree, since the sandbox reaches no network. The tree
// holds only bytes the checked-in sums pin, so no checksum database is asked. Outside Bazel
// (goProxyEnv unset) it is nil, and go reads the environment's own module source.
func moduleSource() ([]string, error) {
	relative := os.Getenv(goProxyEnv)
	if relative == "" {
		return nil, nil
	}
	root := os.Getenv("TEST_SRCDIR")
	if root == "" {
		return nil, fmt.Errorf("%s names %s, but TEST_SRCDIR is unset", goProxyEnv, relative)
	}
	tree := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Stat(tree)
	if err != nil {
		return nil, fmt.Errorf("the module tree %s names: %w", goProxyEnv, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("the module tree %s names, %s, is not a directory", goProxyEnv, tree)
	}
	return []string{"GOPROXY=file://" + filepath.ToSlash(tree) + ",off", "GOSUMDB=off", "GONOSUMDB=", "GONOPROXY=", "GOPRIVATE=", "GOINSECURE="}, nil
}

// compileLegion builds this checkout's ./cmd/legion into binary and answers how long the build
// ran. It builds from the checkout's daemon module (testcheckout), not from the test's working
// directory: under Bazel that directory is in the runfiles tree, where go finds no module that
// holds ./cmd/legion. It builds with the caches of the process's own homes (goHomes), whatever
// homes the test that called buildLegion has set since, and the module source moduleSource names,
// and links leakguardtest.NoNetworkLinked, so no guard of the legion it builds reads GitHub.
func compileLegion(binary string, tags ...string) (time.Duration, error) {
	pkg, err := testcheckout.Find()
	if err != nil {
		return 0, err
	}
	source, err := moduleSource()
	if err != nil {
		return 0, err
	}
	module := filepath.Join(pkg, "..", "..")
	started := time.Now()
	args := []string{"build", "-ldflags", leakguardtest.NoNetworkLinked, "-o", binary}
	if len(tags) != 0 {
		args = append(args, "-tags", strings.Join(tags, ","))
	}
	build := exec.Command("go", append(args, "./cmd/legion")...)
	build.Dir = module
	environ := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains(goHomeKeys, key)
	})
	build.Env = slices.Concat(environ, goHomes, source, []string{"GOFLAGS="})
	if out, err := build.CombinedOutput(); err != nil {
		return 0, fmt.Errorf("build legion from %s: %v\n%s", module, err, out)
	}
	return time.Since(started), nil
}

type idleRigCommand struct {
	stdout, stderr string
	code           int
	err            error
}

// legion runs the `legion` binary with args against the rig's daemon, as an operator runs it on the
// daemon's own host: it finds the daemon by --port (daemonAddress) and reads the operator's bearer
// from the file the configuration names.
func (r *idleWakeRig) legion(binary string, args ...string) idleRigCommand {
	r.t.Helper()
	ran := legionRun(binary, args...)
	if ran.err != nil {
		r.t.Fatalf("run legion %s: %v", strings.Join(args, " "), ran.err)
	}
	return ran
}

// legionRun runs the `legion` binary with args and answers what it printed and its exit. It fails
// nothing itself, so a goroutine of its own may run it.
func legionRun(binary string, args ...string) idleRigCommand {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	ran := idleRigCommand{stdout: stdout.String(), stderr: stderr.String()}
	if exit, ok := err.(*exec.ExitError); ok {
		ran.code = exit.ExitCode()
	} else if err != nil {
		ran.err = err
	}
	return ran
}

func (r *idleWakeRig) operatorFlags() []string {
	return []string{"--operator-token-file", r.cfg.OperatorTokenFile, "--port", strconv.Itoa(r.cfg.Port)}
}

func (r *idleWakeRig) releaseArgs(flags ...string) []string {
	return slices.Concat([]string{"project", "release"}, r.operatorFlags(), flags, []string{"--json"})
}

// projectRelease runs `legion project release … --json` with the extra flags given, once every
// role whose report the release reads has reported since its last turn
// (awaitReportsSinceLastTurn), and answers the run and the release it printed. A dry run waits as
// well, since it names each pod a release would ask by the same reports.
func (r *idleWakeRig) projectRelease(binary string, flags ...string) (idleRigCommand, api.ProjectReleaseResponse) {
	r.t.Helper()
	r.awaitReportsSinceLastTurn()
	ran := r.legion(binary, r.releaseArgs(flags...)...)
	var release api.ProjectReleaseResponse
	if err := json.Unmarshal([]byte(ran.stdout), &release); err != nil {
		r.t.Fatalf("legion project release %s exited %d printing %q (stderr %q), which is no release: %v",
			strings.Join(flags, " "), ran.code, ran.stdout, ran.stderr, err)
	}
	return ran, release
}

func awaitReleaseCommand(t *testing.T, done <-chan idleRigCommand) (idleRigCommand, api.ProjectReleaseResponse) {
	t.Helper()
	ran := testwait.Receive(t, "the end of the run of legion project release", done)
	var release api.ProjectReleaseResponse
	if err := json.Unmarshal([]byte(ran.stdout), &release); err != nil {
		t.Fatalf("legion project release exited %d printing %q (stderr %q), which is no release: %v", ran.code, ran.stdout, ran.stderr, err)
	}
	return ran, release
}

func (r *idleWakeRig) claimsByToken() map[claim.Token]api.OperatorClaim {
	r.t.Helper()
	listed := map[claim.Token]api.OperatorClaim{}
	for _, c := range r.api.claims() {
		listed[c.Token] = c
	}
	return listed
}

type idleRigStart struct {
	id      int64
	issue   string
	request record.SuperviseRequest
}

const idleRigStartsTable = "idle_rig_outbox_starts"

// startWatcher reads every `start` row written into the outbox since it began. The outbox deletes
// a row once its start ran, which at a boot is a few milliseconds after the row's write, so a
// reader of the outbox itself misses rows however often it reads: the rig's database copies each
// row into idleRigStartsTable in the transaction that writes it, and the watcher reads that copy.
type startWatcher struct {
	pool *store.Pool
	// floor is the newest start recorded when the watch began: a row at or under it was written
	// before, by whatever the test did earlier, and is not counted.
	floor int64
}

// watchStarts begins reading the outbox's start rows written from now on. A rig's first watch
// makes the table and the trigger that fills it, in one transaction, so a later watch finds both
// or neither. The database is the rig's own clone (isolatedOutboxPool), dropped when the test
// ends, so no other test sees either.
func (r *idleWakeRig) watchStarts() *startWatcher {
	r.t.Helper()
	ctx := context.Background()
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var made bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, idleRigStartsTable).Scan(&made); err != nil || made {
			return err
		}
		for _, statement := range []string{
			`create table ` + idleRigStartsTable + ` (id bigint not null, issue text not null, payload jsonb not null)`,
			`create function idle_rig_record_start() returns trigger language plpgsql as $$
				begin insert into ` + idleRigStartsTable + ` (id, issue, payload) values (new.id, new.issue, new.payload); return null; end $$`,
			`create trigger idle_rig_record_start after insert on outbox for each row
				when (new.kind = 'supervise' and new.payload->>'op' = 'start') execute function idle_rig_record_start()`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.t.Fatalf("make the record of the outbox's start rows: %v", err)
	}
	w := &startWatcher{pool: r.pool}
	if err := r.pool.QueryRow(ctx, `select coalesce(max(id), 0) from `+idleRigStartsTable).Scan(&w.floor); err != nil {
		r.t.Fatalf("read the newest start row recorded: %v", err)
	}
	return w
}

func (w *startWatcher) seen() (map[string][]idleRigStart, error) {
	rows, err := w.pool.Query(context.Background(),
		`select id, issue, payload::text from `+idleRigStartsTable+` where id > $1 order by id`, w.floor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byRole := map[string][]idleRigStart{}
	for rows.Next() {
		var start idleRigStart
		var payload string
		if err := rows.Scan(&start.id, &start.issue, &payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(payload), &start.request); err != nil {
			return nil, fmt.Errorf("decode start row %d: %w", start.id, err)
		}
		key := idleRigKey(start.issue, string(start.request.Role))
		byRole[key] = append(byRole[key], start)
	}
	return byRole, rows.Err()
}

// letStart ends the rig's hold of issue (idleRigSeed.heldBack): the pod of the issue that stands,
// and each made from now on, readies its disk and starts its launchers. A test lets an issue
// start once.
func (r *idleWakeRig) letStart(issue idleRigIssue) {
	r.t.Helper()
	if issue.heldBack == nil {
		r.t.Fatalf("the rig never held %s back", issue.key)
	}
	close(issue.heldBack)
}

// stopLaunchers stops every launcher of issue's pod in cluster while the pod stands, as the end
// of the pod's one container stops them. The rig starts a pod's launchers once, as the pod comes
// up (podReady), so none of them starts again in that pod.
func (r *idleWakeRig) stopLaunchers(cluster *issueSandboxAPI, issue idleRigIssue) {
	r.pods.podGone(cluster.prefix, issue.pod)
}

// deleteEverySandboxByHand deletes every Sandbox of cluster as a person's `kubectl delete
// sandboxes --all` does (issueSandboxAPI.deleteEverySandbox), and returns the names it deleted
// only when the pod of each is gone and no process of that pod runs. kubectl waits for a
// foreground delete, which deletes the pods before their Sandboxes, and the end of a pod ends its
// processes. A daemon restarted before then finds the role processes of a deleted pod still
// running. Each one dials the new daemon again and holds its claim's stream at the generation that
// the claim records. The claim's relaunch in another cluster is then refused
// (stream.Listener.register, "already bound to a live stream"), its process exits, and each such
// exit charges a launch failure, until the launch budget is spent and the claim fails.
func (r *idleWakeRig) deleteEverySandboxByHand(cluster *issueSandboxAPI) []string {
	r.t.Helper()
	deleted := cluster.deleteEverySandbox()
	idleRigEventually(r.t, "the pod of each Sandbox deleted by hand gone, and no process of it running", func() bool {
		for _, name := range deleted {
			if cluster.pod(name) || r.pods.runs(cluster.prefix, name) {
				return false
			}
		}
		return true
	})
	return deleted
}

// onAnotherAccount has the pod of the Sandbox name read as running on the Kubernetes service
// account account, as a pod made before an operator changed the account issue pods run as: the
// pod's spec names account, which the pod update sweep reads as drift that breaks the pod
// (sandbox's accountDrift, runtime.DriftAccount), so a round opens over it.
// Its containers are left as they are, on the daemon's own image, so the runtime's image mark
// reads no other image. It answers whether the API held the pod.
func (a *issueSandboxAPI) onAnotherAccount(name, account string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	held, ok := a.objects["pods"][name]
	if !ok {
		return false
	}
	pod := kubeClone(held)
	spec, _ := pod["spec"].(map[string]any)
	if spec == nil {
		return false
	}
	spec["serviceAccountName"] = account
	a.putLocked("pods", name, pod)
	return true
}

type idleRigOutboxRow struct {
	attempts  int
	lastError string
}

func (r *idleWakeRig) outboxRowsOf(issue string, kind record.OutboxKind) []idleRigOutboxRow {
	r.t.Helper()
	listed, err := r.pool.Query(context.Background(),
		`select attempts, last_error from outbox where issue = $1 and kind = $2 order by id`, issue, string(kind))
	if err != nil {
		r.t.Fatalf("read the %s rows of %s: %v", kind, issue, err)
	}
	defer listed.Close()
	var rows []idleRigOutboxRow
	for listed.Next() {
		var row idleRigOutboxRow
		if err := listed.Scan(&row.attempts, &row.lastError); err != nil {
			r.t.Fatalf("read a %s row of %s: %v", kind, issue, err)
		}
		rows = append(rows, row)
	}
	if err := listed.Err(); err != nil {
		r.t.Fatalf("read the %s rows of %s: %v", kind, issue, err)
	}
	return rows
}

// dueNow makes every row of kind the outbox holds for issue due now, and answers how many rows
// that is. The outbox runs a row by its due time, so a test moves that time in place of waiting
// while a stopped daemon stays down. The rig drives its other clocks the same way, each by a row
// it back-dates (idleRigTick). It is called while no daemon runs, since a running outbox writes
// the due time of a row it holds.
func (r *idleWakeRig) dueNow(issue string, kind record.OutboxKind) int64 {
	r.t.Helper()
	moved, err := r.pool.Exec(context.Background(),
		`update outbox set next_at = now() where issue = $1 and kind = $2`, issue, string(kind))
	if err != nil {
		r.t.Fatalf("make the %s rows of %s due: %v", kind, issue, err)
	}
	return moved.RowsAffected()
}
