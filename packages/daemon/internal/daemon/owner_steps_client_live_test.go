//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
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
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestOwnerStepsClientLive drives the Legion client through two paths. The current path is this
// checkout's client, run by scripts/e2e/owner-client.ts: it registers task-form plans, reports
// typed tasks to Dispatch under the worker's own session credential, and cancels a task by
// registering a plan version with a `cancellations` entry. The historical path is the pinned
// client of dispatch_owner_source (MODULE.bazel), run by that tree's own driver: it reads state
// and registers at its own contract, and this test calls no task stop through it.
type ownerStepsClientLive struct {
	*tasksRig
	reads       *dispatch.HTTPClient
	root        string
	bun         string
	oldTree     string
	oldContract int
	home        string
	fixture     fixturegit.Runner
	workspaces  map[string]string
	heads       map[string]string
	copies      map[string]copyStorage
}

type copyStorage struct {
	git, jj os.FileInfo
}

var clientHosts = []string{"omp", "claude"}

// issuePlacement is the revision Dispatch names for implementer a, which works in its issue's own
// workspace and reads no input: none (taskLaunchPlacement names a revision for the issue workspace
// only from a pull request or an attested input).
const issuePlacement = ""

const clientCancelReason = "The tester's check moved to another issue. Keep the implementer's report."

const checksDecideNotice = "Dispatch did not use your verdict; the recorded checks decide."

// clientPlanOf is the task-form plan of an issue: implementer a, and tester t, which needs a and
// attests to it.
func clientPlanOf(issue string, pull int) string {
	a := "dispatch://" + issue + "/artifact/plan-md#b-a"
	tested := ""
	if pull > 0 {
		tested = fmt.Sprintf(` pull_request="https://github.com/%s/pull/%d"`, liveRepo, pull)
	}
	return `:::plan_task{#a role="implementer" merges="false"}
Make the change the issue asks for.
:::

:::plan_task{#t role="tester" needs="` + a + `" attests="` + a + `"` + tested + `}
Test a's change at its reported head.
:::
`
}

// clientLonePlan is a plan of implementer a alone: the hosts' issues run it, and version 2 of the
// cancelled issue's plan keeps a's block of clientPlanOf and drops t's.
const clientLonePlan = `:::plan_task{#a role="implementer" merges="false"}
Make the change the issue asks for.
:::
`

// ownerStepsClientPartEnv names the part of the proof one run makes: planned, cancelled, the hosts
// part of each of clientHosts (hostsPart), or older (OWNER_STEPS_CLIENT_PARTS in
// scripts/e2e/lib/proofs.bzl). Unset or empty, a run makes every part. Each part boots its own
// daemon and Dispatch, so each fits the small test's deadline, also on a loaded machine: each host
// has a part of its own for that.
const ownerStepsClientPartEnv = "OWNER_STEPS_CLIENT_PART"

// ownerStepsClientDeclaredEnv holds the parts Bazel declares, one target each (proofs.bzl). The
// test refuses a list other than its own, so no part, and no host's checks, goes without a target.
const ownerStepsClientDeclaredEnv = "OWNER_STEPS_CLIENT_DECLARED_PARTS"

// ownerStepsClientParts is every part: each part's name picks its checks below, and the hosts
// parts come from clientHosts, so each host has its part and each hosts part has its host.
var ownerStepsClientParts = slices.Concat([]string{"planned", "cancelled"}, hostsParts(), []string{"older"})

// hostsPart is the part that makes host's checks.
func hostsPart(host string) string { return "hosts-" + host }

