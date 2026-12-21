package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const admissionOldBinaryEnv = "LEGION_E2E_ADMISSION_OLD_BIN"
const admissionStandinEnv = "LEGION_E2E_ADMISSION_OMP_STANDIN"
const admissionCurrentBinaryEnv = "LEGION_E2E_ADMISSION_CURRENT_BIN"

// This test is deliberately untagged: the ordinary rollout check selects this exact name.
// Only the explicit absence of the released binary skips it. Supplying it requires every real
// boundary, including the prebuilt Dispatch and RPC stand-in; nothing compiles inside the test.
func TestAnOldAndANewDaemonOverOneDispatch(t *testing.T) {
	// Not parallel: the released tmux daemon and this proof own one broker and evidence log.
	old := os.Getenv(admissionOldBinaryEnv)
	if old == "" {
		t.Skip(admissionOldBinaryEnv + " is unset; supply the previous released legion for the rollout proof")
	}
	standin := os.Getenv(admissionStandinEnv)
	for name, path := range map[string]string{admissionOldBinaryEnv: old, admissionStandinEnv: standin, admissionDispatchBinaryEnv: os.Getenv(admissionDispatchBinaryEnv)} {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			t.Fatalf("%s must name an executable: %s (%v)", name, path, err)
		}
	}
	version := rankRun(t, t.TempDir(), old, "version")
	if !strings.Contains(version, "v28.4.0 commit fd466c8eb29549598b0eaa4e26aba8b8429543ab") {
		t.Fatalf("rollout requires the actual previous release, got %s", version)
	}
	contracts := strings.Fields(rankRun(t, t.TempDir(), old, "version", "--contracts"))
	if len(contracts) < 2 || contracts[0] != "contract" {
		t.Fatalf("old binary reports no contract: %v", contracts)
	}
	if _, err := strconv.Atoi(contracts[1]); err != nil {
		t.Fatal(err)
	}
	trace := admissionTrace(t, "rollout")
	trace.put("previous-release", version)
	broker := testnats.URL(t)
	board := admissionBoard(t, broker)
	legacy := newProjectRigOn(t, board, broker, "OL"+randomSuffix(t)[:7], liveRepo, 1)
	legacy.cfg.Gates.Design = []record.DesignStep{}
	// Under gates.design off the old daemon still waits for the root architect's registration,
	// which then opens at once; the old stand-in makes it through the old daemon's own routes.
	launcher := releasedDaemon{t: t, baseLegion: old, baseStandin: standin, baseContract: contracts[1], broker: broker,
		extraConfig: "gates: {design: off}\n", documents: filepath.Join(t.TempDir(), "gate-documents.json")}
	if dir := os.Getenv(admissionEvidenceEnv); dir != "" {
		launcher.daemonLog = evidenceFile(t, filepath.Join(dir, "old-daemon.log"))
	}
	seedReleasedRepository(t, &launcher)
	stopOld := launcher.startBase(legacy)

	waiter := legacy.create(asSession, "Legacy waiting writer", map[string]any{"labels": []string{"legion"}, "force": true})
	launcher.registerGateDocument(waiter)
	setDispatchStatus(t, board.base, waiter.Key, "todo")
	_, waiterState := settled(t, legacy.d, "old build hands the waiter its actual planner task", func(s api.State) bool {
		worker := s.Issues[waiter.Key].Workers[claim.RolePlanner].Claim
		return slices.Contains(s.Admission.Active, waiter.Key) && s.Issues[waiter.Key].Phase == phase.Planning &&
			worker.Session != "" && supervise.SaidReady(supervise.ClaimState(worker.State)) &&
			admissionTaskTaken(t, legacy.pool, waiter.Key, claim.RolePlanner)
	})
	trace.put("old-waiter-task-confirmed", json.RawMessage(waiterState))
	prerequisite := legacy.create(asPerson, "Legacy external dependency", map[string]any{"force": true})
	legacy.setStatus(prerequisite.Key, "in_progress")
	legacy.patch(waiter.Key, asPerson, map[string]any{"blocked_by": []string{prerequisite.Key}})
	admissionWait(t, "old build writes its released-for-wait mark", func() bool {
		var released, row bool
		err := legacy.pool.QueryRow(t.Context(), `select released_for_wait_at is not null,
			exists(select 1 from slots where issue = $1) from issues where key = $1`, waiter.Key).Scan(&released, &row)
		return err == nil && released && !row
	})
	holder := legacy.create(asSession, "Legacy counted occupant", map[string]any{"labels": []string{"legion"}, "force": true})
	launcher.registerGateDocument(holder)
	setDispatchStatus(t, board.base, holder.Key, "todo")
	settled(t, legacy.d, "old build fills its ceiling", func(s api.State) bool { return slices.Equal(holders(s), []string{holder.Key}) })
	urgent := legacy.create(asSession, "Legacy priority bypass", map[string]any{"labels": []string{"legion"}, "force": true})
	launcher.registerGateDocument(urgent)
	setDispatchStatus(t, board.base, urgent.Key, "todo")
	settled(t, legacy.d, "ordinary issue waits on the old build", func(s api.State) bool { return slices.Contains(s.Admission.Waiting, urgent.Key) })
	legacy.patch(urgent.Key, asPerson, map[string]any{"priority": 0})
	_, raw := settled(t, legacy.d, "old P0 edit starts outside the full ceiling", func(s api.State) bool {
		return len(s.Admission.Active) == 2 && slices.Contains(s.Admission.Active, urgent.Key) && slices.Contains(s.Admission.Active, holder.Key)
	})
	trace.put("old-p0-bypass", json.RawMessage(raw))
	// The real old RPC fixture must have registered and taken work, not merely written slots.
	for _, key := range []string{holder.Key, urgent.Key} {
		_, taskState := settled(t, legacy.d, "old agent takes its task on "+key, func(s api.State) bool {
			worker := s.Issues[key].Workers[claim.RolePlanner].Claim
			return worker.Session != "" && supervise.SaidReady(supervise.ClaimState(worker.State)) &&
				admissionTaskTaken(t, legacy.pool, key, claim.RolePlanner)
		})
		trace.put("old-runtime-task-confirmed", json.RawMessage(taskState))
	}
	// Every root has registered once; a later relaunch of the same architect registers nothing.
	launcher.clearGateDocuments()
	oldColumns := admissionOldReaderColumns(t, legacy.pool)
	released := admissionReleasedVersions(t, legacy.pool)

	// The new project's store is isolated, but its issues and ordinary P0 edit are on precisely
	// the same real Dispatch. It also drives the real restart and idle-release/wake producers.
	current := newAdmissionProject(t, board, broker, 1, trace, func(c *config.Config) {
		c.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
		c.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 24 * 60}
	})
	var podRuntime *releaseRuntime
	baseTune := current.tune
	current.tune = func(o *overrides) {
		baseTune(o)
		podRuntime = &releaseRuntime{Runtime: current.rt, image: runtime.PodImageConfigured}
		o.runtime = fakeRuntime(podRuntime, current.built).runtime
		o.clock = supervise.RealClock{}
		o.idleTick, o.outboxSweep = 100*time.Millisecond, 100*time.Millisecond
	}
	current.bootProof()
	defer current.d.stop()
	newHolder := current.file("Modern counted occupant", "")
	token := current.tokenOf(newHolder.Key, claim.RoleArchitect)
	pod := sandbox.SandboxName(token)
	podRuntime.sandboxName = pod
	current.rt.ScriptSpawn(fake.SpawnResult{Locator: admissionPodLocator(token, pod, 1)})
	current.rt.ScriptPodRepository(token, liveRepo)
	current.rt.ScriptIssuePod(newHolder.Key, "admission-pod-1")
	current.todo(newHolder)
	arch := current.architect(newHolder)
	newPermit := current.permit(newHolder.Key)
	newSlot := *current.snapshot("new project fills the ceiling", newHolder.Key).Issues[newHolder.Key].Slot
	newUrgent := current.file("Modern ordinary priority edit", "")
	current.todo(newUrgent)
	current.patch(newUrgent.Key, map[string]any{"priority": 0})
	current.snapshot("ordinary P0 edit starts nothing extra on the new build", newHolder.Key)
	current.forbidden(newUrgent.Key)

	stopOld()
	// The current daemon itself migrates this database. Its boundary reports the old processes
	// gone because stopOld ended their private tmux server; no production source is overlaid.
	upgraded := admissionUpgrade(t, legacy, broker, trace)
	for _, key := range []string{waiter.Key, holder.Key, urgent.Key} {
		upgraded.permit(key)
	}
	upgraded.booted()
	upgraded.snapshot("first pass backfills holders and released waiter", holder.Key, urgent.Key)
	for _, key := range []string{holder.Key, urgent.Key} {
		upgraded.on(key)
		worker := admissionOldClaimant(upgraded, key, claim.RolePlanner)
		prompt := worker.take()
		trace.put("upgraded-runtime-task", map[string]any{"issue": key, "delivery": prompt.DeliveryID, "task": prompt.Message})
		worker.endTurn()
	}
	legacy.setStatus(prerequisite.Key, "done")
	upgraded.board.quiet(prerequisite.Key)
	upgraded.snapshot("legacy released waiter returns above the ceiling on the first build", waiter.Key, holder.Key, urgent.Key)
	upgraded.on(waiter.Key)
	worker := admissionOldClaimant(upgraded, waiter.Key, claim.RolePlanner)
	prompt := worker.take()
	trace.put("legacy-wait-return-task", map[string]any{"issue": waiter.Key, "delivery": prompt.DeliveryID, "task": prompt.Message})
	worker.endTurn()
	upgraded.d.stop()

	before := admissionOldReaderRows(t, legacy.pool, oldColumns, released)
	trace.put("documented-rollback", admissionDocumentedRollback(t, legacy.pool, legacy.cfg.Project, released))
	after := admissionOldReaderRows(t, legacy.pool, oldColumns, released)
	var changed []string
	for table, rows := range before {
		if after[table] != rows {
			changed = append(changed, table)
		}
	}
	if len(changed) != 0 {
		slices.Sort(changed)
		t.Fatalf("documented project rollback dropped or rewrote a row the old release reads, in %v", changed)
	}
	trace.put("rollback-preserved-old-rows", after)
	stopRollback := launcher.startBase(legacy)
	settled(t, legacy.d, "actual old build boots and reads preserved issues", func(s api.State) bool {
		return len(s.Issues) >= 3 && s.Issues[waiter.Key].Generation != 0 && s.Issues[holder.Key].Generation != 0 && s.Issues[urgent.Key].Generation != 0
	})
	_, raw = settled(t, legacy.d, "actual old build reads every preserved holder", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, waiter.Key) && slices.Contains(s.Admission.Active, holder.Key) && slices.Contains(s.Admission.Active, urgent.Key)
	})
	trace.put("old-build-after-rollback", json.RawMessage(raw))
	stopRollback()

	admissionRetiredConfiguration(t, board, broker, trace, standin)

	// Backdate only this scratch fixture's quiet observations. The daemon's periodic idle tick,
	// store mark, outbox boundary and ReleaseIssue all run unchanged, including the workspace read.
	admissionWait(t, "the real idle producer releases the new project's pod", func() bool {
		_, err := current.st.Pool().Exec(t.Context(), `update claims set updated_at = now() - interval '30 minutes',
			activity_at = now() - interval '25 minutes', activity_background = false, activity_kinds = '',
			activity_next_reminder_at = null where issue = $1`, newHolder.Key)
		if err != nil {
			t.Fatal(err)
		}
		_, err = current.st.Pool().Exec(t.Context(), `insert into listener_reports(project, ready_at) values ($1, now())
			on conflict(project) do update set ready_at = excluded.ready_at`, current.project)
		if err != nil {
			t.Fatal(err)
		}
		held := current.d.claim(token)
		var releasing bool
		if err := current.st.Pool().QueryRow(t.Context(), `select exists(select 1 from issue_releases where issue = $1)`, newHolder.Key).Scan(&releasing); err != nil {
			t.Fatal(err)
		}
		return held.State == string(supervise.StateSuspended) && held.SuspendedBy == string(supervise.SuspendedByReleased) && !releasing
	})
	if !slices.Contains(podRuntime.teardownsAsked(), "ReleaseIssue") {
		t.Fatal("idle tick never reached the runtime's actual issue-release boundary")
	}
	current.keepsPermit(newHolder.Key, newPermit)
	current.unchangedHolder(newHolder.Key, newSlot, len(current.rt.Calls()))
	current.forbidden(newUrgent.Key)
	beforeTasks := arch.workedAlone()
	current.rt.ScriptResume(fake.SpawnResult{Locator: admissionPodLocator(token, pod, current.d.claim(token).Generation+1)})
	code, body := current.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true)
	if code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("wake released claim: %d %s", code, body)
	}
	admissionWait(t, "actual idle-wake runtime request", func() bool { return lastLaunch(t, current.rt, token).BootToken != arch.bootToken })
	arch.attach(lastLaunch(t, current.rt, token))
	arch.awaitAlone(beforeTasks + 1)
	current.keepsPermit(newHolder.Key, newPermit)
	current.snapshot("idle release and actual wake keep permission and count", newHolder.Key)
	current.restart()
	current.booted()
	current.keepsPermit(newHolder.Key, newPermit)
	current.snapshot("daemon restart keeps permission and count", newHolder.Key)
	current.forbidden(newUrgent.Key)
	trace.put("restart-and-idle-release", map[string]any{"permit": newPermit, "slot": newSlot, "claim": token})
	current.d.stop()
}

