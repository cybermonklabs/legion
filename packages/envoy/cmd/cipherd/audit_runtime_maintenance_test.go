//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runtimeAssertion(t *testing.T, e *auditEvidence, property auditProperty, ok bool, expected, observed any) bool {
	t.Helper()
	if e != nil {
		e.judge(property, "actual-process", ok, expected, observed)
	} else if !ok {
		t.Fatalf("%s: expected %v, observed %v", property, expected, observed)
	}
	return ok
}

func runtimeProperties(t *testing.T, allowed ...string) map[string]bool {
	t.Helper()
	known := map[string]bool{}
	for _, property := range allowed {
		known[property] = true
	}
	selected := map[string]bool{}
	for _, property := range strings.Split(os.Getenv("AUDIT_PROPERTIES"), ",") {
		if !known[property] || selected[property] {
			t.Fatalf("missing, duplicate or unknown runtime property %q", property)
		}
		selected[property] = true
	}
	return selected
}

func recordRuntimeTarget(t *testing.T, e *auditEvidence, binary, module string) {
	t.Helper()
	e.record("", "tested-target", auditPass, "actual target built from this head/control source, with isolated probe migrations", map[string]any{"binary_sha256": runtimeBinaryDigest(t, binary), "runner_source_sha256": runtimeBinaryDigest(t, filepath.Join(module, "internal/cipher/store/migrate.go")), "source_module": module})
}