// hostsParts is the hosts part of each of clientHosts, in its order.
func hostsParts() []string {
	parts := make([]string, 0, len(clientHosts))
	for _, host := range clientHosts {
		parts = append(parts, hostsPart(host))
	}
	return parts
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestOwnerStepsClientLive(t *testing.T) {
	declared, isDeclared := os.LookupEnv(ownerStepsClientDeclaredEnv)
	if isDeclared && !slices.Equal(strings.Fields(declared), ownerStepsClientParts) {
		t.Fatalf("the parts %q that Bazel declares (%s, from OWNER_STEPS_CLIENT_PARTS in scripts/e2e/lib/proofs.bzl) are not this test's parts %v: make the two lists the same",
			declared, ownerStepsClientDeclaredEnv, ownerStepsClientParts)
	}
	if isDeclared {
		// Under Bazel each part clones the daemon's template from its server's snapshot and migrates
		// none: it needs that time on a loaded machine.
		testpg.RequireBazelSnapshot(t)
	}
	part := os.Getenv(ownerStepsClientPartEnv)
	if part != "" && !slices.Contains(ownerStepsClientParts, part) {
		t.Fatalf("%s is %q; the parts are %v", ownerStepsClientPartEnv, part, ownerStepsClientParts)
	}
	runs := func(name string) bool { return part == "" || part == name }
	// Each part seeds only the one issue its checks use.
	first, issues := map[string]int{}, 0
	for _, name := range ownerStepsClientParts {
		if runs(name) {
			first[name] = issues
			issues++
		}
	}
	if deadline, ok := t.Deadline(); ok {
		diagNote("test begins; t.Deadline in %s", time.Until(deadline).Round(time.Millisecond))
	}
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/owner-steps-client.sh")
	diagNote("newLiveProof done")
	l := newOwnerStepsClientLive(t, proof, issues, runs("planned"))
	diagNote("newOwnerStepsClientLive done")
	if deadline, ok := testwait.Context(t).Deadline(); ok {
		diagNote("testwait.Context ends in %s", time.Until(deadline).Round(time.Millisecond))
	}
	key := func(name string) string { return l.issues[first[name]].key }
	keys := make([]string, 0, len(l.issues))
	for _, issue := range l.issues {
		keys = append(keys, issue.key)
	}
	l.note("Dispatch %s, project %s, issues %v for the part %q (every part when empty) of %v (Bazel declares %q), hosts %v; daemon at %s (contract %d); current client of %s",
		l.dispatch.base, l.cfg.Project, keys, part, ownerStepsClientParts, declared, clientHosts, l.d.base, api.DaemonAPIVersion(), l.root)
	if runs("planned") {
		l.plannedChecks(key("planned"))
	}
	if runs("cancelled") {
		l.cancelledChecks(key("cancelled"))
	}
	for _, host := range clientHosts {
		if runs(hostsPart(host)) {
			l.hostChecks(host, key(hostsPart(host)))
		}
	}
	if runs("older") {
		l.check("older-client-tree", l.olderClient)
		l.check("older-client-reads", func() { l.olderReads(key("older")) })
	}
}

// plannedChecks registers the task-form plan of planned through the current client, reads it as
// its task owner, refuses a report and a registration from the wrong owner, reports a's task and
// returns a to its session from the tester's failure.
func (l *ownerStepsClientLive) plannedChecks(planned string) {
	t := l.t
	var plan string
	var pull int
	l.check("control-client-plan-version-absent", func() {
		l.on(planned)
		pull = l.testerPull(planned)
		plan = l.document("plan.md", clientPlanOf(planned, pull))
		outcome := l.client(l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": planned, "artifactId": plan, "version": 2}, clientCall{})
		l.note("register_plan of version 2, which Dispatch does not hold, with the architect's grant: %s", outcome)
		if err := refused(outcome, http.StatusConflict, "VERSION_NOT_IN_DISPATCH"); err != nil || !strings.Contains(outcome.Message, "at version 1, not 2") {
			t.Fatalf("register_plan of version 2 before Dispatch holds it %s (%v), want 409 VERSION_NOT_IN_DISPATCH naming Dispatch's version 1", outcome, err)
		}
		if err := planTaken(outcome, 1, "a", "t"); err == nil {
			t.Fatalf("control: the check of register_plan passed on %s", outcome)
		} else {
			l.note("control: the check fails: %v", err)
		}
	})
	var registered clientOutcome
	l.check("client-register-plan", func() {
		registered = l.client(l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": planned, "artifactId": plan, "version": 1}, clientCall{})
		if err := planTaken(registered, 1, "a", "t"); err != nil {
			t.Fatal(err)
		}
		approveTypedPlan(l.tasksRig)
		l.note("planRegister of the task-form plan with the architect's grant (mintClaimGrant), version 1: %s", registered)
	})

	var implementer attestationTask
	l.check("client-task-owner-reads", func() {
		implementer = l.take("a", claim.RoleImplementer, issuePlacement, 0)
		view := readTypedPlan(t, l.reads, planned)
		if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != plan || view.Plan.Version == nil || *view.Plan.Version != 1 {
			t.Fatalf("Dispatch selects %+v for %s, want version 1 of %s", view.Plan, planned, plan)
		}
		if tester := typedPlanSlot(t, view, "t"); tester.Ready || tester.LaunchReady || tester.Attempt != "" {
			t.Fatalf("t is ready or started before a reported: %+v", tester)
		}
		state := l.client(implementer.worker, "state", map[string]any{"issue": planned, "project": l.cfg.Project}, clientCall{})
		var read struct {
			Issue json.RawMessage `json:"issue"`
		}
		if !state.OK || json.Unmarshal(state.Answer, &read) != nil || len(read.Issue) == 0 || string(read.Issue) == "null" {
			t.Fatalf("the implementer's state read through the current client %s, want the issue %s", state, planned)
		}
		var named struct {
			Workers map[string]struct {
				Claim struct {
					Session string `json:"session"`
				} `json:"claim"`
			} `json:"workers"`
		}
		if err := json.Unmarshal(read.Issue, &named); err != nil || named.Workers["implementer"].Claim.Session != implementer.worker.session {
			t.Fatalf("the implementer's state read names the implementer session %+v (%v), want %s", named.Workers, err, implementer.worker.session)
		}
		// Control: the daemon refuses a state read that presents no claim credential, so the read
		// above was served on the credential the client itself sent.
		status, body := l.d.request(http.MethodGet, "/legion/v1/state", nil, false)
		if status != http.StatusForbidden {
			t.Fatalf("control: the daemon answered a state read with no claim credential HTTP %d %s, want 403", status, body)
		}
		l.note("after registration, Dispatch launched a's attempt %s (launch %d) to the implementer's own session %s in claim %s, holds t unstarted, and the implementer's own state read through the current client answered %s; control: a state read with no claim credential answered HTTP %d",
			implementer.start.Run, implementer.start.Launch, implementer.worker.session, implementer.worker.token, state, status)
	})

	l.check("control-client-wrong-owner-refused", func() {
		register := l.client(implementer.worker, "register_plan", map[string]any{"issue": planned, "artifactId": plan, "version": 1}, clientCall{})
		if err := refused(register, http.StatusForbidden, "ARCHITECT_REQUIRED"); err != nil {
			t.Fatalf("register_plan with the implementer's grant: %v", err)
		}
		if err := refused(registered, http.StatusForbidden, "ARCHITECT_REQUIRED"); err == nil {
			t.Fatalf("control: the check of ARCHITECT_REQUIRED passed on the architect's own register_plan, %s", registered)
		}
		stranger := "owner-client-stranger-" + planned
		outcome := l.client(implementer.worker, "handoff_complete", l.completion(implementer, "implemented", "", l.reportOf(planned, "implement")),
			clientCall{session: stranger, state: filepath.Join(l.home, "stranger-state")})
		if err := clientRefusedBy(outcome, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"); err != nil {
			t.Fatalf("a's report under the credential of session %s: %v", stranger, err)
		}
		if attempt := attestationAttempt(t, readTypedPlan(t, l.reads, planned), implementer.start.Run); attempt.Report != nil {
			t.Fatalf("the refused report of another session was recorded: %+v", attempt.Report)
		}
		l.note("after registration, register_plan with the implementer's grant %s; a's task report through the current client under the credential of session %s %s; a holds no report",
			register, stranger, outcome)
	})

	var aReceipt report.Receipt
	l.check("client-task-report", func() {
		outcome := l.client(implementer.worker, "handoff_complete", l.completion(implementer, "implemented", "", l.reportOf(planned, "implement")), clientCall{})
		aReceipt = l.receiptOf(outcome, implementer, l.heads[planned])
		implementer.worker.endTurn()
		l.note("executePhaseOp handoff_complete with a's task_report through the current client: Dispatch receipt %s of run %s, session %s, commit %s",
			aReceipt.ID, aReceipt.Run, aReceipt.Session, aReceipt.Commit)
	})

	var tester attestationTask
	l.check("control-client-failed-tasks-refused", func() {
		tester = l.take("t", claim.RoleTester, aReceipt.Commit, pull)
		requireAttestationInputs(t, readTypedPlan(t, l.reads, planned), tester.start.Run, []dispatch.WorkflowInput{{Attempt: implementer.start.Run, Attests: true}})
		outcome := l.client(tester.worker, "handoff_complete", l.completion(tester, "a criterion fails", "fail", l.reportOf(planned, "test"), "t"), clientCall{})
		if err := clientRefusedBy(outcome, http.StatusBadRequest, "RUN_REPORT_INPUT"); err != nil || !strings.Contains(outcome.Message, "must name the attested tasks it failed") {
			t.Fatalf("the tester's fail naming its own task t: %v (%s)", err, outcome)
		}
		view := readTypedPlan(t, l.reads, planned)
		if attempt := attestationAttempt(t, view, tester.start.Run); attempt.Report != nil {
			t.Fatalf("the refused failure was recorded: %+v", attempt)
		}
		requireAttestationResult(t, view, "a", aReceipt)
		l.note("control: the tester's handoff_complete {verdict fail, failed_tasks [t]} %s; a's report %s still stands", outcome, aReceipt.ID)
	})

	var failed report.Receipt
	l.check("client-return-to", func() {
		failure := l.client(tester.worker, "handoff_complete", l.completion(tester, "a criterion fails", "fail", l.reportOf(planned, "test"), "a"), clientCall{})
		failed = l.receiptOf(failure, tester, aReceipt.Commit)
		// The uncancelled tester's failure is Dispatch's accepted result, not historical evidence.
		// The cancelled part requires historical for a cancelled task's late report; this check
		// fails if Dispatch marks every tester report historical while it still records results.
		if failed.Status != report.Accepted {
			t.Fatalf("Dispatch answered the uncancelled tester's failure with status %q, want %s: %+v", failed.Status, report.Accepted, failed)
		}
		if failed.Notice != checksDecideNotice {
			t.Fatalf("Dispatch answered the tester's failure with the notice %q, want %q", failed.Notice, checksDecideNotice)
		}
		tester.worker.endTurn()
		waiting := readTypedPlan(t, l.reads, planned)
		if checked, at := attestationAttempt(t, waiting, tester.start.Run), typedPlanSlot(t, waiting, "a").Attempt; checked.Decision != "waiting" || at != implementer.start.Run {
			t.Fatalf("control: before a check failed, the tester's failure decided %q and a is at %s, want waiting with a at %s", checked.Decision, at, implementer.start.Run)
		}
		result := recordAttestationCheck(l.tasksRig, aReceipt.Commit, "fail")
		checks := awaitAttestationCheck(l.tasksRig, l.reads, aReceipt.Commit, "no", "fail")
		var returned dispatch.WorkflowSnapshot
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the failed check to return a", func() bool {
			returned = readTypedPlan(t, l.reads, planned)
			return typedPlanSlot(t, returned, "a").Attempt != implementer.start.Run
		})
		if checked := attestationAttempt(t, returned, tester.start.Run); checked.Decision != "fail" || checked.CheckSerial != checks.Serial {
			t.Fatalf("the tester's failure decided %q at check serial %d, want fail at the failed check's serial %d", checked.Decision, checked.CheckSerial, checks.Serial)
		}
		repair := attestationAttempt(t, returned, typedPlanSlot(t, returned, "a").Attempt)
		if repair.Previous != implementer.start.Run || !slices.Contains(repair.Findings, failed.ID) {
			t.Fatalf("a's new attempt %+v lacks its previous attempt %s or the tester's finding %s", repair, implementer.start.Run, failed.ID)
		}
		fixer := l.take("a", claim.RoleImplementer, issuePlacement, 0)
		if fixer.start.Run != repair.ID || fixer.worker.session != implementer.worker.session || !strings.Contains(fixer.message, "a criterion fails") {
			t.Fatalf("a did not return to its own session with the finding: first %+v, again %+v, prompt %q", implementer.start, fixer.start, fixer.message)
		}
		l.note("the tester's handoff_complete {verdict fail, failed_tasks [a]} through the current client: receipt %s, status %s, notice %q; control: it waited and a stayed at %s until check %s failed at %s (result %s, serial %d); then a's attempt %s follows %s with that finding, and a's session %s took it",
			failed.ID, failed.Status, failed.Notice, implementer.start.Run, attestationCheck, aReceipt.Commit, result, checks.Serial, fixer.start.Run, implementer.start.Run, fixer.worker.session)
	})
}

// cancelledChecks cancels t of cancelled's plan through the current client, keeps t's late report
// as historical, and refuses a registration of a stale version.
func (l *ownerStepsClientLive) cancelledChecks(cancelled string) {
	t := l.t
	var cancelledTester attestationTask
	var cancelledPlan string
	var done report.Receipt
	l.check("control-client-cancel-absent-task", func() {
		l.on(cancelled)
		cancelledPlan = l.document("plan.md", clientPlanOf(cancelled, 0))
		if err := planTaken(l.client(l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": cancelled, "artifactId": cancelledPlan, "version": 1}, clientCall{}), 1, "a", "t"); err != nil {
			t.Fatal(err)
		}
		approveTypedPlan(l.tasksRig)
		a := l.take("a", claim.RoleImplementer, issuePlacement, 0)
		done = l.receiptOf(l.client(a.worker, "handoff_complete", l.completion(a, "implemented", "", l.reportOf(cancelled, "implement")), clientCall{}), a, l.heads[cancelled])
		a.worker.endTurn()
		cancelledTester = l.take("t", claim.RoleTester, done.Commit, 0)
		if v2 := l.upload("plan.md", clientLonePlan, l.live(cancelledPlan).Token); v2.id != cancelledPlan || v2.version != 2 {
			t.Fatalf("upload version 2 of %s: %+v", cancelledPlan, v2)
		}
		absent := l.client(l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": cancelled, "artifactId": cancelledPlan, "version": 2,
			"cancellations": []map[string]string{{"task": "zz", "reason": clientCancelReason}}}, clientCall{})
		if err := planRefused(absent, "cancellations name task zz"); err != nil {
			t.Fatalf("control: version 2 that drops t and cancels the absent task zz: %v", err)
		}
		view := readTypedPlan(t, l.reads, cancelled)
		if slot := typedPlanSlot(t, view, "t"); slot.Cancelled || view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != 1 {
			t.Fatalf("control: the refused version changed the plan of %s: plan %+v, t %+v", cancelled, view.Plan, slot)
		}
		l.note("control: register_plan of version 2 with a cancellation of the absent task zz %s; %s keeps version 1 and t runs", absent, cancelled)
	})
	var cancellation clientOutcome
	l.check("client-cancel-task", func() {
		cancellation = l.client(l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": cancelled, "artifactId": cancelledPlan, "version": 2,
			"cancellations": []map[string]string{{"task": "t", "reason": clientCancelReason}}}, clientCall{})
		if err := planTaken(cancellation, 2, "a"); err != nil {
			t.Fatal(err)
		}
		view := readTypedPlan(t, l.reads, cancelled)
		slot := typedPlanSlot(t, view, "t")
		if !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != clientCancelReason {
			t.Fatalf("Dispatch holds t of %s as %+v, want it cancelled for %q", cancelled, slot, clientCancelReason)
		}
		l.note("planRegister of version 2 with cancellations [{t}] with the architect's grant: %s; Dispatch holds t cancelled for %q", cancellation, *slot.CancelReason)
	})
	// Dispatch keeps a cancelled task's late report as authored evidence (historicalTaskReport in
	// packages/envoy/internal/dispatch/api/issues/task_reports.go): the receipt says historical,
	// Dispatch holds the report as it was sent, the task snapshot reads only accepted and applied
	// reports, and the plan, the cancelled slot and a's standing result do not change.
	l.check("client-cancelled-report-historical", func() {
		body := l.reportOf(cancelled, "test")
		outcome := l.client(cancelledTester.worker, "handoff_complete", l.completion(cancelledTester, "every criterion holds", "pass", body), clientCall{})
		if !outcome.OK {
			t.Fatalf("the cancelled task's report through the current client %s, want Dispatch's historical receipt", outcome)
		}
		var kept report.Receipt
		if err := json.Unmarshal(outcome.Answer, &kept); err != nil || kept.ID == "" {
			t.Fatalf("decode the receipt %s: %v", outcome.Answer, err)
		}
		if !kept.ForLaunch(cancelled, cancelledTester.start.Run, cancelledTester.start.Launch, cancelledTester.worker.session) ||
			kept.Commit != done.Commit || kept.Status != report.Historical {
			t.Fatalf("Dispatch answered the cancelled task's report with %+v, want it kept as %s for %s's launch %d at %s",
				kept, report.Historical, cancelledTester.start.Run, cancelledTester.start.Launch, done.Commit)
		}
		// The answer alone does not show what Dispatch kept: read the receipt back by its ID.
		readBack := func(run, id string) report.Receipt {
			t.Helper()
			stored, err := l.reads.RunReportReceipt(t.Context(), cancelled, run, id)
			if err != nil || stored.ID != id {
				t.Fatalf("read receipt %s of %s run %s back from Dispatch: %+v, %v", id, cancelled, run, stored, err)
			}
			return stored
		}
		asSent := func(stored report.Receipt) error {
			if stored.Status != report.Historical || stored.Body != body || !stored.Facts.SameAs(kept.Facts) {
				return fmt.Errorf("Dispatch holds receipt %s as %+v, want it %s with the report it was sent byte for byte, %q, and the facts it answered, %+v",
					stored.ID, stored, report.Historical, body, kept.Facts)
			}
			return nil
		}
		if err := asSent(readBack(cancelledTester.start.Run, kept.ID)); err != nil {
			t.Fatal(err)
		}
		if asSent(readBack(done.Run, done.ID)) == nil {
			t.Fatalf("control: the read-back check passed on a's receipt %s, which is another report", done.ID)
		}
		view := readTypedPlan(t, l.reads, cancelled)
		slot := typedPlanSlot(t, view, "t")
		if !slot.Cancelled || slot.Attempt != cancelledTester.start.Run || view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != 2 {
			t.Fatalf("the cancelled task's report changed %s: plan %+v, t %+v", cancelled, view.Plan, slot)
		}
		if attempt := attestationAttempt(t, view, cancelledTester.start.Run); attempt.Report != nil || attempt.PassStands {
			t.Fatalf("the cancelled task's historical report stands as its result: %+v", attempt)
		}
		requireAttestationResult(t, view, "a", done)
		if done.Status == report.Historical {
			t.Fatalf("control: the check of the status passed on a's report %+v, whose task was not cancelled", done)
		}
		l.note("the cancelled tester's handoff_complete through the current client: Dispatch receipt %s, status %s, read back by its ID with the report byte for byte; %s keeps version 2 with t cancelled and a's result %s; control: a's report %s, whose task was not cancelled, has status %s and fails the read-back check",
			kept.ID, kept.Status, cancelled, done.ID, done.ID, done.Status)
	})
	l.check("control-client-stale-plan-read", func() {
		stale := l.client(l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": cancelled, "artifactId": cancelledPlan, "version": 1}, clientCall{})
		if err := planRefused(stale, staleVersionReason); err != nil {
			t.Fatalf("register_plan of version 1 after version 2: %v", err)
		}
		view := readTypedPlan(t, l.reads, cancelled)
		if view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != 2 || !typedPlanSlot(t, view, "t").Cancelled {
			t.Fatalf("the stale registration changed the plan of %s: %+v", cancelled, view.Plan)
		}
		if planRefused(cancellation, staleVersionReason) == nil {
			t.Fatalf("control: the stale-read check passed on the version 2 registration that Dispatch took: %s", cancellation)
		}
		l.note("after registration of version 2, register_plan of the stale version 1 %s; Dispatch keeps version 2 with t cancelled", stale)
	})
}

func newOwnerStepsClientLive(t *testing.T, proof liveProof, issues int, identified bool) *ownerStepsClientLive {
	t.Helper()
	diagNote("setup begins")
	root := liveCLICheckout(t)
	diagNote("liveCLICheckout done")
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	r := newTasksPodRig(t, &proof, false)
	diagNote("newTasksPodRig done")
	if identified {
		r.repo.Identify(attestationRepositoryID)
	}
	options := scratchDispatchOptions{root: root, natsURL: proof.cfg.NatsURLs[0], github: r.githubURL, env: createsStaged}
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		options.log = evidenceFile(t, filepath.Join(filepath.Dir(daemonLog), "dispatch.log"))
	}
	board := startScratchDispatchOn(t, options)
	diagNote("startScratchDispatchOn done")
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, issues, config.Project{}, nil)
	diagNote("seededOwnerStepsRig done")
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	l := &ownerStepsClientLive{tasksRig: r, reads: typedPlanDispatchClient(t, r.cfg), root: root, bun: bun, home: home,
		fixture: fixturegit.Isolated(t, home), workspaces: map[string]string{}, heads: map[string]string{}, copies: map[string]copyStorage{}}
	for _, issue := range r.issues {
		branch := claim.IssueBranch(issue.key)
		head := r.repo.Commit(t, branch, map[string]string{"implementation.txt": issue.key + "\n"}, "implement "+issue.key)
		located, err := workspace.Location(home, ghrepo.MustParse(liveRepo), issue.key)
		if err != nil {
			t.Fatal(err)
		}
		dir := located.Dir
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		l.fixture.Run(home, "jj", "git", "clone", "--colocate", r.repo.Dir(), dir)
		l.fixture.Run(dir, "jj", "bookmark", "track", branch+"@origin")
		l.fixture.Run(dir, "jj", "new", branch+"@origin")
		l.workspaces[issue.key], l.heads[issue.key] = dir, head
		l.note("%s's working copy %s stands on %s at %s@origin", issue.key, dir, head, branch)
		diagNote("working copy %s done", issue.key)
	}
	r.boot()
	diagNote("boot done")
	r.registerArchitects()
	diagNote("registerArchitects done")
	// The daemon launches each issue's planner task after it boots. The rig meets each planner
	// before any plan registers: a registered plan takes the planner's launch back, and the rig
	// cannot register a claim it first meets after that, since its launch is gone.
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "each issue's planner task to launch", func() bool {
		r.attach()
		planners := 0
		for _, c := range r.claims {
			if c.role == claim.RolePlanner {
				planners++
			}
		}
		return planners == len(r.issues)
	})
	diagNote("planners launched")
	return l
}