func seedReleasedRepository(t *testing.T, p *releasedDaemon) {
	t.Helper()
	home := t.TempDir()
	p.seedRepo = filepath.Join(home, "seed")
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitWorkTree(p.seedRepo, "main")...)
	if err := os.WriteFile(filepath.Join(p.seedRepo, "README"), []byte("Released-daemon fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(p.seedRepo, "git", "add", "README")
	tree := git.Run(p.seedRepo, "git", "write-tree")
	p.seedSHA = git.Run(p.seedRepo, "git", "commit-tree", tree, "-m", "Seed released-daemon fixture")
	git.Run(p.seedRepo, "git", "update-ref", "refs/heads/main", p.seedSHA)
}

func admissionUpgrade(t *testing.T, old *personHandoverRig, broker string, trace *admissionEvidence) *admissionProject {
	t.Helper()
	st, err := store.Open(t.Context(), old.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	project, err := claim.ProjectToken(old.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	p := &admissionProject{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t, cfg: old.cfg, st: st, records: record.NewStore(),
		project: project, js: workflowJetStream(t, broker)}, claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16), logs: old.logs}, board: old, trace: trace}
	p.promptRead = func(token claim.Token, prompt shimwire.Prompt) {
		trace.put("upgraded-runtime-prompt", map[string]any{"claim": token, "delivery": prompt.DeliveryID, "task": prompt.Message})
	}
	rt, built := fake.NewRuntime(), &built{}
	rt.InPod = true
	rows, err := old.pool.Query(t.Context(), `select token from claims`)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		rt.ScriptProbeOf(claim.Token(token), fake.ProbeResult{Kind: runtime.Gone})
	}
	old.tune = func(o *overrides) {
		p.hearPasses(o)
		o.runtime = fakeRuntime(rt, built).runtime
		o.clock = supervise.RealClock{}
		o.taskConfirmedApplied = p.confirmations.add
	}
	old.boot()
	old.rt = rt
	p.d, p.rt, p.built = old.d, rt, built
	// Load only after the actual current daemon has migrated and completed its first boot pass.
	rows, err = old.pool.Query(t.Context(), `select key from issues order by key`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for i, key := range keys {
		p.issues = append(p.issues, walkIssue{key: key, number: 9500 + i})
	}
	return p
}

