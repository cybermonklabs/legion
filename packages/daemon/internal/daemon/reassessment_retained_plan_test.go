//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type reassessmentWriterReceipt struct {
	Writer       string                 `json:"writer"`
	Project      string                 `json:"project"`
	Issue        string                 `json:"issue"`
	Title        string                 `json:"title"`
	Spec         string                 `json:"spec"`
	Artifact     string                 `json:"artifact"`
	Version      int                    `json:"version"`
	Generation   uint64                 `json:"generation"`
	Task         string                 `json:"task"`
	GivenBy      claim.Token            `json:"given_by"`
	Pull         int                    `json:"pull"`
	Head         string                 `json:"head"`
	Merge        string                 `json:"merge"`
	LaterVersion int                    `json:"later_version"`
	LaterSource  string                 `json:"later_source"`
	Later        uint64                 `json:"later_generation"`
	Assessment   record.ProductionCheck `json:"assessment"`
	Tester       claim.Token            `json:"tester"`
}

func TestRetainedReassessmentFromTheReleasedPlanWriter(t *testing.T) {
	const writer = "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7"
	previousDriver := os.Getenv("LEGION_E2E_REASSESSMENT_WRITER_DRIVER")
	previousRoot := os.Getenv("LEGION_E2E_REASSESSMENT_WRITER_ROOT")
	currentRoot := os.Getenv(testbuild.RootEnv)
	if !filepath.IsAbs(previousDriver) || !filepath.IsAbs(previousRoot) || !filepath.IsAbs(currentRoot) {
		t.Fatal("the retained reassessment needs the exact previous writer and both source trees")
	}
	natsURL := workflowNATS(t)
	proof := newLiveProofWith(t, natsURL, false, false)
	dispatchDSN := testdb.PlainDatabase(t, "dispatch_reassessment_transfer")
	receiptPath := filepath.Join(t.TempDir(), "selected-plan.json")
	cmd := exec.CommandContext(t.Context(), previousDriver, "-test.run", "^TestSelectReassessmentPlanWithEarlierWriter$", "-test.count=1", "-test.v")
	cmd.Dir = previousRoot
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if key != testbuild.RootEnv && key != testbuild.PrebuiltEnv {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, testbuild.RootEnv+"="+previousRoot, testbuild.PrebuiltEnv+"="+filepath.Join(filepath.Dir(previousDriver), "bin"),
		"LEGION_E2E_REASSESSMENT_TRANSFER_DAEMON="+proof.cfg.PostgresDSN,
		"LEGION_E2E_REASSESSMENT_TRANSFER_DISPATCH="+dispatchDSN,
		"LEGION_E2E_REASSESSMENT_TRANSFER_NATS="+natsURL,
		"LEGION_E2E_REASSESSMENT_TRANSFER_RECEIPT="+receiptPath)
	output, err := cmd.CombinedOutput()
	log := strings.NewReplacer(proof.cfg.PostgresDSN, "<daemon fixture>", dispatchDSN, "<Dispatch fixture>").Replace(string(output))
	if err != nil || !strings.Contains(log, "EARLIER_WRITER_SELECTION committed ") {
		t.Fatalf("run the released plan selection: %v\n%s", err, log)
	}
	t.Log(log)
	var receipt reassessmentWriterReceipt
	body, err := os.ReadFile(receiptPath)
	if err != nil || json.Unmarshal(body, &receipt) != nil || receipt.Writer != writer || receipt.Project == "" || receipt.Issue == "" ||
		receipt.Generation != 1 || receipt.Version != 1 || receipt.Spec == "" || receipt.Artifact == "" || receipt.Task == "" ||
		receipt.Pull <= 0 || receipt.Head != stepRecordsHead || receipt.GivenBy == "" || receipt.Tester == "" ||
		receipt.Merge != doneByChecksMergeCommit || receipt.Later <= receipt.Generation || receipt.LaterVersion <= receipt.Version || receipt.LaterSource == "" ||
		!receipt.Assessment.Open() || receipt.Assessment.LookOpen || receipt.Assessment.WakeAt == nil {
		t.Fatalf("the writer did not return its selected-plan receipt: %v, %+v", err, receipt)
	}
	var selectedArtifact, givenBy, selectedSource string
	if err := proof.st.Pool().QueryRow(t.Context(), `select artifact_id, given_by, source from issue_plans where issue = $1 and generation = $2 and version = $3`,
		receipt.Issue, receipt.Later, receipt.LaterVersion).Scan(&selectedArtifact, &givenBy, &selectedSource); err != nil ||
		selectedArtifact != receipt.Artifact || givenBy != string(receipt.GivenBy) || selectedSource != receipt.LaterSource {
		t.Fatalf("the transfer store has plan %s by %s, want the released selection %+v: %v", selectedArtifact, givenBy, receipt, err)
	}
	t.Logf("REASSESSMENT_CUTOVER_SELECTED writer=%s issue=%s artifact=%s version=%d generation=%d", receipt.Writer, receipt.Issue,
		receipt.Artifact, receipt.Version, receipt.Generation)
	github := newDoneByChecksGitHub(t)
	github.open(receipt.Pull, claim.IssueBranch(receipt.Issue), receipt.Head)
	github.merge(receipt.Pull, receipt.Merge)
	board := newScratchDispatch(t, currentRoot, testbuild.EnvoyBinary(t, "./cmd/dispatch"), dispatchDSN, t.TempDir())
	board.natsURL, board.github = natsURL, github.url
	board.env = append(sharedScratchBroker().dispatchEnv(), "DISPATCH_GITHUB_API_BASE="+github.url,
		"DISPATCH_APP_CLIENT_ID=Iv1.scratch", "DISPATCH_APP_PEM_B64="+scratchAppKey(t))
	t.Cleanup(func() { board.stop() })
	board.start()
	proof.cfg.Project, proof.cfg.DispatchURL, proof.cfg.AdmissionCap = receipt.Project, board.base, 8
	proof.cfg.Projects = map[string]config.Project{receipt.Project: {ProductionCheck: claim.RoleTester}}
	proof.cfg.LaunchFailureLimit = 1
	proof.cfg.DispatchTokenBroker = true
	if err := os.WriteFile(proof.cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proof.project, err = claim.ProjectToken(receipt.Project)
	if err != nil {
		t.Fatal(err)
	}
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board, github: newStepRecordsGitHub(t),
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{receipt.Issue: receipt.Spec}}
	r.github.url = github.url
	r.issues = []walkIssue{{key: receipt.Issue, title: receipt.Title, number: receipt.Pull}}
	r.on(receipt.Issue)
	r.tune = func(o *overrides) { o.outboxSweep = productionOutboxSweep }
	if r.token(claim.RoleArchitect) != receipt.GivenBy {
		t.Fatalf("the current fixture changed plan authority from %s to %s", receipt.GivenBy, r.token(claim.RoleArchitect))
	}
	client := typedPlanDispatchClient(t, r.cfg)
	before, err := client.WorkflowSnapshot(t.Context(), receipt.Issue)
	if err != nil || before.Issue != receipt.Issue {
		t.Fatalf("candidate could not read the original issue through broker authentication: %s, %v", before.Issue, err)
	}
	// The in-process daemon needs the current SQL fences, not the released writer's schema.
	testpg.PreparedName(t)
	r.boot()
	var current dispatch.WorkflowSnapshot
	var committed store.TaskWorkflowImportStage
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the candidate to store the released writer's import receipt", func() bool {
		stage, err := store.ReadTaskWorkflowImport(t.Context(), proof.st.Pool(), receipt.Issue)
		if err != nil {
			t.Fatal(err)
		}
		if !stage.Imported || stage.Generation != int64(receipt.Later) {
			return false
		}
		committed = stage
		current, err = client.WorkflowSnapshot(t.Context(), receipt.Issue)
		return err == nil && current.Plan != nil
	})
	var captured legacyTaskWorkflow
	if err := json.Unmarshal(committed.Legacy, &captured); err != nil {
		t.Fatal(err)
	}
	historical, active := 0, 0
	for _, version := range captured.PlanVersions {
		if version.Artifact != receipt.Artifact {
			continue
		}
		if version.Generation == int64(receipt.Generation) && version.Version == receipt.Version && version.Source == "owner" {
			historical++
		}
		if version.Generation == int64(receipt.Later) && version.Version == receipt.LaterVersion && version.Source == receipt.LaterSource {
			active++
		}
	}
	if historical != 1 || active != 1 {
		t.Fatalf("the migration captured %d historical and %d selected plan rows: %+v", historical, active, captured.PlanVersions)
	}
	var sealed dispatch.TaskWorkflowImport
	if err := json.Unmarshal(committed.Payload, &sealed); err != nil {
		t.Fatal(err)
	}
	endedPlanner := false
	for _, run := range captured.Runs {
		if run.Generation != int64(receipt.Later) || run.Role != string(claim.RolePlanner) {
			continue
		}
		attempt := findImportAttempt(sealed.Attempts, run.ID(receipt.Issue))
		if run.State != "ended" || attempt == nil || attempt.Report == nil {
			runVersion := 0
			if run.PlanVersion != nil {
				runVersion = *run.PlanVersion
			}
			t.Fatalf("the import did not preserve the already completed planner: run version %d, selected version %d, run %+v, attempt %+v, phases %+v",
				runVersion, receipt.LaterVersion, run, attempt, captured.Phases)
		}
		endedPlanner = true
	}
	if !endedPlanner {
		t.Fatalf("the legacy writer left no completed generation-two planner: %+v", captured.Runs)
	}
	if sealed.Plan == nil || sealed.Plan.Source != receipt.LaterSource || sealed.Plan.Generation != int64(receipt.Later) ||
		sealed.Plan.ArtifactID == nil || *sealed.Plan.ArtifactID != receipt.Artifact || sealed.Plan.Version == nil || *sealed.Plan.Version != receipt.LaterVersion {
		t.Fatalf("the conversion writer lost the exact generation selection: %+v", sealed.Plan)
	}
	t.Logf("REASSESSMENT_CUTOVER_WRITER_BOUND issue=%s generation=%d artifact=%s version=%d",
		receipt.Issue, receipt.Later, receipt.Artifact, receipt.LaterVersion)
	plan := current.Plan
	if plan.ArtifactID == nil || *plan.ArtifactID != receipt.Artifact || plan.Version == nil || *plan.Version != receipt.LaterVersion ||
		plan.Generation != int64(receipt.Later) {
		t.Fatalf("the current Dispatch plan lost its released selection: %+v, receipt %+v", plan, receipt)
	}
	if !receipt.Assessment.BoundAt.After(receipt.Assessment.OpenedAt) {
		t.Fatalf("the earlier release opened the reassessment %+v with no bound after its opening, want the bound that release gave each check", receipt.Assessment)
	}
	var assessment record.ProductionCheck
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the boot to close the reassessment an earlier release opened with a bound", func() bool {
		assessment = readProductionCheck(t, r.st.Pool(), r.records, r.key)
		return !assessment.Open()
	})
	closed := receipt.Assessment
	closed.ClosedAt, closed.Outcome = assessment.ClosedAt, record.CheckNotRun
	got, gotErr := json.Marshal(assessment)
	want, wantErr := json.Marshal(closed)
	if gotErr != nil || wantErr != nil || !bytes.Equal(got, want) {
		t.Fatalf("the current daemon's boot left the reassessment %+v, want the earlier release's %+v closed as not run and otherwise unchanged", assessment, receipt.Assessment)
	}
	t.Logf("REASSESSMENT_CUTOVER_IMPORTED issue=%s artifact=%s version=%d generation=%d look=%s",
		current.Issue, *plan.ArtifactID, *plan.Version, plan.Generation, assessment.LookID)
	exerciseRetainedNativeReassessment(t, r, client, github, plan, assessment, receipt.Tester)
}
