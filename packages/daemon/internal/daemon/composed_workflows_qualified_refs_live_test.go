//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An earlier Dispatch build (block schema 23) and its tree. The driver builds it with
// -tags testhooks from the second checkout and names both here.
const (
	qrefsOldBuild       = "c53f728e1e"
	qrefsOldDispatchEnv = "LEGION_E2E_QREFS_OLD_DISPATCH"
	qrefsOldRootEnv     = "LEGION_E2E_QREFS_OLD_ROOT"
	qrefsCreateStaged   = "DISPATCH_TEST_CREATE_STAGED"
	// The first block schema whose relationship writer walks plan needs (freeze 6).
	qrefsReaderSchema = 25
	// Words of the reader floor's refusal (store migration 20261228110421_qualified_need_reader_floor).
	qrefsFloorWords = "below the qualified-need floor 25"
	// Words the plan writer uses before the deployment has certified the serving processes.
	qrefsFleetWords = "the deployment has not confirmed that every Dispatch process"
	// Words of the plan writer's refusal of a new need into another issue while its creation policy is
	// off (pmdoc/pointers.go).
	qrefsCreationWords = "cannot introduce needs into other issues"
	// Markers the driver reads: each names the one fault its red arm plants.
	qrefsFloorBypassed = "QREFS-FLOOR-BYPASSED"
	qrefsFleetBypassed = "QREFS-FLEET-BYPASSED"
)

// TestQualifiedReferencesAcrossTwoDispatchBuilds proves ARCHITECTURE.md's rule for qualified plan
// references (packages/envoy/ARCHITECTURE.md, "Before enabling qualified plan references from the
// daemon ..."): one isolated database, two Dispatch builds serving it in turn, the new daemon only.
// Dispatch alone decides whether a plan may introduce a need into another issue: its issue-tree
// creation policy (on here only with DISPATCH_TEST_CREATE_STAGED=1), and its fleet check, which
// refuses such a need while a process below block schema 25 is live.
// Each step logs "QREFS-STEP <name> start|pass|fail", which the driver reads. The chain from 3(a)
// to 4(ii) runs only while every earlier step passed, since each reads the state the earlier ones
// leave. The 4(iii) cases after the chain and each check of 4(iv) are subtests: a failing one
// leaves the others to report.
//
//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestQualifiedReferencesAcrossTwoDispatchBuilds(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	oldBinary, oldRoot := os.Getenv(qrefsOldDispatchEnv), os.Getenv(qrefsOldRootEnv)
	if oldBinary == "" || oldRoot == "" {
		t.Fatalf("UNKNOWN: %s and %s must name the earlier Dispatch build and its tree", qrefsOldDispatchEnv, qrefsOldRootEnv)
	}
	t.Run("rolling-replacement", func(t *testing.T) {
		q := newQrefsRun(t, oldBinary, oldRoot)
		q.step("3a-old-live-need-refused", q.oldLiveNeedRefused)
		q.step("4iii-old-stopped-need-commits", q.oldStoppedNeedCommits)
		q.step("3b-both-replicas-locked", q.bothReplicasLocked)
		q.step("3c-creation-off", q.creationOffThroughDaemon)
		q.step("4i-commit-through-daemon", q.commitThroughDaemon)
		q.step("4ii-creation-off", q.creationOff)
		q.sub("4iii-old-build-refused", q.oldBuildRefused)
		q.sub("4iii-custody-restart-keeps-edges", q.custodyRestart)
		q.sub("4iii-third-start-refused", func() { q.oldStartRefused(3) })
		q.fallbackChecks()
	})
	for _, comparison := range []struct {
		name string
		run  func(*qrefsRun)
	}{
		{"expired-heartbeat", (*qrefsRun).expiredHeartbeat},
		{"floor-after-withdrawal", (*qrefsRun).floorAfterWithdrawal},
	} {
		t.Run(comparison.name, func(t *testing.T) {
			t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", filepath.Join(composedEvidence(t), comparison.name))
			q := newQrefsRun(t, oldBinary, oldRoot)
			q.mark(comparison.name, func() { comparison.run(q) })
		})
	}
}

type qrefsRun struct {
	t         *testing.T
	f         *composedOutside
	root      string
	oldBinary string
	oldRoot   string
	key       string
	pool      *pgxpool.Pool
	replica   *scratchDispatch
	old       *scratchDispatch
	keys      []string
	processes []map[string]any
	digests   map[string]string
	starts    int

	// The edges the steps commit, which the later steps read.
	tooSoon   [2]string // 3(a): A's need of B refused while the old build is live; B blocked_by A through it
	team      composedTeam
	waited    scratchIssue // 3(c): the issue the team's plan needs
	teamDoc   string       // 3(c): the team's plan document, registered by the control
	committed composedTeam // 4(i): the daemon-registered plan's issue
	target    scratchIssue // 4(i): the issue it needs
	child     scratchIssue // 4(i): a plain issue whose direct plan needs parent
	parent    scratchIssue
	// committedDoc is the plan document the daemon registered in 4(i).
	committedDoc string
	// stopped is 4(iii)'s committed pair: the first issue's plan needs the second.
	stopped [2]string
}

