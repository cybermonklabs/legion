//go:build e2e && linux

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Not parallel: the installed service boots against isolated stores and holds the one project's process boundary.
func TestInstalledJoinedCheckerUpgrade(t *testing.T) {
	if joinedCheckerWorkerMain() {
		return
	}
	a := loadInstalledJoinedBuild(t, "A", installedJoinedACommit, installedJoinedATree)
	b := loadInstalledJoinedBuild(t, "B", os.Getenv("LEGION_TEST_JOINED_UPGRADE_B_COMMIT"), os.Getenv("LEGION_TEST_JOINED_UPGRADE_B_TREE"))
	if len(b.entries) <= len(a.entries) || !slices.Equal(b.entries[:len(a.entries)], a.entries) {
		t.Fatal("candidate daemon API order does not extend A's exact entry prefix")
	}
	startInstalledJoinedPostgres(t)
	workerRoot := stageInstalledJoinedWorker(t)
	listener := os.Getenv(statesListenerBinEnv)
	if listener == "" {
		listener = testbuild.EnvoyBinary(t, "./cmd/listener")
	} else if !filepath.IsAbs(listener) {
		listener = filepath.Join(os.Getenv("TEST_SRCDIR"), listener)
	}
	for _, row := range []struct {
		name        string
		daemonFirst bool
		reportLate  bool
		finish      bool
		rollback    bool
		invalid     string
	}{
		{name: "report_before_retirement_dispatch_first", finish: true},
		{name: "report_after_retirement_daemon_first", daemonFirst: true, reportLate: true},
		{name: "paused_rollback", rollback: true},
		{name: "moved_pull", invalid: "moved"},
		{name: "closed_unmerged_pull", invalid: "closed"},
		{name: "unproven_pull", invalid: "unproven"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newInstalledJoinedDispatch(t, a.binary("dispatch"), listener)
			verifyInstalledJoinedDispatch(t, f.board, a)
			cfg := testConfigOn(t, testdb.PlainDatabase(t, "joined_checker_daemon"))
			cfg.Project, cfg.DispatchURL, cfg.EnvoyURL, cfg.NatsURLs = f.project, f.front.URL, f.envoyURL, []string{f.natsURL}
			worker := newJoinedCheckerWorker(t)
			home := shortTempDir(t)
			d := newInstalledJoinedDaemon(t, cfg, f.host, home, f.githubURL, f.githubCA, worker.Path, f.daemonEnv)
			d.sandbox = newInstalledJoinedSandbox(t, f, a, d.installProfile(a).omp, d.home, worker.Path, workerRoot)
			t.Cleanup(d.stop)
			f.admit(d.boot(a))
			first := worker.nextPrompt(t, claim.RoleImplementer)
			second := worker.nextPrompt(t, claim.RoleImplementer)
			for _, p := range []*joinedCheckerPrompt{first, second} {
				revision := f.firstSHA
				if p.Task == "right" {
					revision = f.secondSHA
				} else if p.Task != "left" {
					t.Fatalf("expected two distinct component tasks, observed task %q", p.Task)
				}
				writeInstalledJoinedReport(t, p, f.front.URL, report.Facts{Summary: "Component ready", Commit: revision, Body: "{}"})
				p.endTurn(t)
			}
			if first.Task == second.Task {
				t.Fatalf("same component task %s delivered twice", first.Task)
			}
			joiner := worker.nextPrompt(t, claim.RoleImplementer)
			if joiner.Task != "join" {
				t.Fatalf("expected selected join after both components, got %q", joiner.Task)
			}
			writeInstalledJoinedReport(t, joiner, f.front.URL, report.Facts{Summary: "Components joined", Commit: f.joinSHA, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: f.repository, Number: f.pullNumber}})
			joiner.endTurn(t)
			original := worker.nextPrompt(t, claim.RoleTester)
			if original.Task != "test" || original.Launch != 1 || !slices.Contains([]string{f.firstSHA, f.secondSHA}, original.Head) {
				t.Fatalf("earlier daemon's first checker must stand at a component: %s launch=%d revision=%s", original.Task, original.Launch, original.Head)
			}
			older := readInstalledJoinedAttempt(t, f.daemonClient, f.issue, original.Attempt)
			assertInstalledJoinedOriginal(t, older, original)
			launcher := d.sandbox.launcherIdentity()
			if launcher.commit != a.Commit {
				t.Fatalf("the original launcher runs %s, want writer A %s", launcher.commit, a.Commit)
			}
			t.Logf("original launcher pod=%s uid=%s pid=%d start=%d commit=%s",
				launcher.pod, launcher.uid, launcher.pid, launcher.start, launcher.commit)
			before := d.api.claim(original.ClaimID)
			assertInstalledJoinedClaim(t, before, original)
			f.trace.original(f.issue, original.Attempt, original.SessionID, original.Launch)
			prepared := original.prepareReport(t, f.front.URL, uuid.NewString(), report.Facts{Summary: "Checked the earlier component", Verdict: "pass", Commit: original.Head, Body: "{}"})
			if original.EnrollmentID == "" || original.EnrollmentKey == "" || original.PluginContract != a.contract {
				t.Fatal("the historical checker did not register through its original plugin contract and broker enrollment")
			}
			t.Logf("original checker claim=%s enrollment=%s session=%s pid=%d start=%d workspace=%s commit=%s attempt=%s launch=%d",
				original.ClaimID, original.EnrollmentID, original.SessionID, original.PID, original.StartTime, original.Workspace, original.Head, original.Attempt, original.Launch)

			if row.daemonFirst {
				d.replace(b)
				assertInstalledJoinedLauncher(t, d.sandbox, launcher)
				assertInstalledJoinedClaim(t, d.api.claim(original.ClaimID), original)
				d.olderCLIRead(a, f.issue)
				f.replaceDispatch(b)
			} else {
				f.replaceDispatch(b)
				d.olderCLIRead(a, f.issue)
			}
			earlier := []byte(original.runDispatchCLI(t, d.profiles[a.Commit].dispatch, f.front.URL,
				"api", "--path", "/api/v2/issues/"+f.issue+"/workflow"))
			if !json.Valid(earlier) || !bytes.Contains(earlier, []byte(original.Attempt)) {
				t.Fatalf("earlier plugin CLI did not read its retained checker %s from upgraded Dispatch", original.Attempt)
			}
			t.Logf("earlier plugin CLI read original attempt=%s after Dispatch replacement", original.Attempt)
			assertInstalledJoinedOriginal(t, readInstalledJoinedAttempt(t, f.daemonClient, f.issue, original.Attempt), original)
			assertInstalledJoinedClaim(t, d.api.claim(original.ClaimID), original)
			if row.invalid != "" {
				switch row.invalid {
				case "moved":
					f.movePull()
				case "closed":
					f.closePull()
				case "unproven":
					f.withholdRepositoryProof()
				}
			}
			if row.reportLate {
				f.readAfterRetirement(d, worker, original, prepared)
				return
			}
			reply := prepared.submit(t)
			receipt := requireInstalledJoinedReceipt(t, reply, original, report.Accepted)
			held := readInstalledJoinedAttempt(t, f.daemonClient, f.issue, original.Attempt)
			if held.Report == nil || held.Report.ID != receipt.ID || held.Decision != string(report.TaskWaiting) || held.PassStands {
				t.Fatalf("component report did not wait at its original assignment: %+v", held)
			}
			if row.rollback {
				original.endTurn(t)
				f.checkPausedRollback(d, a, b, original, receipt)
				return
			}
			if !row.daemonFirst {
				d.replace(b)
				assertInstalledJoinedLauncher(t, d.sandbox, launcher)
			}
			assertInstalledJoinedClaim(t, d.api.claim(original.ClaimID), original)
			assertInstalledJoinedOriginal(t, readInstalledJoinedAttempt(t, f.daemonClient, f.issue, original.Attempt), original)
			if row.invalid != "" {
				original.endTurn(t)
				f.checkInvalidPull(d, original, receipt)
				return
			}
			successor := f.idleSuccessor(d, worker, original, false)
			read := prepared.read(t, receipt.ID)
			stored := requireInstalledJoinedReceipt(t, read, original, report.Accepted)
			if stored.ID != receipt.ID {
				t.Fatalf("original receipt readback changed from %s to %s", receipt.ID, stored.ID)
			}
			replay := prepared.replay(t)
			if replay.Status != http.StatusOK || !bytes.Equal(reply.Body, replay.Body) {
				t.Fatalf("original receipt replay did not return the same reply: HTTP %d", replay.Status)
			}
			f.trace.assertSuccessorOrder(t)
			if row.finish {
				writeInstalledJoinedReport(t, successor, f.front.URL, report.Facts{Summary: "Joined revision checked", Verdict: "pass", Commit: f.joinSHA, Body: "{}"})
				successor.endTurn(t)
				f.mergeAndClose()
			}
		})
	}
}