func (l *ownerStepsClientLive) reportOf(issue, word string) string {
	return string(headBody(issue, word, l.heads[issue]))
}

func (l *ownerStepsClientLive) testerPull(issue string) int {
	t := l.t
	t.Helper()
	branch, head := claim.IssueBranch(issue), l.heads[issue]
	_, number := attestationPull(l.tasksRig, branch, head, l.repo.Head(t, "main"))
	verification := l.document("verification.md", `:::check{#`+attestationCheck+` when="before_merge" surface="cli" run="check joined inputs" negative_control="A broken change to a fails the check."}
a's change works at its reported head.
:::
`)
	l.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	l.note("t tests pull #%d of %s at %s, and the approved verification %s names the check %s", number, branch, head, verification, attestationCheck)
	return number
}

// completion is handoff_complete's arguments for a typed task: its identity copied from the
// task's prompt, as the model copies it.
func (l *ownerStepsClientLive) completion(task attestationTask, summary, verdict, body string, failed ...string) map[string]any {
	l.t.Helper()
	identity, err := json.Marshal(task.start)
	if err != nil {
		l.t.Fatal(err)
	}
	args := map[string]any{"summary": summary, "task_report": json.RawMessage(identity)}
	if verdict != "" {
		args["verdict"] = verdict
	}
	if body != "" {
		args["report"] = body
	}
	if len(failed) != 0 {
		args["failed_tasks"] = failed
	}
	return args
}