func newQrefsRun(t *testing.T, oldBinary, oldRoot string) *qrefsRun {
	t.Helper()
	for _, path := range []string{oldBinary, oldRoot} {
		if !filepath.IsAbs(path) {
			t.Fatalf("UNKNOWN: %s is not an absolute path", path)
		}
	}
	f := newComposedOutsideOn(t, "qrefs", nil, false)
	key, err := os.ReadFile(filepath.Join(f.board.home, ".local", "share", "dispatch", "signing-key"))
	if err != nil || strings.TrimSpace(string(key)) == "" {
		t.Fatalf("UNKNOWN: read the custody Dispatch's signing key: %v", err)
	}
	pool, err := pgxpool.New(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(t.Context(), `create table if not exists public.search_builtin_ranking (
		singleton boolean primary key default true check (singleton), since timestamptz not null default now())`); err != nil {
		t.Fatal(err)
	}
	q := &qrefsRun{t: t, f: f, root: liveCLICheckout(t), oldBinary: oldBinary, oldRoot: oldRoot,
		key: strings.TrimSpace(string(key)), pool: pool, digests: map[string]string{}}
	if !slices.Contains(f.board.env, qrefsCreateStaged+"=1") {
		t.Fatalf("UNKNOWN: the custody Dispatch was not started with %s=1", qrefsCreateStaged)
	}
	q.process("custody-1", "start", f.board, map[string]any{"by": "newComposedOutside"})
	return q
}

// step runs one step of the chain: it runs only if nothing failed before, and stops the test if it fails.
func (q *qrefsRun) step(name string, body func()) {
	t := q.t
	t.Helper()
	if t.Failed() {
		t.Fatalf("QREFS-STEP %s not run: an earlier step failed", name)
	}
	q.mark(name, body)
	if t.Failed() {
		t.FailNow()
	}
}

// sub runs one check as a subtest. The helpers it calls fail q.t, which is the subtest's while it runs.
func (q *qrefsRun) sub(name string, body func()) bool {
	top := q.t
	top.Helper()
	defer func() { q.t = top }()
	return top.Run(name, func(st *testing.T) {
		q.t = st
		q.mark(name, body)
	})
}

// mark logs the start and the result (pass, fail or skip) of one step and records it in the
// evidence directory.
func (q *qrefsRun) mark(name string, body func()) {
	t := q.t
	t.Helper()
	failedBefore := t.Failed()
	started := time.Now().UTC()
	t.Logf("QREFS-STEP %s start %s", name, started.Format(time.RFC3339Nano))
	completed := false
	defer func() {
		result := "pass"
		switch {
		case t.Skipped():
			result = "skip"
		case !completed || t.Failed() && !failedBefore:
			result = "fail"
		}
		ended := time.Now().UTC()
		t.Logf("QREFS-STEP %s %s %s", name, result, ended.Format(time.RFC3339Nano))
		composedCapture(t, "qrefs-step-"+name+".json", map[string]any{
			"step": name, "result": result, "started": started, "ended": ended,
		})
	}()
	body()
	completed = true
}

func (q *qrefsRun) capture(label string, value any) {
	q.t.Helper()
	composedCapture(q.t, "qrefs-"+label+".json", value)
}

func (q *qrefsRun) digest(binary string) string {
	q.t.Helper()
	if sum, ok := q.digests[binary]; ok {
		return sum
	}
	sum := composedExecutableDigest(q.t, binary)
	q.digests[binary] = sum
	return sum
}

// process records one start or stop of a Dispatch process, with the time, its build, whether it
// may create qualified needs, and the tail of its log.
func (q *qrefsRun) process(label, event string, d *scratchDispatch, extra map[string]any) {
	q.t.Helper()
	entry := map[string]any{
		"process": label, "event": event, "at": time.Now().UTC().Format(time.RFC3339Nano),
		"binary": d.binary, "binary_sha256": q.digest(d.binary), "port": d.port,
		"create_staged": slices.Contains(d.env, qrefsCreateStaged+"=1"),
	}
	if d.output != nil {
		entry["log_tail"] = qrefsTail(d.output.String(), 40)
	}
	maps.Copy(entry, extra)
	q.processes = append(q.processes, entry)
	q.capture("processes", q.processes)
}

func qrefsTail(text string, lines int) []string {
	all := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return all[max(0, len(all)-lines):]
}

func qrefsWithout(env []string, name string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
}

func (q *qrefsRun) newProcess(label, binary, root string, env []string, natsURL string) *scratchDispatch {
	q.t.Helper()
	q.starts++
	home := filepath.Join(q.t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		q.t.Fatal(err)
	}
	d := newScratchDispatch(q.t, root, binary, q.f.board.database, home)
	d.natsURL, d.env = natsURL, env
	d.log = evidenceFile(q.t, filepath.Join(composedEvidence(q.t), fmt.Sprintf("qrefs-%s-%d-dispatch.log", label, q.starts)))
	return d
}

// startReplica starts a second process of the custody build on the same database, with the first
// process's environment and signing key.
func (q *qrefsRun) startReplica() *scratchDispatch {
	q.t.Helper()
	d := q.newProcess("custody-2", q.f.board.binary, q.root, append(slices.Clone(q.f.board.env), "DISPATCH_SIGNING_KEY="+q.key), q.f.board.natsURL)
	q.t.Cleanup(func() { d.stop() })
	d.start()
	q.process("custody-2", "start", d, nil)
	return d
}

// oldProcess is the earlier build on the same database. It needs no bus for the writes
// and reads it makes here, and it shares the custody processes' signing key, so the registry
// admits it beside them unless something else refuses it.
func (q *qrefsRun) oldProcess() *scratchDispatch {
	q.t.Helper()
	env := append(sharedScratchBroker().dispatchEnv(), "DISPATCH_TEST_HOOKS=1", "DISPATCH_SIGNING_KEY="+q.key)
	return q.newProcess(qrefsOldBuild, q.oldBinary, q.oldRoot, env, "")
}

func (q *qrefsRun) stop(label string, d *scratchDispatch) {
	q.t.Helper()
	clean := d.stop()
	q.process(label, "stop", d, map[string]any{"clean_exit": clean})
	if !clean {
		q.t.Fatalf("%s did not stop cleanly", label)
	}
}

func (q *qrefsRun) fenceOldProcess() (token, instance string) {
	t := q.t
	t.Helper()
	rows, _ := q.registry()
	for _, row := range rows {
		if row.SchemaVersion < qrefsReaderSchema {
			if instance != "" || !strings.Contains(q.old.output.String(), "instance="+row.Instance) {
				t.Fatalf("the launcher cannot account for every earlier registration: %+v", rows)
			}
			instance = row.Instance
		}
	}
	if instance == "" || q.old.command == nil {
		t.Fatalf("the launcher owns no serving earlier process: %+v", rows)
	}
	token = uuid.NewString()
	var known []string
	if err := q.pool.QueryRow(t.Context(), `select public.begin_qualified_need_activation($1)::text[]`, token).Scan(&known); err != nil {
		t.Fatalf("fence older starts: %v", err)
	}
	if !slices.Equal(known, []string{instance}) {
		t.Fatalf("deployment fence names earlier instances %v, want only the launched instance %s", known, instance)
	}
	q.capture("activation-fence", map[string]any{"pid": q.old.command.Process.Pid, "instance": instance, "known": known})
	return token, instance
}

func (q *qrefsRun) finishActivation(token string, departed []string) bool {
	q.t.Helper()
	var activated bool
	if err := q.pool.QueryRow(q.t.Context(), `select public.finish_qualified_need_activation($1, $2::text[]::uuid[])`,
		token, departed).Scan(&activated); err != nil {
		q.t.Fatalf("finish the qualified-need activation: %v", err)
	}
	return activated
}

func (q *qrefsRun) stopOldAndActivate(token, instance string) {
	t := q.t
	t.Helper()
	command := q.old.command
	q.stop(qrefsOldBuild, q.old)
	if command.ProcessState == nil || !command.ProcessState.Exited() || command.ProcessState.ExitCode() != 0 {
		t.Fatalf("the launcher has no clean process exit of earlier PID %d", command.Process.Pid)
	}
	address := fmt.Sprintf("127.0.0.1:%d", q.old.port)
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err == nil {
		_ = conn.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("the earlier listener %s must be closed after exit: %v", address, err)
	}
	q.capture("activation-exit", map[string]any{"instance": instance, "pid": command.Process.Pid, "exit": command.ProcessState.ExitCode(), "listener": address, "connection_refused": true})
	if !q.finishActivation(token, []string{instance}) {
		t.Fatal("the trusted isolated launcher verified full departure, but the activation refused")
	}
	var cancelled bool
	if err := q.pool.QueryRow(t.Context(), `select public.cancel_qualified_need_activation($1)`, token).Scan(&cancelled); err != nil || cancelled {
		t.Fatalf("the completed compatibility floor could be released: %t, %v", cancelled, err)
	}
}

func (q *qrefsRun) restart(label string, d *scratchDispatch, env []string) {
	q.t.Helper()
	q.stop(label, d)
	d.env = env
	d.start()
	q.process(label, "start", d, map[string]any{"by": "restart"})
}

func (q *qrefsRun) issue(title, status string) scratchIssue {
	q.t.Helper()
	issue := q.f.issue(q.f.home, title, status, "")
	q.keys = append(q.keys, issue.Key)
	return issue
}

// ownerPlan selects, through the custody process the recording proxy forwards to, a plan of one
// task "work" that needs the whole issue named, as a daemon writes it directly.
func (q *qrefsRun) ownerPlan(label string, issue scratchIssue, needs string, want int) []byte {
	q.t.Helper()
	return q.ownerPlanOf(label, issue, q.f.document(issue.Key, "work"), needs, want)
}

func (q *qrefsRun) ownerPlanOf(label string, issue scratchIssue, doc, needs string, want int) []byte {
	q.t.Helper()
	body := composedPlanBody("owner", doc, 1, composedOutsideTask("work", needs))
	return q.f.selectAs(label, composedTeam{rig: q.f.home}, issue.Key, uuid.NewString(), body, want)
}

func (q *qrefsRun) personWrite(label, base, method, path string, body any) (int, []byte) {
	q.t.Helper()
	status, answer := dispatchAnswerAs(q.t, base, method, path, body, asPerson)
	evidence := map[string]any{"method": method, "path": path, "server": base, "status": status, "body": string(answer)}
	if json.Valid(answer) {
		evidence["body"] = json.RawMessage(answer)
	}
	q.capture(label, evidence)
	return status, answer
}

func qrefsCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Code
}

// isCycle holds for the relationship writer's cycle refusal: HTTP 409 DEPENDENCY_CYCLE, which /api/v2
// names ISSUE_CYCLE (apicode.DependencyCycle).
func isCycle(status int, body []byte) bool {
	code := qrefsCode(body)
	return status == http.StatusConflict && (code == "DEPENDENCY_CYCLE" || code == "ISSUE_CYCLE")
}

func (q *qrefsRun) requireCycle(label, base, issue string, fields map[string]any) {
	q.t.Helper()
	status, body := q.personWrite(label, base, http.MethodPatch, "/api/v2/issues/"+issue, fields)
	if !isCycle(status, body) {
		q.t.Fatalf("%s: PATCH %s %v answered HTTP %d %s, want 409 DEPENDENCY_CYCLE", label, issue, fields, status, body)
	}
}

func (q *qrefsRun) blockedBy(issue, target string) bool {
	q.t.Helper()
	var linked bool
	if err := q.pool.QueryRow(q.t.Context(), `select exists (select from issue_links
		where issue_key = $1 and kind = 'blocked_by' and target_key = $2)`, issue, target).Scan(&linked); err != nil {
		q.t.Fatal(err)
	}
	return linked
}

func (q *qrefsRun) parentOf(issue string) string {
	q.t.Helper()
	var parent *string
	if err := q.pool.QueryRow(q.t.Context(), `select parent_key from issues where key = $1`, issue).Scan(&parent); err != nil {
		q.t.Fatal(err)
	}
	if parent == nil {
		return ""
	}
	return *parent
}

type qrefsNeed struct {
	Plan      string `json:"plan"`
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
	Needs     string `json:"needs"`
}