func verifyInstalledJoinedDispatch(t *testing.T, board *scratchDispatch, build installedJoinedBuild) int64 {
	t.Helper()
	pid := board.command.Process.Pid
	verifyInstalledJoinedTree(t, fmt.Sprintf("/proc/%d/exe", pid), build.Tree)
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(board.base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var health struct {
		OK     bool   `json:"ok"`
		Commit string `json:"commit"`
		Schema int64  `json:"schema_version"`
	}
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil || response.StatusCode != http.StatusOK || !health.OK || health.Commit != build.Commit || health.Schema == 0 {
		t.Fatalf("installed Dispatch pid=%d health=%+v HTTP %d (%v), want commit %s", pid, health, response.StatusCode, err, build.Commit)
	}
	t.Logf("Dispatch serving pid=%d commit=%s tree=%s schema=%d", pid, build.Commit, build.Tree, health.Schema)
	return health.Schema
}

func (f *installedJoinedDispatch) replaceDispatch(build installedJoinedBuild) int64 {
	f.t.Helper()
	if !f.board.stop() {
		f.t.Fatal("earlier Dispatch did not stop before replacement")
	}
	f.board.binary = build.binary("dispatch")
	f.board.start()
	return verifyInstalledJoinedDispatch(f.t, f.board, build)
}

func (d *installedJoinedDaemon) olderCLIRead(build installedJoinedBuild, issue string) {
	d.t.Helper()
	cmd := exec.CommandContext(testwait.Context(d.t), build.binary("legion"), "state", "--config", d.path, "--json")
	cmd.Dir, cmd.Env = d.home, fixtureenv.Isolated(d.home)
	out, err := cmd.Output()
	if err != nil || !json.Valid(out) || !bytes.Contains(out, []byte(`"`+issue+`"`)) {
		d.t.Fatalf("earlier installed CLI could not read retained issue %s via daemon %s: %v", issue, d.current.Commit, err)
	}
	d.t.Logf("earlier CLI %s read issue %s through daemon %s", build.Commit, issue, d.current.Commit)
}

func readInstalledJoinedAttempt(t *testing.T, client *dispatch.HTTPClient, issue, attempt string) dispatch.WorkflowAttempt {
	t.Helper()
	view, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatalf("read %s native workflow: %v", issue, err)
	}
	found, ok := taskAttemptOf(view, attempt)
	if !ok || !found.Current {
		t.Fatalf("%s/%s has no current checker attempt", issue, attempt)
	}
	return found
}

