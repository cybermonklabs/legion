//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStepRunRollbackAndReapplyWithTheNewPaneLive(t *testing.T) {
	// Not parallel: the real hosts need fixtureenv.Live's process environment.
	fixtureenv.Live(t)
	proveCompletionRollback(t, runtime.BackendOmp)
}

func TestStepRunRollbackAndReapplyWithTheNewClaudePaneLive(t *testing.T) {
	// Not parallel: the real hosts need fixtureenv.Live's process environment.
	fixtureenv.Live(t)
	proveCompletionRollback(t, runtime.BackendClaude)
}

func proveCompletionRollback(t *testing.T, backend runtime.Backend) {
	t.Helper()
	if os.Getenv("LEGION_E2E_TWO_TREE_INPUT") == "" {
		t.Skip("scripts/e2e/completion-rollback.sh supplies the published support release and stamped H inputs")
	}
	t.Setenv("LEGION_E2E_TWO_TREE_MODE", "rollback")
	control := os.Getenv("COMPLETION_ROLLBACK_CONTROL")
	if control != "" && control != "omit-step-runs" && control != "restart-pane-at-support" {
		t.Fatal("unknown COMPLETION_ROLLBACK_CONTROL")
	}
	r := newLateCompletionLive(t, backend, loadTwoTreeInputs(t), "")
	if r.twoTree == nil || r.twoTreeInputs == nil {
		t.Fatal("rollback requires the separate-process two-tree harness")
	}
	input := r.twoTreeInputs
	if input.Server.Tree == input.Client.Tree {
		t.Fatal("tree-identities: rollback support and H must be different trees")
	}
	t.Cleanup(func() {
		if t.Failed() {
			body, err := json.Marshal(map[string]any{"row": input.Row, "status": "fail", "control": control, "server": input.Server, "client": input.Client})
			if err != nil {
				t.Error(err)
				return
			}
			r.rollbackCapture("failed-pairing.json", body)
		}
	})
	var original twoTreePane
	var completedBefore []stepRecordRead
	r.step("head-data-and-held-new-pane", func() {
		r.implementerCompletes()
		firstTest := r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
		r.testRecord = r.writeRecord(firstTest.Session, "test")
		r.testerCall.input = map[string]any{"op": "handoff_complete", "summary": "A second implementation run is needed.", "verdict": "fail", "return_to": 2}
		r.implementerCall = r.panes[r.token(claim.RoleImplementer)].arm("Phase: implementing.",
			map[string]any{"op": "handoff_complete", "summary": "The returned implementation is complete at its pushed head."}, true)
		r.rollbackReleaseCompletion(r.testerCall, claim.RoleTester, r.testRecord, phase.Implementing, claim.RoleImplementer)
		r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
		original = r.twoTree.pane(r.token(claim.RoleImplementer))
		if original.Claim.PluginContract != input.Client.Contract || len(original.PluginDigests) == 0 {
			t.Fatalf("head-data-and-held-new-pane: pane contract %d plugins %v, want H contract %d and installed plugin digests", original.Claim.PluginContract, original.PluginDigests, input.Client.Contract)
		}
		if original.PanePID <= 0 || original.ShimPID <= 0 || backend == runtime.BackendClaude && original.BridgePID <= 0 {
			t.Fatalf("head-data-and-held-new-pane: missing real host process identity: pane=%d shim=%d bridge=%d", original.PanePID, original.ShimPID, original.BridgePID)
		}
		body, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		r.rollbackCapture("head-pane.json", body)
		r.implementRecord = r.writeRecord(original.Session, "implement")
		r.rollbackRecord(claim.RoleImplementer, phase.Implementing, "head-record")
		starts := stepStartRows(t, r.rollbackRows(stepRecordsStartRows))
		var ended, open bool
		for _, row := range starts {
			if row["issue"] == r.key && row["task"] == "default" && row["place"] == json.Number("2") {
				ended = ended || row["run"] == "ended"
				open = open || row["run"] == "open" && row["claim"] == string(r.token(claim.RoleImplementer))
			}
		}
		if !ended || !open {
			t.Fatalf("head-data-and-held-new-pane: need an ended and a live implementing run before the real fold, got %+v", starts)
		}
		var known int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from step_starts where issue = $1 and given_pull_known`, r.key).Scan(&known); err != nil || known == 0 {
			t.Fatalf("head-data-and-held-new-pane: no actual saved selection to discard: %d (%v)", known, err)
		}
		r.await("Dispatch to retain the completed H implementation and failed test records", time.Minute, func() bool {
			completedBefore = nil
			for _, step := range r.rollbackStepRecords("head-dispatch-steps").records() {
				if step.EndedAt != nil && (step.Role == "implementer" || step.Role == "tester") {
					completedBefore = append(completedBefore, step)
				}
			}
			return len(completedBefore) >= 2
		})
		r.rollbackSchema("head-schema")
	})

	var selected []migrations.Migration
	r.step("documented-way-back-to-support", func() {
		r.twoTree.stop()
		selected = r.applyDocumentedCompletionRollback(input.Server, control == "omit-step-runs")
	})
	r.step("rollback-schema-support-operation", func() {
		if !slices.ContainsFunc(selected, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, "_step_runs.up.sql") }) {
			t.Fatal("rollback-schema-support-operation: target did not require the step_runs way back")
		}
		columns := r.rollbackRows(stepRecordsStartColumns)
		if slices.Contains(columns, "claim") || !slices.Contains(columns, "agent") || slices.Contains(columns, "generation") {
			t.Fatalf("rollback-schema-support-operation: support requires the per-place agent shape, got columns %v", columns)
		}
		var shape bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from pg_constraint
			where conrelid = 'step_starts'::regclass and contype = 'p'
			and pg_get_constraintdef(oid) = 'PRIMARY KEY (issue, task, kind, place)')`).Scan(&shape); err != nil || !shape {
			t.Fatalf("rollback-schema-support-operation: support's per-place start conflict target exists=%t, error=%v", shape, err)
		}
	})
	// R's launches load R's own helpers, as a rollback that also moves the hosts' launch bundle
	// gives them; the held H pane keeps the H plugin files it loaded.
	r.step("boot-published-support-with-its-own-launch-helpers", func() {
		r.d = r.twoTree.boot(input.Server, input.Server, nil)
		r.rollbackSchema("support-schema")
	})
	r.step("retained-session-pids-at-support", func() {
		if control == "restart-pane-at-support" {
			token := r.token(claim.RoleImplementer)
			r.twoTree.killPane(token)
			r.await("support to launch the pane's real replacement", time.Minute, func() bool {
				return slices.ContainsFunc(daemonMessages(t, r.twoTree.logs.String(), "supervise: launched"), func(line map[string]any) bool {
					generation, _ := line["generation"].(float64)
					return line["claim"] == string(token) && generation > float64(original.Claim.Generation)
				})
			})
		}
		time.Sleep(liveSettle)
		r.rollbackRetained("retained-session-pids-at-support", original)
	})
	var supportTester twoTreePane
	r.step("support-record-completion-and-next-start", func() {
		r.rollbackRecord(claim.RoleImplementer, phase.Implementing, "support-record")
		r.testerCall = r.panes[r.token(claim.RoleTester)].arm("Phase: testing.",
			map[string]any{"op": "handoff_complete", "summary": "The rolled-forward work passes.", "verdict": "pass"}, true)
		r.rollbackReleaseCompletion(r.implementerCall, claim.RoleImplementer, r.implementRecord, phase.Testing, claim.RoleTester)
		r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
		r.rollbackDelivered(claim.RoleTester, phase.Testing)
		supportTester = r.twoTree.pane(r.token(claim.RoleTester))
	})
	var supportStarts []string
	r.step("reapply-head-through-normal-boot", func() {
		r.twoTree.stop()
		supportStarts = r.rollbackRows(stepRecordsStartRows)
		r.d = r.twoTree.boot(input.Client, input.Client, nil)
		r.rollbackSchema("reapplied-head-schema")
		for _, migration := range selected {
			var exists bool
			if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from schema_version where version = $1)`, migration.Version).Scan(&exists); err != nil || !exists {
				t.Fatalf("reapply-head-through-normal-boot: migration %s recorded=%t, error=%v", migration.Name, exists, err)
			}
		}
		if slices.ContainsFunc(selected, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, "_saved_start_pull.up.sql") }) {
			var known int
			if err := r.st.Pool().QueryRow(context.Background(), `select
				(select count(*) from issues where children_wait_pull_known)
				+ (select count(*) from plan_tasks where start_pull_known or start_first)
				+ (select count(*) from step_starts where given_pull_known)`).Scan(&known); err != nil || known != 0 {
				t.Fatalf("reapply-head-through-normal-boot: discarded saved selections/provenance were inferred again: %d (%v)", known, err)
			}
		}
		r.rollbackReappliedStarts(supportStarts)
	})
	r.step("reapplied-record-completion-and-next-start", func() {
		r.rollbackRetained("retained-support-turn-at-reapply", supportTester)
		r.retainedTurns = map[claim.Token]int{supportTester.Claim.Token: supportTester.Claim.PluginContract}
		held := r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
		r.testRecord = r.writeRecord(held.Session, "test")
		r.rollbackRecord(claim.RoleTester, phase.Testing, "reapplied-record")
		r.rollbackReleaseCompletion(r.testerCall, claim.RoleTester, r.testRecord, phase.Reviewing, claim.RoleReviewer)
		r.heldTurn(claim.RoleReviewer, phase.Reviewing, r.reviewerCall)
		r.rollbackDelivered(claim.RoleReviewer, phase.Reviewing)
		if got := r.dispatch.latest(r.key, "implement"); got.ID != r.implementRecord.ID || got.Version != r.implementRecord.Version || recordHeadOf(got.Body) != r.head {
			t.Fatalf("reapplied-record-completion-and-next-start: implementing handoff changed: %+v", got)
		}
		after := r.rollbackStepRecords("reapplied-dispatch-steps").records()
		for _, before := range completedBefore {
			at := slices.IndexFunc(after, func(step stepRecordRead) bool { return step.ID == before.ID })
			if at < 0 || !reflect.DeepEqual(after[at], before) {
				t.Fatalf("dispatch-record-preservation: completed H record %s changed across rollback/reapplication; before %+v; after %+v", before.ID, before, after)
			}
		}
	})
	r.recordTwoTreePairing()
}

// rollbackRetained fails checkpoint unless before's pane, held in its turn across a daemon swap,
// is the same process, session, generation, contract and plugin files after it.
func (r *lateCompletionLive) rollbackRetained(checkpoint string, before twoTreePane) {
	r.t.Helper()
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", before.PanePID)); errors.Is(err, os.ErrNotExist) {
		r.t.Fatalf("%s: original pane PID %d no longer exists after the swap; session was %s", checkpoint, before.PanePID, before.Session)
	} else if err != nil {
		r.t.Fatalf("%s: cannot observe original pane PID %d: %v", checkpoint, before.PanePID, err)
	}
	after := r.twoTree.pane(before.Claim.Token)
	if before.Session != after.Session || before.PanePID != after.PanePID || before.ShimPID != after.ShimPID ||
		before.BridgePID != after.BridgePID || before.HostPID != after.HostPID || before.HostStart != after.HostStart ||
		before.ShimDigest != after.ShimDigest || before.BridgeDigest != after.BridgeDigest ||
		before.Claim.Generation != after.Claim.Generation || before.Claim.PluginContract != after.Claim.PluginContract ||
		!reflect.DeepEqual(before.PluginDigests, after.PluginDigests) {
		r.t.Fatalf("%s: before session=%s pane=%d shim=%d bridge=%d host=%d@%s generation=%d contract=%d digests=%s/%s plugins=%v; after session=%s pane=%d shim=%d bridge=%d host=%d@%s generation=%d contract=%d digests=%s/%s plugins=%v",
			checkpoint, before.Session, before.PanePID, before.ShimPID, before.BridgePID, before.HostPID, before.HostStart, before.Claim.Generation, before.Claim.PluginContract, before.ShimDigest, before.BridgeDigest, before.PluginDigests,
			after.Session, after.PanePID, after.ShimPID, after.BridgePID, after.HostPID, after.HostStart, after.Claim.Generation, after.Claim.PluginContract, after.ShimDigest, after.BridgeDigest, after.PluginDigests)
	}
}

func (r *lateCompletionLive) rollbackRecord(role claim.Role, want phase.Phase, name string) {
	r.t.Helper()
	path := "/legion/v1/issues/" + r.key + "/record?claim=" + url.QueryEscape(string(r.token(role)))
	status, body := r.d.request(http.MethodGet, path, nil, false)
	r.rollbackCapture(name+".json", body)
	r.note("GET %s = %d %s", path, status, body)
	var issue api.Issue
	if err := json.Unmarshal(body, &issue); err != nil || status != http.StatusOK || issue.Key != r.key || issue.Generation != 1 || issue.CompletionPhase != want {
		r.t.Fatalf("%s: actual record status=%d issue=%s generation=%d completionPhase=%s, decode=%v; want 200 and %s generation 1 of %s", name, status, issue.Key, issue.Generation, issue.CompletionPhase, err, r.key, want)
	}
	place := json.Number("2")
	if want == phase.Testing {
		place = "3"
	}
	token := string(r.token(role))
	runs := stepStartRows(r.t, r.rollbackRows(stepRecordsStartRows))
	at := slices.IndexFunc(runs, func(run map[string]any) bool {
		agent := run["claim"]
		if agent == nil {
			agent = run["agent"]
		}
		return run["issue"] == r.key && run["task"] == "default" && run["kind"] == "step" && run["place"] == place &&
			run["run"] == "open" && agent == token
	})
	if at < 0 {
		r.t.Fatalf("%s: completion metadata names no matching open run of the claim's own default task: %+v", name, runs)
	}
	encoded, err := json.Marshal(runs[at])
	if err != nil {
		r.t.Fatal(err)
	}
	r.rollbackCapture(name+"-run.json", encoded)
	r.note("completion identity: %s", encoded)
}

func (r *lateCompletionLive) rollbackReleaseCompletion(call *paneCall, role claim.Role, handoff handoffRecord, next phase.Phase, started claim.Role) {
	r.t.Helper()
	mark := time.Now()
	call.release()
	result := call.awaitResult(r.t, 2*time.Minute)
	r.note("real pane legion %s answered (error %t): %s", inputOf(call), result.isError, result.text)
	token := r.token(role)
	read := func() []loggedRecord {
		return r.twoTree.completionLogs(func(l loggedRecord) bool {
			return l.Attrs["claim"] == string(token) && l.at.After(mark)
		})
	}
	r.await("the actual server's completion response", time.Minute, func() bool { return len(read()) > 0 })
	time.Sleep(liveSettle)
	lines := read()
	for _, line := range lines {
		r.note("daemon: %s", answeredLine(line))
	}
	if len(lines) != 1 {
		r.t.Fatalf("completion response: %s made %d actual requests, want one", token, len(lines))
	}
	answer := lines[0].Attrs
	if result.isError || answer["status"] != float64(http.StatusOK) || answer["handoffId"] != handoff.ID ||
		answer["handoffVersion"] != float64(handoff.Version) || answer["commit"] != r.head || answer["started"] != string(started) {
		r.t.Fatalf("completion response: %s answered %s; tool error=%t result=%s; want 200 naming record %s version %d at %s and queued start %s",
			token, answeredLine(lines[0]), result.isError, result.text, handoff.ID, handoff.Version, r.head, started)
	}
	r.waitPhase(next)
}

// rollbackDelivered requires role's next start to be queued and confirmed by the turn it started.
// DeliveredAt is the prompt's acknowledgement, not proof that the task arrived
// (supervise.Delivery): the daemon leaves it unset when the turn's start reaches it first, so it
// is recorded as observed and not required.
func (r *lateCompletionLive) rollbackDelivered(role claim.Role, want phase.Phase) {
	r.t.Helper()
	c := r.claim(r.token(role))
	if c.Pending == nil || c.Pending.Phase != want || c.Pending.QueuedAt.IsZero() || c.Pending.ConfirmedAt == nil {
		r.t.Fatalf("next-start-queued-and-confirmed: %s session %s pending=%+v, want %s queued and confirmed by the turn it started", c.Token, c.Session, c.Pending, want)
	}
	r.note("next start claim=%s session=%s generation=%d delivery=%s phase=%s queued=%s acknowledged=%v confirmed=%s", c.Token, c.Session, c.Generation,
		c.Pending.ID, c.Pending.Phase, c.Pending.QueuedAt, c.Pending.DeliveredAt, c.Pending.ConfirmedAt)
}

func (r *lateCompletionLive) rollbackRows(query string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), query)
	if err != nil {
		r.t.Fatalf("rollback store read: %v", err)
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			r.t.Fatal(err)
		}
		found = append(found, value)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return found
}

func (r *lateCompletionLive) rollbackStepRecords(name string) stepRecordsRead {
	r.t.Helper()
	var read stepRecordsRead
	r.dispatch.user(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, http.StatusOK, &read)
	body, err := json.Marshal(read)
	if err != nil {
		r.t.Fatal(err)
	}
	r.rollbackCapture(name+".json", body)
	return read
}

func (r *lateCompletionLive) rollbackCapture(name string, body []byte) {
	r.t.Helper()
	dir := os.Getenv("COMPLETION_ROLLBACK_EVIDENCE_DIR")
	if dir == "" {
		dir = filepath.Dir(os.Getenv(liveDaemonLogEnv))
	}
	dir = filepath.Join(dir, "rollback", r.key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *lateCompletionLive) rollbackSchema(name string) []string {
	r.t.Helper()
	const query = `select version, applied_at from schema_version order by applied_at desc, version desc`
	env := r.rollbackPSQLEnvironment()
	cmd := exec.CommandContext(testwait.Context(r.t), "psql", completionRollbackPGURL(env), "-X", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-c", query)
	cmd.Dir, cmd.Env = proofCheckoutRoot(r.t), env
	out, err := cmd.CombinedOutput()
	r.rollbackCapture(name+".psql.txt", out)
	if err != nil {
		r.t.Fatalf("schema-version-capture: psql failed: %v; output captured without connection credentials", err)
	}
	rows := r.rollbackRows(`select row_to_json(v)::text from (` + query + `) v`)
	r.rollbackCapture(name+".jsonl", []byte(strings.Join(rows, "\n")+"\n"))
	r.note("%s: psql <isolated database> -X -A -t -v ON_ERROR_STOP=1 -c %q\n%s", name, query, out)
	return rows
}

// The documentation, rather than a version cutoff or a second SQL inventory, selects this chain.
func (r *lateCompletionLive) applyDocumentedCompletionRollback(target twoTreeBuild, omitStepRuns bool) []migrations.Migration {
	r.t.Helper()
	t := r.t
	root := proofCheckoutRoot(t)
	runner := r.run
	resolved := strings.TrimSpace(runner.Out(root, "git", "rev-parse", "--verify", target.Ref+"^{commit}"))
	if resolved != target.Commit {
		t.Fatalf("documented rollback: target %s resolves to %s, want %s", target.Ref, resolved, target.Commit)
	}
	guide, err := os.ReadFile(filepath.Join(root, "docs/kubernetes.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(guide), "### The ways back a rollback runs\n")
	if !ok {
		t.Fatal("documented rollback: ways-back section is missing")
	}
	_, fenced, ok := strings.Cut(section, "```sh\n")
	if !ok {
		t.Fatal("documented rollback: command fence is missing")
	}
	command, _, ok := strings.Cut(fenced, "\n```")
	if !ok || !strings.Contains(command, "<tag>") || !strings.Contains(command, "<pgpass file>") || !strings.Contains(command, "'<postgres_url>'") {
		t.Fatal("documented rollback: command substitutions no longer match the guide")
	}
	env := r.rollbackPSQLEnvironment()
	command = strings.NewReplacer("<tag>", shellQuote(target.Ref), "<pgpass file>", `"$COMPLETION_ROLLBACK_PGPASS"`, "'<postgres_url>'", `"$COMPLETION_ROLLBACK_PG_URL"`).Replace(command)
	r.rollbackCapture("documented-command.sh", []byte(command+"\n"))
	r.note("executing the documented command from H for %s at %s (database credential supplied privately):\n%s", target.Ref, target.Commit, command)
	r.rollbackSchema("before-way-backs")
	cmd := exec.CommandContext(testwait.Context(t), "bash", "-c", command)
	cmd.Dir, cmd.Env = root, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		r.rollbackCapture("documented-command.stderr", stderr.Bytes())
		t.Fatalf("documented rollback command failed: %v; stderr captured, credentials not printed", err)
	}
	printed := stdout.String()
	r.rollbackCapture("documented-way-backs.sql", stdout.Bytes())
	r.note("documented selected order and SQL:\n%s", printed)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var selected []migrations.Migration
	blocks := map[int]string{}
	for remaining := printed; strings.TrimSpace(remaining) != ""; {
		matched := false
		for _, migration := range all {
			name := strings.TrimSuffix(migration.Name, ".up.sql")
			block, err := migrations.WayBack(migration.Version)
			chunk := "-- " + name + "\n" + block + "\n\n"
			if errors.Is(err, migrations.ErrNoWayBack) {
				chunk = "-- " + name + " carries no way back\n\n"
			} else if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(remaining, chunk) {
				continue
			}
			selected = append(selected, migration)
			blocks[migration.Version] = block
			remaining = strings.TrimPrefix(remaining, chunk)
			matched = true
			break
		}
		if !matched {
			t.Fatal("documented rollback: printed SQL differs from native migration headers; see documented-way-backs.sql")
		}
	}
	index := func(suffix string) int {
		return slices.IndexFunc(selected, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, suffix) })
	}
	if saved, runs := index("_saved_start_pull.up.sql"), index("_step_runs.up.sql"); saved >= 0 && runs >= 0 && saved >= runs {
		t.Fatal("documented rollback order: saved_start_pull must precede step_runs")
	}
	for _, pair := range [][2]string{{"_step_run_waits.up.sql", "_step_runs.up.sql"}, {"_task_attestations.up.sql", "_join_wait.up.sql"}, {"_phase_work_revision.up.sql", "_completed_phase_assignment.up.sql"}} {
		if first, second := index(pair[0]), index(pair[1]); first >= 0 && second >= 0 && first >= second {
			t.Fatalf("documented rollback prerequisite order: %s must precede %s", pair[0], pair[1])
		}
	}
	for _, suffix := range []string{"_pod_replacement_pause_hold.up.sql", "_pod_replacements.up.sql", "_idle_release_declines_told_pod.up.sql", "_idle_release_keeps_no_workspace.up.sql"} {
		if index(suffix) >= 0 {
			t.Fatalf("documented rollback prerequisites: %s crosses the saved-workspace grouped procedure; this completion-support fixture must not execute those blocks separately", target.Ref)
		}
	}
	if index("_tree_run.up.sql") >= 0 && index("_done_by_checks.up.sql") < 0 {
		t.Fatal("documented rollback prerequisites: this target needs the supplemental done_by_checks block A, not the canonical completion-support procedure")
	}
	for i, migration := range selected {
		header := completionRollbackHeader(migration.SQL)
		r.rollbackCapture(migration.Name+".header", []byte(header+"\n"))
		r.note("selected header %s:\n%s", migration.Name, header)
		doc := filepath.Join(root, "docs/rollbacks", strings.TrimSuffix(migration.Name, ".up.sql")+".md")
		if body, err := os.ReadFile(doc); err == nil {
			r.rollbackCapture(filepath.Base(doc), body)
			r.note("selected supplemental procedure %s:\n%s", filepath.Base(doc), body)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		block := blocks[migration.Version]
		if block == "" {
			continue
		}
		if omitStepRuns && strings.HasSuffix(migration.Name, "_step_runs.up.sql") {
			r.note("control omit-step-runs: omitted only printed group %s", migration.Name)
			continue
		}
		before := r.rollbackRows(stepRecordsStartRows)
		columns := r.rollbackRows(stepRecordsStartColumns)
		outbox := r.rollbackRows(stepRecordsOutboxRows)
		var savedIssues, savedTasks []string
		const issueRows = `select row_to_json(i)::text from issues i order by key`
		const taskRows = `select row_to_json(t)::text from plan_tasks t order by issue, generation, task`
		if strings.HasSuffix(migration.Name, "_saved_start_pull.up.sql") {
			savedIssues, savedTasks = r.rollbackRows(issueRows), r.rollbackRows(taskRows)
		}
		block = strings.ReplaceAll(block, "<PROJECT>", r.cfg.Project)
		r.rollbackCapture(migration.Name+".way-back.sql", []byte(block+"\n"))
		psql := exec.CommandContext(testwait.Context(t), "psql", completionRollbackPGURL(env), "-X", "-v", "ON_ERROR_STOP=1")
		psql.Dir, psql.Env, psql.Stdin = root, env, strings.NewReader(block)
		out, err := psql.CombinedOutput()
		r.rollbackCapture(migration.Name+".psql.log", out)
		r.note("PGPASSFILE=<private file> psql <isolated database> -X -v ON_ERROR_STOP=1 < %s.way-back.sql:\n%s", migration.Name, out)
		if err != nil {
			t.Fatalf("documented rollback: psql group %d %s failed: %v", i+1, migration.Name, err)
		}
		r.rollbackPreserved(migration, before, columns, outbox)
		if strings.HasSuffix(migration.Name, "_saved_start_pull.up.sql") {
			r.rollbackSavedRows(savedIssues, issueRows, []string{"children_wait_pull_known", "children_wait_pull_repo", "children_wait_pull_number"})
			r.rollbackSavedRows(savedTasks, taskRows, []string{"start_pull_known", "start_pull_repo", "start_pull_number", "start_first"})
		}
		r.rollbackSchema(fmt.Sprintf("after-%02d-%s", i+1, migration.Name))
	}
	r.rollbackSchema("after-way-backs")
	return selected
}