func runtimeBinaryDigest(t *testing.T, path string) string {
	t.Helper()
	digest, err := writerHashFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestAuditRuntimeMaintenancePrerequisite(t *testing.T) {
	// Not parallel: the scenario measures the previous broker's real 300-second startup bound.
	if !auditChild() {
		runAuditScenario(t, "maintenance")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	selected := runtimeProperties(t, append([]string{"migration-history", "serving-boot-skips-concurrent", "failed-concurrent-unrecorded", "old-boot-during-index", "old-boot-lock-observations", "invalid-index-retry", "work-pool-capacity-auth", "work-pool-token-redial", "migration-runner-exclusion", "migration-runner-idle", "migration-runner-backend-disposal", "closed-set-boot-lock", "closed-set-boot-release", "closed-set-idle-retry", "closed-set-recheck", "closed-set-builder-exclusion", "old-boot-progress-unrelated-build", "runner-lock-order"}, testPageBoundGuards...)...)
	module := filepath.Join(in.source, "packages/envoy")
	for _, property := range testPageBoundGuards {
		if selected[property] {
			runtimePageBoundRefusals(t, e, in, selected)
			break
		}
	}
	var prior *mixedPredecessor
	if selected["closed-set-builder-exclusion"] || selected["closed-set-idle-retry"] || selected["old-boot-progress-unrelated-build"] {
		t.Run("mixed-runner-predecessor", func(t *testing.T) {
			built := maintenancePredecessor(t, module)
			prior = &built
			e.record("", "mixed-runner-predecessor", auditPass, "BASELINE_SHA's archived source holds the #9293 closed files 0061/0062 byte for byte, and the broker compiled from it carries that commit as its version stamp", built.identity)
		})
		if prior == nil {
			for _, property := range []auditProperty{"closed-set-builder-exclusion", "closed-set-idle-retry", "old-boot-progress-unrelated-build"} {
				if selected[string(property)] {
					e.unknown(property, "mixed-runner-predecessor", "the baseline-built #9293 serving broker, bound to its source and version stamp", "the baseline builder could not establish the predecessor's identity")
				}
			}
		}
	}
	if selected["migration-history"] {
		judgeTargetTests(t, e, "migration-history", "named-target-tests", module, []string{"TestMigrateWidensTheBaseRunnersNumberedVersionsWithoutChangingTheirHistory", "TestMigrateAppliesLateTimestampFilesOnceInPendingOrder"}, nil, nil, "the numbered files' original identities, bigint widening and late timestamp order preserved")
	}
	if selected["serving-boot-skips-concurrent"] {
		// Serving judges the recorded migrations read-only (store.CheckServingVersions): this
		// real-PostgreSQL test drives that gate on a pending concurrent file, and the
		// actual-serving-gate row below drives the serving startup itself.
		const gate = "TestServingRefusesNonTransactionalAndLaterPendingMigrations"
		judgeTargetTests(t, e, "serving-boot-skips-concurrent", "named-target-tests", module, []string{gate}, map[string][]string{
			gate: {"want the first pending concurrent migration", "want only the explicitly prepared transactional prefix", "want only the explicit prefix", "serving after explicit migration"},
		}, nil, "serving refuses the first pending concurrent file and neither builds nor records it or a later file; the explicit runner alone completes the set, which serving then accepts")
	}
	if selected["failed-concurrent-unrecorded"] {
		judgeTargetTests(t, e, "failed-concurrent-unrecorded", "named-target-tests", module, []string{"TestMigrateAllRepairsAFailedConcurrentIndexBeforeRecordingIt"}, map[string][]string{
			"TestMigrateAllRepairsAFailedConcurrentIndexBeforeRecordingIt": {"failed build recorded"},
		}, nil, "a concurrent build that fails records no version")
	}
	if selected["migration-runner-exclusion"] || selected["migration-runner-idle"] || selected["runner-lock-order"] || selected["invalid-index-retry"] || selected["serving-boot-skips-concurrent"] || selected["failed-concurrent-unrecorded"] || selected["closed-set-boot-lock"] || selected["closed-set-boot-release"] || selected["closed-set-recheck"] || selected["closed-set-builder-exclusion"] || selected["closed-set-idle-retry"] {
		binary := maintenanceBrokerFrom(t, module, maintenanceShortProbe)
		recordRuntimeTarget(t, e, binary, module)
		recordRuntimeTarget(t, e, maintenanceBrokerFrom(t, module, maintenancePrefixProbe), module)
		scenarios := []struct {
			properties []auditProperty
			run        func(*testing.T)
		}{
			{[]auditProperty{"closed-set-boot-lock", "closed-set-boot-release"}, func(t *testing.T) { runClosedSetBootLock(t, module, binary, e, selected) }},
			{[]auditProperty{"closed-set-recheck"}, func(t *testing.T) { runClosedSetRecheck(t, module, binary, e) }},
			{[]auditProperty{"closed-set-builder-exclusion", "closed-set-idle-retry"}, func(t *testing.T) { runClosedSetBuilderExclusion(t, module, binary, *prior, e, selected) }},
		}
		for _, scenario := range scenarios {
			var requested []auditProperty
			for _, property := range scenario.properties {
				if selected[string(property)] {
					requested = append(requested, property)
				}
			}
			if len(requested) == 0 || scenario.properties[0] == "closed-set-builder-exclusion" && prior == nil {
				continue
			}
			completed := false
			t.Run(string(scenario.properties[0]), func(t *testing.T) { scenario.run(t); completed = true })
			if !completed {
				for _, property := range requested {
					e.unknown(property, "closed-set-process-proof", "a completed actual-process observation", "the scenario ended before its observations completed")
				}
			}
		}
		if selected["serving-boot-skips-concurrent"] {
			var gate servingGate
			completed := false
			t.Run("actual-serving-gate", func(t *testing.T) { gate = observeServingGate(t, module, binary); completed = true })
			if completed {
				e.judge("serving-boot-skips-concurrent", "actual-serving-gate", gate.refusedUntilMigrated(), "on the explicitly migrated transactional prefix the full probe build's real serving startup exits nonzero before listening, naming the pending concurrent-index file, which stays unbuilt and unrecorded; once that build's explicit migrate builds and records it, the same startup listens, answers health and stops cleanly", gate)
			} else {
				e.unknown("serving-boot-skips-concurrent", "actual-serving-gate", "complete actual serving startup before and after the explicit migrate", "target scenario ended before its observations completed")
			}
		}
		if selected["migration-runner-exclusion"] || selected["migration-runner-idle"] || selected["runner-lock-order"] {
			target := maintenanceTargetFrom(t, module)
			recordRuntimeTarget(t, e, target, module)
			t.Run("two-real-commands", func(t *testing.T) { runTwoMigrationCommands(t, module, binary, target, e, selected["runner-lock-order"]) })
		}
		if selected["invalid-index-retry"] || selected["failed-concurrent-unrecorded"] {
			var got interruptedBuild
			completed := false
			t.Run("actual-interrupt-and-repair", func(t *testing.T) { got = runInterruptedBuildRepair(t, module, binary); completed = true })
			for _, property := range []auditProperty{"failed-concurrent-unrecorded", "invalid-index-retry"} {
				switch {
				case !selected[string(property)]:
				case !completed:
					e.unknown(property, "actual-interrupt-and-repair", "complete actual process proof", "target scenario ended before its observations completed")
				case property == "failed-concurrent-unrecorded" && !got.failedBuild():
					e.unknown(property, "actual-interrupt-and-repair", "an interrupted build that exits 1 and leaves its INVALID index", fieldsOf(map[string]any{"build": got}))
				case property == "failed-concurrent-unrecorded":
					e.judge(property, "actual-interrupt-and-repair", got.RecordsAfterFailure == 0, "the interrupted build's version stays unapplied before the repair", got)
				default:
					e.judge(property, "actual-interrupt-and-repair", got.failedBuild() && got.RecordsAfterFailure == 0 && got.RepairExit == 0 && got.RecordsAfterRepair == 1 && got.ValidAfterRepair, "interrupted build is INVALID and unrecorded; the next real command repairs and records it", got)
				}
			}
		}
	}
	if selected["old-boot-during-index"] || selected["old-boot-lock-observations"] || selected["old-boot-progress-unrelated-build"] {
		long := []auditProperty{"old-boot-during-index", "old-boot-lock-observations", "old-boot-progress-unrelated-build"}
		longSelected := make(map[string]bool)
		for _, property := range long {
			if selected[string(property)] {
				longSelected[string(property)] = true
			}
		}
		if in.previous == "" {
			for _, property := range []auditProperty{"old-boot-during-index", "old-boot-lock-observations"} {
				if longSelected[string(property)] {
					e.unknown(property, "long-concurrent-build", "the pinned production image's broker serves during the build", "the build extracted no previous serving broker; its previous/manifest.json says why")
					delete(longSelected, string(property))
				}
			}
		}
		if prior == nil {
			delete(longSelected, "old-boot-progress-unrelated-build")
		}
		if len(longSelected) > 0 {
			binary := maintenanceBrokerFrom(t, module, maintenanceLongProbe)
			recordRuntimeTarget(t, e, binary, module)
			recordRuntimeTarget(t, e, maintenanceBrokerFrom(t, module, maintenancePrefixProbe), module)
			var old map[string]any
			if in.previous != "" {
				old = previousBrokerIdentity(t, in.previous)
			}
			completed := false
			t.Run("long-concurrent-build", func(t *testing.T) {
				runLongConcurrentBuild(t, module, binary, in.previous, old, prior, e, longSelected)
				completed = true
			})
			for _, property := range long {
				if longSelected[string(property)] && !completed {
					e.unknown(property, "long-concurrent-build", "complete actual race observation", "target scenario ended before its observations completed")
				}
			}
		}
	}
	if selected["migration-runner-backend-disposal"] {
		runner := observeMigrationDisposal(t, module)
		mixed := observeMixedMigrationDisposal(t, module)
		recordRuntimeTarget(t, e, migrationDisposalTarget(t, module), module)
		e.judge("migration-runner-backend-disposal", "actual-migrate-before-outer-close", runner.ReachedBeforeOuterClose && runner.ReportedUnlockError && runner.Dropped > 0 && runner.Disposed, "dropped runner-class unlock DataRow reports uncertainty and closes its backend BEFORE deferred Store.Close", runner)
		e.judge("migration-runner-backend-disposal", "actual-migrate-mixed-key-unlock", mixed.ReachedBeforeOuterClose && mixed.ReportedUnlockError && mixed.Dropped > 0 && mixed.Disposed && mixed.Error == "", "dropped 8330002 unlock DataRow after 0061 reports uncertainty and closes its backend BEFORE deferred Store.Close, with no 0062 or DISCARD ALL after it", mixed)
	}
	if selected["work-pool-capacity-auth"] {
		runtimeWorkPool(t, e, in, module)
	}
	if selected["work-pool-token-redial"] {
		// The kept four-connection, five-mint stage runs first, so only a replacement's refused
		// sign-in is the redial's causal failure: a mint-count failure reads UNKNOWN. A pass keeps
		// the test's structured observation and is UNKNOWN without it.
		const redial = "TestWorkPoolSignsEachNewConnectionWithItsOwnToken"
		judgeTargetTests(t, e, "work-pool-token-redial", "compiled-target-password-change", module, []string{redial}, map[string][]string{redial: {"sign-in refused after the token change"}}, map[string]func(string) (any, error){redial: readRedialObservation}, "after four work connections and five mints, the changed role password refuses the first token with 28P01 on the work pool's route; after a forced redial each of two held new work backends mints its own token and signs in by password with the changed one")
	}
	e.record("", "scenario-complete", auditPass, "every requested scenario finished", "complete")
}

// runtimePageBoundRefusals records after pageBoundRefusals' join, never before its parallel
// descendants finish. A mutant's own isolated row fails causally only at acceptance or DB access.
func runtimePageBoundRefusals(t *testing.T, e *auditEvidence, in auditInputs, selected map[string]bool) {
	t.Helper()
	wanted, rows := pageBoundRefusals(t, in.broker, in.capacity(t))
	for _, property := range testPageBoundGuards {
		if !selected[property] {
			continue
		}
		var observed []brokerRefusalObservation
		for _, row := range rows {
			if row.Property != property {
				continue
			}
			observed = append(observed, row.brokerRefusalObservation)
		}
		const expected = "every required isolated actual-binary row exits nonzero naming the setting and its guard before database access or listening"
		status := pageBoundGuardVerdict(wanted[property], observed)
		evidence := map[string]any{"wanted": wanted[property], "seen": len(observed), "rows": observed}
		if status == auditUnknown {
			e.unknown(auditProperty(property), "isolated-actual-binary-guard", expected, fieldsOf(evidence))
		} else {
			e.judge(auditProperty(property), "isolated-actual-binary-guard", status == auditPass, expected, evidence)
		}
	}
}

// pageBoundGuardVerdict requires complete coverage before judging a guard. An unrelated
// failure leaves the property UNKNOWN even when a sibling reached the database or accepted.
func pageBoundGuardVerdict(wanted int, rows []brokerRefusalObservation) auditStatus {
	if wanted <= 0 || len(rows) != wanted {
		return auditUnknown
	}
	status := auditPass
	for _, row := range rows {
		if row.Database || row.Listening || row.Exit == 0 {
			status = auditFail
		} else if !row.Refused {
			return auditUnknown
		}
	}
	return status
}

func TestPageBoundGuardVerdictRequiresCompleteRows(t *testing.T) {
	t.Parallel()
	refused := brokerRefusalObservation{Exit: 1, Refused: true}
	database := brokerRefusalObservation{Exit: 1, Database: true}
	listening := brokerRefusalObservation{Exit: 1, Listening: true}
	accepted := brokerRefusalObservation{Exit: 0}
	unrelated := brokerRefusalObservation{Exit: 1}
	for _, tc := range []struct {
		name   string
		wanted int
		rows   []brokerRefusalObservation
		want   auditStatus
	}{
		{"complete refusals", 2, []brokerRefusalObservation{refused, refused}, auditPass},
		{"database reached", 2, []brokerRefusalObservation{refused, database}, auditFail},
		{"listening", 2, []brokerRefusalObservation{refused, listening}, auditFail},
		{"accepted", 2, []brokerRefusalObservation{refused, accepted}, auditFail},
		{"unrelated failure", 2, []brokerRefusalObservation{refused, unrelated}, auditUnknown},
		{"unrelated after acceptance", 2, []brokerRefusalObservation{accepted, unrelated}, auditUnknown},
		{"unrelated before acceptance", 2, []brokerRefusalObservation{unrelated, accepted}, auditUnknown},
		{"missing all rows", 2, nil, auditUnknown},
		{"partial refusals", 2, []brokerRefusalObservation{refused}, auditUnknown},
		{"partial database reached", 2, []brokerRefusalObservation{database}, auditUnknown},
		{"extra refused row", 1, []brokerRefusalObservation{refused, refused}, auditUnknown},
		{"no required rows", 0, nil, auditUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pageBoundGuardVerdict(tc.wanted, tc.rows); got != tc.want {
				t.Errorf("guard verdict = %s, want %s", got, tc.want)
			}
		})
	}
}

// judgeTargetTests judges property in caseName by named real-PostgreSQL tests compiled from the
// tested source; causes names each test's causal failure texts, and observations the reader of
// each passing test's structured observation (runtimeTargetTests).
func judgeTargetTests(t *testing.T, e *auditEvidence, property auditProperty, caseName, module string, names []string, causes map[string][]string, observations map[string]func(string) (any, error), expected string) {
	t.Helper()
	status, observed := runtimeTargetTests(t, module, "./internal/cipher/store", names, causes, observations)
	if status == auditUnknown {
		e.unknown(property, caseName, expected, fieldsOf(observed))
		return
	}
	e.judge(property, caseName, status == auditPass, expected, observed)
}

// workPoolRedialObservation starts the one line TestWorkPoolSignsEachNewConnectionWithItsOwnToken
// logs once its redial has passed (internal/cipher/store/workpool_test.go).
const workPoolRedialObservation = "work-pool redial observation: "

// redialObservation is that line's JSON, read with no field beyond these: backend process ids,
// the SQLSTATE that refused the first token, and each replacement's fresh mints and sign-in
// method. It holds no token, password, role or authority.
type redialObservation struct {
	FirstBackends   []uint32            `json:"first_backends"`
	OldTokenRefusal string              `json:"old_token_refusal"`
	Replacements    []redialReplacement `json:"replacements"`
}

type redialReplacement struct {
	Backend            uint32 `json:"backend"`
	StartedAfterChange bool   `json:"started_after_change"`
	FreshMints         int    `json:"fresh_mints"`
	SignIn             string `json:"sign_in"`
}

// readRedialObservation reads output's one redial observation and answers it when it shows what
// work-pool-token-redial requires: four distinct first backends, the first token refused with
// 28P01, and two distinct new backends, each started after the change with one fresh mint and a
// password sign-in. Its errors quote no value of the output, only counts read from it.
func readRedialObservation(output string) (any, error) {
	var lines []string
	for line := range strings.Lines(output) {
		if _, observation, ok := strings.Cut(line, workPoolRedialObservation); ok {
			lines = append(lines, observation)
		}
	}
	if len(lines) != 1 {
		return nil, fmt.Errorf("%d redial observation lines, want 1", len(lines))
	}
	decoder := json.NewDecoder(strings.NewReader(lines[0]))
	decoder.DisallowUnknownFields()
	var got redialObservation
	if err := decoder.Decode(&got); err != nil || decoder.More() {
		return nil, errors.New("the redial observation is not its allowlisted JSON")
	}
	first := map[uint32]bool{}
	for _, backend := range got.FirstBackends {
		first[backend] = true
	}
	switch {
	case len(got.FirstBackends) != 4 || len(first) != 4:
		return nil, fmt.Errorf("%d first backends, %d distinct, want 4 distinct", len(got.FirstBackends), len(first))
	case got.OldTokenRefusal != "28P01":
		return nil, errors.New("the first token's refusal is not SQLSTATE 28P01")
	case len(got.Replacements) != 2:
		return nil, fmt.Errorf("%d replacements, want 2", len(got.Replacements))
	}
	replaced := map[uint32]bool{}
	for i, replacement := range got.Replacements {
		switch {
		case replacement.Backend == 0 || first[replacement.Backend] || replaced[replacement.Backend]:
			return nil, fmt.Errorf("replacement %d is not a new backend", i+1)
		case !replacement.StartedAfterChange:
			return nil, fmt.Errorf("replacement %d started before the password change", i+1)
		case replacement.FreshMints != 1:
			return nil, fmt.Errorf("replacement %d made %d fresh mints, want 1", i+1, replacement.FreshMints)
		case replacement.SignIn != "scram-sha-256" && replacement.SignIn != "md5" && replacement.SignIn != "password":
			return nil, fmt.Errorf("replacement %d did not sign in by password", i+1)
		}
		replaced[replacement.Backend] = true
	}
	return got, nil
}

var runtimeTestTargets sync.Map

type runtimeTestBuild struct {
	sync.Once
	path, digest string
}

// The target is compiled from the tested source, including each mutant's code, as a static
// CGO_ENABLED=0 binary with the multiprocess tag, so its tagged real-PostgreSQL helpers are in it
// and it runs unchanged inside a contained process.
// A nonzero process exit alone is never a causal failure: each named test must
// have a terminal event, and a failing control must emit its assertion's reason.
// The result keeps, for each failing test, that reason and the output line that
// holds it (targetVerdict), so a reader sees why a control failed.
// observations reads, for each test it names that passes, that test's structured observation from
// its output, which the result keeps; a passing test whose observation is missing or refused is
// UNKNOWN. No other output is kept. A test's output includes its subtests'.
// With one contained, the target runs inside that container (runContained), and a container that
// fails its process limit leaves the result UNKNOWN.
func runtimeTargetTests(t *testing.T, module, pkg string, names []string, causes map[string][]string, observations map[string]func(string) (any, error), contained ...containedOptions) (auditStatus, map[string]any) {
	t.Helper()
	key := module + ":" + pkg
	entry, _ := runtimeTestTargets.LoadOrStore(key, &runtimeTestBuild{})
	build := entry.(*runtimeTestBuild)
	build.Do(func() {
		build.path = filepath.Join(cmdtest.TempDir(t, "runtime-target-tests-"), "target.test")
		cmd := exec.Command("go", "test", "-c", "-tags", "multiprocess", "-trimpath", "-o", build.path, pkg)
		cmd.Dir, cmd.Env = module, append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("compile tested-source %s: %v\n%s", pkg, err, out)
		}
		build.digest = runtimeBinaryDigest(t, build.path)
	})
	if build.path == "" || build.digest == "" {
		t.Fatal("runtime target build incomplete")
	}
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	args := []string{"-test.v=test2json", "-test.run=^(" + strings.Join(quoted, "|") + ")$", "-test.timeout=5m"}
	var out []byte
	var processExit int
	switch len(contained) {
	case 0:
		cmd := exec.Command("go", append([]string{"tool", "test2json", "-t", "-p", pkg, build.path}, args...)...)
		cmd.Dir, cmd.Env = filepath.Join(module, strings.TrimPrefix(pkg, "./")), append(os.Environ(), "GOWORK=off")
		var runErr error
		out, runErr = cmd.Output()
		if runErr != nil && cmd.ProcessState == nil {
			t.Fatal(runErr)
		}
		processExit = cmd.ProcessState.ExitCode()
	case 1:
		options := contained[0]
		options.Binary, options.Args = build.path, args
		got := runContained(t, options)
		if !got.Isolation.Valid || got.OOMKilled {
			return auditUnknown, map[string]any{"reason": "target container failed its process limit", "oom": got.OOMKilled, "isolation_valid": got.Isolation.Valid, "target_sha256": build.digest}
		}
		cmd := exec.Command("go", "tool", "test2json", "-t", "-p", pkg)
		cmd.Stdin = strings.NewReader(got.Output)
		var err error
		out, err = cmd.Output()
		if err != nil {
			return auditUnknown, map[string]any{"reason": "contained target test2json conversion failed"}
		}
		processExit = got.Exit
	default:
		t.Fatal("runtime target accepts at most one contained execution")
	}
	type event struct{ Action, Test, Output string }
	verdicts := map[string]string{}
	outputs := map[string]string{}
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var row event
		err := decoder.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			return auditUnknown, map[string]any{"reason": "target test2json could not be decoded"}
		}
		if row.Action == "pass" || row.Action == "fail" || row.Action == "skip" {
			if row.Test != "" {
				if verdicts[row.Test] != "" {
					return auditUnknown, map[string]any{"reason": "duplicate named terminal event"}
				}
				verdicts[row.Test] = row.Action
			}
		}
		for _, name := range names {
			if row.Test == name || strings.HasPrefix(row.Test, name+"/") {
				outputs[name] += row.Output
			}
		}
	}
	status, matched, unknown := targetVerdict(names, verdicts, outputs, causes)
	if unknown != nil {
		return auditUnknown, unknown
	}
	if processExit != 0 && status == auditPass {
		return auditUnknown, map[string]any{"reason": "target process failed outside the named assertions"}
	}
	result := map[string]any{"tests": verdicts, "target_sha256": build.digest, "source_module": module, "contained": len(contained) == 1, "resource_scenario_complete": bytes.Contains(out, []byte("RESOURCE_SCENARIO_COMPLETE"))}
	if len(matched) > 0 {
		result["causal_assertions"] = matched
	}
	kept := map[string]any{}
	for name, read := range observations {
		if verdicts[name] != "pass" {
			continue
		}
		observed, err := read(outputs[name])
		if err != nil {
			return auditUnknown, map[string]any{"test": name, "terminal": "pass", "reason": "structured observation: " + err.Error()}
		}
		kept[name] = observed
	}
	if len(kept) > 0 {
		result["observations"] = kept
	}
	return status, result
}