func assertInstalledJoinedOriginal(t *testing.T, attempt dispatch.WorkflowAttempt, p *joinedCheckerPrompt) {
	t.Helper()
	if len(attempt.Launches) != 1 || attempt.Launches[0].Number != p.Launch || attempt.Launches[0].Session != p.SessionID ||
		attempt.Launches[0].Retired || attempt.Launches[0].Placement == nil || attempt.Launches[0].Placement.Revision != p.Head ||
		attempt.Launches[0].Placement.PullRequest != 0 {
		t.Fatalf("original component assignment changed or was not read: launches=%+v", attempt.Launches)
	}
}
func assertInstalledJoinedLauncher(t *testing.T, sandbox *installedJoinedSandbox, before installedJoinedSandboxIdentity) {
	t.Helper()
	if after := sandbox.launcherIdentity(); after != before {
		t.Fatalf("daemon replacement changed the installed launcher from %+v to %+v", before, after)
	}
}

func assertInstalledJoinedClaim(t *testing.T, live api.OperatorClaim, original *joinedCheckerPrompt) {
	t.Helper()
	if live.Token != original.ClaimID || live.Session != original.SessionID || live.Generation != original.Generation || live.Locator == nil || live.ProcessGone {
		t.Fatalf("retained checker changed its claim, enrollment, generation or locator: %+v", live)
	}
	if at, alive, err := startTicks(original.PID); err != nil || !alive || at != original.StartTime {
		t.Fatalf("retained checker PID %d start=%d, want %d", original.PID, at, original.StartTime)
	}
	if real, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", original.PID)); err != nil || real != original.Workspace {
		t.Fatalf("retained checker PID %d workspace %q (%v), want %s", original.PID, real, err, original.Workspace)
	}
}

