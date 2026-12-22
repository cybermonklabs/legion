//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func controlV87Overlap(t *testing.T, db earlyV87Databases) {
	t.Helper()
	driver, root := os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_DRIVER"), os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_ROOT")
	readyFile := filepath.Join(composedEvidence(t), "v87-overlap-ready.json")
	cmd := exec.CommandContext(testwait.Context(t), driver, "-test.run", "^TestComposedWorkflowsSealV87$", "-test.count=1", "-test.v")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), testbuild.RootEnv+"="+root, testbuild.PrebuiltEnv+"="+filepath.Join(filepath.Dir(driver), "bin"),
		"LEGION_E2E_COMPOSED_TRANSFER_DAEMON="+db.daemon, "LEGION_E2E_COMPOSED_TRANSFER_DISPATCH="+db.dispatch,
		"LEGION_E2E_COMPOSED_EARLY_SEAL=overlap")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	// A process the probe starts can keep the output pipes open after the probe exits; its
	// return must not wait on them.
	cmd.WaitDelay = 30 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = input.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("the earlier overlap probe did not stop cleanly: %v", err)
		}
		composedCapture(t, "v87-overlap-old-boot.log", log.String(), db.daemon, "<private daemon fixture>", db.dispatch, "<private Dispatch fixture>")
	}()
	var ready struct {
		Writer, Project, Dispatch, Daemon string
	}
	testwait.Eventually(t, "v28.13.1 to serve during the overlap probe", func() bool {
		data, err := os.ReadFile(readyFile)
		return err == nil && json.Unmarshal(data, &ready) == nil && ready.Daemon != ""
	})
	if ready.Writer != pausedV87Predecessor || ready.Project != db.project || ready.Dispatch == "" || !v87Health(t, ready.Daemon) {
		t.Fatal("overlap probe did not observe the v28.13.1 daemon serving its own project")
	}
	t.Logf("v87 overlap: v28.13.1 serves %s at %s; reading its rows", ready.Project, ready.Daemon)
	before := snapshotV87(t, db.daemon, db.project)
	// The two daemons meet at the project's hold in PostgreSQL, which the candidate's boot takes
	// after it settles its Dispatch credential. That credential is the broker's, which the earlier
	// release's Dispatch does not hold, so the candidate settles it against a Dispatch of its own.
	nats := os.Getenv(liveNATSURLEnv)
	board := newScratchDispatch(t, liveCLICheckout(t), testbuild.EnvoyBinary(t, "./cmd/dispatch"),
		testdb.PlainDatabase(t, "dispatch_v87_overlap"), t.TempDir())
	board.natsURL, board.env = nats, sharedScratchBroker().dispatchEnv()
	t.Cleanup(func() { board.stop() })
	board.start()
	cfg := workflowConfig(t, nats)
	cfg.Project, cfg.PostgresDSN, cfg.DispatchURL = db.project, db.daemon, board.base
	cfg.Projects = map[string]config.Project{db.project: {}}
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.projectLockWait = holdTries(2)
	o.workflowTokens = &workflowTokenRecorder{}
	bootLog := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(composedEvidence(t), "v87-overlap-candidate-boot.log")), nil))
	t.Log("v87 overlap: booting the candidate beside it")
	second := startBoot(t, cfg, o, bootLog)
	var refused error
	select {
	case refused = <-second.answers:
	case <-time.After(3 * time.Minute):
		t.Fatal("v87 overlap: the candidate boot neither refused nor served within 3 minutes; see v87-overlap-candidate-boot.log")
	}
	if !errors.Is(refused, store.ErrProjectHeld) {
		t.Fatalf("overlap probe: candidate did not refuse the real earlier process's project lock: %v", refused)
	}
	after := snapshotV87(t, db.daemon, db.project)
	if !slices.Equal(before.Versions, after.Versions) || !slices.Equal(before.Claims, after.Claims) || len(rt.CallsOf("Spawn"))+len(rt.CallsOf("Resume")) != 0 || !v87Health(t, ready.Daemon) {
		t.Fatal("overlap probe's candidate acted on the earlier project's database or stopped its daemon")
	}
	t.Fatal("v87 overlap refused: earlier daemon still served the same project and the candidate could not boot")
}

