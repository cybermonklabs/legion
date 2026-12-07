//go:build multiprocess

package main

//ci:builds packages/envoy ./internal/cipher/store ./internal/cipher/store/advisory runtimeTargetTests compiles named real-PostgreSQL target tests from each head/control source, not from the unmodified driver's imports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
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
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func TestAuditRuntimeMaintenancePrerequisite(t *testing.T) {
	// Not parallel: the scenario measures the previous broker's real 300-second startup bound.
	if !auditChild() {
		runAuditScenario(t, "maintenance")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	selected := runtimeProperties(t, "migration-history", "old-boot-during-index", "invalid-index-retry", "work-pool-capacity-auth", "migration-runner-exclusion", "migration-runner-idle", "migration-runner-backend-disposal")
	module := filepath.Join(in.source, "packages/envoy")
	if selected["migration-history"] {
		status, observed := runtimeTargetTests(t, module, "./internal/cipher/store", []string{"TestMigrateWidensTheBaseRunners57VersionsWithoutChangingTheirHistory", "TestMigrateAppliesLateTimestampFilesOnceInPendingOrder"}, nil)
		if status == auditUnknown {
			e.unknown("migration-history", "named-target-tests", "both named target tests pass", fieldsOf(observed))
		} else {
			e.judge("migration-history", "named-target-tests", status == auditPass, "57 original identities, bigint widening and late timestamp order preserved", observed)
		}
	}
	if selected["migration-runner-exclusion"] || selected["migration-runner-idle"] || selected["invalid-index-retry"] {
		binary := maintenanceBrokerFrom(t, module, false)
		recordRuntimeTarget(t, e, binary, module)
		if selected["migration-runner-exclusion"] || selected["migration-runner-idle"] {
			t.Run("two-real-commands", func(t *testing.T) { runTwoMigrationCommands(t, binary, e) })
		}
		if selected["invalid-index-retry"] {
			completed := false
			t.Run("actual-interrupt-and-repair", func(t *testing.T) { runInterruptedBuildRepair(t, binary); completed = true })
			if completed {
				e.record("invalid-index-retry", "actual-interrupt-and-repair", auditPass, "interrupted build is INVALID and unrecorded; the next real command repairs and records it", map[string]any{"completed": true})
			} else {
				e.unknown("invalid-index-retry", "actual-interrupt-and-repair", "complete actual process proof", "target scenario ended before its observations completed")
			}
		}
	}
	if selected["old-boot-during-index"] {
		// The old serving process is the binary production runs during the roll: the broker the
		// build extracted from the pinned production image, never a rebuild or the merge base.
		if in.previous == "" {
			e.unknown("old-boot-during-index", "long-concurrent-build", "the pinned production image's broker serves during the build", "the build extracted no previous serving broker; its previous/manifest.json says why")
		} else {
			binary := maintenanceBrokerFrom(t, module, true)
			recordRuntimeTarget(t, e, binary, module)
			old := previousBrokerIdentity(t, in.previous)
			t.Run("long-concurrent-build", func(t *testing.T) { runLongConcurrentBuild(t, binary, in.previous, old, e) })
		}
	}
	if selected["migration-runner-backend-disposal"] {
		got := observeMigrationDisposal(t, module)
		recordRuntimeTarget(t, e, migrationDisposalTarget(t, module), module)
		e.judge("migration-runner-backend-disposal", "actual-migrate-before-outer-close", got.ReachedBeforeOuterClose && got.ReportedUnlockError && got.Dropped > 0 && got.Disposed, "dropped unlock DataRow reports uncertainty and closes its backend BEFORE deferred Store.Close", got)
	}
	if selected["work-pool-capacity-auth"] {
		runtimeWorkPool(t, e, in, module)
	}
	e.record("", "scenario-complete", auditPass, "every requested scenario finished", "complete")
}

var runtimeTestTargets sync.Map

type runtimeTestBuild struct {
	sync.Once
	path, digest string
}

// The target is compiled from the tested source, including each mutant's code.
// A nonzero process exit alone is never a causal failure: each named test must
// have a terminal event, and a failing control must emit its assertion's reason.
func runtimeTargetTests(t *testing.T, module, pkg string, names []string, causes map[string][]string) (auditStatus, map[string]any) {
	t.Helper()
	key := module + ":" + pkg
	entry, _ := runtimeTestTargets.LoadOrStore(key, &runtimeTestBuild{})
	build := entry.(*runtimeTestBuild)
	build.Do(func() {
		build.path = filepath.Join(cmdtest.TempDir(t, "runtime-target-tests-"), "target.test")
		cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", build.path, pkg)
		cmd.Dir, cmd.Env = module, append(os.Environ(), "GOWORK=off")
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
	cmd := exec.Command("go", "tool", "test2json", "-t", "-p", pkg, build.path, "-test.v=test2json", "-test.run=^("+strings.Join(quoted, "|")+")$", "-test.timeout=5m")
	cmd.Dir, cmd.Env = filepath.Join(module, strings.TrimPrefix(pkg, "./")), append(os.Environ(), "GOWORK=off")
	out, runErr := cmd.Output()
	if runErr != nil && cmd.ProcessState == nil {
		t.Fatal(runErr)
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
		if row.Test != "" {
			outputs[row.Test] += row.Output
		}
	}
	status := auditPass
	for _, name := range names {
		switch verdicts[name] {
		case "pass":
		case "fail":
			causal := false
			for _, cause := range causes[name] {
				if strings.Contains(outputs[name], cause) {
					causal = true
				}
			}
			if !causal {
				return auditUnknown, map[string]any{"test": name, "terminal": "fail", "reason": "no declared causal assertion"}
			}
			status = auditFail
		default:
			return auditUnknown, map[string]any{"test": name, "terminal": verdicts[name], "reason": "missing or skipped named target test"}
		}
	}
	if cmd.ProcessState.ExitCode() != 0 && status == auditPass {
		return auditUnknown, map[string]any{"reason": "target process failed outside the named assertions"}
	}
	return status, map[string]any{"tests": verdicts, "target_sha256": build.digest, "source_module": module}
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
	status, observed := runtimeTargetTests(t, module, "./internal/cipher/store", names, causes)
	if status == auditUnknown {
		e.unknown("work-pool-capacity-auth", "compiled-target-auth-and-capacity", "actual connection authentication, four work connections, closure and no request fallback", fieldsOf(observed))
		return
	}
	capacity := runtimeGrantLogCapacity(t, in.broker)
	observed["http_work_waiters"] = capacity.work
	observed["authenticated_request_status"] = capacity.request
	observed["http_consumers_complete"] = !capacity.incomplete
	if capacity.incomplete {
		e.unknown("work-pool-capacity-auth", "compiled-target-auth-and-real-http", "every real grant-log consumer returns an HTTP status", fieldsOf(observed))
		return
	}
	e.judge("work-pool-capacity-auth", "compiled-target-auth-and-real-http", status == auditPass && capacity.work == 4 && capacity.request == http.StatusOK, "four real grant-log consumers occupy only work capacity; authenticated requests retain request capacity; new work connections retain the token-minter hook", observed)
}

type grantLogCapacity struct {
	work, request int
	incomplete    bool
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

func runtimeGrantLogCapacity(t *testing.T, binary string) grantLogCapacity {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := storetest.URL(t)
	brokerURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	settings := brokerURL.Query()
	settings.Set("pool_max_conns", "2")
	brokerURL.RawQuery = settings.Encode()
	f := newApprovalFixture(t)
	f.binary = binary
	const reviewer = "system:serviceaccount:example:access-review"
	env := append(f.signInEnv(), "BROKER_API_ACCOUNTS=dispatch="+approvalDispatchAccount+" access-review="+reviewer)
	process := f.start(t, brokerURL.String(), "http://127.0.0.1:0", env...)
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
	holder, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, "lock table audit in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	observer := connectToBroker(t, dsn)
	client := ciphertest.NewClient(t, base, process.Addr)
	client.UIToken = f.issuer.Mint(t, f.podKey, f.issuer.Claims(reviewer, approvalPodAudience))
	period := url.Values{"since": {time.Now().Add(-72 * time.Hour).UTC().Format(time.RFC3339)}, "until": {time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)}, "limit": {"1"}}
	done := make(chan grantLogResult, 4)
	for range 4 {
		go grantLogConsumer(done, func() int {
			status, _ := client.UI(t, http.MethodGet, "/v1/grant-log?"+period.Encode(), nil)
			return status
		})
	}
	result := grantLogCapacity{}
	auditWait(15*time.Second, func() bool {
		if err := observer.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and query like '%left join enrollments e on e.id = a.enrollment_id%' and $1=any(pg_blocking_pids(pid))`, int32(holder.Conn().PgConn().PID())).Scan(&result.work); err != nil {
			t.Fatal(err)
		}
		return result.work == 4
	})
	result.request, _ = client.Session(t, pod.key, pod.enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		got := testwait.Receive(t, "real grant-log consumer after work release", done)
		if !got.complete {
			result.incomplete = true
		} else if got.status != http.StatusOK {
			t.Fatalf("grant-log consumer=%d", got.status)
		}
	}
	return result
}