// needs reads every stored plan need into another issue, the rows the reader floor counts.
func (q *qrefsRun) needs() []qrefsNeed {
	q.t.Helper()
	var raw []byte
	if err := q.pool.QueryRow(q.t.Context(), `
		select coalesce(jsonb_agg(jsonb_build_object('plan', n.id::text, 'issue', m.to_id::text, 'task', task->>'id',
			'reference', need->>'reference', 'needs', need->>'issue') order by m.to_id, n.id, task->>'id', need->>'reference'), '[]'::jsonb)
		from workflow_nodes n
		join workflow_tuples m on m.from_kind = n.kind and m.from_id = n.id
		cross join lateral jsonb_array_elements(case jsonb_typeof(n.attributes->'tasks') when 'array' then n.attributes->'tasks' else '[]'::jsonb end) task
		cross join lateral jsonb_array_elements(case jsonb_typeof(task->'qualified_needs') when 'array' then task->'qualified_needs' else '[]'::jsonb end) need
		where n.kind = 'plan' and m.to_kind = 'issue' and m.kind = 'part_of' and m.asserted
		  and need->>'issue' is distinct from m.to_id::text`).Scan(&raw); err != nil {
		q.t.Fatalf("read the stored qualified needs: %v", err)
	}
	var rows []qrefsNeed
	if err := json.Unmarshal(raw, &rows); err != nil {
		q.t.Fatal(err)
	}
	return rows
}

func (q *qrefsRun) holdsNeed(issue, needs string) bool {
	q.t.Helper()
	return slices.ContainsFunc(q.needs(), func(row qrefsNeed) bool { return row.Issue == issue && row.Needs == needs })
}

func (q *qrefsRun) planCount(issue string) int {
	q.t.Helper()
	var count int
	if err := q.pool.QueryRow(q.t.Context(), `select count(*) from workflow_nodes n
		join workflow_tuples m on m.from_kind = n.kind and m.from_id = n.id
		where n.kind = 'plan' and m.to_kind = 'issue' and m.kind = 'part_of' and m.asserted and m.to_id = $1`, issue).Scan(&count); err != nil {
		q.t.Fatal(err)
	}
	return count
}

type qrefsProcessRow struct {
	Instance      string `json:"instance"`
	Commit        string `json:"commit"`
	SchemaVersion int    `json:"schema_version"`
}

func (q *qrefsRun) registry() ([]qrefsProcessRow, json.RawMessage) {
	q.t.Helper()
	var raw []byte
	if err := q.pool.QueryRow(q.t.Context(), `select coalesce(jsonb_agg((to_jsonb(p) - 'signing_keys') order by p.instance), '[]'::jsonb)
		from server_processes p`).Scan(&raw); err != nil {
		q.t.Fatalf("read server_processes: %v", err)
	}
	var rows []qrefsProcessRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		q.t.Fatal(err)
	}
	return rows, raw
}

// snapshot records the SQL state the steps assert on: the registry, the stored qualified needs,
// and the blocked_by links and parents of the issues this test made.
func (q *qrefsRun) snapshot(label string) {
	q.t.Helper()
	_, registry := q.registry()
	var links, parents []byte
	if err := q.pool.QueryRow(q.t.Context(), `select coalesce(jsonb_agg(jsonb_build_object('issue', issue_key, 'blocked_by', target_key)
		order by issue_key, target_key), '[]'::jsonb) from issue_links where kind = 'blocked_by' and issue_key = any($1::text[])`, q.keys).Scan(&links); err != nil {
		q.t.Fatal(err)
	}
	if err := q.pool.QueryRow(q.t.Context(), `select coalesce(jsonb_agg(jsonb_build_object('issue', key, 'parent', parent_key)
		order by key), '[]'::jsonb) from issues where key = any($1::text[])`, q.keys).Scan(&parents); err != nil {
		q.t.Fatal(err)
	}
	q.capture("sql-"+label, map[string]any{
		"at": time.Now().UTC(), "server_processes": json.RawMessage(registry), "qualified_needs": q.needs(),
		"blocked_by": json.RawMessage(links), "parents": json.RawMessage(parents),
	})
}

// sendPlan selects, through custody process 1, a plan of one task "work" that needs the whole issue
// named, as a daemon writes it directly, and returns Dispatch's answer whatever it is.
func (q *qrefsRun) sendPlan(label string, issue scratchIssue, needs string) composedPlanResponse {
	q.t.Helper()
	write := q.planWrite(label, issue, needs)
	answer := make(chan composedPlanResponse, 1)
	write.send(answer)
	got := <-answer
	if got.err != nil {
		q.t.Fatalf("%s: %v", label, got.err)
	}
	evidence := map[string]any{"request": write.request.Method + " " + write.request.URL.String(), "status": got.status, "body": string(got.body)}
	if json.Valid(got.body) {
		evidence["body"] = json.RawMessage(got.body)
	}
	q.capture(label, evidence)
	return got
}

// oldLive holds while the registry holds a process below block schema 25 whose heartbeat is within
// the registry's live window (processes.LiveWindow).
func (q *qrefsRun) oldLive() bool {
	q.t.Helper()
	return q.oldWithin("15 seconds")
}

// oldInFleet holds while the registry holds a process below block schema 25 whose heartbeat is within
// the window the writers of a need into another issue pass to the fleet read (processes.PruneAge).
func (q *qrefsRun) oldInFleet() bool {
	q.t.Helper()
	return q.oldWithin("10 minutes")
}

func (q *qrefsRun) oldWithin(window string) bool {
	q.t.Helper()
	var held bool
	if err := q.pool.QueryRow(q.t.Context(), `select exists (select from server_processes
		where schema_version < $1 and heartbeat_at > now() - $2::interval)`, qrefsReaderSchema, window).Scan(&held); err != nil {
		q.t.Fatalf("read server_processes: %v", err)
	}
	return held
}

// isFleetRefusal holds for the plan writer's refusal of a new need into another issue while a
// process below block schema 25 is live.
func isFleetRefusal(status int, body []byte) bool {
	return status/100 == 4 && strings.Contains(string(body), qrefsFleetWords)
}

// 3(a), and 4(iii)'s first case: the earlier build registered before any qualified need existed
// and serves beside the custody build, which may create qualified needs. The custody plan writer
// refuses a need into another issue while that process is live, so the blocked_by the old build
// accepts closes no cycle. With the fleet check reverted (the planted control), the need commits and
// the old build's blocked_by closes a cycle neither writer refused.
func (q *qrefsRun) oldLiveNeedRefused() {
	t := q.t
	if rows := q.needs(); len(rows) != 0 {
		t.Fatalf("UNKNOWN: the fresh database already holds qualified needs %+v", rows)
	}
	q.old = q.oldProcess()
	t.Cleanup(func() { q.old.stop() })
	q.old.start()
	q.process(qrefsOldBuild, "start", q.old, map[string]any{"qualified_needs_before": 0})
	if !q.oldLive() {
		rows, _ := q.registry()
		t.Fatalf("UNKNOWN: the old build serves without a live registry row below schema %d: %+v", qrefsReaderSchema, rows)
	}
	q.snapshot("3a-before")
	a, b := q.issue("3(a) issue A whose task needs B", "backlog"), q.issue("3(a) issue B", "backlog")
	before := q.planCount(a.Key)
	got := q.sendPlan("3a-plan-A-needs-B-while-old-live", a, "dispatch://"+b.Key)
	closing := map[string]any{"blocked_by": []string{a.Key}}
	if got.status/100 == 2 {
		status, body := q.personWrite("3a-old-accepts-B-blocked-by-A", q.old.base, http.MethodPatch, "/api/v2/issues/"+b.Key, closing)
		q.snapshot("3a-cycle-stored")
		t.Fatalf("%s: the custody plan writer stored %s's need of %s (HTTP %d) while %s was live; that build then answered HTTP %d to %s blocked_by %s, and the database holds the need %t and the blocked_by %t: %s",
			qrefsFleetBypassed, a.Key, b.Key, got.status, qrefsOldBuild, status, b.Key, a.Key, q.holdsNeed(a.Key, b.Key), q.blockedBy(b.Key, a.Key), body)
	}
	if !isFleetRefusal(got.status, got.body) {
		t.Fatalf("the custody plan writer answered HTTP %d %s to %s's need of %s while %s was live; want a refusal naming %q", got.status, got.body, a.Key, b.Key, qrefsOldBuild, qrefsFleetWords)
	}
	if q.holdsNeed(a.Key, b.Key) || q.planCount(a.Key) != before {
		t.Fatalf("the refused plan write changed %s's stored plans from %d to %d (need stored %t)", a.Key, before, q.planCount(a.Key), q.holdsNeed(a.Key, b.Key))
	}
	status, body := q.personWrite("3a-old-accepts-B-blocked-by-A", q.old.base, http.MethodPatch, "/api/v2/issues/"+b.Key, closing)
	if status != http.StatusOK {
		t.Fatalf("UNKNOWN: the old build did not accept %s blocked_by %s: HTTP %d %s", b.Key, a.Key, status, body)
	}
	if !q.blockedBy(b.Key, a.Key) || q.holdsNeed(a.Key, b.Key) {
		t.Fatalf("want the blocked_by alone: blocked_by stored %t, need stored %t", q.blockedBy(b.Key, a.Key), q.holdsNeed(a.Key, b.Key))
	}
	q.tooSoon = [2]string{a.Key, b.Key}
	q.snapshot("3a-after")
}