func writeInstalledJoinedReport(t *testing.T, p *joinedCheckerPrompt, address string, facts report.Facts) report.Receipt {
	t.Helper()
	return requireInstalledJoinedReceipt(t, p.prepareReport(t, address, uuid.NewString(), facts).submit(t), p, report.Accepted)
}

func requireInstalledJoinedReceipt(t *testing.T, reply joinedCheckerReportResponse, p *joinedCheckerPrompt, disposition string) report.Receipt {
	t.Helper()
	var receipt report.Receipt
	if err := json.Unmarshal(reply.Body, &receipt); err != nil || reply.Status != http.StatusOK || receipt.ID == "" ||
		!receipt.ForLaunch(p.Issue, p.Attempt, p.Launch, p.SessionID) || receipt.Status != disposition {
		t.Fatalf("report for %s launch %d returned HTTP %d disposition %q: decode %v, request %v", p.Attempt, p.Launch, reply.Status, receipt.Status, err, reply.Err)
	}
	t.Logf("report receipt=%s attempt=%s launch=%d disposition=%s", receipt.ID, receipt.Run, receipt.Launch, receipt.Status)
	return receipt
}

func (f *installedJoinedDispatch) checkSuccessor(original, next *joinedCheckerPrompt) {
	t := f.t
	t.Helper()
	if next.Attempt != original.Attempt || next.Task != original.Task || next.Launch != original.Launch+1 || next.ClaimID != original.ClaimID {
		t.Fatalf("joined checker did not receive exactly one successor: attempt=%s launch=%d claim=%s", next.Attempt, next.Launch, next.ClaimID)
	}
	if next.PID != original.PID || next.StartTime != original.StartTime || next.SessionID != original.SessionID ||
		next.Generation != original.Generation || next.PluginContract != original.PluginContract || next.Workspace != original.Workspace ||
		next.WorkspaceDevice != original.WorkspaceDevice || next.WorkspaceInode != original.WorkspaceInode ||
		next.EnrollmentID != original.EnrollmentID || next.EnrollmentKey != original.EnrollmentKey {
		t.Fatal("joined successor restarted the idle checker or changed its workspace or enrollment")
	}
	live := readInstalledJoinedAttempt(t, f.daemonClient, f.issue, original.Attempt)
	if len(live.Launches) != 2 || !live.Launches[0].Retired || live.Launches[1].Retired || live.Launches[1].Number != next.Launch || live.Launches[1].Session != next.SessionID {
		t.Fatalf("joined checker launch census has a missing or duplicate start: %+v", live.Launches)
	}
	placement := live.Launches[1].Placement
	if placement == nil || placement.Revision != f.joinSHA || placement.PullRequest != f.pullNumber || placement.Repository != f.repository {
		t.Fatalf("successor does not name the captured covering pull: %+v", placement)
	}
	if head := next.checkout(t, f.joinSHA); head != f.joinSHA {
		t.Fatalf("joined checker retained actual checkout %s, want %s", head, f.joinSHA)
	}
	t.Logf("successor pid=%d start=%d workspace=%s session=%s commit=%s attempt=%s launch=%d",
		next.PID, next.StartTime, next.Workspace, next.SessionID, f.joinSHA, next.Attempt, next.Launch)
}