// Resume under the real old process's session identity and session file, not a fresh session
// invented by the current proof. The agent runtime is the sole recording boundary.
func admissionOldClaimant(r *admissionProject, issue string, role claim.Role) *stepClaimant {
	t := r.t
	t.Helper()
	token := r.tokenOf(issue, role)
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	held := r.d.claim(token)
	session, file := held.Session, launch.ResumeSessionFile
	if session == "" || file == "" {
		t.Fatalf("legacy continuation %s lost the real old worker's session/file: session %q, resume file %q", token, session, file)
	}
	c := &stepClaimant{r: r.stepRecordsRig, token: token, issue: issue, tree: issue, role: role, session: session,
		model: stepRecordsModel, setModel: stepRecordsModel, bootToken: launch.BootToken,
		sh: dialCountingShim(t, r.built.address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	code, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: session, OmpSessionFile: file, AgentID: session, PluginContract: api.DaemonAPIVersion()}, false)
	if code != http.StatusOK {
		t.Fatalf("register legacy continuation %s: %d %s", token, code, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatal(err)
	}
	c.secret = registered.Secret
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[token] = c
	return c
}

func admissionPodLocator(token claim.Token, name string, generation uint64) runtime.Locator {
	uid := "admission-pod-" + strconv.FormatUint(generation, 10)
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(uid, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: sandboxNamespace, Name: name, PodUID: uid, Container: runtime.IssuePodContainer, Generation: generation}}
}