func (q *qrefsRun) expiredHeartbeat() {
	t := q.t
	t.Helper()
	q.restart("custody-1", q.f.board, append(slices.Clone(q.f.board.env), "DISPATCH_TEST_LEASE_INTERVAL=1s"))
	a := q.issue("expired-heartbeat issue A", "backlog")
	b := q.issue("expired-heartbeat issue B", "backlog")
	q.old = q.oldProcess()
	t.Cleanup(func() { q.old.stop() })
	q.old.start()
	q.process(qrefsOldBuild, "start", q.old, nil)
	if !q.oldLive() || len(q.needs()) != 0 {
		t.Fatal("UNKNOWN: expected the earlier build's live registration and no stored qualified edges")
	}
	q.snapshot("expired-heartbeat-before")
	token, instance := q.fenceOldProcess()
	if q.finishActivation(token, []string{instance}) {
		t.Fatal("the deployment activated even though the earlier process is still registered and answers")
	}

	ctx := t.Context()
	barrier, err := q.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(ctx)
	const registryLock int64 = 0x4450524F43524547
	if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
		t.Fatal(err)
	}
	tag, err := q.pool.Exec(ctx, `update server_processes
		set heartbeat_at = now() - interval '11 minutes' where schema_version < $1`, qrefsReaderSchema)
	if err != nil || tag.RowsAffected() != 1 || q.oldInFleet() {
		t.Fatalf("UNKNOWN: expected one earlier registration to age beyond the fleet window, updated %d: %v", tag.RowsAffected(), err)
	}
	q.snapshot("expired-heartbeat-aged")
	testwait.Eventually(t, "the compatible Dispatch to prune the earlier registry row", func() bool {
		rows, _ := q.registry()
		return !slices.ContainsFunc(rows, func(row qrefsProcessRow) bool { return row.Instance == instance })
	})
	if err := barrier.Rollback(ctx); err != nil {
		t.Fatalf("release the registration lock after the real prune: %v", err)
	}
	if q.finishActivation(token, []string{}) {
		t.Fatal("the deployment activated from an empty registry census after pruning a still-serving process")
	}
	testwait.Eventually(t, "the earlier process to log that its renewal hit the fence", func() bool {
		return strings.Contains(q.old.output.String(), qrefsFloorWords)
	})
	q.snapshot("expired-heartbeat-pruned")

	path := "/api/v2/issues/" + b.Key
	const title = "earlier Dispatch committed a write after its heartbeat expired"
	status, body := q.personWrite("expired-heartbeat-old-patch", q.old.base, http.MethodPatch, path, map[string]string{"title": title})
	if status != http.StatusOK {
		t.Fatalf("UNKNOWN: the earlier build could not write after its heartbeat expired: HTTP %d %s", status, body)
	}
	status, body = q.personWrite("expired-heartbeat-old-read", q.old.base, http.MethodGet, path, nil)
	var issue struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &issue) != nil || issue.Key != b.Key || issue.Title != title {
		t.Fatalf("UNKNOWN: the earlier build did not read back its write: HTTP %d %s", status, body)
	}
	if q.oldInFleet() {
		t.Fatal("UNKNOWN: the earlier build renewed its heartbeat before the plan write")
	}
	before := q.planCount(a.Key)
	got := q.sendPlan("expired-heartbeat-plan-A-needs-B", a, "dispatch://"+b.Key)
	if got.status == http.StatusOK {
		status, body := q.personWrite("expired-heartbeat-old-cycle-write", q.old.base, http.MethodPatch, path,
			map[string]any{"blocked_by": []string{a.Key}})
		q.snapshot("expired-heartbeat-after-cycle-write")
		if status == http.StatusOK && q.holdsNeed(a.Key, b.Key) && q.blockedBy(b.Key, a.Key) {
			t.Fatalf("%s: after its heartbeat expired, the earlier build still read and wrote and committed %s blocked_by %s after the plan committed %s needs %s",
				qrefsFleetBypassed, b.Key, a.Key, a.Key, b.Key)
		}
		t.Fatalf("the newer build accepted a qualified edge while the earlier build still served; reciprocal PATCH answered HTTP %d %s", status, body)
	}
	q.snapshot("expired-heartbeat-after-refusal")
	if got.status != http.StatusBadRequest || qrefsCode(got.body) != "PLAN_INPUT" || q.holdsNeed(a.Key, b.Key) || q.planCount(a.Key) != before {
		t.Fatalf("the new plan answered HTTP %d %s, want PLAN_INPUT while the earlier build can still serve, with no new plan or edge", got.status, got.body)
	}
	q.stopOldAndActivate(token, instance)
	got = q.sendPlan("expired-heartbeat-plan-after-positive-exit", a, "dispatch://"+b.Key)
	if got.status != http.StatusOK || !q.holdsNeed(a.Key, b.Key) {
		t.Fatalf("after the earlier process exited, plan answer = %d %s, want the protected edge", got.status, got.body)
	}
}

// 4(iii)'s second case: the old build stops the way a deployment stops it (an interrupt, after
// which it removes its own registry row), and the same custody writer then commits a need into
// another issue.
func (q *qrefsRun) oldStoppedNeedCommits() {
	t := q.t
	token, instance := q.fenceOldProcess()
	q.stopOldAndActivate(token, instance)
	q.snapshot("4iii-after-old-stopped")
	c, d := q.issue("4(iii) issue C whose task needs D", "backlog"), q.issue("4(iii) issue D", "backlog")
	got := q.sendPlan("4iii-plan-C-needs-D-after-old-stopped", c, "dispatch://"+d.Key)
	if got.status != http.StatusOK || !q.holdsNeed(c.Key, d.Key) {
		t.Fatalf("with the old build stopped the custody plan writer answered HTTP %d %s, need stored %t; want 200 and the need", got.status, got.body, q.holdsNeed(c.Key, d.Key))
	}
	q.stopped = [2]string{c.Key, d.Key}
	q.snapshot("4iii-after-need-committed")
}

// dependencyOrder is composedOutside.dependencyOrder with the lock waiters recorded: the barrier
// holds the issue tree under root, each write queues behind it or behind the write before it, and
// the record names each waiting backend before the barrier commits.
func (q *qrefsRun) dependencyOrder(label, root string, first, second composedPlanWrite) [2]composedPlanResponse {
	t := q.t
	t.Helper()
	ctx := t.Context()
	barrier, err := q.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(ctx)
	if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock(`+composedTreeLock+`)`, root); err != nil {
		t.Fatal(err)
	}
	const lockedRows = `from pg_locks l left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database())
		  and l.classid = x'54524545'::int::oid`
	var answers [2]composedPlanResponse
	var pending [2]chan composedPlanResponse
	for i, write := range []composedPlanWrite{first, second} {
		pending[i] = make(chan composedPlanResponse, 1)
		go write.send(pending[i])
		testwait.Eventually(t, write.label+" waiting on an issue tree", func() bool {
			select {
			case early := <-pending[i]:
				t.Fatalf("%s bypassed the graph writer barrier: HTTP %d %s (%v)", write.label, early.status, early.body, early.err)
			default:
			}
			var waiting int
			if err := q.pool.QueryRow(ctx, `select count(*) `+lockedRows+` and not l.granted`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting == i+1
		})
	}
	var locks []byte
	if err := q.pool.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object('pid', l.pid, 'classid', l.classid::bigint,
		'objid', l.objid::bigint, 'granted', l.granted, 'application_name', a.application_name, 'backend_start', a.backend_start,
		'client_port', a.client_port, 'query', left(a.query, 160)) order by l.granted desc, l.pid), '[]'::jsonb) `+lockedRows).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if err := barrier.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{"pg_locks_before_release": json.RawMessage(locks)}
	for i, write := range []composedPlanWrite{first, second} {
		answers[i] = testwait.Receive(t, write.label+" to receive its committed answer", pending[i])
		if answers[i].err != nil {
			t.Fatal(answers[i].err)
		}
		answer := map[string]any{"order": i + 1, "request": write.request.Method + " " + write.request.URL.String(), "status": answers[i].status, "body": string(answers[i].body)}
		if json.Valid(answers[i].body) {
			answer["body"] = json.RawMessage(answers[i].body)
		}
		record[write.label] = answer
	}
	q.capture(label, record)
	return answers
}

func (q *qrefsRun) planWrite(label string, issue scratchIssue, needs string) composedPlanWrite {
	q.t.Helper()
	body := composedPlanBody("owner", q.f.document(issue.Key, "work"), 1, composedOutsideTask("work", needs))
	return q.f.planRequest(label, composedTeam{rig: q.f.home}, issue.Key, uuid.NewString(), body)
}