// take waits for the prompt of task id's launch on the current issue and checks that the worker
// that got it owns the task: the prompt names the slot's current attempt and its launch, Dispatch
// records that launch under the worker's own session with the durable report route, in the
// repository at revision, and the daemon saved the same binding for the worker's claim. Dispatch's
// snapshot serves no launch binding of an issue's own tasks (workflowstore's launchBinding serves
// it only to an outside team's daemon), so the binding is compared with the daemon's saved launch.
func (l *ownerStepsClientLive) take(id string, role claim.Role, revision string, pull int) attestationTask {
	t := l.t
	t.Helper()
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the "+id+" prompt on "+l.key, func() bool {
		l.attach()
		for _, c := range l.claims {
			if c.issue != l.key || c.role != role {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					continue
				}
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.Launch == 0 ||
					identity.BindingID == "" || identity.BindingID != p.DeliveryID {
					t.Fatalf("the %s prompt lacks its launch identity: %+v (%v)", id, p, err)
				}
				view := readTypedPlan(t, l.reads, l.key)
				attempt := attestationAttempt(t, view, identity.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				slot := typedPlanSlot(t, view, id)
				if !attempt.Current || slot.Attempt != identity.Run || attempt.Definition.Role != string(role) {
					t.Fatalf("the %s prompt names another attempt than the slot's current one: %+v, slot %+v", id, attempt, slot)
				}
				var launch *dispatch.WorkflowLaunch
				for i := range attempt.Launches {
					if attempt.Launches[i].Number == identity.Launch {
						launch = &attempt.Launches[i]
					}
				}
				if launch == nil || launch.Retired || launch.Session != c.session || launch.ReportWriteRoute != report.DurableWriteRoute ||
					launch.Placement == nil || launch.Placement.Workspace != "issue" || launch.Placement.PlaceKey != l.key ||
					!strings.EqualFold(launch.Placement.Repository, liveRepo) ||
					launch.Placement.Revision != revision || launch.Placement.PullRequest != pull {
					t.Fatalf("Dispatch's launch %d of %s is not the worker's own in the issue workspace of %s at %s %q, pull %d: %+v, worker session %s",
						identity.Launch, id, l.key, liveRepo, revision, pull, launch, c.session)
				}
				saved, found, err := l.st.LatestTaskLaunch(t.Context(), l.key, slot.Key, identity.Run)
				if err != nil || !found || saved.Launch != identity.Launch || saved.BindingID != identity.BindingID ||
					saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
					t.Fatalf("the daemon did not save the %s launch for the worker's claim %s: %+v (%v)", id, c.token, saved, err)
				}
				task = attestationTask{worker: c, start: identity, saved: saved, placement: *launch.Placement, message: p.Message}
				received = p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := task.worker.begunAt(received); begun {
		task.worker.awaitTurn(received, before)
	} else {
		task.worker.startTurn(received)
	}
	want := ""
	if role == claim.RoleImplementer {
		want = claim.TaskBranch(l.key, id)
	}
	if task.start.Branch != want {
		t.Fatalf("the daemon names %s of %s the branch %q in its report identity, want %q: %q", id, l.key, task.start.Branch, want, task.message)
	}
	if want != "" {
		l.openTaskCopy(task)
	}
	return task
}

func (l *ownerStepsClientLive) openTaskCopy(task attestationTask) {
	t := l.t
	t.Helper()
	branch := task.start.Branch
	got, from, ok := workingCopyStart(task.message)
	if !ok || got != branch || from != task.placement.Revision {
		t.Fatalf("the brief names the task's branch %s with no working-copy command for it from %q: %q", branch, task.placement.Revision, task.message)
	}
	origin, ref := l.repo.Dir(), "refs/heads/"+branch
	start := l.fixture.Run(origin, "git", "for-each-ref", "--format=%(objectname)", ref)
	made := "kept"
	if start == "" {
		start = from
		if start == "" {
			start = l.fixture.Run(origin, "git", "rev-parse", "HEAD")
		}
		l.fixture.Run(origin, "git", "update-ref", ref, start, "")
		made = "made"
	}
	dir, err := workspace.TaskDir(l.workspaces[l.key], branch)
	if err != nil {
		t.Fatal(err)
	}
	opened := "reused"
	switch info, err := os.Lstat(dir); {
	case errors.Is(err, os.ErrNotExist):
		l.fixture.Run(l.home, "jj", "git", "clone", "--colocate", origin, dir)
		l.fixture.Run(dir, "jj", "bookmark", "track", branch+"@origin")
		l.fixture.Run(dir, "jj", "new", branch+"@origin")
		storage, err := storageOf(dir)
		if err != nil {
			t.Fatal(err)
		}
		l.copies[dir] = storage
		opened = "opened"
	case err != nil:
		t.Fatal(err)
	case !info.IsDir():
		t.Fatalf("the copy %s of %s is not a directory: %s", dir, branch, info.Mode())
	default:
		was, known := l.copies[dir]
		storage, err := storageOf(dir)
		if !known || err != nil || !os.SameFile(storage.git, was.git) || !os.SameFile(storage.jj, was.jj) {
			t.Fatalf("the copy %s does not hold the Git and Jujutsu storage an earlier launch opened it with (opened by this test: %t): %v", dir, known, err)
		}
	}
	head := l.heads[l.key]
	if _, err := l.fixture.Try(origin, "git", "merge-base", "--is-ancestor", start, head); err != nil {
		t.Fatalf("the agent's work %s does not descend from %s's head %s on origin, so origin refuses its push: %v", head, branch, start, err)
	}
	if head != start {
		l.fixture.Run(origin, "git", "update-ref", ref, head, start)
		l.fixture.Run(dir, "jj", "git", "fetch")
		l.fixture.Run(dir, "jj", "new", branch+"@origin")
	}
	l.note("the daemon names %s's own branch %s: the working-copy command %s it on origin at %s and %s its copy %s; the agent's work there is %s",
		task.start.Run, branch, made, start, opened, dir, head)
}

func storageOf(dir string) (copyStorage, error) {
	git, gitErr := os.Stat(filepath.Join(dir, ".git"))
	jj, jjErr := os.Stat(filepath.Join(dir, ".jj", "repo"))
	return copyStorage{git: git, jj: jj}, errors.Join(gitErr, jjErr)
}

// receiptOf reads Dispatch's receipt from the client's answer and checks that Dispatch holds it on
// the task's attempt, under the worker's own session, at the commit the report names.
func (l *ownerStepsClientLive) receiptOf(outcome clientOutcome, task attestationTask, commit string) report.Receipt {
	t := l.t
	t.Helper()
	if !outcome.OK {
		t.Fatalf("the task report of %s through the current client %s, want Dispatch's receipt", task.start.Run, outcome)
	}
	var receipt report.Receipt
	if err := json.Unmarshal(outcome.Answer, &receipt); err != nil || receipt.ID == "" {
		t.Fatalf("decode the receipt %s: %v", outcome.Answer, err)
	}
	if !receipt.ForLaunch(task.worker.issue, task.start.Run, task.start.Launch, task.worker.session) || receipt.Commit != commit {
		t.Fatalf("Dispatch's receipt %+v is not for %s's launch %d in session %s at %s", receipt, task.start.Run, task.start.Launch, task.worker.session, commit)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the attempt to hold its report", func() bool {
		attempt := attestationAttempt(t, readTypedPlan(t, l.reads, task.worker.issue), task.start.Run)
		return attempt.Report != nil && attempt.Report.ID == receipt.ID
	})
	return receipt
}