func completionRollbackHeader(sql string) string {
	var header []string
	for line := range strings.SplitSeq(sql, "\n") {
		if !strings.HasPrefix(line, "--") {
			break
		}
		header = append(header, line)
	}
	return strings.Join(header, "\n")
}

func completionRollbackPGURL(env []string) string {
	for _, value := range env {
		if url, found := strings.CutPrefix(value, "COMPLETION_ROLLBACK_PG_URL="); found {
			return url
		}
	}
	return ""
}

func (r *lateCompletionLive) rollbackPSQLEnvironment() []string {
	r.t.Helper()
	pool := r.st.Pool().Config().ConnConfig
	plain, err := testdb.DatabaseURL(r.cfg.PostgresDSN, pool.Database)
	if err != nil {
		r.t.Fatal("documented rollback: cannot make the private psql connection")
	}
	parsed, err := url.Parse(plain)
	if err != nil {
		r.t.Fatal("documented rollback: cannot read the private psql URL")
	}
	parsed.User = url.User(pool.User)
	var pairs []string
	for _, pair := range strings.Split(parsed.RawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		key, err = url.PathUnescape(key)
		if err != nil {
			r.t.Fatal("documented rollback: cannot read a private psql parameter")
		}
		if key != "password" && key != "passfile" && pair != "" {
			pairs = append(pairs, pair)
		}
	}
	parsed.RawQuery = strings.Join(pairs, "&")
	work := r.t.TempDir()
	passfile := filepath.Join(work, "pgpass")
	escape := func(value string) string {
		if strings.ContainsAny(value, "\r\n") {
			r.t.Fatal("documented rollback: a credential cannot be represented in pgpass")
		}
		return strings.NewReplacer("\\", "\\\\", ":", "\\:").Replace(value)
	}
	body := strings.Join([]string{escape(pool.Host), strconv.Itoa(int(pool.Port)), escape(pool.Database), escape(pool.User), escape(pool.Password)}, ":") + "\n"
	if err := os.WriteFile(passfile, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	env := slices.DeleteFunc(fixtureenv.Isolated(work), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(key, "PG")
	})
	return append(env, "PGPASSFILE="+passfile,
		"COMPLETION_ROLLBACK_PGPASS="+passfile, "COMPLETION_ROLLBACK_PG_URL="+parsed.String())
}