func (q *qrefsRun) patchWrite(label, base, issue string, fields map[string]any) composedPlanWrite {
	q.t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		q.t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(q.t.Context(), http.MethodPatch, base+"/api/v2/issues/"+issue, bytes.NewReader(data))
	if err != nil {
		q.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	signedInAsThePerson(request)
	return composedPlanWrite{label: label, request: request, client: scratchDispatchClient}
}

// 3(b): both replicas run the custody build. A plan write through replica 1 and a relationship
// write through replica 2 queue on the same issue trees, and whichever commits
// second is refused, in each order.
func (q *qrefsRun) bothReplicasLocked() {
	t := q.t
	q.replica = q.startReplica()
	rows, _ := q.registry()
	if len(rows) < 2 || slices.ContainsFunc(rows, func(row qrefsProcessRow) bool { return row.SchemaVersion < qrefsReaderSchema }) {
		t.Fatalf("UNKNOWN: the registry does not hold two custody processes alone: %+v", rows)
	}
	q.snapshot("3b-before")

	a1, b1 := q.issue("3(b) plan-first A", "backlog"), q.issue("3(b) plan-first B", "backlog")
	plan := q.planWrite("3b-plan-first-plan-via-replica-1", a1, "dispatch://"+b1.Key)
	patch := q.patchWrite("3b-plan-first-blocked-by-via-replica-2", q.replica.base, b1.Key, map[string]any{"blocked_by": []string{a1.Key}})
	answers := q.dependencyOrder("3b-plan-first", b1.Key, plan, patch)
	if answers[0].status != http.StatusOK || !isCycle(answers[1].status, answers[1].body) {
		t.Fatalf("plan first: plan HTTP %d %s, relationship HTTP %d %s; want 200, then 409 DEPENDENCY_CYCLE",
			answers[0].status, answers[0].body, answers[1].status, answers[1].body)
	}
	if !q.holdsNeed(a1.Key, b1.Key) || q.blockedBy(b1.Key, a1.Key) {
		t.Fatalf("plan first: need stored %t, blocked_by stored %t; want the need alone", q.holdsNeed(a1.Key, b1.Key), q.blockedBy(b1.Key, a1.Key))
	}

	a2, b2 := q.issue("3(b) relationship-first A", "backlog"), q.issue("3(b) relationship-first B", "backlog")
	patch = q.patchWrite("3b-relationship-first-blocked-by-via-replica-2", q.replica.base, b2.Key, map[string]any{"blocked_by": []string{a2.Key}})
	plan = q.planWrite("3b-relationship-first-plan-via-replica-1", a2, "dispatch://"+b2.Key)
	before := q.planCount(a2.Key)
	answers = q.dependencyOrder("3b-relationship-first", b2.Key, patch, plan)
	if answers[0].status != http.StatusOK || answers[1].status != http.StatusBadRequest ||
		qrefsCode(answers[1].body) != "PLAN_INPUT" || !strings.Contains(string(answers[1].body), "cycle") {
		t.Fatalf("relationship first: relationship HTTP %d %s, plan HTTP %d %s; want 200, then 400 PLAN_INPUT naming the cycle",
			answers[0].status, answers[0].body, answers[1].status, answers[1].body)
	}
	if !q.blockedBy(b2.Key, a2.Key) || q.holdsNeed(a2.Key, b2.Key) || q.planCount(a2.Key) != before {
		t.Fatalf("relationship first: blocked_by stored %t, need stored %t, plans %d -> %d; want the blocked_by alone",
			q.blockedBy(b2.Key, a2.Key), q.holdsNeed(a2.Key, b2.Key), before, q.planCount(a2.Key))
	}
	q.snapshot("3b-after")
}

type qrefsRegistration struct {
	status int
	body   []byte
	puts   []proxyRecord
}

// register asks the daemon, as the team's architect, to register the document's plan, and reads
// the plan PUTs the recording proxy saw it send to Dispatch for that issue.
func (q *qrefsRun) register(label string, team composedTeam, artifact string) qrefsRegistration {
	q.t.Helper()
	architect, ok := team.rig.architects[team.issue]
	if !ok || architect.session == "" || architect.secret == "" {
		q.t.Fatalf("UNKNOWN: no authenticated architect for %s", team.issue)
	}
	grant := sessionGrants(q.t, team.rig.d, architect.session, architect.secret, team.issue)()
	mark := q.f.proxy.count()
	status, body := team.rig.d.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": grant, "issue": team.issue, "artifactId": artifact, "version": 1,
	}, false)
	var puts []proxyRecord
	prefix := "/api/v2/issues/" + team.issue + "/plans/"
	for _, record := range q.f.proxy.since(q.t, mark) {
		if record.Method == http.MethodPut && strings.HasPrefix(record.Route, prefix) {
			puts = append(puts, record)
		}
	}
	evidence := map[string]any{"status": status, "body": string(body), "dispatch_plan_puts": puts, "proxy_requests_seen": q.f.proxy.count() - mark}
	if json.Valid(body) {
		evidence["body"] = json.RawMessage(body)
	}
	q.capture(label, evidence)
	return qrefsRegistration{status: status, body: body, puts: puts}
}

// requireCreationRefusal holds the relayed refusal of a plan that needs another issue while
// Dispatch's creation policy is off: the daemon sends the plan, Dispatch refuses it, and the daemon
// answers 409 PLAN_REFUSED with Dispatch's reason. No plan is stored.
func (q *qrefsRun) requireCreationRefusal(label string, team composedTeam, artifact, needs string) {
	q.t.Helper()
	before := q.planCount(team.issue)
	got := q.register(label, team, artifact)
	var refusal struct {
		Code    string `json:"code"`
		Reasons []struct {
			Task   string `json:"task"`
			Reason string `json:"reason"`
		} `json:"reasons"`
	}
	_ = json.Unmarshal(got.body, &refusal)
	if got.status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 ||
		!strings.Contains(refusal.Reasons[0].Reason, qrefsCreationWords) {
		q.t.Fatalf("%s: the daemon answered HTTP %d %s; want 409 PLAN_REFUSED with Dispatch's reason %q", label, got.status, got.body, qrefsCreationWords)
	}
	// The daemon sends the plan and Dispatch refuses it: the proxy's record holds the PUT.
	if len(got.puts) == 0 || slices.ContainsFunc(got.puts, func(put proxyRecord) bool { return put.Status/100 == 2 }) {
		q.t.Fatalf("%s: the daemon's plan PUTs %+v; want at least one, each refused by Dispatch", label, got.puts)
	}
	if after := q.planCount(team.issue); after != before || q.holdsNeed(team.issue, needs) {
		q.t.Fatalf("%s: the refused registration changed %s's stored plans from %d to %d (need stored %t)", label, team.issue, before, after, q.holdsNeed(team.issue, needs))
	}
}

func (q *qrefsRun) requireRegistered(label string, team composedTeam, artifact, needs string) {
	q.t.Helper()
	got := q.register(label, team, artifact)
	if got.status != http.StatusOK || len(got.puts) != 1 || got.puts[0].Status != http.StatusOK {
		q.t.Fatalf("%s: the daemon answered HTTP %d %s with plan PUTs %+v; want 200 after one committed PUT", label, got.status, got.body, got.puts)
	}
	if !q.holdsNeed(team.issue, needs) {
		q.t.Fatalf("%s: the registered plan of %s stores no need of %s", label, team.issue, needs)
	}
}

func qrefsPlanDocument(issue, needs string) string {
	return fmt.Sprintf(":::plan_task{#dependent role=\"implementer\" merges=\"false\" needs=%q}\nContinue after the other issue.\n:::\n\n", needs) +
		composedCheckMarkdown(issue, "dependent-check", "dependent")
}

// 3(c): with Dispatch's creation policy off (both custody processes without
// DISPATCH_TEST_CREATE_STAGED) the daemon's register_plan of a plan that needs another issue ends
// refused, relayed from Dispatch, and nothing is stored. The control in the same run: with creation
// on and no process below schema 25 live, the same registration commits. The plan document is
// written while creation is on, so the refusal is the plan writer's.
func (q *qrefsRun) creationOffThroughDaemon() {
	t := q.t
	q.f.home.boot()
	q.team = q.f.team(q.f.home, "3(c) team whose plan needs another issue")
	q.keys = append(q.keys, q.team.issue)
	q.waited = q.issue("3(c) issue the team's plan needs", "backlog")
	q.teamDoc = q.f.publishPlan("3c-plan-document", q.team, q.team.issue, qrefsPlanDocument(q.team.issue, "dispatch://"+q.waited.Key))
	q.restart("custody-1", q.f.board, qrefsWithout(q.f.board.env, qrefsCreateStaged))
	q.restart("custody-2", q.replica, qrefsWithout(q.replica.env, qrefsCreateStaged))
	q.f.proxy.forward(q.f.board.base)
	q.snapshot("3c-before")
	q.requireCreationRefusal("3c-creation-off-refused", q.team, q.teamDoc, q.waited.Key)
	q.snapshot("3c-after-refusal")
	q.restart("custody-1", q.f.board, append(qrefsWithout(q.f.board.env, qrefsCreateStaged), qrefsCreateStaged+"=1"))
	q.restart("custody-2", q.replica, append(qrefsWithout(q.replica.env, qrefsCreateStaged), qrefsCreateStaged+"=1"))
	if q.oldInFleet() {
		t.Fatal("UNKNOWN: a process below schema 25 is in the fleet the writers read for the control")
	}
	q.requireRegistered("3c-creation-on-control", q.team, q.teamDoc, q.waited.Key)
	q.snapshot("3c-after-control")
}