func v87Health(t *testing.T, base string) bool {
	t.Helper()
	check, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(check, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode == http.StatusOK
}

func v87ReviewFixture(t *testing.T, db earlyV87Databases) earlyV87Issue {
	t.Helper()
	for _, row := range db.issues {
		if row.Form == "legacy-reviewing" && row.Role == "reviewer" && row.Entry > 0 && row.Claim != "" {
			return row
		}
	}
	t.Fatal("v87 reviewer control lacks the observed pre-plan reviewer entry")
	return earlyV87Issue{}
}

func plantV87LostReviewClaim(t *testing.T, db earlyV87Databases) {
	t.Helper()
	old := v87ReviewFixture(t, db)
	conn, err := connectV87Database(t, db.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tag, err := conn.Exec(t.Context(), `delete from claims where token = $1 and issue = $2`, old.Claim, old.Issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("v87 reviewing-claim plant did not remove its one claim: %v", err)
	}
}

// plantV87LostIssueRecord deletes the admitted boundary issue, which holds no claim, after the
// before snapshot read it: the red of the "no record is deleted" check (assertV87NoRecordDeleted),
// which must name it.
func plantV87LostIssueRecord(t *testing.T, db earlyV87Databases) {
	t.Helper()
	key := db.settled["admitted"]
	conn, err := connectV87Database(t, db.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tag, err := conn.Exec(t.Context(), `delete from issues where key = $1 and phase = 'admitted'
		and not exists (select 1 from claims where issue = $1)`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("v87 record-loss plant did not delete the one admitted issue %q: %v", key, err)
	}
}

// assertV87StoredPause compares the paused copy with the earlier controller's receipt: the same
// pause, still open, by that controller's session. The v87-ended-pause control ends it first.
func assertV87StoredPause(t *testing.T, db earlyV87Databases) {
	t.Helper()
	conn, err := connectV87Database(t, db.pausedDaemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var open int
	if err := conn.QueryRow(t.Context(), `select count(*) from project_pauses where id = $1 and project = $2
		and ended_at is null and by_kind = 'controller' and by_session = $3`, db.pause, db.project, db.pauseSession).Scan(&open); err != nil {
		t.Fatalf("v87 read the stored pause of the paused copy: %v", err)
	}
	if open != 1 {
		t.Fatalf("v87 stored pause ended before candidate boot: pause %d by controller session %s is not open", db.pause, db.pauseSession)
	}
}

// assertV87LaunchesOnce fails when a claim that the first boot launched launches again in the
// second boot: the claim would then launch two times.
func assertV87LaunchesOnce(t *testing.T, first, second []fake.Call) {
	t.Helper()
	launched := map[string]int{}
	for _, call := range first {
		if call.Method == "Spawn" || call.Method == "Resume" {
			launched[string(call.Spec.Claim)]++
		}
	}
	for _, call := range second {
		if (call.Method == "Spawn" || call.Method == "Resume") && launched[string(call.Spec.Claim)] > 0 {
			t.Fatalf("v87 repeated launch of the same entered claim %s: first boot %d, then again in the paused boot",
				call.Spec.Claim, launched[string(call.Spec.Claim)])
		}
	}
}

// replayLaunches has rt take each Spawn and Resume of calls again, with the same spec and the same
// previous locator, through rt's own call path, which records each call before it answers: a
// control's second launch of a claim, in the record that a launch check reads. The answers do not
// matter.
func replayLaunches(t *testing.T, rt *fake.Runtime, calls []fake.Call) {
	t.Helper()
	for _, call := range calls {
		switch call.Method {
		case "Spawn":
			_, _ = rt.Spawn(t.Context(), call.Spec)
		case "Resume":
			_, _ = rt.Resume(t.Context(), call.Previous, call.Spec)
		}
	}
}