func (f *installedJoinedDispatch) checkInvalidPull(d *installedJoinedDaemon, p *joinedCheckerPrompt, receipt report.Receipt) {
	t := f.t
	t.Helper()
	if !testwait.Holds(25*time.Second, testwait.Poll, func() bool {
		live := d.api.claim(p.ClaimID)
		return live.State == string(supervise.StateIdle) && !live.InTurn
	}) {
		t.Fatal("the earlier checker did not become idle at an invalid joining pull")
	}
	if testwait.Holds(3*time.Second, testwait.Poll, func() bool {
		a := readInstalledJoinedAttempt(t, f.daemonClient, f.issue, p.Attempt)
		return len(a.Launches) != 1 || a.Launches[0].Retired || a.PassStands || a.Report == nil || a.Report.ID != receipt.ID
	}) {
		t.Fatal("invalid joining pull changed the waiting receipt, gave current credit or started a successor")
	}
	assertInstalledJoinedClaim(t, d.api.claim(p.ClaimID), p)
	t.Logf("invalid joining pull preserved waiting receipt=%s for attempt=%s launch=%d", receipt.ID, p.Attempt, p.Launch)
}

func (f *installedJoinedDispatch) idleSuccessor(d *installedJoinedDaemon, worker *joinedCheckerWorker, original *joinedCheckerPrompt, retireBeforeReport bool) *joinedCheckerPrompt {
	t := f.t
	t.Helper()
	readback := f.trace.intercept(t, installedJoinedGate{method: http.MethodGet, path: "/api/v2/issues/" + f.issue + "/workflow", retired: true})
	if retireBeforeReport {
		retired, err := f.daemonThroughFront.RetireReportLaunch(t.Context(), f.issue, original.Attempt, original.Launch)
		if err != nil || retired.Receipt != nil || retired.Result != "" {
			t.Fatalf("retire the original assignment before the delayed report: %+v (%v)", retired, err)
		}
	}
	original.endTurn(t)
	testwait.ReceiveWithin(t, 30*time.Second, "the original checker's exact retired readback", "joined checker did not retire its original assignment", readback.arrived)
	retired := readInstalledJoinedAttempt(t, f.daemonClient, f.issue, original.Attempt)
	if len(retired.Launches) != 1 || !retired.Launches[0].Retired || retired.Launches[0].Session != original.SessionID {
		t.Fatalf("successor started before exact retired readback: Dispatch launches %+v", retired.Launches)
	}
	assertInstalledJoinedReservationHeld(t, d.cfg.PostgresDSN, original)
	assertInstalledJoinedClaim(t, d.api.claim(original.ClaimID), original)
	readback.unblock()
	successor := worker.nextPrompt(t, claim.RoleTester)
	f.checkSuccessor(original, successor)
	if worker.extraPromptFor(original.Attempt, 0, 2*time.Second) {
		t.Fatal("joined checker received a duplicate start")
	}
	return successor
}

func (f *installedJoinedDispatch) readAfterRetirement(d *installedJoinedDaemon, worker *joinedCheckerWorker, original *joinedCheckerPrompt, prepared *joinedCheckerReport) {
	t := f.t
	t.Helper()
	successor := f.idleSuccessor(d, worker, original, true)
	path := "/api/v2/issues/" + f.issue + "/runs/" + original.Attempt + "/reports"
	dropped := f.trace.intercept(t, installedJoinedGate{method: http.MethodPut, path: path, drop: true})
	dropped.unblock()
	lost := prepared.submit(t)
	testwait.Receive(t, "the committed historical report reply to be dropped", dropped.arrived)
	if lost.Status == http.StatusOK {
		t.Fatal("late report writer received the reply the transport had to drop")
	}
	reply := prepared.replay(t)
	receipt := requireInstalledJoinedReceipt(t, reply, original, report.Historical)
	stored := requireInstalledJoinedReceipt(t, prepared.read(t, receipt.ID), original, report.Historical)
	if stored.ID != receipt.ID {
		t.Fatalf("historical receipt readback changed from %s to %s", receipt.ID, stored.ID)
	}
	replay := prepared.replay(t)
	if replay.Status != http.StatusOK || !bytes.Equal(reply.Body, replay.Body) {
		t.Fatal("the historical report did not return its original durable reply")
	}
	recovered := readInstalledJoinedAttempt(t, f.daemonClient, f.issue, original.Attempt)
	if recovered.PassStands || recovered.Report != nil && recovered.Report.ID == receipt.ID || len(recovered.Launches) != 2 {
		t.Fatalf("retired report gave current credit or caused another start: %+v", recovered)
	}
	f.trace.assertSuccessorOrder(t)
	successor.endTurn(t)
}