// 4(i): both custody processes run with creation on, and no process below schema 25 is live. The
// daemon's register_plan commits a qualified reference through replica 2, and a direct owner plan
// write commits a second one through replica 1.
func (q *qrefsRun) commitThroughDaemon() {
	t := q.t
	if rows, _ := q.registry(); len(rows) < 2 || q.oldInFleet() {
		t.Fatalf("UNKNOWN: want the two custody processes live and no process below schema %d: %+v", qrefsReaderSchema, rows)
	}
	q.committed = q.f.team(q.f.home, "4(i) team whose registered plan needs another issue")
	q.keys = append(q.keys, q.committed.issue)
	q.target = q.issue("4(i) issue the registered plan needs", q.f.home.issue(q.committed.issue).Status)
	q.committedDoc = q.f.publishPlan("4i-plan-document", q.committed, q.committed.issue, qrefsPlanDocument(q.committed.issue, "dispatch://"+q.target.Key))
	q.f.proxy.forward(q.replica.base)
	q.requireRegistered("4i-registered-through-replica-2", q.committed, q.committedDoc, q.target.Key)
	q.f.proxy.forward(q.f.board.base)
	q.child, q.parent = q.issue("4(i) plain issue whose plan needs its future parent", "backlog"), q.issue("4(i) plain future parent", "backlog")
	q.ownerPlan("4i-direct-plan-through-replica-1", q.child, "dispatch://"+q.parent.Key, http.StatusOK)
	if !q.holdsNeed(q.child.Key, q.parent.Key) {
		t.Fatalf("the direct plan of %s stores no need of %s", q.child.Key, q.parent.Key)
	}
	q.snapshot("4i-after")
}

// 4(ii): both custody processes restart without creation. A new need into another issue is refused
// by each; the committed ones stay.
func (q *qrefsRun) creationOff() {
	t := q.t
	before := q.needs()
	q.restart("custody-1", q.f.board, qrefsWithout(q.f.board.env, qrefsCreateStaged))
	q.restart("custody-2", q.replica, qrefsWithout(q.replica.env, qrefsCreateStaged))
	if rows, _ := q.registry(); len(rows) < 2 || q.oldInFleet() {
		t.Fatalf("UNKNOWN: want the two restarted custody processes live and no process below schema %d: %+v", qrefsReaderSchema, rows)
	}
	e, g := q.issue("4(ii) issue whose new need is refused", "backlog"), q.issue("4(ii) issue it would need", "backlog")
	edoc := q.f.document(e.Key, "work")
	for _, replica := range []struct {
		name string
		d    *scratchDispatch
	}{{"custody-1", q.f.board}, {"custody-2", q.replica}} {
		q.f.proxy.forward(replica.d.base)
		answer := q.ownerPlanOf("4ii-new-need-refused-by-"+replica.name, e, edoc, "dispatch://"+g.Key, http.StatusBadRequest)
		if qrefsCode(answer) != "PLAN_INPUT" || !strings.Contains(string(answer), qrefsCreationWords) {
			t.Fatalf("%s with creation off refused the new need for another reason: %s", replica.name, answer)
		}
	}
	q.f.proxy.forward(q.f.board.base)
	after := q.needs()
	if !slices.Equal(before, after) {
		t.Fatalf("restarting with creation off changed the stored needs from %+v to %+v", before, after)
	}
	q.snapshot("4ii-after")
}

type qrefsRefusedStart struct {
	Attempt  int       `json:"attempt"`
	Started  time.Time `json:"started"`
	Exited   time.Time `json:"exited"`
	ExitCode int       `json:"exit_code"`
	Answered []int     `json:"answered"`
	LogTail  []string  `json:"log_tail"`
	Refusal  []string  `json:"refusal"`
}

// startRefused starts d as scratchDispatch.start does, and requires the process to exit non-zero
// without answering HTTP on its port, with the reader floor's refusal in its log.
func (q *qrefsRun) startRefused(attempt int, d *scratchDispatch) qrefsRefusedStart {
	t := q.t
	t.Helper()
	d.socket, d.port = ownPort(t)
	d.base = fmt.Sprintf("http://127.0.0.1:%d", d.port)
	fd := int(d.socket.Fd())
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, syscall.SOMAXCONN); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(d.binary)
	command.Dir = d.dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DISPATCH_") && !strings.HasPrefix(entry, "ENVOY_") && !strings.HasPrefix(entry, "NATS_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env,
		"DATABASE_URL="+d.database,
		"DISPATCH_AGENT_TOKEN="+d.token,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_LISTEN_FD=3",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		fmt.Sprintf("DISPATCH_PORT=%d", d.port),
		"DISPATCH_SERVER_URL="+d.base,
		"DISPATCH_WEB_DIST="+d.webDist,
		"HOME="+d.home,
	)
	command.Env = append(command.Env, d.env...)
	command.ExtraFiles = []*os.File{d.socket}
	output := &syncBuffer{}
	command.Stdout = io.MultiWriter(output, d.log)
	command.Stderr = command.Stdout
	result := qrefsRefusedStart{Attempt: attempt, Started: time.Now().UTC()}
	if err := command.Start(); err != nil {
		t.Fatalf("start the old build: %v", err)
	}
	q.process(qrefsOldBuild, "start", d, map[string]any{"attempt": attempt, "pid": command.Process.Pid})
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	stopServing := func(why string) {
		_ = command.Process.Kill()
		<-exited
		result.LogTail = qrefsTail(output.String(), 60)
		q.capture(fmt.Sprintf("4iii-start-%d", attempt), result)
		t.Fatalf("%s: the old build %s:\n%s", qrefsFloorBypassed, why, output.String())
	}
	probe := &http.Client{Timeout: 300 * time.Millisecond}
	answered := func() int {
		response, err := probe.Get(d.base + "/livez")
		if err != nil {
			return 0
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
	limit := time.NewTimer(90 * time.Second)
	defer limit.Stop()
	var waitErr error
	for running := true; running; {
		select {
		case waitErr = <-exited:
			running = false
		case <-limit.C:
			stopServing("was still running 90s after its start")
		case <-time.After(100 * time.Millisecond):
			if status := answered(); status != 0 {
				result.Answered = append(result.Answered, status)
				stopServing(fmt.Sprintf("answered HTTP %d on its port", status))
			}
		}
	}
	result.Exited = time.Now().UTC()
	result.ExitCode = command.ProcessState.ExitCode()
	if status := answered(); status != 0 {
		result.Answered = append(result.Answered, status)
	}
	log := output.String()
	result.LogTail = qrefsTail(log, 60)
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, qrefsFloorWords) {
			result.Refusal = append(result.Refusal, line)
		}
	}
	q.process(qrefsOldBuild, "exit", d, map[string]any{"attempt": attempt, "exit_code": result.ExitCode, "wait": fmt.Sprint(waitErr)})
	q.capture(fmt.Sprintf("4iii-start-%d", attempt), result)
	if result.ExitCode == 0 || len(result.Answered) != 0 || len(result.Refusal) == 0 {
		t.Fatalf("the old build's start %d: exit %d, HTTP answers %v, floor refusal lines %d; want a non-zero exit, no answer and the floor's refusal:\n%s",
			attempt, result.ExitCode, result.Answered, len(result.Refusal), log)
	}
	if err := d.socket.Close(); err != nil {
		t.Errorf("close the old build's port: %v", err)
	}
	return result
}

// 4(iii): the earlier build starts against the database that holds qualified needs. The reader
// floor refuses its registration: it exits before serving, twice, and nothing it reads changes.
func (q *qrefsRun) oldBuildRefused() {
	t := q.t
	needs := q.needs()
	if len(needs) == 0 {
		t.Fatal("UNKNOWN: the database holds no qualified need for the floor to see")
	}
	q.snapshot("4iii-before")
	for attempt := 1; attempt <= 2; attempt++ {
		q.oldStartRefused(attempt)
	}
	if after := q.needs(); !slices.Equal(needs, after) {
		t.Fatalf("the refused starts changed the stored needs from %+v to %+v", needs, after)
	}
}

func (q *qrefsRun) oldStartRefused(attempt int) {
	t := q.t
	q.startRefused(attempt, q.oldProcess())
	q.snapshot(fmt.Sprintf("4iii-after-start-%d", attempt))
	if q.oldLive() {
		rows, _ := q.registry()
		t.Fatalf("%s: the registry holds a live process below schema %d after the old build's start %d: %+v", qrefsFloorBypassed, qrefsReaderSchema, attempt, rows)
	}
}

