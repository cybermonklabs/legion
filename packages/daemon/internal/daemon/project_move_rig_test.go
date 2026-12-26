package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

var goHomeKeys = []string{"HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME"}

var goHomes = func() []string {
	var homes []string
	for _, key := range goHomeKeys {
		if value, ok := os.LookupEnv(key); ok {
			homes = append(homes, key+"="+value)
		}
	}
	return homes
}()

var legionBuild struct {
	once   sync.Once
	binary string
	by     string
	took   time.Duration
	err    error
}

func buildLegion(t *testing.T) string {
	t.Helper()
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		root, path := os.Getenv("TEST_SRCDIR"), os.Getenv("LEGION_TEST_BUILD_LEGION")
		if root == "" || path == "" {
			t.Fatal("the Bazel Legion fixture requires TEST_SRCDIR and LEGION_TEST_BUILD_LEGION")
		}
		binary, err := testbuild.Runfile(root, path)
		if err != nil {
			t.Fatalf("resolve the Bazel Legion fixture: %v", err)
		}
		return binary
	}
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

func compileLegion(binary string) (time.Duration, error) {
	pkg, err := testcheckout.Find()
	if err != nil {
		return 0, err
	}
	module := filepath.Join(pkg, "..", "..")
	started := time.Now()
	build := exec.Command("go", "build", "-tags=legion_move_fixture", "-ldflags", leakguardtest.NoNetworkLinked, "-o", binary, "./cmd/legion")
	build.Dir = module
	environ := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains(goHomeKeys, key)
	})
	build.Env = slices.Concat(environ, goHomes, []string{"GOFLAGS="})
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

func (r *idleWakeRig) legion(binary string, args ...string) idleRigCommand {
	r.t.Helper()
	ran := legionRun(binary, args...)
	if ran.err != nil {
		r.t.Fatalf("run legion %s: %v", strings.Join(args, " "), ran.err)
	}
	return ran
}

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

type startWatcher struct {
	pool  *store.Pool
	floor int64
}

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

func (r *idleWakeRig) queuedStartFor(t *testing.T, token claim.Token) (idleRigStart, bool) {
	t.Helper()
	rows, err := r.pool.Query(t.Context(),
		`select id, issue, payload::text from outbox where kind = 'supervise' and payload->>'op' = 'start' order by id`)
	if err != nil {
		t.Fatalf("read the queued start of %s: %v", token, err)
	}
	defer rows.Close()
	var found []idleRigStart
	for rows.Next() {
		var start idleRigStart
		var payload string
		if err := rows.Scan(&start.id, &start.issue, &payload); err != nil {
			t.Fatalf("read a queued start row: %v", err)
		}
		if err := json.Unmarshal([]byte(payload), &start.request); err != nil {
			t.Fatalf("decode queued start row %d: %v", start.id, err)
		}
		named, err := start.request.ClaimOf(r.project, start.issue)
		if err != nil {
			t.Fatalf("resolve the claim of queued start row %d: %v", start.id, err)
		}
		if named == token {
			found = append(found, start)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queued start of %s: %v", token, err)
	}
	if len(found) > 1 {
		t.Fatalf("the unfinished launch of %s has the queued starts %+v, want at most one", token, found)
	}
	if len(found) == 0 {
		return idleRigStart{}, false
	}
	return found[0], true
}

func moveStartsFor(project string, token claim.Token, batches ...[]idleRigStart) ([]idleRigStart, error) {
	byID := map[int64]idleRigStart{}
	var found []idleRigStart
	for _, batch := range batches {
		for _, start := range batch {
			if previous, seen := byID[start.id]; seen {
				if !reflect.DeepEqual(previous, start) {
					return nil, fmt.Errorf("start row %d was recorded inconsistently: %+v and %+v", start.id, previous, start)
				}
				continue
			}
			byID[start.id] = start
			named, err := start.request.ClaimOf(project, start.issue)
			if err != nil {
				return nil, fmt.Errorf("resolve the claim of start row %d: %w", start.id, err)
			}
			if named == token {
				found = append(found, start)
			}
		}
	}
	return found, nil
}

func (r *idleWakeRig) letStart(issue idleRigIssue) {
	r.t.Helper()
	if issue.heldBack == nil {
		r.t.Fatalf("the rig never held %s back", issue.key)
	}
	close(issue.heldBack)
}

func (r *idleWakeRig) stopLaunchers(cluster *issueSandboxAPI, issue idleRigIssue) {
	r.pods.podGone(cluster.prefix, issue.pod)
}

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

func (r *idleWakeRig) dueNow(issue string, kind record.OutboxKind) int64 {
	r.t.Helper()
	moved, err := r.pool.Exec(context.Background(),
		`update outbox set next_at = now() where issue = $1 and kind = $2`, issue, string(kind))
	if err != nil {
		r.t.Fatalf("make the %s rows of %s due: %v", kind, issue, err)
	}
	return moved.RowsAffected()
}