// causalMatch is the declared cause a failing named test's output held, and the line that held it.
type causalMatch struct {
	Cause string `json:"cause"`
	Line  string `json:"line"`
}

// targetVerdict judges names from their terminal events and outputs: PASS when each passed, FAIL
// when one failed by a declared cause, whose match it keeps, and otherwise UNKNOWN with the reason.
func targetVerdict(names []string, verdicts, outputs map[string]string, causes map[string][]string) (auditStatus, map[string]causalMatch, map[string]any) {
	status := auditPass
	matched := map[string]causalMatch{}
	for _, name := range names {
		switch verdicts[name] {
		case "pass":
		case "fail":
			match, causal := causalAssertion(outputs[name], causes[name])
			if !causal {
				return auditUnknown, nil, map[string]any{"test": name, "terminal": "fail", "reason": "no declared causal assertion"}
			}
			matched[name] = match
			status = auditFail
		default:
			return auditUnknown, nil, map[string]any{"test": name, "terminal": verdicts[name], "reason": "missing or skipped named target test"}
		}
	}
	return status, matched, nil
}

// causalAssertion answers the first line of output that holds one of causes, trimmed of the
// indentation go test gives it, with the cause it holds.
func causalAssertion(output string, causes []string) (causalMatch, bool) {
	for line := range strings.Lines(output) {
		for _, cause := range causes {
			if strings.Contains(line, cause) {
				return causalMatch{Cause: cause, Line: strings.TrimSpace(line)}, true
			}
		}
	}
	return causalMatch{}, false
}