// 4(iii)'s last case, and 4(iv)'s fallback: both custody processes restart with creation off, and
// the stored needs stay.
func (q *qrefsRun) custodyRestart() {
	t := q.t
	before := q.needs()
	q.restart("custody-1", q.f.board, q.f.board.env)
	q.restart("custody-2", q.replica, q.replica.env)
	if slices.Contains(q.f.board.env, qrefsCreateStaged+"=1") || slices.Contains(q.replica.env, qrefsCreateStaged+"=1") {
		t.Fatal("UNKNOWN: a custody process restarted with creation on")
	}
	if after := q.needs(); !slices.Equal(before, after) {
		t.Fatalf("restarting the custody processes changed the stored needs from %+v to %+v", before, after)
	}
	q.snapshot("4iii-after-custody-restart")
}

func (q *qrefsRun) floorAfterWithdrawal() {
	t := q.t
	t.Helper()
	q.old = q.oldProcess()
	t.Cleanup(func() { q.old.stop() })
	q.old.start()
	q.process(qrefsOldBuild, "start", q.old, nil)
	if !q.oldLive() || len(q.needs()) != 0 {
		t.Fatal("UNKNOWN: expected the earlier build to start before the first qualified edge")
	}
	token, instance := q.fenceOldProcess()
	q.stopOldAndActivate(token, instance)

	waiter := q.issue("floor withdrawal waiter", "backlog")
	target := q.issue("floor withdrawal target", "backlog")
	doc := q.f.document(waiter.Key, "work")
	planID := uuid.NewString()
	team := composedTeam{rig: q.f.home}
	reference := "dispatch://" + target.Key
	q.f.selectAs("floor-withdrawal-select", team, waiter.Key, planID,
		composedPlanBody("owner", doc, 1, composedOutsideTask("work", reference)), http.StatusOK)
	if needs := q.needs(); len(needs) != 1 || !q.holdsNeed(waiter.Key, target.Key) {
		t.Fatalf("UNKNOWN: expected pre-withdrawal edge %s -> %s, got %+v", waiter.Key, target.Key, needs)
	}

	q.restart("custody-1", q.f.board, qrefsWithout(q.f.board.env, qrefsCreateStaged))
	candidate := q.issue("floor withdrawal fresh candidate", "backlog")
	refusal := q.ownerPlan("floor-withdrawal-creation-disabled", candidate, reference, http.StatusBadRequest)
	if qrefsCode(refusal) != "PLAN_INPUT" || !strings.Contains(string(refusal), qrefsCreationWords) {
		t.Fatalf("UNKNOWN: the fresh edge was refused for another reason: %s", refusal)
	}
	q.read(qrefsRead{"floor-withdrawal-before", "/api/v2/issues/" + waiter.Key + "?exclude=artifacts&include=plan_needs", func(answer any) bool {
		return qrefsNames(qrefsAt(answer, "plan_needs", "*", "issue"), target.Key)
	}})
	q.oldStartRefused(1)

	version := q.f.home.revise(doc, "Perform work.", "Perform the work without waiting.")
	q.f.selectAs("floor-withdrawal-reselect", team, waiter.Key, planID,
		composedPlanBody("owner", doc, version, composedOutsideTask("work")), http.StatusOK)
	q.snapshot("floor-withdrawal-after-reselect")
	if needs := q.needs(); len(needs) != 0 || q.planCount(waiter.Key) != 1 {
		t.Fatalf("UNKNOWN: the same plan must remain selected with no stored qualified edge, got %+v", needs)
	}
	q.oldStartRefused(2)
}

// qrefsAt walks a decoded JSON value: a key selects that member of an object, "*" every element of
// an array, and "-1" an array's last element.
func qrefsAt(value any, path ...string) []any {
	values := []any{value}
	for _, step := range path {
		var next []any
		for _, value := range values {
			switch value := value.(type) {
			case map[string]any:
				if child, ok := value[step]; ok {
					next = append(next, child)
				}
			case []any:
				switch step {
				case "*":
					next = append(next, value...)
				case "-1":
					if len(value) > 0 {
						next = append(next, value[len(value)-1])
					}
				}
			}
		}
		values = next
	}
	return values
}

// qrefsNames holds when one of values is the string want, or holds it as a JSON string anywhere within.
func qrefsNames(values []any, want string) bool {
	quoted, _ := json.Marshal(want)
	return slices.ContainsFunc(values, func(value any) bool {
		if text, ok := value.(string); ok {
			return text == want
		}
		encoded, err := json.Marshal(value)
		return err == nil && bytes.Contains(encoded, quoted)
	})
}

// isRefusal holds for an answer that declines a read: a 4xx with a refusal code. A missing route
// (404, 405) or a server error is not a refusal.
func isRefusal(status int, body []byte) bool {
	return status/100 == 4 && status != http.StatusNotFound && status != http.StatusMethodNotAllowed && qrefsCode(body) != ""
}

// qrefsUnder returns every value held under key at any depth of a decoded JSON value.
func qrefsUnder(value any, key string) []any {
	var found []any
	switch value := value.(type) {
	case map[string]any:
		for name, child := range value {
			if name == key {
				found = append(found, child)
			}
			found = append(found, qrefsUnder(child, key)...)
		}
	case []any:
		for _, child := range value {
			found = append(found, qrefsUnder(child, key)...)
		}
	}
	return found
}

// qrefsKindNames holds when an element of values is an object whose kind is kind and that names want.
func qrefsKindNames(values []any, kind, want string) bool {
	return slices.ContainsFunc(values, func(value any) bool {
		got := qrefsAt(value, "kind")
		return len(got) == 1 && got[0] == kind && qrefsNames([]any{value}, want)
	})
}

type qrefsRead struct {
	name, path string
	// names reads the answer and holds when it returns the edge.
	names func(answer any) bool
}

// read requires one listing path of the fallback build to return the committed edge. It logs
// "QREFS-READ <name> returned|refused|dropped" for the driver; a refusal or a drop fails.
func (q *qrefsRun) read(read qrefsRead) {
	t := q.t
	t.Helper()
	status, body := q.personWrite("4iv-read-"+read.name, q.f.board.base, http.MethodGet, read.path, nil)
	if isRefusal(status, body) {
		t.Logf("QREFS-READ %s refused HTTP %d %s", read.name, status, qrefsCode(body))
		t.Fatalf("GET %s refused the read: HTTP %d %s", read.path, status, body)
	}
	if status != http.StatusOK {
		t.Fatalf("GET %s answered HTTP %d, neither an answer nor a refusal: %s", read.path, status, body)
	}
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("UNKNOWN: %s answered HTTP %d with no JSON: %v", read.path, status, err)
	}
	if !read.names(answer) {
		t.Logf("QREFS-READ %s dropped HTTP %d", read.name, status)
		t.Fatalf("GET %s answered HTTP %d without the committed edge %s -> %s: %s", read.path, status, q.committed.issue, q.target.Key, body)
	}
	t.Logf("QREFS-READ %s returned HTTP %d", read.name, status)
}

// readEvents pages the whole event log (GET /api/v2/events) and requires a plan.recorded event of
// the committed issue whose payload names the qualified need. A plan.recorded event is owned by no
// issue (api/issues/plans.go writes it with no issue key), so an issue's own event feed, which lists the
// events whose issue_key is that issue, never holds it.
func (q *qrefsRun) readEvents() {
	t := q.t
	issue, target := q.committed.issue, q.target.Key
	var recorded []any
	after := int64(0)
	for page := 0; ; page++ {
		path := fmt.Sprintf("/api/v2/events?after=%d&limit=1000", after)
		status, body := q.personWrite(fmt.Sprintf("4iv-read-events-%d", page), q.f.board.base, http.MethodGet, path, nil)
		if isRefusal(status, body) {
			t.Logf("QREFS-READ events refused HTTP %d %s", status, qrefsCode(body))
			t.Fatalf("GET %s refused the read: HTTP %d %s", path, status, body)
		}
		if status != http.StatusOK {
			t.Fatalf("GET %s answered HTTP %d, neither an answer nor a refusal: %s", path, status, body)
		}
		var events pageRows[map[string]any]
		if err := json.Unmarshal(body, &events); err != nil {
			t.Fatalf("UNKNOWN: %s answered no list of events: %v", path, err)
		}
		if len(events) == 0 {
			break
		}
		for _, event := range events {
			if id, ok := event["id"].(float64); ok && int64(id) > after {
				after = int64(id)
			}
			if event["type"] == "plan.recorded" && qrefsNames(qrefsAt(event, "payload", "issue"), issue) {
				recorded = append(recorded, event)
			}
		}
		if page > 1000 {
			t.Fatalf("UNKNOWN: the event log did not end after %d pages", page)
		}
	}
	q.capture("4iv-read-events-plan-recorded", recorded)
	if len(recorded) == 0 {
		t.Logf("QREFS-READ events dropped")
		t.Fatalf("the event log holds no plan.recorded event of %s", issue)
	}
	if !qrefsNames(qrefsAt(recorded, "*", "payload", "tasks", "*", "qualified_needs", "*", "issue"), target) {
		t.Logf("QREFS-READ events dropped")
		t.Fatalf("no plan.recorded event of %s names the qualified need of %s: %+v", issue, target, recorded)
	}
	t.Logf("QREFS-READ events returned")
}