func assertInstalledJoinedReservationHeld(t *testing.T, dsn string, original *joinedCheckerPrompt) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var count int
	var ended bool
	err = conn.QueryRow(t.Context(), `select count(*), coalesce(bool_or(ended_at is not null), false)
		from task_agent_launches where issue = $1 and attempt = $2::uuid`, original.Issue, original.Attempt).
		Scan(&count, &ended)
	if err != nil || count != 1 || ended {
		t.Fatalf("successor started before exact retired readback: local reservations=%d previous-ended=%t (%v)", count, ended, err)
	}
}

func installedJoinedSchema(t *testing.T, dsn string, dispatchSchema bool) []int64 {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	query := "select version from schema_version order by version"
	if dispatchSchema {
		query = "select version from schema_migrations order by version"
	}
	rows, err := conn.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(versions) == 0 {
		t.Fatalf("read installed migration ledger (%d versions): %v", len(versions), err)
	}
	return versions
}

func (f *installedJoinedDispatch) checkPausedRollback(d *installedJoinedDaemon, a, b installedJoinedBuild, p *joinedCheckerPrompt, receipt report.Receipt) {
	t := f.t
	t.Helper()
	beforeDaemon := installedJoinedSchema(t, d.cfg.PostgresDSN, false)
	launcher := d.sandbox.launcherIdentity()
	status, body := d.api.request(http.MethodPost, "/legion/v1/operator/project/pause", map[string]string{"reason": "the synthetic rollout is paused"}, true)
	if status != http.StatusOK {
		t.Fatalf("pause the rollback copy via its operator route: HTTP %d %s", status, body)
	}
	d.replace(b)
	assertInstalledJoinedLauncher(t, d.sandbox, launcher)
	laterDaemon := installedJoinedSchema(t, d.cfg.PostgresDSN, false)
	laterDispatch := installedJoinedSchema(t, f.board.database, true)
	added := []int64{20270101105141, 20270101200110, 20270101205600, 20270101210706, 20270101215500, 20270101215501, 20270101215502}
	var got []int64
	for _, version := range laterDaemon {
		if !slices.Contains(beforeDaemon, version) {
			got = append(got, version)
		}
	}
	if !slices.Equal(got, added) {
		t.Fatalf("unexpected daemon migration additions: got %v, want %v", got, added)
	}
	before := d.api.claim(p.ClaimID)
	d.replace(a)
	assertInstalledJoinedLauncher(t, d.sandbox, launcher)
	reported := f.replaceDispatch(a)
	if reported == 0 || reported != laterDispatch[len(laterDispatch)-1] ||
		!slices.Equal(laterDaemon, installedJoinedSchema(t, d.cfg.PostgresDSN, false)) ||
		!slices.Equal(laterDispatch, installedJoinedSchema(t, f.board.database, true)) {
		t.Fatal("pausing and rolling back the binaries changed the later database schema")
	}
	after := d.api.claim(p.ClaimID)
	attempt := readInstalledJoinedAttempt(t, f.daemonClient, f.issue, p.Attempt)
	if before.Generation != after.Generation || before.Session != after.Session || before.Token != after.Token ||
		!reflect.DeepEqual(before.Locator, after.Locator) || len(attempt.Launches) != 1 || attempt.Report == nil || attempt.Report.ID != receipt.ID {
		t.Fatal("rollback changed the retained checker claim, assignment or receipt")
	}
	d.olderCLIRead(a, f.issue)
	t.Logf("paused rollback served original checker=%s attempt=%s receipt=%s on later schema=%d", p.ClaimID, p.Attempt, receipt.ID, reported)
}