func runtimeWorkPool(t *testing.T, e *auditEvidence, in auditInputs, module string) {
	t.Helper()
	names := []string{"TestWorkPoolReusesFourConnectionsAndKeepsRequestCapacity", "TestWorkPoolSignsEachNewConnectionWithItsOwnToken", "TestWorkPoolCannotConnectWithoutItsMintedToken", "TestWorkPoolConnectionFailureNeverUsesTheRequestPool"}
	causes := map[string][]string{
		names[0]: {"grant-log read with work saturated"},
		names[1]: {"password authentication failed", "minted ", "work connection signed in as"},
		names[2]: {"work connection with its minted password"},
		names[3]: {"grant-log sign-in failure"},
	}
	status, observed := runtimeTargetTests(t, module, "./internal/cipher/store", names, causes, nil)
	if status == auditUnknown {
		e.unknown("work-pool-capacity-auth", "compiled-target-auth-and-capacity", "actual connection authentication, four work connections, closure and no request fallback", fieldsOf(observed))
		return
	}
	binary := in.capacity(t)
	capacity := runtimeGrantLogCapacity(t, binary)
	observed["binary_sha256"] = runtimeBinaryDigest(t, binary)
	observed["bound"] = capacityPageBound
	observed["holders_needed"] = store.WorkPoolSize
	observed["holders_reached"] = capacityPageBound + 1
	observed["http_work_waiters"] = capacity.work
	observed["lag_sample_held"] = capacity.sampleHeld
	observed["lag_sample_completed"] = capacity.sampleCompleted
	observed["authenticated_request_status"] = capacity.request
	observed["http_consumers_complete"] = !capacity.incomplete
	if capacity.incomplete || !capacity.sampleTaken {
		e.unknown("work-pool-capacity-auth", "compiled-target-auth-and-real-http", "every real grant-log consumer returns an HTTP status and a real lag sample reaches its hold", fieldsOf(observed))
		return
	}
	e.judge("work-pool-capacity-auth", "compiled-target-auth-and-real-http", status == auditPass && capacity.work == capacityPageBound && capacity.sampleHeld && capacity.sampleCompleted && capacity.request == http.StatusOK, "three real grant-log consumers and the real lag sample, held at its Execute, occupy every work connection and nothing else; authenticated requests retain request capacity; new work connections retain the token-minter hook", observed)
}