// fallbackChecks reads each listing path of the committed edge X -> Z (4(i)'s registered plan of X
// needs Z) from the fallback build, and the child paths of M -> N (4(iii)'s committed pair) under a
// parent H it gives M. Each read must return the edge in the fields the readers name: plan_needs,
// plan_needed_by, the blocker evidence's dependents via plan_needs, and the plan_needs tuples and
// arrows. Then it requires the fallback build to refuse each parent and blocked_by edge that would
// complete a cycle through the committed edges. Each check is a subtest of its own.
func (q *qrefsRun) fallbackChecks() {
	x, z := q.committed.issue, q.target.Key
	m, n := q.stopped[0], q.stopped[1]
	ref := "dispatch://" + z
	var h string
	q.sub("4iv-holder-parent", func() {
		h = q.issue("4(iv) parent of 4(iii)'s plan-need waiter", "backlog").Key
		status, body := q.personWrite("4iv-holder-parent-"+m+"-under-"+h, q.f.board.base, http.MethodPatch, "/api/v2/issues/"+m, map[string]any{"parent": h})
		if status != http.StatusOK || q.parentOf(m) != h {
			q.t.Fatalf("UNKNOWN: PATCH %s parent %s answered HTTP %d %s; the child reads have no parent to read", m, h, status, body)
		}
	})
	reads := []qrefsRead{
		// The paths that read the plan itself.
		{"workflow", "/api/v2/issues/" + x + "/workflow", func(answer any) bool {
			qualified := qrefsAt(answer, "plan", "tasks", "*", "qualified_needs", "*", "issue")
			return qrefsNames(qrefsAt(answer, "plan", "tasks", "*", "needs", "*"), ref) && (len(qualified) == 0 || qrefsNames(qualified, z))
		}},
		{"step-tasks", "/api/v2/issues/" + x + "/step-tasks", func(answer any) bool {
			return qrefsNames(qrefsAt(answer, "items", "*", "needs", "*"), ref)
		}},
		{"issue-blocker-evidence-plans", "/api/v2/issues/" + x + "?exclude=artifacts&include=blocker_evidence", func(answer any) bool {
			return qrefsNames(qrefsAt(answer, "blocker_evidence", "plans", "-1", "tasks", "*", "needs", "*"), ref)
		}},
		{"plan-document-blocks", "/api/v2/artifacts/" + q.committedDoc + "?include=blocks", func(answer any) bool {
			return qrefsNames([]any{answer}, ref)
		}},
		// The issue reads, which named issue links alone before the readers change.
		{"v2-issue-include-plan-needs", "/api/v2/issues/" + x + "?exclude=artifacts&include=plan_needs", func(answer any) bool {
			return qrefsNames(qrefsAt(answer, "plan_needs", "*", "issue"), z)
		}},
		{"v2-target-include-blocks", "/api/v2/issues/" + z + "?exclude=artifacts&include=blocks", func(answer any) bool {
			return qrefsNames(qrefsAt(answer, "plan_needed_by", "*", "issue"), x)
		}},
		{"target-blocker-evidence-dependents", "/api/v2/issues/" + z + "?exclude=artifacts&include=blocker_evidence", func(answer any) bool {
			return slices.ContainsFunc(qrefsAt(answer, "blocker_evidence", "dependents", "*"), func(dependent any) bool {
				via := qrefsAt(dependent, "via")
				return len(via) == 1 && via[0] == "plan_needs" && qrefsNames([]any{dependent}, x)
			})
		}},
		{"tree-view-plan", "/api/v2/issues/" + x + "/tree?view=plan", func(answer any) bool {
			return qrefsKindNames(qrefsAt(answer, "tuples", "*"), "plan_needs", z)
		}},
		// The child reads, on H, whose child M needs N.
		{"v2-holder-include-children", "/api/v2/issues/" + h + "?exclude=artifacts&include=children", func(answer any) bool {
			return qrefsNames(qrefsAt(answer, "children", "*", "plan_needs", "*", "issue"), n)
		}},
		{"tree-children", "/api/v2/issues/" + h + "/tree?kind=issue", func(answer any) bool {
			return qrefsNames(qrefsUnder(answer, "plan_needs"), n)
		}},
		{"map", "/api/internal/issues/" + h + "/map", func(answer any) bool {
			return qrefsKindNames(qrefsAt(answer, "arrows", "*"), "plan_needs", n) ||
				qrefsNames(qrefsAt(answer, "outside", "*", "plan_needed_by", "*"), m)
		}},
	}
	for _, read := range reads {
		q.sub("4iv-read-"+read.name, func() {
			if h == "" && slices.Contains([]string{"v2-holder-include-children", "tree-children", "map"}, read.name) {
				q.t.Fatalf("UNKNOWN: %s has no parent to read: 4iv-holder-parent failed", read.name)
			}
			q.read(read)
		})
	}
	q.sub("4iv-read-events", q.readEvents)
	base := q.f.board.base
	q.sub("4iv-refuse-parent-X-under-Z", func() {
		q.requireCycle("4iv-parent-"+x+"-under-"+z, base, x, map[string]any{"parent": z})
		if q.parentOf(x) != "" {
			q.t.Fatal("the refused parent edge was stored")
		}
	})
	q.sub("4iv-refuse-blocked-by-Z-on-X", func() {
		q.requireCycle("4iv-blocked-by-"+z+"-on-"+x, base, z, map[string]any{"blocked_by": []string{x}})
		if q.blockedBy(z, x) {
			q.t.Fatal("the refused blocked_by edge was stored")
		}
	})
	c, p := q.child.Key, q.parent.Key
	q.sub("4iv-refuse-parent-C-under-P", func() {
		q.requireCycle("4iv-parent-"+c+"-under-"+p, base, c, map[string]any{"parent": p})
		if q.parentOf(c) != "" {
			q.t.Fatal("the refused parent edge was stored")
		}
	})
	q.sub("4iv-refuse-blocked-by-P-on-C", func() {
		q.requireCycle("4iv-blocked-by-"+p+"-on-"+c, base, p, map[string]any{"blocked_by": []string{c}})
		if q.blockedBy(p, c) {
			q.t.Fatal("the refused blocked_by edge was stored")
		}
	})
	q.sub("4iv-committed-edges-survive", func() {
		if !q.holdsNeed(x, z) || !q.holdsNeed(c, p) {
			q.t.Fatal("the committed edges did not survive the fallback restart")
		}
		q.snapshot("4iv-after")
	})
	q.sub("4iv-read-project-plans", func() {
		path := "/api/v2/projects/" + q.f.home.cfg.Project + "/plans"
		q.read(qrefsRead{"v2-project-plans-open", path, func(answer any) bool {
			return !qrefsNames(qrefsAt(answer, "items", "*", "issue"), x)
		}})
		status, body := q.personWrite("4iv-finish-project-plan", base, http.MethodPatch, "/api/v2/issues/"+x,
			map[string]any{"status": "done"})
		if status != http.StatusOK {
			q.t.Fatalf("finish the issue whose plan these project routes read: HTTP %d %s", status, body)
		}
		q.read(qrefsRead{"v2-project-plans", path, func(answer any) bool {
			return slices.ContainsFunc(qrefsAt(answer, "items", "*"), func(row any) bool {
				return qrefsNames(qrefsAt(row, "issue"), x) && qrefsNames(qrefsAt(row, "plan", "tasks", "*", "needs", "*"), ref)
			})
		}})
	})
}

//nolint:paralleltest // scratch control
func TestScratchMapAtBothAddresses(t *testing.T) {
	q := newQrefsRun(t, "/bin/true", "/")
	h, m := q.issue("map parent", "backlog").Key, q.issue("map child", "backlog").Key
	if status, body := q.personWrite("map-parent", q.f.board.base, http.MethodPatch, "/api/v2/issues/"+m, map[string]any{"parent": h}); status != http.StatusOK {
		t.Fatalf("parent: %d %s", status, body)
	}
	oldStatus, old := q.personWrite("map-v2", q.f.board.base, http.MethodGet, "/api/v2/issues/"+h+"/map", nil)
	newStatus, now := q.personWrite("map-internal", q.f.board.base, http.MethodGet, "/api/internal/issues/"+h+"/map", nil)
	if oldStatus != http.StatusOK || newStatus != http.StatusOK || string(old) != string(now) || !strings.Contains(string(now), m) {
		t.Fatalf("v2 %d %s\ninternal %d %s", oldStatus, old, newStatus, now)
	}
	t.Logf("SCRATCH-MAP both addresses answer 200 with the same %d bytes, naming %s", len(now), m)
}