func (l *ownerStepsClientLive) hostChecks(host, issue string) {
	t := l.t
	t.Helper()
	var worker attestationTask
	var body string
	tool := func(input map[string]any) clientOutcome {
		t.Helper()
		input["op"] = "handoff_complete"
		return l.client(worker.worker, "tool", map[string]any{"host": host, "input": input}, clientCall{})
	}
	l.check("control-"+host+"-report-required", func() {
		l.on(issue)
		plan := l.document("plan.md", clientLonePlan)
		if err := planTaken(l.client(l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": issue, "artifactId": plan, "version": 1}, clientCall{}), 1, "a"); err != nil {
			t.Fatal(err)
		}
		approveTypedPlan(l.tasksRig)
		worker = l.take("a", claim.RoleImplementer, issuePlacement, 0)
		body = ownerStepsReport(issue, l.heads[issue], "finished through the "+host+" tool")
		outcome := tool(l.completion(worker, "implemented", "", ""))
		if outcome.OK || !strings.Contains(outcome.Message, "call handoff_complete again with `report`") {
			t.Fatalf("control: the %s tool's handoff_complete of %s with no report %s, want it refused for want of its report", host, issue, outcome)
		}
		if attempt := attestationAttempt(t, readTypedPlan(t, l.reads, issue), worker.start.Run); attempt.Report != nil {
			t.Fatalf("control: a report was recorded on a refused completion: %+v", attempt.Report)
		}
		l.note("control: the %s tool's handoff_complete of %s with no report %s; Dispatch holds no report of a", host, issue, outcome)
	})
	var first report.Receipt
	l.check(host+"-one-call-completion", func() {
		first = l.receiptOf(tool(l.completion(worker, "implemented", "", body)), worker, l.heads[issue])
		attempt := attestationAttempt(t, readTypedPlan(t, l.reads, issue), worker.start.Run)
		if attempt.Report.Facts.Body != body {
			t.Fatalf("Dispatch holds a's report body %q, want the %s tool's report byte for byte, %q", attempt.Report.Facts.Body, host, body)
		}
		l.note("the %s tool's one handoff_complete carrying its report: Dispatch receipt %s on %s's attempt %s under the implementer's session %s at %s, with the report byte for byte",
			host, first.ID, issue, worker.start.Run, worker.worker.session, first.Commit)
	})
	l.check("control-"+host+"-retry-changed", func() {
		again := l.receiptOf(tool(l.completion(worker, "implemented", "", body)), worker, l.heads[issue])
		changed := ownerStepsReport(issue, l.heads[issue], "reworded through the "+host+" tool")
		other := l.receiptOf(tool(l.completion(worker, "implemented", "", changed)), worker, l.heads[issue])
		attempt := attestationAttempt(t, readTypedPlan(t, l.reads, issue), worker.start.Run)
		if again.ID != first.ID || other.ID != first.ID || attempt.Report.ID != first.ID || attempt.Report.Facts.Body != body {
			t.Fatalf("the %s tool's retries of %s made receipts %s and %s, and Dispatch holds %+v; want the first receipt %s and its report alone",
				host, issue, again.ID, other.ID, attempt.Report, first.ID)
		}
		// Those two retries are answered from the plugin's own report store. From an empty store the
		// changed report reaches Dispatch, which holds the first report for this launch's submission
		// and refuses different facts for it (acceptRunReport in packages/envoy/internal/dispatch/api/issues).
		input := l.completion(worker, "implemented", "", changed)
		input["op"] = "handoff_complete"
		fresh := l.client(worker.worker, "tool", map[string]any{"host": host, "input": input},
			clientCall{state: filepath.Join(l.home, host+"-empty-report-store")})
		const taken = "Dispatch holds a different report for this launch. This report was not taken."
		if fresh.OK || !strings.Contains(fresh.Message, taken) {
			t.Fatalf("the %s tool's changed report from an empty report store %s, want the client's answer to Dispatch's refusal RUN_REPORT_CONFLICT, %q", host, fresh, taken)
		}
		const held = "this submission already holds different report facts"
		// The hosts format the refusal differently, so read the answer Dispatch itself kept for the
		// refused report: its status, code and reason, and the session that sent it.
		want := fmt.Sprintf("%d RUN_REPORT_CONFLICT %q by %s", http.StatusConflict, held, worker.worker.session)
		if kept := l.reportRefusals(issue, worker.start.Run); len(kept) != 1 || kept[0] != want {
			t.Fatalf("Dispatch kept the report refusals %q for %s run %s, want only %q", kept, issue, worker.start.Run, want)
		}
		attempt = attestationAttempt(t, readTypedPlan(t, l.reads, issue), worker.start.Run)
		if attempt.Report.ID != first.ID || attempt.Report.Facts.Body != body || attempt.Report.Facts.Body == changed {
			t.Fatalf("after the refused report Dispatch holds %+v; want the first receipt %s and its report alone", attempt.Report, first.ID)
		}
		worker.worker.endTurn()
		l.note("control: the %s tool's same completion again and with another report each answered the first receipt %s from the plugin's report store; from an empty store the changed report %s, and Dispatch kept the refusal %s; Dispatch holds the one report the first call wrote", host, first.ID, fresh, want)
	})
}

// reportRefusals reads the report refusals Dispatch kept for the run (workflow_run_report_refusals),
// each as "<status> <code> <reason, quoted> by <session>".
func (l *ownerStepsClientLive) reportRefusals(issue, run string) []string {
	t := l.t
	t.Helper()
	conn, err := pgx.Connect(t.Context(), l.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(t.Context())
	rows, err := conn.Query(t.Context(), `select status, code, reason, submitter_session from workflow_run_report_refusals
		where issue_key = $1 and run_id = $2::uuid order by launch, request_key`, issue, run)
	if err != nil {
		t.Fatalf("read Dispatch's report refusals: %v", err)
	}
	var kept []string
	for rows.Next() {
		var status int
		var code, reason, session string
		if err := rows.Scan(&status, &code, &reason, &session); err != nil {
			t.Fatalf("read Dispatch's report refusals: %v", err)
		}
		kept = append(kept, fmt.Sprintf("%d %s %q by %s", status, code, reason, session))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read Dispatch's report refusals: %v", err)
	}
	return kept
}

func (l *ownerStepsClientLive) olderClient() {
	t := l.t
	t.Helper()
	if !api.ContractOrderStamped() {
		t.Fatal("the older client requires the daemon's merge-order stamp")
	}
	const (
		pinnedFloorEntry = 20261218082828
		pinnedContract   = 371
	)
	floor, current := api.DaemonAPIFloor(), api.DaemonAPIVersion()
	if pinnedFloor, ok := api.ContractNumber(pinnedFloorEntry); !ok || floor != pinnedFloor {
		t.Fatalf("daemon API floor is contract %d, not the pinned floor entry %d; pin dispatch_owner_source in MODULE.bazel to the first main commit containing the new floor entry and update the fixture check", floor, pinnedFloorEntry)
	}
	tree := os.Getenv("LEGION_E2E_PREVIOUS_CLIENT")
	if !filepath.IsAbs(tree) {
		t.Fatal("LEGION_E2E_PREVIOUS_CLIENT must name the extracted plugin checkout")
	}
	printed := l.run(tree, "bash", "scripts/daemon-contract.sh")
	contract, err := strconv.Atoi(printed)
	if err != nil || contract != pinnedContract || contract < floor || contract >= current {
		t.Fatalf("pinned client reported contract %q, want contract %d (the first main build at or above floor %d and below daemon contract %d); check dispatch_owner_source in MODULE.bazel", printed, pinnedContract, floor, current)
	}
	if _, err := os.Stat(filepath.Join(tree, "scripts/e2e/owner-steps-client.ts")); err != nil {
		t.Fatalf("the pinned client tree %s holds no driver of its own: %v", tree, err)
	}
	l.oldTree, l.oldContract = tree, contract
	l.note("pinned plugin at contract %d, daemon at %d (pod floor %d)", contract, current, floor)
}

// olderReads runs the pinned client through its own driver as the architect of an issue whose
// claim records the pinned contract, so the daemon shapes what it serves to that contract.
func (l *ownerStepsClientLive) olderReads(older string) {
	t := l.t
	t.Helper()
	l.on(older)
	architect := l.worker(claim.RoleArchitect)
	l.d.stop()
	l.exec("update claims set plugin_contract = $1 where token = $2", l.oldContract, string(architect.token))
	rebindHeldPorts(t, &l.cfg)
	l.boot()
	for _, c := range l.claims {
		c.reconnect()
	}
	if got := l.d.claim(architect.token).PluginContract; got != l.oldContract {
		t.Fatalf("the older architect's claim records plugin contract %d after the restart, want %d", got, l.oldContract)
	}
	credential := contractEntryNumber(t, "state-read-credential")
	bare := l.older(architect, "state", map[string]any{"issue": older, "project": l.cfg.Project, "bare": true}, nil)
	if l.oldContract >= credential {
		if !bare.OK {
			t.Fatalf("the contract %d client's state read as it makes it %s, want it served: a client from contract %d on presents its claim's credential", l.oldContract, bare, credential)
		}
		if err := olderStateNames(bare.Answer, older, architect.session); err != nil {
			t.Fatalf("the contract %d client's state read as it makes it: %v", l.oldContract, err)
		}
	} else if err := refused(bare, http.StatusForbidden, ""); err != nil {
		t.Fatalf("the older client's state read with no credential: %v", err)
	}
	state := l.older(architect, "state", map[string]any{"issue": older, "project": l.cfg.Project}, nil)
	if !state.OK {
		t.Fatalf("the older client's state read of %s %s", older, state)
	}
	if err := olderStateNames(state.Answer, older, architect.session); err != nil {
		t.Fatalf("the older client's state read of %s: %v", older, err)
	}
	// Control: the same answer with its issue taken out fails that check, so a daemon that served
	// the read without the issue could not pass it.
	var stripped map[string]json.RawMessage
	if err := json.Unmarshal(state.Answer, &stripped); err != nil {
		t.Fatalf("the older client's state answer is not an object: %v: %s", err, state.Answer)
	}
	delete(stripped, "issue")
	withoutIssue, err := json.Marshal(stripped)
	if err != nil {
		t.Fatal(err)
	}
	if olderStateNames(withoutIssue, older, architect.session) == nil {
		t.Fatalf("control: the older client's state answer with no issue %s passed the check of its issue and architect", withoutIssue)
	}
	planRoutes := l.oldContract >= api.OwnerPlanContract
	for _, route := range []string{"planRegister", "taskStop"} {
		if has := slices.Contains(state.Methods, route); has != planRoutes {
			t.Fatalf("the contract %d client has %s: %t, want %t, since the route arrived at contract %d", l.oldContract, route, has, planRoutes, api.OwnerPlanContract)
		}
	}
	// This rig names no plugin versions (runtime.kubernetes.plugins), so the daemon cannot relaunch
	// a process onto another contract. supervise's staleRegistration then keeps the registration
	// and logs NoPluginSourceMessage for the claim; a daemon with plugin versions answers 409
	// "speaks daemon API contract" instead.
	if k := l.cfg.Runtime.Kubernetes; k != nil && k.Plugins != nil {
		t.Fatalf("the rig names plugin versions %+v; this check reads the registration of a daemon that names none", *k.Plugins)
	}
	before, _ := l.noPluginSourceLines(architect.token, l.oldContract)
	registered := l.older(architect, "register", map[string]any{"bootToken": architect.bootToken, "sessionId": architect.session,
		"ompSessionFile": "/sessions/" + architect.session + ".jsonl", "agentId": architect.session, "pluginContract": l.oldContract}, nil)
	var answer struct {
		Role       claim.Role `json:"role"`
		Generation int64      `json:"generation"`
	}
	if !registered.OK || json.Unmarshal(registered.Answer, &answer) != nil || answer.Role != claim.RoleArchitect {
		t.Fatalf("the contract %d client's own registration %s, want the architect's registration kept by a daemon that knows no plugin versions", l.oldContract, registered)
	}
	var logged, all int
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon's log of the registration on another contract", func() bool {
		logged, all = l.noPluginSourceLines(architect.token, l.oldContract)
		return logged > before
	})
	if got := l.d.claim(architect.token).PluginContract; got != l.oldContract {
		t.Fatalf("after the contract %d registration the architect's claim records contract %d; want it kept at %d, since the daemon relaunches nothing", l.oldContract, got, l.oldContract)
	}
	if all != logged {
		t.Fatalf("control: %d no-plugin-source lines in all, %d of them for %s at contract %d; want no line for another claim or contract", all, logged, architect.token, l.oldContract)
	}
	l.note("contract %d client, run by its own driver from %s: state() as it makes it %s; state() %s, naming issue %s and architect session %s (control: the same answer without its issue fails that check); methods %v; register() at its own contract %s, and the daemon, which names no plugin versions, logged %q for claim %s at contract %d against %d (%d lines, %d before the call; control: %d such lines in all, so none for any other claim or contract)",
		l.oldContract, l.oldTree, bare, state, older, architect.session, state.Methods, registered, supervise.NoPluginSourceMessage, architect.token, l.oldContract, api.DaemonAPIVersion(),
		logged, before, all)
}