// grantLogCapacity is what the bound-3 real HTTP scenario observed: page consumers, the
// authenticated request, and the actual sampler's hold and completion.
type grantLogCapacity struct {
	work, request                            int
	incomplete                               bool
	sampleTaken, sampleHeld, sampleCompleted bool
}

type grantLogResult struct {
	status   int
	complete bool
}

func grantLogConsumer(done chan<- grantLogResult, request func() int) {
	result := grantLogResult{}
	defer func() { done <- result }()
	result.status = request()
	result.complete = true
}

func TestGrantLogConsumerReportsIncompleteAfterGoexit(t *testing.T) {
	t.Parallel()
	done := make(chan grantLogResult, 1)
	go grantLogConsumer(done, func() int {
		runtime.Goexit()
		return 0
	})
	if got := testwait.Receive(t, "grant-log consumer completion after Goexit", done); got.complete || got.status != 0 {
		t.Fatalf("consumer completion after Goexit = %+v", got)
	}
}

// runtimeGrantLogCapacity starts the tested broker on a request pool of two connections, through
// a relay of its own, with its audit export on against the Cloud Storage stand, so its real lag
// sampler samples on the work pool. It holds every work connection with real work acquisitions:
// the bound's grant-log consumers, blocked on an access-exclusive lock of the audit table, and a
// lag sample held at its wire Execute before it reads anything, timed to a sample that ticks with
// no export round, so no round's read meets the lock. An authenticated request must then be
// answered on request capacity. The lock and the sample are let go after it, the sample after the
// lock so its reads meet none, and each consumer and the sample must finish.
func runtimeGrantLogCapacity(t *testing.T, binary string) grantLogCapacity {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := storetest.URL(t)
	brokerURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	// testdb.DatabaseURL keeps the other query pairs byte for byte, which url.Values.Encode would not.
	brokerDSN := testdb.DatabaseURL(*brokerURL, strings.TrimPrefix(brokerURL.Path, "/"), "pool_max_conns=2")
	relay := pgrelay.Start(t, brokerURL.Host)
	through, err := relay.URL(brokerDSN)
	if err != nil {
		t.Fatal(err)
	}
	storage := newExportStorage(t)
	f := newApprovalFixture(t)
	f.binary = binary
	env := append(f.signInEnv(), "BROKER_API_ACCOUNTS=dispatch="+approvalDispatchAccount+" access-review="+partitionAuditReviewer,
		"BROKER_AUDIT_EXPORT_BUCKET=audit-runtime", "BROKER_AUDIT_TEST_GCS_URL="+storage.server.URL, capacityPageBoundEnv)
	started := time.Now()
	process := f.start(t, through, "http://127.0.0.1:0", env...)
	base := "http://" + process.Addr
	pods := podBroker{t: t, base: base, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	launcher := pods.logIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.enroll(launcher, "work-capacity-authenticated", approvalPodAccount, "")
	pods.ask(pod, approvalSecretName)
	db := connectToBroker(t, dsn)
	var requestID string
	if err := db.QueryRow(ctx, "select id::text from requests where enrollment_id=$1 limit 1", pod.enrollmentID).Scan(&requestID); err != nil {
		t.Fatal(err)
	}
	// The exporter samples as it starts and every LagSampleInterval, and runs a round as it starts
	// and every ExportInterval, two sample intervals: a sample an odd number of intervals after the
	// first ticks with no round.
	auditWait(auditexport.LagSampleInterval, func() bool { return len(lagSampleStarts(relay, started)) > 0 })
	tick, sampled := nextLagSample(relay, started, 5*time.Second)
	if !sampled {
		t.Fatal("the relay saw no lag sample of the capacity broker")
	}
	if first := lagSampleStarts(relay, started)[0]; tick.Sub(first).Round(auditexport.LagSampleInterval)/auditexport.LagSampleInterval%2 == 0 {
		tick = tick.Add(auditexport.LagSampleInterval)
	}
	timer := time.NewTimer(time.Until(tick.Add(-3 * time.Second)))
	<-timer.C
	sampler := holdLagSampler(relay)
	defer sampler.stop()
	result := grantLogCapacity{sampleTaken: sampler.await(10 * time.Second)}
	if !result.sampleTaken {
		return result
	}
	admin := connectToBroker(t, storetest.AdminURL(t, dsn))
	holder, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, "lock table audit in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	observer := connectToBroker(t, storetest.AdminURL(t, dsn))
	client := ciphertest.NewClient(t, base, process.Addr)
	client.UIToken = f.issuer.Mint(t, f.podKey, f.issuer.Claims(partitionAuditReviewer, approvalPodAudience))
	period := url.Values{"since": {time.Now().Add(-72 * time.Hour).UTC().Format(time.RFC3339)}, "until": {time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)}, "limit": {"1"}}
	done := make(chan grantLogResult, capacityPageBound)
	for range capacityPageBound {
		go grantLogConsumer(done, func() int {
			status, _ := client.UI(t, http.MethodGet, "/v1/grant-log?"+period.Encode(), nil)
			return status
		})
	}
	auditWait(15*time.Second, func() bool {
		if err := observer.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and query like $2 and $1=any(pg_blocking_pids(pid))`, int32(holder.Conn().PgConn().PID()), grantLogPageSQLPrefix+"%").Scan(&result.work); err != nil {
			t.Fatal(err)
		}
		return result.work == capacityPageBound
	})
	result.request, _ = client.Session(t, pod.key, pod.enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
	result.sampleHeld = sampler.intact(time.Now())
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	sampler.letGo()
	for range capacityPageBound {
		got := testwait.Receive(t, "real grant-log consumer after work release", done)
		if !got.complete {
			result.incomplete = true
		} else if got.status != http.StatusOK {
			t.Fatalf("grant-log consumer=%d", got.status)
		}
	}
	// The held sample's own transaction, on its relay connection, reads and commits once let go.
	result.sampleCompleted = auditWait(10*time.Second, func() bool {
		for _, tx := range relay.Transactions() {
			if tx.Conn == sampler.Conn && !tx.Begin.After(sampler.At) && !tx.End.IsZero() && sourceKindOf(tx) == "sampler" {
				return true
			}
		}
		return false
	})
	return result
}

// A passing redial row keeps the store test's one allowlisted observation only when it shows
// four first backends, the first token refused with 28P01, and two new backends that each made one
// fresh mint and signed in by password after the change; anything else, an added field included,
// is no observation.
func TestTheRedialObservationMustShowEachNewBackendsOwnMintAndPasswordSignIn(t *testing.T) {
	t.Parallel()
	valid := redialObservation{
		FirstBackends:   []uint32{11, 12, 13, 14},
		OldTokenRefusal: "28P01",
		Replacements: []redialReplacement{
			{Backend: 21, StartedAfterChange: true, FreshMints: 1, SignIn: "scram-sha-256"},
			{Backend: 22, StartedAfterChange: true, FreshMints: 1, SignIn: "scram-sha-256"},
		},
	}
	logged := func(change func(*redialObservation)) string {
		got := valid
		got.FirstBackends = append([]uint32(nil), valid.FirstBackends...)
		got.Replacements = append([]redialReplacement(nil), valid.Replacements...)
		if change != nil {
			change(&got)
		}
		line, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		return "=== RUN   TestWorkPoolSignsEachNewConnectionWithItsOwnToken\n    workpool_test.go:227: " + workPoolRedialObservation + string(line) + "\n--- PASS: TestWorkPoolSignsEachNewConnectionWithItsOwnToken (0.40s)\n"
	}
	got, err := readRedialObservation(logged(nil))
	if err != nil || !reflect.DeepEqual(got, valid) {
		t.Fatalf("valid observation = %+v, %v; want %+v", got, err, valid)
	}
	for name, output := range map[string]string{
		"no observation":       "--- PASS: TestWorkPoolSignsEachNewConnectionWithItsOwnToken (0.40s)\n",
		"two observations":     logged(nil) + logged(nil),
		"an added field":       strings.Replace(logged(nil), `"old_token_refusal"`, `"password":"x","old_token_refusal"`, 1),
		"three first backends": logged(func(o *redialObservation) { o.FirstBackends = o.FirstBackends[:3] }),
		"no 28P01":             logged(func(o *redialObservation) { o.OldTokenRefusal = "08006" }),
		"one replacement":      logged(func(o *redialObservation) { o.Replacements = o.Replacements[:1] }),
		"a reused backend":     logged(func(o *redialObservation) { o.Replacements[0].Backend = 12 }),
		"one backend twice":    logged(func(o *redialObservation) { o.Replacements[1].Backend = 21 }),
		"an earlier backend":   logged(func(o *redialObservation) { o.Replacements[1].StartedAfterChange = false }),
		"no fresh mint":        logged(func(o *redialObservation) { o.Replacements[0].FreshMints = 0 }),
		"a trusted sign-in":    logged(func(o *redialObservation) { o.Replacements[1].SignIn = "trust" }),
	} {
		if got, err := readRedialObservation(output); err == nil {
			t.Errorf("observation with %s = %+v, want it refused", name, got)
		}
	}
}

// A failing named test is causal only by a declared assertion. The evidence keeps the cause it
// matched and the line of its output that held it, so a reader can see why a control failed: the
// first such line, whole, and no other line of the output. A failure with no declared assertion,
// or a named test with no terminal event, stays UNKNOWN and keeps nothing.
func TestATargetFailureIsCausalOnlyByADeclaredAssertionAndKeepsItsLine(t *testing.T) {
	t.Parallel()
	const redial = "TestWorkPoolSignsEachNewConnectionWithItsOwnToken"
	output := "=== RUN   " + redial + "\n" +
		"    workpool_test.go:153: minted 4 tokens, want request Open's one and four work connections\n" +
		"    workpool_test.go:197: replacement work connection 1: sign-in refused after the token change (SQLSTATE 28P01), want it signed in with the changed token: refused\n" +
		"--- FAIL: " + redial + " (0.40s)\n"
	failed := map[string]string{redial: "fail"}
	outputs := map[string]string{redial: output}
	status, matched, unknown := targetVerdict([]string{redial}, failed, outputs, map[string][]string{redial: {"sign-in refused after the token change"}})
	want := causalMatch{Cause: "sign-in refused after the token change", Line: "workpool_test.go:197: replacement work connection 1: sign-in refused after the token change (SQLSTATE 28P01), want it signed in with the changed token: refused"}
	if status != auditFail || unknown != nil || matched[redial] != want {
		t.Fatalf("a declared failure = %s, %+v, %v; want FAIL keeping %+v", status, matched, unknown, want)
	}
	if _, matched, _ := targetVerdict([]string{redial}, failed, outputs, map[string][]string{redial: {"minted ", "sign-in refused after the token change"}}); matched[redial].Cause != "minted " || !strings.HasPrefix(matched[redial].Line, "workpool_test.go:153: minted 4 tokens") {
		t.Errorf("with two declared assertions the kept match is %+v; want the first line that holds either", matched[redial])
	}
	if status, matched, unknown := targetVerdict([]string{redial}, failed, outputs, map[string][]string{redial: {"grant-log read with work saturated"}}); status != auditUnknown || matched != nil || unknown["reason"] != "no declared causal assertion" {
		t.Errorf("a failure with no declared assertion = %s, %+v, %v; want UNKNOWN keeping nothing", status, matched, unknown)
	}
	if status, _, unknown := targetVerdict([]string{redial}, map[string]string{}, outputs, nil); status != auditUnknown || unknown["reason"] != "missing or skipped named target test" {
		t.Errorf("a named test with no terminal event = %s, %v; want UNKNOWN", status, unknown)
	}
	if status, matched, unknown := targetVerdict([]string{redial}, map[string]string{redial: "pass"}, outputs, nil); status != auditPass || len(matched) != 0 || unknown != nil {
		t.Errorf("a passing named test = %s, %+v, %v; want PASS keeping no match", status, matched, unknown)
	}
}
