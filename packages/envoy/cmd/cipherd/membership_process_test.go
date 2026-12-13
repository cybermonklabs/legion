//go:build hotreadsprocess

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestCipherdMembershipMigrateProcess is run only by name on the external proof
// worker. Build mode retains binaries; run mode cannot invoke a compiler.
func TestCipherdMembershipMigrateProcess(t *testing.T) {
	// Not parallel: build mode selects supplied binaries through t.Setenv, and the
	// measured source-write bounds require an otherwise idle disposable worker.
	membershipProcess(t, false)
}

// TestCipherdMembershipFreshBootProcess runs only the fresh serving-boot component of the
// same retained inputs, for the head or one fresh-boot control. Its evidence is labelled
// component-only and ends in no M4 summary row, so it closes no whole-M4, deployment,
// scale or deadline row, and neither the wrapper nor M3 can read it as M4 evidence.
func TestCipherdMembershipFreshBootProcess(t *testing.T) {
	// Not parallel: the retained inputs select binaries through t.Setenv.
	membershipProcess(t, true)
}

// membershipFreshBootScope labels component-only evidence.
const membershipFreshBootScope = "fresh-boot-component-only"

func membershipProcess(t *testing.T, component bool) {
	t.Helper()
	root, out := os.Getenv("MEMBERSHIP_SOURCE_ROOT"), os.Getenv("MEMBERSHIP_CAPTURE")
	for _, path := range []string{root, out, os.Getenv("TMPDIR")} {
		if !filepath.IsAbs(path) {
			t.Fatal("MEMBERSHIP_SOURCE_ROOT, MEMBERSHIP_CAPTURE and TMPDIR must be absolute")
		}
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("MEMBERSHIP_ACTION") == "build" {
		if component {
			t.Fatal("build retained inputs with TestCipherdMembershipMigrateProcess")
		}
		membershipBuildInputs(t, root, out)
		return
	}
	if os.Getenv("MEMBERSHIP_ACTION") != "run" {
		t.Fatal("MEMBERSHIP_ACTION must be build or run")
	}
	f, err := os.OpenFile(filepath.Join(out, "evidence.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	e := &membershipEvidence{file: f, seen: map[string]string{}, label: os.Getenv("MEMBERSHIP_LABEL"), started: time.Now(), component: component}
	t.Cleanup(func() { e.finish(t) })
	inputs := os.Getenv("MEMBERSHIP_INPUTS")
	if !filepath.IsAbs(inputs) {
		t.Fatal("MEMBERSHIP_INPUTS must name retained inputs")
	}
	e.manifest = membershipLoadInputs(t, root, inputs)
	e.required = membershipRows()
	if component {
		e.required = membershipFreshBootRows()
	}
	if e.label != "head" {
		e.required = slices.Clone(e.manifest.MustFail)
	}
	identity := map[string]any{"kind": "identity", "manifest": e.manifest, "command": os.Args}
	if component {
		identity["scope"] = membershipFreshBootScope
	}
	e.write(t, identity)
	freshControl := membershipFreshBootControl(e.label)
	if component && e.label != "head" && !freshControl {
		t.Fatal("UNKNOWN: the fresh-boot component runs only the head and the fresh-boot controls")
	}
	t.Setenv("AUDIT_BINARIES", filepath.Join(inputs, "bin"))
	fixture := newApprovalFixture(t)
	origin := newFront(t)
	admin := os.Getenv("MEMBERSHIP_POSTGRES_URL")
	if admin == "" {
		admin = os.Getenv("LEGION_TEST_PG_DSN")
	}
	if admin == "" {
		t.Fatal("a disposable MEMBERSHIP_POSTGRES_URL or LEGION_TEST_PG_DSN is required")
	}
	suite := &membershipSuite{e: e, inputs: inputs, admin: admin, fixture: fixture, origin: origin}
	if e.label == "head" || freshControl {
		// Its own empty database, before this run's templates, preflight or any explicit migrate.
		t.Run("fresh_boot", func(t *testing.T) { suite.freshBoot(t) })
	}
	if component || freshControl {
		e.completed = true
		return
	}
	// A URL is never written to evidence; the template and all scenario clones are
	// databases owned by this invocation, not the input URL's database.
	deployment, available := membershipReadDeployment(t, e)
	templates := map[int]string{}
	one := membershipTemplate(t, e, inputs, admin, 1, fixture, origin)
	templates[1] = one
	preflightInputs := inputs
	if e.label != "head" {
		preflightInputs = filepath.Join(filepath.Dir(inputs), "head")
	}
	throughput := membershipThroughput(t, e, preflightInputs, admin, one)
	e.judge(t, "throughput/tenfold-projection", throughput.ReconciliationSeconds*10 < 1800, map[string]any{"one_times": throughput, "tenfold_reconciliation_seconds": throughput.ReconciliationSeconds * 10, "whole_command_seconds": 1800})
	if throughput.ReconciliationSeconds*10 >= 1800 {
		e.designGap = true
		return
	}
	if e.label == "head" {
		templates[10] = membershipTemplate(t, e, inputs, admin, 10, fixture, origin)
	}
	suite.templates, suite.deployment = templates, deployment
	suite.run(t)
	if e.label == "head" {
		if available {
			e.judge(t, "deployment/actual-merged-contract", deployment.valid(), deployment)
		} else {
			e.unknown(t, "deployment/actual-merged-contract", map[string]any{"reason": "actual merged declaration/readback and producer validator are required; no synthetic export substitutes"})
		}
	}
	e.completed = true
}

type membershipEvidence struct {
	file                 *os.File
	label                string
	seen                 map[string]string
	required             []string
	failed               []string
	manifest             membershipInputs
	causes               map[string]bool
	completed, designGap bool
	// component marks a TestCipherdMembershipFreshBootProcess run: its terminal row is not
	// the M4 summary.
	component bool
	started   time.Time
}

func (e *membershipEvidence) write(t testing.TB, value any) {
	t.Helper()
	if err := json.NewEncoder(e.file).Encode(value); err != nil {
		t.Fatal("write membership evidence")
	}
	if err := e.file.Sync(); err != nil {
		t.Fatal("sync membership evidence")
	}
}
func (e *membershipEvidence) judge(t testing.TB, row string, ok bool, observed any) {
	t.Helper()
	if _, exists := e.seen[row]; exists {
		t.Fatal("duplicate membership assertion: ", row)
	}
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
		e.failed = append(e.failed, row)
	}
	e.seen[row] = verdict
	e.write(t, map[string]any{"row": row, "verdict": verdict, "observed": observed, "at": time.Now().UTC()})
}
func (e *membershipEvidence) unknown(t testing.TB, row string, observed any) {
	t.Helper()
	e.seen[row] = "UNKNOWN"
	e.write(t, map[string]any{"row": row, "verdict": "UNKNOWN", "observed": observed})
}
func (e *membershipEvidence) finish(t testing.TB) {
	defer e.file.Close()
	missing := []string{}
	for _, row := range e.required {
		if _, ok := e.seen[row]; !ok {
			missing = append(missing, row)
		}
	}
	verdict, control := "PASS", "not-a-control"
	if len(e.failed) > 0 {
		verdict = "FAIL"
	}
	if !e.completed || len(missing) > 0 || t.Failed() {
		verdict = "UNKNOWN"
	}
	for _, v := range e.seen {
		if v == "UNKNOWN" {
			verdict = "UNKNOWN"
		}
	}
	want := slices.Clone(e.manifest.MustFail)
	got := slices.Clone(e.failed)
	slices.Sort(want)
	slices.Sort(got)
	if e.label != "head" {
		control = "UNJUDGED"
		qualified := true
		if membershipLegacyControl(e.label) {
			for _, row := range got {
				qualified = qualified && e.causes[row]
			}
		}
		if verdict != "UNKNOWN" && qualified && len(want) > 0 && slices.Equal(want, got) {
			control = "CAUGHT"
		} else {
			verdict = "UNKNOWN"
		}
	}
	summary := map[string]any{"row": "summary", "verdict": verdict, "control": control, "failed": got, "missing": missing, "design_gap": e.designGap, "elapsed_seconds": time.Since(e.started).Seconds()}
	if e.component {
		// The wrapper and M3 read only a "summary" row; a component run never supplies one.
		summary["row"], summary["scope"] = "component-summary", membershipFreshBootScope
	}
	e.write(t, summary)
	if verdict != "PASS" {
		t.Errorf("membership-migrate %s control=%s; see evidence.jsonl", verdict, control)
	}
}

var membershipWriterRows = []string{
	"record_insert", "request_insert_state_deadline_hold", "machine_terminal_event", "dismissal", "old_writer", "rollback", "backfill_dismiss_expire_adopt", "exact_judge_boundary", "exact_deadline_boundary", "source_delete", "event_update_delete", "dismissal_update_delete", "migration_0026_0033_and_maintenance_sql", "requests_then_terminal_event_same_record", "apply_decision_grant", "apply_decision_deny", "end_pending_requests_idempotent_event", "cancel_before_deadline", "cancel_at_or_after_deadline", "cancel_null_deadline", "deny_undecidable", "broker_moved_end", "enrollment_end", "log_judged_handover", "dismiss_keeps_stored_pending", "login_device_no_requests_row", "machine_nonterminal_event_ignored", "expire_pending", "adopt_move_held_keys_unchanged", "secret_record_without_request", "immediately_decided_no_record", "direct_fixture_write",
}

func membershipRows() []string {
	rows := []string{"throughput/tenfold-projection", "deployment/actual-merged-contract", "runner/size-one-owned-connection", "checkpoint/seed", "checkpoint/backfill", "reconciliation/restarts-from-beginning", "reconciliation/refuses-corruption", "reconciliation/refuses-multiplicity", "cancellation/no-false-ready", "compatibility/insert-history", "compatibility/no-trigger-between-files-and-phase", "history/migration_0026", "anchor_rights_exact", "rights/compatibility-anchor-update-control", "serving/boot-no-backfill", "serving/unready-legacy-complete", "serving/unready-observability", "serving/no-unready-anchor-read", "serving/same-process-activation", "writers/old-during-backfill", "writers/head-during-backfill", "source_write_latency_and_lock_waits_during_backfill"}
	rows = append(rows, membershipFreshBootRows()...)
	rows = append(rows, membershipAfterGrantsRow, membershipAlreadyTrackingRow, membershipPriorReadyRow,
		"source_write_latency_and_lock_waits_during_backfill/tenfold")
	for _, control := range membershipActiveCorruptions {
		rows = append(rows, control.row)
	}
	for _, scale := range []string{"one_times", "tenfold"} {
		rows = append(rows, "scale/"+scale+"/complete", "initialization_duration_and_derived_bytes_per_scale/"+scale)
	}
	for _, stage := range []string{"unfinished-seed", "continuous-cutover-contention", "unfinished-backfill", "unfinished-reconciliation"} {
		rows = append(rows, "deadline/"+stage)
	}
	for _, iso := range []string{"read_committed", "repeatable_read_by_default"} {
		for _, race := range []string{"dismiss-expiry/dismiss-first", "dismiss-expiry/expiry-first", "rollback-waiter/first", "rollback-waiter/reverse", "backfill-then-writer", "writer-held-skip-locked", "opposite-order-sweep-backfill", "snapshot-before-cutover", "machine-go-clock-ahead", "expire-on-conflict-loser", "corrupt-intervals", "multiple-source-requests"} {
			rows = append(rows, "race/"+iso+"/"+race)
		}
		for _, table := range []string{"credential_requests", "requests", "credential_request_events", "credential_request_dismissals"} {
			rows = append(rows, "cutover/"+iso+"/"+table)
		}
		rows = append(rows, "seed-trigger-contention/"+iso, "rights/"+iso+"/"+membershipActiveDeleteRow)
		for _, actor := range []string{"head", "compatibility"} {
			for _, writer := range membershipWriterRows {
				rows = append(rows, "rights/"+iso+"/"+actor+"/"+writer)
			}
		}
	}
	return rows
}
func membershipTextDigest(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

type membershipDeployment struct {
	Declaration           string   `json:"declaration"`
	Readback              string   `json:"readback"`
	SourceCommit          string   `json:"source_commit"`
	SourceRoot            string   `json:"source_root"`
	Merged                bool     `json:"merged"`
	ActiveDeadlineSeconds int      `json:"activeDeadlineSeconds"`
	CommandTimeoutSeconds int      `json:"command_timeout_seconds"`
	AwaitMarginSeconds    int      `json:"await_margin_seconds"`
	StartupProbeSeconds   int      `json:"startup_probe_seconds"`
	Validator             []string `json:"validator_command"`
}

func (d membershipDeployment) valid() bool {
	return d.Merged && len(d.SourceCommit) == 40 && d.ActiveDeadlineSeconds == 1800 && d.CommandTimeoutSeconds == 1800 && d.AwaitMarginSeconds > 0 && d.StartupProbeSeconds == 300 && len(d.Validator) > 0 && d.Declaration != "" && d.Readback != ""
}
func membershipReadDeployment(t *testing.T, e *membershipEvidence) (membershipDeployment, bool) {
	t.Helper()
	path := os.Getenv("MEMBERSHIP_DEPLOYMENT_INPUT")
	if path == "" {
		return membershipDeployment{}, false
	}
	var d membershipDeployment
	pendingReadJSON(t, path, &d)
	// This is an adapter to the producer's captured, validated readback, not a new
	// rollout-order validator. Both raw files and the producer argv are retained.
	for _, file := range []string{d.Declaration, d.Readback} {
		if !filepath.IsAbs(file) {
			t.Fatal("deployment captures must be absolute")
		}
		e.write(t, map[string]any{"kind": "deployment-input", "path": file, "sha256": pendingDigest(t, file)})
	}
	if !d.valid() || !filepath.IsAbs(d.SourceRoot) || !filepath.IsAbs(d.Validator[0]) {
		return d, false
	}
	head := exec.Command("git", "-C", d.SourceRoot, "rev-parse", "HEAD")
	head.Env = pendingEnv(t)
	actual, err := head.Output()
	if err != nil || strings.TrimSpace(string(actual)) != d.SourceCommit {
		return d, false
	}
	merged := exec.Command("git", "-C", d.SourceRoot, "merge-base", "--is-ancestor", d.SourceCommit, "origin/main")
	merged.Env = pendingEnv(t)
	if err := merged.Run(); err != nil {
		return d, false
	}
	validator := exec.Command(d.Validator[0], d.Validator[1:]...)
	validator.Dir, validator.Env = d.SourceRoot, pendingEnv(t)
	err = validator.Run()
	e.write(t, map[string]any{"kind": "deployment-validator", "command": d.Validator, "source_commit": d.SourceCommit, "executable_sha256": pendingDigest(t, d.Validator[0]), "passed": err == nil})
	return d, err == nil
}

type membershipSuite struct {
	e             *membershipEvidence
	inputs, admin string
	templates     map[int]string
	deployment    membershipDeployment
	fixture       approvalFixture
	origin        *front
}

func (s *membershipSuite) clone(t *testing.T, scale int) string {
	t.Helper()
	template := s.templates[scale]
	if template == "" {
		template = s.templates[1]
	}
	return testdb.DatabaseOn(t, s.admin, template, "membership_process")
}
func (s *membershipSuite) selected(row string) bool {
	return s.e.label == "head" || slices.Contains(s.e.manifest.MustFail, row) || strings.HasPrefix(row, "race/") && s.e.label == "waiting-backfill" || strings.HasPrefix(row, "serving/") && (s.e.label == "explicit-unready-page" || s.e.label == "silent-fallback")
}
func (s *membershipSuite) headInputs() string {
	if s.e.label == "head" {
		return s.inputs
	}
	return filepath.Join(filepath.Dir(s.inputs), "head")
}

func TestMembershipWriterLatencyPreservesContextualJudgment(t *testing.T) {
	t.Parallel()
	const latencyRow = "source_write_latency_and_lock_waits_during_backfill"
	progress := membershipProgress{Generation: 2, SeedInstalled: true, SeedComplete: true, Tracking: true, Reconciled: true, Ready: true, Anchors: 1, Records: 1}
	attempt := membershipControlReport(progress, 0, 1, "", true)
	check := func(t *testing.T, label, row string, change func(*membershipWriterLatencyObservation), wantControl, wantRow string) {
		t.Helper()
		o := membershipWriterLatencyObservation{Attempt: attempt, Overlap: true, ListsEqual: true, ImagesOK: true, ChurnOK: true, P95: 0.1, P99: 0.2, Cause: true}
		if change != nil {
			change(&o)
		}
		verdicts := []string{wantRow}
		if label == "missing-old-trigger" {
			verdicts = []string{"FAIL", "FAIL", wantRow}
		}
		membershipAssertLegacyResult(t, label, func(e *membershipEvidence) {
			if label == "missing-old-trigger" {
				for _, writerRow := range e.required {
					e.judgeLegacy(t, writerRow, false, true, nil, map[string]any{})
				}
				e.required = append(e.required, row)
			} else {
				e.required = []string{row}
			}
			s := &membershipSuite{e: e}
			s.judgeWriterLatency(t, row, o, map[string]any{})
		}, wantControl, verdicts...)
	}
	for _, tc := range []struct {
		name   string
		change func(*membershipWriterLatencyObservation)
		want   string
	}{
		{"complete_ignores_unselected_additions", func(o *membershipWriterLatencyObservation) {
			o.ImagesOK, o.ChurnOK = false, false
			o.AddedQueryErrors = []string{"42501"}
		}, "PASS"},
		{"no_backfill_overlap", func(o *membershipWriterLatencyObservation) { o.Overlap = false }, "UNKNOWN"},
		{"migrate_failure", func(o *membershipWriterLatencyObservation) {
			p := progress
			p.Ready, p.Reconciled, p.Stage = false, false, "backfill"
			o.Attempt = membershipControlReport(p, 1, 1, "migrate: pending membership backfill: observation failure\n", false)
		}, "UNKNOWN"},
		{"invalid_migrate_readback", func(o *membershipWriterLatencyObservation) { o.Attempt.Readback = nil }, "UNKNOWN"},
		{"unequal_lists", func(o *membershipWriterLatencyObservation) { o.ListsEqual = false }, "UNKNOWN"},
		{"slow_p95", func(o *membershipWriterLatencyObservation) { o.P95 = 0.6 }, "UNKNOWN"},
		{"slow_p99", func(o *membershipWriterLatencyObservation) { o.P99 = 3 }, "UNKNOWN"},
		{"original_query_error", func(o *membershipWriterLatencyObservation) { o.QueryErrors = []string{"42501"} }, "UNKNOWN"},
	} {
		t.Run("contextual_"+tc.name, func(t *testing.T) {
			control := "UNJUDGED"
			if tc.want == "PASS" {
				control = "CAUGHT"
			}
			check(t, "missing-old-trigger", latencyRow, tc.change, control, tc.want)
		})
	}
	for _, row := range []string{latencyRow, latencyRow + "/tenfold"} {
		for _, tc := range []struct {
			name   string
			change func(*membershipWriterLatencyObservation)
			want   string
		}{
			{"complete", nil, "PASS"},
			{"missing_image_facts", func(o *membershipWriterLatencyObservation) { o.ImagesOK = false }, "FAIL"},
			{"incomplete_churn", func(o *membershipWriterLatencyObservation) { o.ChurnOK = false }, "FAIL"},
			{"original_query_error", func(o *membershipWriterLatencyObservation) { o.QueryErrors = []string{"42501"} }, "FAIL"},
			{"added_query_error", func(o *membershipWriterLatencyObservation) { o.AddedQueryErrors = []string{"42501"} }, "FAIL"},
		} {
			t.Run(row+"/"+tc.name, func(t *testing.T) {
				check(t, "head", row, tc.change, "not-a-control", tc.want)
			})
		}
	}
	t.Run("selected_attributed_lock_cause", func(t *testing.T) {
		check(t, "long-source-lock", latencyRow, func(o *membershipWriterLatencyObservation) { o.P95 = 0.7 }, "CAUGHT", "FAIL")
	})
	t.Run("selected_added_query_error", func(t *testing.T) {
		check(t, "long-source-lock", latencyRow, func(o *membershipWriterLatencyObservation) {
			o.P95 = 0.7
			o.AddedQueryErrors = []string{"42501"}
		}, "UNJUDGED", "UNKNOWN")
	})
}