func admissionOldReaderColumns(t *testing.T, pool *store.Pool) map[string][]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select c.table_name, c.column_name
		from information_schema.columns c join information_schema.tables t
			on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE'
		order by c.table_name, c.ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := map[string][]string{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		columns[table] = append(columns[table], pgx.Identifier{column}.Sanitize())
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

// admissionOldReaderRows reads every row of each table the old schema holds, in the old schema's
// columns. Of schema_version it reads only the versions the release applied: those are the rows the
// old release wrote. A migration's whole way back deletes that migration's own version row, as a
// real rollback does, while run_permit's per-project way back keeps its row for the other projects.
func admissionOldReaderRows(t *testing.T, pool *store.Pool, columns map[string][]string, released map[int]bool) map[string]string {
	t.Helper()
	versions := make([]int, 0, len(released))
	for version := range released {
		versions = append(versions, version)
	}
	read := map[string]string{}
	for table, fields := range columns {
		query := `select coalesce(jsonb_agg(to_jsonb(r) order by to_jsonb(r)::text), '[]'::jsonb)::text from (select ` +
			strings.Join(fields, ",") + ` from ` + pgx.Identifier{table}.Sanitize()
		var args []any
		if table == "schema_version" {
			query += ` where version = any($1)`
			args = append(args, versions)
		}
		var rows string
		if err := pool.QueryRow(t.Context(), query+`) r`, args...).Scan(&rows); err != nil {
			t.Fatalf("old reader table %s: %v", table, err)
		}
		read[table] = rows
	}
	return read
}

// admissionReleasedVersions is the set of migrations the released daemon applied to its store, read
// before this build migrates it.
func admissionReleasedVersions(t *testing.T, pool *store.Pool) map[int]bool {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select version from schema_version`)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	released := make(map[int]bool, len(versions))
	for _, version := range versions {
		released[version] = true
	}
	return released
}

// admissionDocumentedRollback runs the way back from this build to the release, as a real rollback
// does: the way back each header carries, for every migration this build applied beyond the
// release's, newest first (migrations.WaysBackAbove, which leaves out a migration whose header says
// it carries no way back, so that migration stays in place, as it does on that rollback). The set
// is no range of versions, since a migration that merged after the release can carry a lower
// version than one the release holds. It answers the migrations it rolled back.
func admissionDocumentedRollback(t *testing.T, pool *store.Pool, project string, released map[int]bool) []string {
	t.Helper()
	chain, err := migrations.WaysBackAbove(0)
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	permitRolledBack := false
	for _, migration := range chain {
		if released[migration.Version] {
			continue
		}
		if _, err := pool.Exec(t.Context(), strings.ReplaceAll(migration.Block, "<PROJECT>", project)); err != nil {
			t.Fatalf("documented rollback of %s: %v", migration.Name, err)
		}
		ran = append(ran, migration.Name)
		permitRolledBack = permitRolledBack || migration.Version == 20261208082032
	}
	if !permitRolledBack {
		t.Fatalf("documented rollback ran no way back of this change's run_permit: %v", ran)
	}
	fmt.Printf("   applied documented project rollback for %s: %s\n", project, strings.Join(ran, ", "))
	return ran
}

// The loader, config-check command and boot logger are in cmd/legion, not run(). Exercise
// that real executable with the same process launcher as the archived release.
func admissionRetiredConfiguration(t *testing.T, board *scratchDispatch, broker string, trace *admissionEvidence, standin string) {
	t.Helper()
	current := os.Getenv(admissionCurrentBinaryEnv)
	if current == "" {
		t.Fatalf("%s must name this head's prebuilt legion executable", admissionCurrentBinaryEnv)
	}
	contracts := strings.Fields(rankRun(t, t.TempDir(), current, "version", "--contracts"))
	if len(contracts) < 2 || contracts[0] != "contract" || contracts[1] != strconv.Itoa(api.DaemonAPIVersion()) {
		t.Fatalf("current executable and proof driver speak different contracts: %v, driver %d", contracts, api.DaemonAPIVersion())
	}
	r := newProjectRigOn(t, board, broker, "CF"+randomSuffix(t)[:7], liveRepo, 1)
	const warning = "setting admission_p0_bound changes nothing:"
	launcher := releasedDaemon{t: t, baseLegion: current, baseStandin: standin, baseContract: contracts[1], broker: broker,
		extraConfig: "gates: {design: off}\nadmission_p0_bound: 0\n", warning: warning,
		dispatchTokenBroker: true, documents: filepath.Join(t.TempDir(), "gate-documents.json")}
	if dir := os.Getenv(admissionEvidenceEnv); dir != "" {
		launcher.daemonLog = evidenceFile(t, filepath.Join(dir, "current-config-daemon.log"))
	}
	seedReleasedRepository(t, &launcher)
	stop := launcher.startBase(r)
	defer stop()

	// Only HTTP API facts use source "api". Boot publications and deliveries may still change
	// outbox after health answers, so freeze its population across both observations.
	observing := testwait.Context(t)
	observation, err := r.pool.BeginTx(observing, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer observation.Rollback(t.Context())
	if _, err := observation.Exec(observing, "lock table outbox in share mode"); err != nil {
		t.Fatal(err)
	}
	// ApplyFact commits its processed row with any settings or outbox work the fact writes.
	// None of these requests redeems a claim grant or invokes the handoff's GitHub read.
	// The exact no-route refusal below also rejects a retired success or success-shaped no-op.
	writes := func() [3]int {
		var counts [3]int
		if err := observation.QueryRow(observing, `select
			(select count(*) from project_p0_bound_changes),
			(select count(*) from outbox),
			(select count(*) from processed_events where source = 'api')`).Scan(&counts[0], &counts[1], &counts[2]); err != nil {
			t.Fatal(err)
		}
		return counts
	}
	before := writes()
	for _, target := range []string{
		"/legion/v1/project/p0-bound", "/legion/v1/project/p0-bound/clear",
		"/legion/v1/operator/project/p0-bound", "/legion/v1/operator/project/p0-bound/clear",
	} {
		status, body := r.d.request(http.MethodPost, target, map[string]any{"bound": 2, "reason": "a retired caller"}, strings.Contains(target, "/operator/"))
		if status != http.StatusNotFound || strings.TrimSpace(string(body)) != `{"error":"no route"}` {
			t.Fatalf("retired route %s: %d %s, want the standard route-not-found refusal", target, status, body)
		}
		trace.put("retired-route-refused", map[string]any{"path": target, "status": status, "body": string(body)})
	}
	admissionRetiredTool(t, r.d.base, trace)
	if after := writes(); after != before {
		t.Fatalf("retired operations wrote settings/outbox/API facts: before %v, after %v", before, after)
	}
	if err := observation.Rollback(observing); err != nil {
		t.Fatal(err)
	}

	holder := r.create(asSession, "Legacy config ordinary holder", map[string]any{"labels": []string{"legion"}, "force": true})
	launcher.registerGateDocument(holder)
	r.setStatus(holder.Key, "todo")
	settled(t, r.d, "a legacy file still boots and admits ordinary work", func(s api.State) bool {
		return slices.Equal(holders(s), []string{holder.Key}) && admissionTaskTaken(t, r.pool, holder.Key, claim.RolePlanner)
	})
	urgent := r.create(asSession, "Legacy config priority contender", map[string]any{"labels": []string{"legion"}, "force": true})
	launcher.registerGateDocument(urgent)
	r.setStatus(urgent.Key, "todo")
	// Every grant line from here on is read from this mark. The launcher copies the daemon's output
	// in chunks, so the buffer can end inside a line: the mark is the start of the line being
	// written, and each read below stops at the last complete line (admissionSlotGrants).
	mark := strings.LastIndexByte(launcher.logs.String(), '\n') + 1
	edited := r.patch(urgent.Key, asPerson, map[string]any{"priority": 0})
	r.applied(r.newestEvent(urgent.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == edited.LastSeq }))
	// The edit leaves the line with no current delivery rank decision, and a pass with no current
	// decision starts no new run. The pass that could start P0 is the one that applies Dispatch's
	// answer read after the edit: Admission.Apply applies the answer and runs that pass in one
	// transaction. So once the committed rank state is current, has read the edit and lists the P0
	// issue waiting, the pass that judged the line against that answer has committed with it.
	// A pass that grants P0 a slot changes the holders, which leaves no current decision that lists
	// P0 waiting, so this wait would never end; it ends at once on a logged grant of P0 instead, and
	// the grant-line assertion below names it.
	admissionWait(t, "a committed delivery rank decision reads the P0 edit and lists "+urgent.Key+" waiting", func() bool {
		if len(admissionGrantsOf(admissionSlotGrants(t, launcher.logs, mark), urgent.Key)) != 0 {
			return true
		}
		rank, err := store.ReadOnly(t.Context(), r.pool, "read the delivery rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
			return record.NewStore().RankState(ctx, tx, r.cfg.Project)
		})
		if err != nil {
			t.Fatal(err)
		}
		decision := rank.Decision
		return rank.Unread == nil && decision != nil && decision.ReadSet.Issues[urgent.Key] >= edited.LastSeq &&
			slices.Contains(decision.Waiting, urgent.Key)
	})
	// Admission logs a slot taken only once the grant's transaction commits (Admission.logSlot), so
	// each line is a grant that committed.
	if granted := admissionGrantsOf(admissionSlotGrants(t, launcher.logs, mark), urgent.Key); len(granted) != 0 {
		t.Fatalf("the legacy configuration granted P0 a slot at a full ceiling: %v", granted)
	}
	_, full := settled(t, r.d, "the warned key grants P0 no capacity exception", func(s api.State) bool {
		return slices.Equal(holders(s), []string{holder.Key}) && slices.Contains(s.Admission.Waiting, urgent.Key)
	})
	if got := r.record(urgent.Key); record.Continues(got) {
		t.Fatalf("the legacy configuration let P0 start at a full ceiling: %+v", got.RunPermit)
	}
	trace.put("legacy-config-p0-at-ceiling", json.RawMessage(full))
	r.setStatus(holder.Key, "done")
	_, started := settled(t, r.d, "the retired zero bound cannot hold P0 below the ceiling", func(s api.State) bool {
		return slices.Equal(holders(s), []string{urgent.Key}) && admissionTaskTaken(t, r.pool, urgent.Key, claim.RolePlanner)
	})
	// urgent started, so the pass that granted its slot committed and logged its line. The ceiling is
	// 1 and both runs are new ones, which take a slot only below the ceiling: no grant since the mark
	// may leave more holders than the cap, and one of them must be urgent's.
	grants := admissionSlotGrants(t, launcher.logs, mark)
	for _, line := range grants {
		slots, counted := line["slots"].(float64)
		ceiling, capped := line["cap"].(float64)
		if !counted || !capped || slots > ceiling {
			t.Fatalf("a slot taken under the legacy configuration left more holders than the cap: %v", line)
		}
	}
	if len(admissionGrantsOf(grants, urgent.Key)) == 0 {
		t.Fatalf("%s started, but no %q line since its P0 edit names it: %v", urgent.Key, slotTakenLine, grants)
	}
	trace.put("legacy-config-slot-grants", grants)
	trace.put("legacy-config-ignored-after-real-boot", map[string]any{"warning": warning, "state": json.RawMessage(started)})
}

// admissionSlotGrants is every complete `admission: slot taken` line in logs from mark on,
// decoded. A line still being copied in is left for a later read.
func admissionSlotGrants(t *testing.T, logs *syncBuffer, mark int) []map[string]any {
	t.Helper()
	logged := logs.String()[mark:]
	return loggedMessages(t, logged[:strings.LastIndexByte(logged, '\n')+1], slotTakenLine)
}

// admissionGrantsOf is the lines of grants that name issue.
func admissionGrantsOf(grants []map[string]any, issue string) []map[string]any {
	return slices.DeleteFunc(slices.Clone(grants), func(line map[string]any) bool { return line["issue"] != issue })
}

// Run the current tool itself with its real daemon client. A successful read_state proves
// that the peer is reachable and its response passes the current contract before validation
// refuses either removed operation without minting a grant or making any HTTP request.
func admissionRetiredTool(t *testing.T, daemonURL string, trace *admissionEvidence) {
	t.Helper()
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		t.Fatalf("%s must name the checkout whose current legion tool is exercised", testbuild.RootEnv)
	}
	home := t.TempDir()
	program := filepath.Join(home, "retired-tool.mjs")
	if err := os.WriteFile(program, []byte(`
import { createRequire } from "node:module";
const root = process.env.ADMISSION_TOOL_ROOT;
const require = createRequire(root + "/packages/pi-legion/package.json");
const { z } = require("zod");
const { createLegionTool } = await import(root + "/packages/pi-legion/src/tools.ts");
const { createLegionDaemonClient } = await import(root + "/packages/pi-shared/src/daemon-client.ts");
const requests = [];
const client = createLegionDaemonClient(process.env.ADMISSION_TOOL_DAEMON, {
  pluginContract: Number(process.env.ADMISSION_TOOL_CONTRACT),
  fetch: (url, init) => { requests.push(String(url)); return fetch(url, init); },
});
let grants = 0;
const unexpected = async () => { throw new Error("unexpected dependency of retired operation"); };
const tool = createLegionTool({
  pi: { zod: z }, daemon: () => client,
  session: () => ({ kind: "controller", sessionID: "retirement-proof" }),
  controllerGrant: async () => { grants++; return unexpected(); },
  onUpdateAnswered: unexpected, handoffReport: unexpected,
  branchHead: unexpected, dispatch: unexpected,
});
const invoke = (parameters) => tool.execute("", parameters, undefined, undefined, { cwd: root });
const positive = await invoke({ op: "read_state" });
if (positive.isError || requests.length !== 1) {
  throw new Error("the actual tool could not read the reachable daemon: " + JSON.stringify(positive));
}
requests.length = 0;
const refusals = [];
for (const op of ["set_p0_bound", "clear_p0_bound"]) {
  if (tool.parameters.shape.op.safeParse(op).success) throw new Error(op + " remains in the live schema");
  const result = await invoke({ op, bound: 2, reason: "a retired caller" });
  if (!result.isError || !result.content.some(part => part.type === "text" && part.text.includes("not available to"))) {
    throw new Error(op + " did not receive the standard unavailable-operation refusal: " + JSON.stringify(result));
  }
  refusals.push({ op, result });
}
if (requests.length || grants || Object.keys(client).some(name => /p0.*bound/i.test(name))) {
  throw new Error("a retired operation still has a client call or wrote: " + JSON.stringify({ requests, grants }));
}
console.log(JSON.stringify({ reachable: true, refusals, requests, grants }));
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bun", program)
	cmd.Dir = root
	cmd.Env = append(fixtureenv.Isolated(home), "ADMISSION_TOOL_ROOT="+root, "ADMISSION_TOOL_DAEMON="+daemonURL,
		"ADMISSION_TOOL_CONTRACT="+strconv.Itoa(api.DaemonAPIVersion()))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("current legion tool against the real daemon: %v\n%s", err, output)
	}
	var observed struct {
		Reachable bool              `json:"reachable"`
		Refusals  []json.RawMessage `json:"refusals"`
	}
	if err := json.Unmarshal(output, &observed); err != nil || !observed.Reachable || len(observed.Refusals) != 2 {
		t.Fatalf("actual tool returned no complete refusal proof: %v\n%s", err, output)
	}
	trace.put("current-tool-refusals", json.RawMessage(output))
}

// A root's public handshake is its architect's even while a phase worker runs. Read the
// phase worker's own durable handshake to prove the real released/current process took
// that entry's task, rather than only registering a session or accepting a launch.
func admissionTaskTaken(t *testing.T, pool *store.Pool, issue string, role claim.Role) bool {
	t.Helper()
	var taken bool
	if err := pool.QueryRow(t.Context(), `select exists (
		select 1 from claims c join issues i on i.key = c.issue
		join phases p on p.issue = c.issue and p.role = c.role
		where c.issue = $1 and c.role = $2 and p.entry > 0
			and c.handshake_entry = p.entry and c.handshake_generation = i.generation
			and c.handshake_confirmed_at is not null)`, issue, string(role)).Scan(&taken); err != nil {
		t.Fatal(err)
	}
	return taken
}