func (r *lateCompletionLive) rollbackPreserved(migration migrations.Migration, before, columns, outbox []string) {
	r.t.Helper()
	afterColumns := r.rollbackRows(stepRecordsStartColumns)
	after := r.rollbackRows(stepRecordsStartRows)
	want := stepStartRows(r.t, before)
	wantColumns := slices.Clone(columns)
	var dropped []string
	switch {
	case strings.HasSuffix(migration.Name, "_saved_start_pull.up.sql"):
		dropped = []string{"given_pull_known", "given_pull_repo", "given_pull_number"}
	case strings.HasSuffix(migration.Name, "_step_run_waits.up.sql"):
		dropped = []string{"declared_wait"}
	case strings.HasSuffix(migration.Name, "_step_commits.up.sql"):
		dropped = []string{"start_commit", "end_commit"}
	case strings.HasSuffix(migration.Name, "_step_runs.up.sql"):
		dropped = []string{"generation", "entry", "entry_task", "given_task", "entry_from", "entry_moved_back",
			"plan_artifact", "plan_version", "branch", "pr_repo", "pr_number", "role", "claim"}
		wantColumns = append(wantColumns, "agent", "sign_off_generation", "sign_off_unproved", "sign_off_placeholder")
		latest := make([]map[string]any, 0, len(want))
		for _, row := range want {
			starts, err := row["starts"].(json.Number).Int64()
			if err != nil {
				r.t.Fatal(err)
			}
			if slices.ContainsFunc(want, func(later map[string]any) bool {
				count, _ := later["starts"].(json.Number).Int64()
				return row["issue"] == later["issue"] && row["task"] == later["task"] && row["kind"] == later["kind"] &&
					row["place"] == later["place"] && count > starts
			}) {
				continue
			}
			row["agent"] = row["claim"]
			row["sign_off_generation"], row["sign_off_unproved"], row["sign_off_placeholder"] = nil, nil, false
			latest = append(latest, row)
		}
		if os.Getenv("LEGION_E2E_TWO_TREE_MODE") == "rollback" && (len(latest) == 0 || len(latest) >= len(want)) {
			r.t.Fatal("step-run-preservation: setup must contain earlier runs that the documented latest-run fold removes")
		}
		want = latest
	}
	wantColumns = slices.DeleteFunc(wantColumns, func(column string) bool { return slices.Contains(dropped, column) })
	slices.Sort(wantColumns)
	if !slices.Equal(afterColumns, wantColumns) {
		r.t.Fatalf("step-run-preservation: %s columns %v, want only its documented conversion %v", migration.Name, afterColumns, wantColumns)
	}
	for _, row := range want {
		for _, key := range dropped {
			delete(row, key)
		}
		if strings.HasSuffix(migration.Name, "_step_commits.up.sql") {
			if kept, ok := row["record"].(map[string]any); ok {
				delete(kept, "startCommit")
				delete(kept, "endCommit")
			}
		}
	}
	if !reflect.DeepEqual(stepStartRows(r.t, after), want) {
		r.t.Fatalf("step-run-preservation: %s changed more than its documented dropped columns/latest-run fold:\nwant %+v\nafter %s", migration.Name, want, strings.Join(after, "\n"))
	}
	wantOutbox := stepStartRows(r.t, outbox)
	wantOutbox = slices.DeleteFunc(wantOutbox, func(row map[string]any) bool {
		payload, _ := row["payload"].(map[string]any)
		switch {
		case strings.HasSuffix(migration.Name, "_outbox_project.up.sql"):
			delete(row, "project")
		case strings.HasSuffix(migration.Name, "_step_runs.up.sql"):
			return row["kind"] == "task_pull_requests_close" || row["kind"] == "task_copy_remove"
		case strings.HasSuffix(migration.Name, "_task_attestations.up.sql"):
			_, computed := payload["readAttestations"]
			return row["kind"] == "task_branch" && computed
		case strings.HasSuffix(migration.Name, "_join_wait.up.sql"):
			if row["kind"] == "task_branch" {
				delete(payload, "attempt")
			}
			return row["kind"] == "notice" && payload["kind"] == "task-join-failed"
		case strings.HasSuffix(migration.Name, "_step_run_waits.up.sql"):
			if row["kind"] == "supervise" {
				if payload["wakeKind"] == "wait_time" {
					payload["wakeKind"] = "backstop"
					delete(payload, "wakeDetail")
				}
				delete(payload, "waitId")
			}
			return row["kind"] == "wait_due"
		case strings.HasSuffix(migration.Name, "_launch_profile.up.sql"):
			if row["kind"] == "step_record" {
				delete(payload, "profile")
			}
		case strings.HasSuffix(migration.Name, "_step_commits.up.sql"):
			if row["kind"] == "step_record" {
				delete(payload, "startCommit")
				delete(payload, "endCommit")
			}
		}
		return false
	})
	afterOutbox := r.rollbackRows(stepRecordsOutboxRows)
	if !reflect.DeepEqual(stepStartRows(r.t, afterOutbox), wantOutbox) {
		r.t.Fatalf("outbox-preservation: %s changed queued rows beyond its documented conversion:\nwant %+v\nafter %q", migration.Name, wantOutbox, afterOutbox)
	}
	r.rollbackCapture(migration.Name+".starts-before.jsonl", []byte(strings.Join(before, "\n")+"\n"))
	r.rollbackCapture(migration.Name+".starts-after.jsonl", []byte(strings.Join(after, "\n")+"\n"))
	r.rollbackCapture(migration.Name+".outbox-before.jsonl", []byte(strings.Join(outbox, "\n")+"\n"))
	r.rollbackCapture(migration.Name+".outbox-after.jsonl", []byte(strings.Join(afterOutbox, "\n")+"\n"))
}