// olderStateNames checks an older client's state answer, the pinned driver's {issue, held,
// settings}: it must carry the issue it asked for, by that issue's key, with the architect's
// session on the issue's architect claim (api.Issue.Architect, `architect` in the pinned schema;
// the architect is not one of the issue's phase workers).
func olderStateNames(answer json.RawMessage, issue, session string) error {
	var read struct {
		Issue *struct {
			Key       string `json:"key"`
			Architect *struct {
				Session string `json:"session"`
			} `json:"architect"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(answer, &read); err != nil {
		return fmt.Errorf("answer %s: %w", answer, err)
	}
	if read.Issue == nil {
		return fmt.Errorf("answer %s carries no issue, want %s", answer, issue)
	}
	if read.Issue.Key != issue {
		return fmt.Errorf("answer names issue %q, want %s: %s", read.Issue.Key, issue, answer)
	}
	if read.Issue.Architect == nil || read.Issue.Architect.Session != session {
		return fmt.Errorf("answer names architect %+v for %s, want session %s: %s", read.Issue.Architect, issue, session, answer)
	}
	return nil
}

// noPluginSourceLines reads one snapshot of the daemon's log and counts the lines that say the
// daemon cannot relaunch a process onto its own contract: `mine` counts those for the claim at
// plugin contract `contract`, and `all` counts them whatever their claim and contracts.
func (l *ownerStepsClientLive) noPluginSourceLines(token claim.Token, contract int) (mine, all int) {
	scanner := bufio.NewScanner(strings.NewReader(l.logs.String()))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var line struct {
			Msg      string `json:"msg"`
			Claim    string `json:"claim"`
			Contract int    `json:"pluginContract"`
			Daemon   int    `json:"daemonApiVersion"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil || line.Msg != supervise.NoPluginSourceMessage {
			continue
		}
		all++
		if line.Claim == string(token) && line.Contract == contract && line.Daemon == api.DaemonAPIVersion() {
			mine++
		}
	}
	if err := scanner.Err(); err != nil {
		l.t.Fatalf("read the daemon's log: %v", err)
	}
	return mine, all
}

func (l *ownerStepsClientLive) run(dir, name string, args ...string) string {
	l.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		l.t.Fatalf("%s %s in %s: %v; stderr %q", name, strings.Join(args, " "), dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// clientCall varies a current-client call: session names the session whose Dispatch credential
// the call presents (the claim's own when empty), and state the client's state directory.
type clientCall struct {
	session string
	state   string
}

// client runs one call through this checkout's client (scripts/e2e/owner-client.ts).
func (l *ownerStepsClientLive) client(c *stepClaimant, call string, args map[string]any, as clientCall) clientOutcome {
	l.t.Helper()
	session := as.session
	if session == "" {
		session = c.session
	}
	state := as.state
	if state == "" {
		state = filepath.Join(l.home, "dispatch-state")
	}
	token, key := l.credential(session)
	return l.drive(filepath.Join(l.root, "scripts/e2e/owner-client.ts"), l.root, c, call, args, nil,
		"DISPATCH_STATE_DIR="+state, "DISPATCH_BROKER_TOKEN_FILE="+token, "DISPATCH_BROKER_DPOP_KEY_FILE="+key)
}

// older runs one call through the pinned client, by the driver its own tree holds.
func (l *ownerStepsClientLive) older(c *stepClaimant, call string, args, report map[string]any) clientOutcome {
	l.t.Helper()
	return l.drive(filepath.Join(l.oldTree, "scripts/e2e/owner-steps-client.ts"), l.oldTree, c, call, args, report,
		"DISPATCH_STATE_DIR="+filepath.Join(l.home, "older-dispatch-state"), "DISPATCH_TOKEN="+l.dispatch.token)
}

func (l *ownerStepsClientLive) drive(driver, tree string, c *stepClaimant, call string, args, report map[string]any, env ...string) clientOutcome {
	t := l.t
	t.Helper()
	request := map[string]any{
		"daemon": l.d.base,
		"claim": map[string]any{"sessionID": c.session, "tree": c.issue, "issue": c.issue, "role": string(c.role),
			"secret": c.secret, "claimToken": string(c.token), "generation": l.d.claim(c.token).Generation},
		"call":  call,
		"args":  args,
		"state": filepath.Join(l.home, "hosts", c.session),
	}
	if report != nil {
		request["report"] = report
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, l.bun, driver)
	cmd.WaitDelay = time.Second
	cmd.Dir = l.workspaces[c.issue]
	cmd.Env = append(slices.Clone(l.fixture.Env), append([]string{
		"ENVOY_CONFIG_FILE=" + filepath.Join(l.home, "envoy.json"),
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + c.session, "DISPATCH_URL=" + l.dispatch.base,
		"LEGION_ISSUE=" + c.issue, "LEGION_WORKSPACE=" + l.workspaces[c.issue], "LEGION_PROJECT=" + l.cfg.Project,
		"OWNER_STEPS_CLIENT_REQUEST=" + string(encoded), "OWNER_STEPS_CLIENT_ROOT=" + tree,
	}, env...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	began := time.Now()
	out, err := cmd.Output()
	diagNote("bun %s %s took %.3fs", filepath.Base(driver), call, time.Since(began).Seconds())
	if err != nil {
		t.Fatalf("bun %s %s (client of %s): %v (testwait.Context: %v); stdout %q; stderr %q", driver, call, tree, err, ctx.Err(), out, stderr.String())
	}
	var last string
	for scanner := bufio.NewScanner(bytes.NewReader(out)); scanner.Scan(); {
		if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome clientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		t.Fatalf("decode what %s %s printed, %q: %v (stderr %q)", driver, call, out, err, stderr.String())
	}
	return outcome
}

// credential writes the Dispatch credential a pane's broker hands a session: a DPoP access token
// the scratch broker minted for the session and project, and its P-256 key.
func (l *ownerStepsClientLive) credential(session string) (string, string) {
	t := l.t
	t.Helper()
	dir := filepath.Join(l.home, "credentials", session)
	token, keyFile := filepath.Join(dir, "token"), filepath.Join(dir, "key.pem")
	if _, err := os.Stat(token); err == nil {
		return token, keyFile
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	minted := sharedScratchBroker().mint(session, l.cfg.Project, false, keyThumbprint(t, key))
	if err := os.WriteFile(token, []byte(minted+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return token, keyFile
}

// planTaken checks register_plan's answer: the version, and the task-form tasks it names in order,
// a as implementer and t, when named, as the tester that needs a.
func planTaken(outcome clientOutcome, version int, tasks ...string) error {
	if !outcome.OK {
		return fmt.Errorf("register_plan %s, want 200 with the plan", outcome)
	}
	var answer api.PlanRegisterResponse
	if err := json.Unmarshal(outcome.Answer, &answer); err != nil {
		return fmt.Errorf("decode register_plan's answer %s: %v", outcome.Answer, err)
	}
	roles := map[string]string{"a": string(claim.RoleImplementer), "t": string(claim.RoleTester)}
	needs := map[string][]string{"a": nil, "t": {"a"}}
	if answer.Plan.Version != version || len(answer.Plan.Tasks) != len(tasks) {
		return fmt.Errorf("register_plan answered %s, want version %d with the tasks %v", outcome.Answer, version, tasks)
	}
	for i, task := range answer.Plan.Tasks {
		var got []string
		if task.Needs != nil {
			got = *task.Needs
		}
		if task.ID != tasks[i] || task.Role != roles[task.ID] || len(task.Steps) != 0 || !slices.Equal(got, needs[task.ID]) {
			return fmt.Errorf("register_plan answered %s: task %+v, want %s as %s needing %v", outcome.Answer, task, tasks[i], roles[tasks[i]], needs[tasks[i]])
		}
	}
	return nil
}

func refused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Error != "LegionDaemonApiError" || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the client %s, want LegionDaemonApiError %d %s", outcome, status, code)
	}
	return nil
}

// staleVersionReason is the daemon's reason for refusing a registration of a plan version that
// Dispatch has not selected (packages/daemon/internal/api/task_plan.go).
const staleVersionReason = "Dispatch selected another document version."

// planRefused reports whether the client's register_plan was refused with 409 PLAN_REFUSED for
// the given reason.
func planRefused(outcome clientOutcome, reason string) error {
	if err := refused(outcome, http.StatusConflict, "PLAN_REFUSED"); err != nil {
		return err
	}
	if !strings.Contains(outcome.Message, reason) {
		return fmt.Errorf("the client %s, want the refusal to say %q", outcome, reason)
	}
	return nil
}

func clientRefusedBy(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the client %s, want Dispatch's refusal %d %s", outcome, status, code)
	}
	return nil
}