func (r *lateCompletionLive) rollbackSavedRows(before []string, query string, dropped []string) {
	r.t.Helper()
	want := stepStartRows(r.t, before)
	for _, row := range want {
		for _, column := range dropped {
			if _, present := row[column]; !present {
				r.t.Fatalf("saved-selection-preservation: source row lacks %s", column)
			}
			delete(row, column)
		}
	}
	after := r.rollbackRows(query)
	if !reflect.DeepEqual(stepStartRows(r.t, after), want) {
		r.t.Fatalf("saved-selection-preservation: rows changed beyond discarded metadata %v:\nwant %+v\nafter %q", dropped, want, after)
	}
}

func (r *lateCompletionLive) rollbackReappliedStarts(support []string) {
	r.t.Helper()
	before, after := stepStartRows(r.t, support), stepStartRows(r.t, r.rollbackRows(stepRecordsStartRows))
	for _, row := range before {
		at := slices.IndexFunc(after, func(candidate map[string]any) bool {
			return row["issue"] == candidate["issue"] && row["task"] == candidate["task"] && row["kind"] == candidate["kind"] &&
				row["place"] == candidate["place"] && row["starts"] == candidate["starts"]
		})
		if at < 0 {
			r.t.Fatalf("roll-forward-preservation: retained support row disappeared: %+v", row)
		}
		for _, key := range []string{"started_at", "run", "record", "start_commit", "end_commit"} {
			if value, present := row[key]; present && !reflect.DeepEqual(after[at][key], value) {
				r.t.Fatalf("roll-forward-preservation: %s changed for retained run %+v: %v -> %v", key, row, value, after[at][key])
			}
		}
		if after[at]["claim"] != row["agent"] {
			r.t.Fatalf("roll-forward-preservation: run claim %v differs from support agent %v", after[at]["claim"], row["agent"])
		}
	}
}
