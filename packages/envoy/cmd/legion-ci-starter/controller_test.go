package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const testEvidenceGeneration int64 = 7194806458233718

type testGitHub struct {
	githubBoundary
	stale, loseCreateReply bool
	created                int
	published              *githubapp.CheckRunPost
	visible                bool
	findErr                error
	recheckErr             error
}

func (g *testGitHub) recheck(context.Context, delivery.AdmittedServiceCIRequest) error {
	if g.stale {
		return delivery.ErrServiceCIAttemptStale
	}
	return g.recheckErr
}

func (g *testGitHub) findReceipt(_ context.Context, expected githubapp.CheckRunPost) (int64, error) {
	if g.findErr != nil {
		return 0, g.findErr
	}
	if !g.visible {
		return 0, nil
	}
	if g.published == nil || *g.published != expected {
		return 0, errors.New("the fixture returned a different receipt")
	}
	return 81, nil
}

func (g *testGitHub) createReceipt(_ context.Context, receipt githubapp.CheckRunPost) (int64, error) {
	g.published = &receipt
	g.created++
	if g.loseCreateReply {
		return 0, errors.New("connection ended after creating the check")
	}
	g.visible = true
	return 81, nil
}

func testAttempt(t *testing.T) (*attempt, *journal, func() time.Time) {
	entry, j, now, unlock := testAttemptWithUnlock(t)
	t.Cleanup(unlock)
	return entry, j, now
}

func testAttemptWithUnlock(t *testing.T) (*attempt, *journal, func() time.Time, func()) {
	t.Helper()
	var request delivery.AdmittedServiceCIRequest
	recipe := strings.Repeat("a", 40)
	tested := strings.Repeat("b", 40)
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"repository_id":1146927990,"run_id":4,"run_attempt":1,"job_id":5,"mode":"exact-target","source_sha":"%s","tested_sha":"%s","recipe_sha":"%s","started_at":"2026-12-29T06:00:00Z","evidence":"go-cases","labels_sha256":"%s"}`, recipe, tested, recipe, strings.Repeat("c", 64))), &request); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "journal")
	j, unlock, err := openJournal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, closeSecond, err := openJournal(state); err == nil {
		closeSecond()
		unlock()
		t.Fatal("two controllers acquired the same private journal")
	}
	entry := &attempt{workerRequest: workerRequest{AttemptID: attemptID(4, 1, 5), Request: request}}
	return entry, j, func() time.Time { return request.StartedAt.Add(time.Minute) }, unlock
}

func TestStarterStagingJournalBindsTheExactOpenPush(t *testing.T) {
	const stage = "01a2bf66-0000-7000-8000-000000000000"
	const ref = "refs/heads/automation/merge-bot/" + stage + "/1"
	id, day, err := stagingSourceDay(ref)
	if err != nil || id != stage || day.Format(time.DateOnly) != "2026-12-29" {
		t.Fatalf("staging ref did not select its UTC journal day: %q %v %v", id, day, err)
	}
	var record stagingJournal
	body := fmt.Sprintf(`{"stagings":[{"id":"%s","base_sha":"base","sha":"tested","members":[{"head":"member"}],"pushes":[{"ref":"automation/merge-bot/%s/1","run":52425039048,"sent_at":"2026-12-29T00:06:00Z"}]}]}`, stage, stage)
	if err := json.Unmarshal([]byte(body), &record); err != nil {
		t.Fatal(err)
	}
	if base, found, err := record.comparisonBase(stage, "tested", ref, 52425039048); err != nil || !found || base != "base" {
		t.Fatalf("exact staging push did not bind its base: %q %t %v", base, found, err)
	}
	if _, found, err := record.comparisonBase(stage, "tested", ref, 52425039049); found || err != nil {
		t.Fatalf("different Actions run obtained staging authority: %t %v", found, err)
	}
	record.Stagings[0].EndedAt = &day
	if _, _, err := record.comparisonBase(stage, "tested", ref, 52425039048); !errors.Is(err, delivery.ErrServiceCIAttemptStale) {
		t.Fatalf("ended staging authorized a worker: %v", err)
	}
}

func TestStarterRecoversAnUncertainSubmitAndCancelsOnlyItsOriginalJob(t *testing.T) {
	entry, j, now := testAttempt(t)
	git := new(testGitHub)
	var actions []string
	ctrl := controller{journal: j, github: git, now: now, worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
		actions = append(actions, op)
		reply := workerReply{AttemptID: req.AttemptID, State: "running", workerIdentity: workerIdentity{ManagerJobUID: "original"}}
		switch op {
		case "submit":
			return reply, errors.New("connection ended after admission")
		case "cancel":
			if req.ManagerJobUID != "original" {
				t.Fatalf("cancel used a different allocation: %#v", req)
			}
			reply.State = "absent"
		}
		return reply, nil
	}}
	if err := ctrl.reconcile(t.Context(), entry); err == nil {
		t.Fatal("lost submit reply appeared successful")
	}
	restored, err := j.read(entry.AttemptID + ".json")
	if err != nil || !restored.SubmitStarted || restored.ManagerJobUID != "" {
		t.Fatalf("journal did not preserve the uncertain reservation: %#v, %v", restored, err)
	}
	git.stale = true
	if err := ctrl.reconcile(t.Context(), &restored); err != nil || !restored.Done || git.created != 0 {
		t.Fatalf("stale attempt did not clean up without publishing: %#v, %v", restored, err)
	}
	if !slices.Equal(actions, []string{"submit", "observe", "cancel"}) {
		t.Fatalf("the resumed attempt repeated admission or omitted exact cancellation: %v", actions)
	}
}

func TestStarterClosesAnUnidentifiedOriginalAtItsOwnDeadline(t *testing.T) {
	first, journal, now := testAttempt(t)
	git := new(testGitHub)
	var actions []string
	ctrl := controller{journal: journal, github: git, now: now,
		worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
			actions = append(actions, op)
			if op == "submit" {
				return workerReply{}, errors.New("connection ended after admission")
			}
			return workerReply{AttemptID: req.AttemptID, State: "pending"}, nil
		}}
	if err := ctrl.reconcile(t.Context(), first); err == nil || !first.SubmitStarted {
		t.Fatalf("lost first submit was not journaled: %#v, %v", first, err)
	}
	if err := ctrl.reconcile(t.Context(), first); err != nil || !slices.Equal(actions, []string{"submit", "observe"}) {
		t.Fatalf("an active attempt with unknown native identity tried to submit again: %v, %v", actions, err)
	}
	retry := &attempt{workerRequest: workerRequest{Request: first.Request}}
	retry.Request.RunAttempt++
	retry.Request.JobID++
	retry.Request.StartedAt = first.Request.StartedAt.Add(time.Minute)
	retry.AttemptID = attemptID(retry.Request.RunID, retry.Request.RunAttempt, retry.Request.JobID)
	if err := ctrl.reconcile(t.Context(), retry); err != nil || retry.Done || retry.SubmitStarted || git.created != 0 {
		t.Fatalf("a retry launched or reported before original evidence: %#v, %v", retry, err)
	}
	git.recheckErr = delivery.ErrServiceCIAttemptRetried
	if err := ctrl.reconcile(t.Context(), first); err != nil || first.Done || first.Receipt != nil {
		t.Fatalf("unidentified original should stay pending until its cutoff: %#v, %v", first, err)
	}
	ctrl.now = func() time.Time { return first.Request.StartedAt.Add(42 * time.Minute) }
	if err := ctrl.reconcile(t.Context(), first); err != nil || !first.Done {
		t.Fatalf("the original's own cutoff did not settle it: %#v, %v", first, err)
	}
	git.recheckErr = nil
	if err := ctrl.reconcile(t.Context(), retry); err != nil || !retry.Done || retry.SubmitStarted ||
		git.created != 1 || git.published.Conclusion != "failure" || !strings.Contains(git.published.Text, `"original_attempt"`) {
		t.Fatalf("the later reporter did not carry the original failure: %#v, %v", retry, err)
	}
	if !slices.Equal(actions, []string{"submit", "observe", "observe", "observe"}) {
		t.Fatalf("unidentified allocation was launched twice or cleaned up by name: %v", actions)
	}
}

func TestStarterSettlesRejectedObservationsAtTheOriginalCutoff(t *testing.T) {
	for _, kind := range []string{"transport error", "unrelated attempt", "replacement Pod"} {
		t.Run(kind, func(t *testing.T) {
			entry, journal, _ := testAttempt(t)
			entry.SubmitStarted = true
			if kind == "replacement Pod" {
				entry.workerIdentity = workerIdentity{ManagerJobUID: "original", WorkerJobUID: "worker", PodUID: "pod"}
			}
			original := entry.workerIdentity
			start := entry.Request.StartedAt
			now := start.Add(41 * time.Minute)
			git := new(testGitHub)
			var operations []string
			ctrl := controller{journal: journal, github: git, now: func() time.Time { return now },
				worker: func(_ context.Context, op string, request workerRequest) (workerReply, error) {
					operations = append(operations, op)
					if request.workerIdentity != original {
						t.Fatalf("native operation used unproven IDs: %#v", request.workerIdentity)
					}
					if op == "cleanup" && kind == "replacement Pod" {
						return workerReply{AttemptID: request.AttemptID, State: "absent", workerIdentity: request.workerIdentity}, nil
					}
					switch kind {
					case "transport error":
						return workerReply{}, errors.New("observer connection unavailable")
					case "unrelated attempt":
						return workerReply{AttemptID: strings.Repeat("f", 32), State: "running",
							workerIdentity: workerIdentity{ManagerJobUID: "unrelated"}}, nil
					default:
						return workerReply{AttemptID: request.AttemptID, State: "running",
							workerIdentity: workerIdentity{ManagerJobUID: "original", WorkerJobUID: "worker", PodUID: "replacement"}}, nil
					}
				}}
			if err := ctrl.reconcile(t.Context(), entry); err == nil || entry.Done || entry.Receipt != nil {
				t.Fatalf("before cutoff the original should stay open: %#v, %v", entry, err)
			}
			now = start.Add(42 * time.Minute)
			if err := ctrl.reconcile(t.Context(), entry); err != nil {
				t.Fatalf("the original cutoff did not settle after the observe error: %v", err)
			}
			restored, err := journal.read(entry.AttemptID + ".json")
			if err != nil || !restored.Done || restored.workerIdentity != original || restored.Receipt == nil ||
				restored.Receipt.Conclusion != "failure" || git.created != 0 {
				t.Fatalf("the original cutoff did not record a durable failure: %#v, %v", restored, err)
			}
			want := []string{"observe", "observe"}
			if kind == "replacement Pod" {
				want = append(want, "cleanup")
			}
			if !slices.Equal(operations, want) {
				t.Fatalf("native operations %v, want %v", operations, want)
			}
		})
	}
}

func TestStarterDoesNotReplaceAValidTerminalFailureAfterAJournalError(t *testing.T) {
	entry, journal, _ := testAttempt(t)
	entry.SubmitStarted = true
	if err := journal.save(entry); err != nil {
		t.Fatal(err)
	}
	identity := workerIdentity{ManagerJobUID: "original", WorkerJobUID: "worker", PodUID: "pod"}
	exit := 1
	result := &delivery.ServiceCIResult{
		Request: entry.Request, ManagerJobUID: identity.ManagerJobUID, WorkerJobUID: identity.WorkerJobUID, PodUID: identity.PodUID,
		ObservedJobExitCode: &exit, ObservedTestedSHA: entry.Request.TestedSHA, ObservedBaseSHA: entry.Request.BaseSHA,
		ObservedRecipeSHA: entry.Request.RecipeSHA, EvidenceSHA256: strings.Repeat("a", 64), WorkerRecordSHA256: strings.Repeat("b", 64),
		EvidenceGeneration: testEvidenceGeneration,
	}
	git := new(testGitHub)
	var operations []string
	ctrl := controller{journal: journal, github: git,
		now: func() time.Time { return entry.Request.StartedAt.Add(42 * time.Minute) },
		readEvidence: func(context.Context, string, int64, int64) ([]byte, error) {
			return nil, errors.New("archive still unavailable")
		},
		worker: func(_ context.Context, op string, request workerRequest) (workerReply, error) {
			operations = append(operations, op)
			switch op {
			case "observe":
				return workerReply{AttemptID: request.AttemptID, State: "terminal", workerIdentity: identity,
					NativeExit: &exit, PodPhase: "Failed", DispatchObserved: true, Result: result}, nil
			case "cleanup":
				if request.workerIdentity != identity {
					t.Fatalf("cleanup did not use the durably recorded original: %#v", request.workerIdentity)
				}
				return workerReply{AttemptID: request.AttemptID, State: "absent", workerIdentity: identity}, nil
			default:
				t.Fatalf("unexpected operation: %s", op)
				return workerReply{}, nil
			}
		}}
	dir := journal.dir
	journal.dir = filepath.Join(dir, "unavailable")
	err := ctrl.reconcile(t.Context(), entry)
	journal.dir = dir
	if !errors.Is(err, os.ErrNotExist) || entry.workerIdentity != (workerIdentity{}) || entry.Receipt != nil || entry.Terminal != nil ||
		!slices.Equal(operations, []string{"observe"}) || git.created != 0 {
		t.Fatalf("failed storage write adopted UIDs or replaced the terminal failure: %#v, %v", entry, err)
	}
	restored, err := journal.read(entry.AttemptID + ".json")
	if err != nil || restored.workerIdentity != (workerIdentity{}) || restored.Receipt != nil {
		t.Fatalf("the persisted claim changed during the outage: %#v, %v", restored, err)
	}
	if err := ctrl.reconcile(t.Context(), &restored); err != nil || !restored.Done || restored.Terminal == nil ||
		restored.Receipt == nil || !strings.Contains(restored.Receipt.Text, `"reported_failure":{"exit_code":1}`) ||
		!slices.Equal(operations, []string{"observe", "observe", "cleanup"}) {
		t.Fatalf("the original terminal result could not settle after storage recovered: %#v, %v", restored, err)
	}
}

func TestStarterDoesNotReplayASuccessFirstVerifiedAfterTheOriginalDeadline(t *testing.T) {
	first, journal, _ := testAttempt(t)
	first.SubmitStarted = true
	first.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
	members := testExactTargetArchive(t, first, "go-cases")
	data := testZIP(t, members)
	exit := 0
	result := &delivery.ServiceCIResult{
		Request: first.Request, ManagerJobUID: first.ManagerJobUID, WorkerJobUID: first.WorkerJobUID, PodUID: first.PodUID,
		ObservedJobExitCode: &exit, ObservedTestedSHA: first.Request.TestedSHA, ObservedRecipeSHA: first.Request.RecipeSHA,
		ObservedLabelsSHA256: first.Request.LabelsSHA256, ExactTargetsVerified: true,
		EvidenceSHA256: files.SHA256(data), WorkerRecordSHA256: files.SHA256([]byte(members["worker-record.json"])),
		EvidenceGeneration: testEvidenceGeneration,
		Runtime: &delivery.ServiceCIRuntime{BazelSandbox: "linux-sandbox", UserNamespaceExit: &exit,
			SandboxOptionsSHA256: strings.Repeat("d", 64), Docker: &delivery.ServiceCIDockerRuntime{Start: "passed", Isolation: "passed", Stop: "passed"}},
	}
	git := new(testGitHub)
	ctrl := controller{journal: journal, github: git,
		now: func() time.Time { return first.Request.StartedAt.Add(42 * time.Minute) },
		worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
			switch op {
			case "observe":
				return workerReply{AttemptID: req.AttemptID, workerIdentity: first.workerIdentity, State: "terminal",
					PodPhase: "Succeeded", NativeExit: &exit, DispatchObserved: true, Result: result}, nil
			case "cleanup":
				return workerReply{AttemptID: req.AttemptID, workerIdentity: first.workerIdentity, State: "absent"}, nil
			default:
				t.Fatalf("late proof caused another native operation: %s", op)
				return workerReply{}, nil
			}
		},
		readEvidence: func(_ context.Context, digest string, generation, _ int64) ([]byte, error) {
			if digest != result.EvidenceSHA256 || generation != testEvidenceGeneration {
				t.Fatalf("read a different private archive: digest %s, generation %d", digest, generation)
			}
			return data, nil
		}}
	if err := ctrl.reconcile(t.Context(), first); err != nil || !first.Done || git.created != 0 {
		t.Fatalf("published for an expired reporter: %#v, %v", first, err)
	}
	retry := &attempt{workerRequest: workerRequest{Request: first.Request}}
	retry.Request.RunAttempt++
	retry.Request.JobID++
	retry.Request.StartedAt = first.Request.StartedAt.Add(time.Minute)
	retry.AttemptID = attemptID(retry.Request.RunID, retry.Request.RunAttempt, retry.Request.JobID)
	if err := ctrl.reconcile(t.Context(), retry); err != nil || !retry.Done || git.created != 1 ||
		git.published.Conclusion != "failure" || !strings.Contains(git.published.Text, result.EvidenceSHA256) {
		t.Fatalf("late verification did not stay a failure with its original evidence: %#v, %v", git.published, err)
	}
}

func TestStarterReportsTheOriginalFailureOnOuterAttempts(t *testing.T) {
	for _, anotherRun := range []bool{false, true} {
		name := "rerun"
		if anotherRun {
			name = "original relay request redispatched"
		}
		t.Run(name, func(t *testing.T) {
			first, _, now := testAttempt(t)
			dir := filepath.Join(t.TempDir(), "journal")
			journal, unlock, err := openJournal(dir)
			if err != nil {
				t.Fatal(err)
			}
			first.Request.ActorID, first.Request.RequestID = 19, "original-relay-request"
			first.SubmitStarted, first.Done = true, true
			first.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
			originalFailure := unavailableCheck(first.Request)
			originalFailure.Text = `{"first_failed_phase":"test","failed_targets":["//pkg:failure"],"run_id":4,"run_attempt":1,"job_id":5}`
			first.Receipt = &originalFailure
			if err := journal.save(first); err != nil {
				t.Fatal(err)
			}
			unlock()
			journal, unlock, err = openJournal(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
			retry := &attempt{workerRequest: workerRequest{Request: first.Request}}
			retry.Request.RunAttempt++
			retry.Request.JobID++
			if anotherRun {
				retry.Request.RunID++
				retry.Request.RunAttempt = 1
			}
			retry.AttemptID = attemptID(retry.Request.RunID, retry.Request.RunAttempt, retry.Request.JobID)
			git := new(testGitHub)
			ctrl := controller{journal: journal, github: git, now: now,
				worker: func(_ context.Context, op string, _ workerRequest) (workerReply, error) {
					t.Fatalf("reporting a retry called native operation %q", op)
					return workerReply{}, nil
				}}
			if err := ctrl.reconcile(t.Context(), retry); err != nil || !retry.Done ||
				retry.SubmitStarted || git.created != 1 || git.published.Conclusion != "failure" {
				t.Fatalf("retry did not report the original failure: %#v, %v", retry, err)
			}
			var details struct {
				RunID       int64    `json:"run_id"`
				RunAttempt  int      `json:"run_attempt"`
				JobID       int64    `json:"job_id"`
				FirstFailed string   `json:"first_failed_phase"`
				Failed      []string `json:"failed_targets"`
				Original    struct {
					RunID      int64 `json:"run_id"`
					RunAttempt int   `json:"run_attempt"`
					JobID      int64 `json:"job_id"`
				} `json:"original_attempt"`
			}
			if err := json.Unmarshal([]byte(git.published.Text), &details); err != nil {
				t.Fatal(err)
			}
			if details.RunID != retry.Request.RunID || details.RunAttempt != retry.Request.RunAttempt || details.JobID != retry.Request.JobID ||
				details.Original.RunID != 4 || details.Original.RunAttempt != 1 || details.Original.JobID != 5 ||
				details.FirstFailed != "test" || !slices.Equal(details.Failed, []string{"//pkg:failure"}) {
				t.Fatalf("retry changed the original failure or reported it at the wrong job: %#v", details)
			}
			original, err := journal.read(first.AttemptID + ".json")
			if err != nil || original.Receipt == nil || *original.Receipt != originalFailure || original.workerIdentity != first.workerIdentity {
				t.Fatalf("retry overwrote the original attempt: %#v, %v", original, err)
			}
		})
	}
}

func TestStarterKeepsTheOriginalAllocationWhileAReplacementAttemptCanReport(t *testing.T) {
	first, journal, now := testAttempt(t)
	first.SubmitStarted = true
	first.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
	git := &testGitHub{recheckErr: delivery.ErrServiceCIAttemptRetried}
	var calls []string
	ctrl := controller{journal: journal, github: git, now: now,
		worker: func(_ context.Context, op string, request workerRequest) (workerReply, error) {
			calls = append(calls, op)
			if request.workerIdentity != first.workerIdentity {
				t.Fatalf("retry altered the original allocation: %#v", request)
			}
			reply := workerReply{AttemptID: request.AttemptID, workerIdentity: first.workerIdentity, State: "running"}
			if op == "cancel" {
				reply.State = "absent"
			}
			return reply, nil
		}}
	if err := ctrl.reconcile(t.Context(), first); err != nil || first.CancelStarted || !slices.Equal(calls, []string{"observe"}) {
		t.Fatalf("a retry cancelled its original job: %v, %v", calls, err)
	}
	ctrl.now = func() time.Time { return first.Request.StartedAt.Add(42 * time.Minute) }
	if err := ctrl.reconcile(t.Context(), first); err != nil || !first.Done || !slices.Equal(calls, []string{"observe", "observe", "cancel"}) {
		t.Fatalf("a retry changed the original reporting deadline: %v, %v", calls, err)
	}
}

func TestRequiredPackageReceiptNeedsTheOriginalExplicitSelectionFile(t *testing.T) {
	entry, _, _ := testAttempt(t)
	entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
	entry.Request.TargetEvidence, entry.Request.LabelsSHA256 = "", ""
	entry.Request.RecipeSHA = strings.Repeat("7", 40)
	entry.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
	zero := 0
	const emptySelection = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	for _, tc := range []struct {
		name, selectorFile, originalScope, want string
		includeSelector                         bool
	}{
		{"explicit zero", "", "required", "success", true},
		{"missing selector", "", "required", "failure", false},
		{"full fallback substituted", "//...\n", "required", "failure", true},
		{"affected archive relabeled as required", "", "affected", "failure", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalRequest := entry.Request
			originalRequest.BaseRef, originalRequest.Ref, originalRequest.StartedAt = "", "", time.Time{}
			workerRecord, err := json.Marshal(map[string]any{
				"request": originalRequest, "pod_uid": entry.PodUID, "worker_job_uid": entry.WorkerJobUID,
				"selection": map[string]any{"scope": tc.originalScope, "sha256": emptySelection, "patterns": 0},
			})
			if err != nil {
				t.Fatal(err)
			}
			members := map[string]string{"worker-record.json": string(workerRecord)}
			if tc.includeSelector {
				members["affected-targets.txt"] = tc.selectorFile
			}
			data := testZIP(t, members)
			result := &delivery.ServiceCIResult{
				Request: entry.Request, ManagerJobUID: entry.ManagerJobUID, WorkerJobUID: entry.WorkerJobUID, PodUID: entry.PodUID,
				ObservedJobExitCode: &zero, ObservedTestedSHA: entry.Request.TestedSHA,
				ObservedBaseSHA: entry.Request.BaseSHA, ObservedRecipeSHA: entry.Request.RecipeSHA,
				ObservedSmallTests: &zero, ObservedLabelsSHA256: emptySelection, SelectionComplete: true,
				Selection:          delivery.ServiceCISelection{Scope: "required", SHA256: emptySelection, DockerTests: &zero},
				EvidenceSHA256:     files.SHA256(data),
				WorkerRecordSHA256: files.SHA256(workerRecord),
				EvidenceGeneration: testEvidenceGeneration,
				Runtime: &delivery.ServiceCIRuntime{BazelSandbox: "linux-sandbox", UserNamespaceExit: &zero,
					SandboxOptionsSHA256: strings.Repeat("d", 64)},
			}
			ctrl := controller{readEvidence: func(_ context.Context, digest string, generation, _ int64) ([]byte, error) {
				if digest != result.EvidenceSHA256 || generation != testEvidenceGeneration {
					t.Fatal("required job read a different archive generation")
				}
				return data, nil
			}}
			check, err := ctrl.terminalReceipt(t.Context(), entry, workerReply{
				AttemptID: entry.AttemptID, workerIdentity: entry.workerIdentity, State: "terminal",
				PodPhase: "Succeeded", NativeExit: &zero, DispatchObserved: true, Result: result,
			})
			if err != nil || check.Conclusion != tc.want {
				t.Fatalf("required selection receipt = %#v, %v, want %s", check, err, tc.want)
			}
		})
	}
}

func TestRequiredPackageReceiptBindsOriginalPreselectionEvidence(t *testing.T) {
	entry, _, _ := testAttempt(t)
	entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
	entry.Request.TargetEvidence, entry.Request.LabelsSHA256 = "", ""
	entry.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
	request := entry.Request
	original := request
	original.BaseRef, original.Ref, original.StartedAt = "", "", time.Time{}
	const deadline = "build-test-deadline"
	vet := delivery.ServiceCIModuleVetFailure{Module: "scripts/nats-census", Stage: "vet", Exit: 23}
	other := delivery.ServiceCIModuleVetFailure{Module: "tools", Stage: "vet", Exit: 23}
	for _, tc := range []struct {
		name, want                string
		originalVet, reportedVet  *delivery.ServiceCIModuleVetFailure
		originalStop, checkedStop string
		selector                  bool
	}{
		{name: "original vet", originalVet: &vet, reportedVet: &vet, want: "failure"},
		{name: "substituted vet", originalVet: &vet, reportedVet: &other, want: "failure"},
		{name: "unwritten selector", want: "failure"},
		{name: "spurious empty file on vet failure", originalVet: &vet, reportedVet: &vet, selector: true, want: "failure"},
		{name: "original preselection deadline", originalStop: deadline, checkedStop: deadline, want: "timed_out"},
		{name: "invented deadline", checkedStop: deadline, want: "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := map[string]any{"request": original, "worker_job_uid": entry.WorkerJobUID, "pod_uid": entry.PodUID}
			if tc.originalVet != nil {
				record["vet_failure"] = tc.originalVet
			}
			if tc.originalStop != "" {
				record["stop_reason"], record["prepare_budget_seconds"], record["timeout_seconds"] = tc.originalStop, 3590, 3600
			}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			members := map[string]string{"worker-record.json": string(raw)}
			if tc.selector {
				members["affected-targets.txt"] = ""
			}
			archive := testZIP(t, members)
			exit := 1
			result := &delivery.ServiceCIResult{
				Request: request, ManagerJobUID: entry.ManagerJobUID, WorkerJobUID: entry.WorkerJobUID, PodUID: entry.PodUID,
				ObservedJobExitCode: &exit, ObservedTestedSHA: request.TestedSHA, ObservedBaseSHA: request.BaseSHA,
				ObservedRecipeSHA: request.RecipeSHA, EvidenceSHA256: files.SHA256(archive), WorkerRecordSHA256: files.SHA256(raw),
				EvidenceGeneration: testEvidenceGeneration,
			}
			if tc.reportedVet != nil {
				result.ReportedFailure = &delivery.ServiceCIFailure{FirstFailedPhase: "module_vet", ExitCode: tc.reportedVet.Exit, ModuleVet: tc.reportedVet}
			}
			if tc.checkedStop != "" {
				exit = 124
				result.StopReason, result.PrepareBudgetSeconds, result.TimeoutSeconds = tc.checkedStop, 3590, 3600
			}
			ctrl := controller{readEvidence: func(context.Context, string, int64, int64) ([]byte, error) {
				return archive, nil
			}}
			check, err := ctrl.terminalReceipt(t.Context(), entry, workerReply{
				AttemptID: entry.AttemptID, workerIdentity: entry.workerIdentity, State: "terminal",
				PodPhase: "Failed", NativeExit: &exit, DispatchObserved: true, Result: result,
			})
			if err != nil || check.Conclusion != tc.want {
				t.Fatalf("preselection receipt = %#v, %v; want %s", check, err, tc.want)
			}
			var receipt struct {
				Selection       *delivery.ServiceCISelection
				ReportedFailure *delivery.ServiceCIFailure `json:"reported_failure"`
			}
			if err := json.Unmarshal([]byte(check.Text), &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.Selection != nil {
				t.Fatal("an incomplete selection published labels")
			}
			if tc.originalVet != nil && tc.originalVet == tc.reportedVet && !tc.selector {
				if receipt.ReportedFailure == nil || receipt.ReportedFailure.ModuleVet == nil || *receipt.ReportedFailure.ModuleVet != vet {
					t.Fatalf("original module failure was lost: %#v", receipt.ReportedFailure)
				}
			} else if receipt.ReportedFailure != nil && receipt.ReportedFailure.ModuleVet != nil {
				t.Fatalf("unverified module entered the receipt: %#v", receipt.ReportedFailure)
			}
		})
	}
}

func TestRequiredTestEventsRejectsTheChangedDockerCountAndTestActions(t *testing.T) {
	const label = "//pkg:witness"
	const id = `"label":"//pkg:witness","configuration":{"id":"configured"}`
	const configure = `{"id":{"targetConfigured":{"label":"//pkg:witness"}},"configured":{"testSize":"SMALL","tag":["requires-docker"]},"children":[{"targetCompleted":{` + id + `}}]}` + "\n"
	const analysis = configure + `{"id":{"targetCompleted":{` + id + `}},"aborted":{"reason":"NO_BUILD"}}` + "\n" +
		`{"finished":{"exitCode":{"code":1}},"lastMessage":true}` + "\n"
	const first = `"testResult":{` + id + `,"run":1,"shard":1,"attempt":1}`
	const second = `"testResult":{` + id + `,"run":1,"shard":2,"attempt":1}`
	const third = `"testResult":{` + id + `,"run":1,"shard":3,"attempt":1}`
	passed := func(action string) string {
		return `{"id":{` + action + `},"testResult":{"status":"PASSED"}}` + "\n"
	}
	const completion = `{"id":{"targetCompleted":{` + id + `}},"completed":{"success":true,"tag":["requires-docker"]},"children":[{` + first + `},{` + second + `},{` + third + `}]}` + "\n"
	actual := configure + completion + passed(third) + passed(first) + passed(second) +
		`{"id":{"testSummary":{` + id + `}},"testSummary":{"overallStatus":"PASSED","runCount":1,"attemptCount":1,"shardCount":3,"totalRunCount":3}}` + "\n" +
		`{"finished":{"exitCode":{"code":0}},"lastMessage":true}` + "\n"
	omitted := strings.Replace(strings.Replace(actual, ",{"+second+"}", "", 1), passed(second), "", 1)
	for _, tc := range []struct {
		name, stream string
		docker       int
	}{
		{"Docker count replaced", actual, 0},
		{"passing summary with a flaky action", strings.Replace(actual, `"status":"PASSED"`, `"status":"FLAKY"`, 1), 1},
		{"retried action", strings.ReplaceAll(actual, `"attempt":1`, `"attempt":2`), 1},
		{"another configured test", strings.ReplaceAll(actual, `"id":"configured"`, `"id":"different"`), 1},
		{"shard omitted from completion and results", omitted, 1},
		{"shard identity replaced in completion and results", strings.ReplaceAll(actual, `"shard":2`, `"shard":4`), 1},
		{"summary reports multiple runs", strings.Replace(actual, `"runCount":1`, `"runCount":2`, 1), 1},
		{"summary reports multiple attempts", strings.Replace(actual, `"attemptCount":1`, `"attemptCount":2`, 1), 1},
		{"summary reports a different shard count", strings.Replace(actual, `"shardCount":3`, `"shardCount":2`, 1), 1},
		{"summary reports a different total", strings.Replace(actual, `"totalRunCount":3`, `"totalRunCount":2`, 1), 1},
		{"original selected action", actual, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := testZIP(t, map[string]string{"test-configuration.json": analysis, "bep.json": tc.stream})
			archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			exit := 0
			result := delivery.ServiceCIResult{
				Test:      &delivery.ServiceCIPhase{ExitCode: &exit},
				Selection: delivery.ServiceCISelection{DockerTests: &tc.docker},
			}
			err = verifyRequiredTestEvents(archive, &result, []string{label})
			if (err == nil) != (tc.name == "original selected action") {
				t.Fatalf("original evidence verification = %v", err)
			}
		})
	}
}

func TestRequiredFailFastClosesOnlyTheOriginalSummarizedAction(t *testing.T) {
	const label = "//pkg:first"
	const id = `"label":"//pkg:first","configuration":{"id":"configured"}`
	const action = `"testResult":{` + id + `,"run":1,"shard":1,"attempt":1}`
	const advertised = `{"id":{"targetCompleted":{` + id + `}},"completed":{"success":true},"children":[{` + action + `}]}` + "\n"
	const failed = `{"id":{` + action + `},"testResult":{"status":"FAILED"}}` + "\n"
	const summary = `{"id":{"testSummary":{` + id + `}},"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	const closure = `{"id":{` + action + `},"testResult":{"status":"FAILED_TO_BUILD"}}` + "\n"
	const genuine = advertised + failed + summary + closure
	for _, tc := range []struct {
		name, events string
		option       string
		exit         int
		want         bool
	}{
		{"exact closing event", genuine, "--notest_keep_going", 3, true},
		{"ordinary test lacks full fail-fast pair", genuine, "", 3, false},
		{"passing exit", genuine, "--notest_keep_going", 0, false},
		{"second closure", genuine + closure, "--notest_keep_going", 3, false},
		{"unadvertised action", failed + summary + closure, "--notest_keep_going", 3, false},
		{"closure before summary", advertised + failed + closure + summary, "--notest_keep_going", 3, false},
		{"normalized alias is not the same identity", advertised + failed + summary + strings.Replace(closure, label, "@@"+label, 1), "--notest_keep_going", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := tc.events + fmt.Sprintf("{\"finished\":{\"exitCode\":{\"code\":%d}},\"lastMessage\":true}\n", tc.exit)
			data := testZIP(t, map[string]string{"bep.json": events})
			archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			result := &delivery.ServiceCIResult{Test: &delivery.ServiceCIPhase{
				Command:  []string{"bazel", "test", "--config=ci", "--nokeep_going", tc.option},
				ExitCode: &tc.exit, FailedTargets: []string{label},
			}}
			if err := verifyRequiredTestEvents(archive, result, []string{label}); (err == nil) != tc.want {
				t.Fatalf("exact fail-fast closure acceptance = %v, want %t", err, tc.want)
			}
		})
	}
}

func TestRequiredTestEventsKeepsTheActualFailedLabel(t *testing.T) {
	const first = `{"id":{"testSummary":{"label":"//pkg:first","configuration":{"id":"same"}}},"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	const unjudged = `{"id":{"testSummary":{"label":"//pkg:incomplete","configuration":{"id":"same"}}},"testSummary":{"overallStatus":"INCOMPLETE"}}` + "\n"
	const later = `{"id":{"testSummary":{"label":"//pkg:later","configuration":{"id":"same"}}},"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	data := testZIP(t, map[string]string{"bep.json": first + unjudged + later})
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	exit, cutoff := 124, int64(len(first+unjudged))
	result := &delivery.ServiceCIResult{Test: &delivery.ServiceCIPhase{
		ExitCode: &exit, StoppedBEPBytes: &cutoff, FailedTargets: []string{"//pkg:later"},
	}}
	labels := []string{"//pkg:first", "//pkg:incomplete", "//pkg:later"}
	if verifyRequiredTestEvents(archive, result, labels) == nil {
		t.Fatal("a same-count selected label after the cutoff was accepted")
	}
	result.Test.FailedTargets = []string{"//pkg:first", "//pkg:incomplete"}
	if verifyRequiredTestEvents(archive, result, labels) == nil {
		t.Fatal("an unjudged summary was accepted as a verified failure")
	}
	result.Test.FailedTargets = []string{"//pkg:first"}
	if err := verifyRequiredTestEvents(archive, result, labels); err != nil {
		t.Fatalf("the original failed label before the cutoff was lost: %v", err)
	}
}

func TestRequiredStoppedPrefixBindsTheOriginalFailedSummary(t *testing.T) {
	const one = `"label":"//pkg:first","configuration":{"id":"one"}`
	const two = `"label":"//pkg:unfinished","configuration":{"id":"two"}`
	const ready = `{"id":{"targetConfigured":{"label":"//pkg:first"}},"configured":{"testSize":"SMALL"},"children":[{"targetCompleted":{` + one + `}}]}` + "\n" +
		`{"id":{"targetConfigured":{"label":"//pkg:unfinished"}},"configured":{"testSize":"SMALL"},"children":[{"targetCompleted":{` + two + `}}]}` + "\n"
	const plan = ready + `{"id":{"targetCompleted":{` + one + `}},"aborted":{"reason":"NO_BUILD"}}` + "\n" +
		`{"id":{"targetCompleted":{` + two + `}},"aborted":{"reason":"NO_BUILD"}}` + "\n" +
		`{"finished":{"exitCode":{"code":1}},"lastMessage":true}` + "\n"
	const first = `{"id":{"testSummary":{` + one + `}},"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	const later = `{"id":{"testSummary":{` + two + `}},"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	frozen := ready + first
	hash := func(data string) string { return files.SHA256([]byte(data)) }
	for _, tc := range []struct {
		name, frozenFile, frozenHash, firstHash string
		want                                    bool
		cutoff                                  int64
	}{
		{"verified stopped prefix", frozen, hash(frozen), hash(first), true, int64(len(frozen))},
		{"two selected failures before the stop", frozen + later, hash(frozen + later), hash(first), true, int64(len(frozen + later))},
		{"substituted frozen bytes", frozen + later, hash(frozen), hash(first), false, int64(len(frozen))},
		{"post-stop summary", frozen, hash(frozen), hash(later), false, int64(len(frozen))},
		{"omitted first failure", frozen, hash(frozen), "", false, int64(len(frozen))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := testZIP(t, map[string]string{
				"test-configuration.json": plan, "bep.stopped.json": tc.frozenFile, "bep.json": frozen + later,
			})
			archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			var result delivery.ServiceCIResult
			raw := fmt.Sprintf(`{"Test":{"exit_code":124,"stopped_bep_bytes":%d,"stopped_bep_sha256":%q,"stopped_test_failure_sha256":%q,"failed_targets":["//pkg:first"]},`+
				`"ReportedFailure":{"first_failed_phase":"test","exit_code":124,"stopped_test_failure_sha256":%q}}`, tc.cutoff, tc.frozenHash, tc.firstHash, tc.firstHash)
			if err := json.Unmarshal([]byte(raw), &result); err != nil {
				t.Fatal(err)
			}
			err = verifyRequiredTestEvents(archive, &result, []string{"//pkg:first", "//pkg:unfinished"})
			if (err == nil) != tc.want {
				t.Fatalf("stopped prefix verification = %v, want accepted %t", err, tc.want)
			}
		})
	}
}

func TestStarterChecksOriginalArchiveAndRecoversAReceiptWithoutPublishingTwice(t *testing.T) {
	entry, j, now := testAttempt(t)
	git := &testGitHub{loseCreateReply: true}
	members := testExactTargetArchive(t, entry, "go-cases")
	data := testZIP(t, members)
	original := members["worker-record.json"]
	entry.SubmitStarted = true
	entry.workerIdentity = workerIdentity{ManagerJobUID: "original", WorkerJobUID: "central", PodUID: "pod"}
	exit := 0
	result := &delivery.ServiceCIResult{
		Request: entry.Request, ManagerJobUID: "original", WorkerJobUID: "central", PodUID: "pod",
		ObservedJobExitCode: &exit, ObservedTestedSHA: entry.Request.TestedSHA, ObservedRecipeSHA: entry.Request.RecipeSHA,
		ObservedLabelsSHA256: entry.Request.LabelsSHA256, ExactTargetsVerified: true,
		EvidenceSHA256: files.SHA256(data), WorkerRecordSHA256: files.SHA256([]byte(original)),
		EvidenceGeneration: testEvidenceGeneration,
		Runtime: &delivery.ServiceCIRuntime{BazelSandbox: "linux-sandbox", UserNamespaceExit: &exit,
			SandboxOptionsSHA256: strings.Repeat("d", 64), Docker: &delivery.ServiceCIDockerRuntime{Start: "passed", Isolation: "passed", Stop: "passed"}},
	}
	if _, err := verifyArchive(data, result.EvidenceSHA256, files.SHA256([]byte("different supervisor record"))); err == nil {
		t.Fatal("a substituted original worker record passed")
	}
	var actions []string
	ctrl := controller{journal: j, github: git, now: now, worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
		actions = append(actions, op)
		reply := workerReply{AttemptID: req.AttemptID, workerIdentity: entry.workerIdentity, State: "terminal",
			PodPhase: "Succeeded", NativeExit: &exit, DispatchObserved: true, Result: result}
		if op == "cleanup" {
			if req.ManagerJobUID != "original" {
				t.Fatalf("cleanup used another manager job: %#v", req)
			}
			reply.State = "absent"
		}
		return reply, nil
	}, readEvidence: func(_ context.Context, digest string, generation, _ int64) ([]byte, error) {
		if digest != result.EvidenceSHA256 || generation != testEvidenceGeneration {
			t.Fatalf("read a different private archive: digest %s, generation %d", digest, generation)
		}
		return data, nil
	}}
	if err := ctrl.reconcile(t.Context(), entry); err == nil || git.published == nil || git.published.Conclusion != "success" {
		t.Fatalf("expected a verified success with a lost write reply: %v, %#v", err, git.published)
	}
	restored, err := j.read(entry.AttemptID + ".json")
	if err != nil || !restored.PublishStarted || restored.CheckID != 0 {
		t.Fatalf("journal did not preserve the uncertain App write: %#v, %v", restored, err)
	}
	if err := ctrl.reconcile(t.Context(), &restored); err == nil || git.created != 1 {
		t.Fatalf("uncertain App write was attempted again: %v, creates=%d", err, git.created)
	}
	git.visible = true
	if err := ctrl.reconcile(t.Context(), &restored); err != nil || !restored.Done || restored.CheckID != 81 || git.created != 1 {
		t.Fatalf("recovery did not retain its one receipt and clean up: %#v, %v", restored, err)
	}
	if !slices.Equal(actions, []string{"observe", "cleanup"}) {
		t.Fatalf("native Job was duplicated or removed before proof: %v", actions)
	}
	reporting := &testGitHub{}
	ctrl.github = reporting
	retry := &attempt{workerRequest: workerRequest{Request: entry.Request}}
	retry.Request.RunAttempt++
	retry.Request.JobID++
	retry.AttemptID = attemptID(retry.Request.RunID, retry.Request.RunAttempt, retry.Request.JobID)
	if err := ctrl.reconcile(t.Context(), retry); err != nil || !retry.Done || retry.SubmitStarted ||
		reporting.created != 1 || reporting.published.Conclusion != "success" ||
		!strings.Contains(reporting.published.Text, result.EvidenceSHA256) || !slices.Equal(actions, []string{"observe", "cleanup"}) {
		t.Fatalf("the subsequent reporter lost the verified original result or repeated native work: %#v, %v", retry, err)
	}

	ctrl.github = &testGitHub{}
	changed := &attempt{workerRequest: workerRequest{Request: retry.Request}}
	changed.Request.RecipeSHA = strings.Repeat("f", 40)
	changed.Request.RunAttempt++
	changed.Request.JobID++
	changed.AttemptID = attemptID(changed.Request.RunID, changed.Request.RunAttempt, changed.Request.JobID)
	if err := ctrl.reconcile(t.Context(), changed); err != nil || !changed.Done || changed.SubmitStarted ||
		changed.Receipt.Conclusion != "failure" || strings.Contains(changed.Receipt.Text, result.EvidenceSHA256) ||
		!strings.Contains(changed.Receipt.Text, `"original_attempt"`) || !slices.Equal(actions, []string{"observe", "cleanup"}) {
		t.Fatalf("the subsequent reporter certified changed work or repeated native work: %#v, %v", changed, err)
	}
}

func testExactTargetArchive(t *testing.T, entry *attempt, mode string) map[string]string {
	t.Helper()
	entry.Labels = []string{"//pkg:case"}
	entry.Request.TargetEvidence = mode
	entry.Request.RequestID = "original-request"
	entry.Request.LabelsSHA256 = files.SHA256([]byte("//pkg:case\n"))
	identity := map[string]any{
		"workflow_sha": entry.Request.SourceSHA, "tested_sha": entry.Request.TestedSHA,
		"request_id": entry.Request.RequestID, "evidence": mode, "labels": entry.Labels,
	}
	request, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	const reports = "test-reports/pkg/case/run-1-shard-1-attempt-1/"
	const invocation = "19fcbb32-a1de-4ebd-b367-325d49bfab5c"
	report := map[string]any{"run": 1, "shard": 1, "attempt": 1, "provenance": "test_xml", "cases": 1}
	members := map[string]string{
		"request.json": string(request), "worker-record.json": `{"order":["exact-target"],"exit":0}`,
		"bazel.log": "one test passed", "bazel-log-size": "15\n", "bazel-exit-code": "0\n",
		"bazel-run-id": invocation + "\n", "bazel-result.json": `{"invocation":"` + invocation + `"}`,
		"bep.json":           `{"started":{"uuid":"` + invocation + `"}}` + "\n" + `{"buildFinished":{"exitCode":{"code":0}}}`,
		reports + "test.log": "PASS\n",
		reports + "test.xml": `<testsuite tests="1"><testcase name="TestCase"/></testsuite>`,
	}
	command, err := json.Marshal([]string{"bazel", "test", "--config=ci", "--nocache_test_results",
		"--flaky_test_attempts=1", "--runs_per_test=1", "--build_metadata=COMMIT_SHA=" + entry.Request.TestedSHA,
		"--build_metadata=WORKFLOW_COMMIT_SHA=" + entry.Request.SourceSHA, entry.Labels[0]})
	if err != nil {
		t.Fatal(err)
	}
	members["command.json"] = string(command)
	if mode == "go-cases" {
		report["provenance"] = "go_test2json_and_xml"
		report["nested_case_completeness"] = "verified"
		report["events"] = reports + "go-events.jsonl"
		members[reports+"go-events.jsonl"] = "{\"Action\":\"pass\",\"Test\":\"TestCase\"}\n"
	}
	identity["certification_status"] = "accepted"
	identity["execution_status"] = "passed"
	identity["bazel_step_outcome"] = "success"
	identity["exit_code"] = 0
	identity["replay"] = false
	identity["report_evidence"] = map[string][]any{entry.Labels[0]: {report}}
	proof, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	members["proof.json"] = string(proof)
	return members
}

func testZIP(t *testing.T, members map[string]string) []byte {
	t.Helper()
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	for name, body := range members {
		member, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprint(member, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestStarterExactTargetRequiresItsOriginalDownloadableProof(t *testing.T) {
	for _, control := range []struct {
		name, mode, want string
		change           func(map[string]string)
	}{
		{"target exit", "target-exit", "success", nil},
		{"Go cases", "go-cases", "success", nil},
		{"missing proof", "target-exit", "failure", func(m map[string]string) { delete(m, "proof.json") }},
		{"wrong request", "target-exit", "failure", func(m map[string]string) {
			m["proof.json"] = strings.ReplaceAll(m["proof.json"], `"original-request"`, `"different-request"`)
		}},
		{"missing Go report", "go-cases", "failure", func(m map[string]string) {
			delete(m, "test-reports/pkg/case/run-1-shard-1-attempt-1/go-events.jsonl")
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			entry, _, _ := testAttempt(t)
			members := testExactTargetArchive(t, entry, control.mode)
			if control.change != nil {
				control.change(members)
			}
			data := testZIP(t, members)
			entry.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
			exit := 0
			result := &delivery.ServiceCIResult{
				Request: entry.Request, ManagerJobUID: entry.ManagerJobUID, WorkerJobUID: entry.WorkerJobUID, PodUID: entry.PodUID,
				ObservedJobExitCode: &exit, ObservedTestedSHA: entry.Request.TestedSHA, ObservedRecipeSHA: entry.Request.RecipeSHA,
				ObservedLabelsSHA256: entry.Request.LabelsSHA256, ExactTargetsVerified: true,
				EvidenceSHA256: files.SHA256(data), WorkerRecordSHA256: files.SHA256([]byte(members["worker-record.json"])),
				EvidenceGeneration: testEvidenceGeneration,
				Runtime: &delivery.ServiceCIRuntime{BazelSandbox: "linux-sandbox", UserNamespaceExit: &exit,
					SandboxOptionsSHA256: strings.Repeat("e", 64), Docker: &delivery.ServiceCIDockerRuntime{Start: "passed", Isolation: "passed", Stop: "passed"}},
			}
			ctrl := controller{readEvidence: func(context.Context, string, int64, int64) ([]byte, error) { return data, nil }}
			check, err := ctrl.terminalReceipt(t.Context(), entry, workerReply{
				State: "terminal", PodPhase: "Succeeded", NativeExit: &exit, DispatchObserved: true, Result: result,
			})
			if err != nil || check.Conclusion != control.want {
				t.Fatalf("exact-target conclusion = %q, want %q: %v", check.Conclusion, control.want, err)
			}
		})
	}
}

func TestStarterCleansUpUnreadableTerminalEvidenceAfterReportingCloses(t *testing.T) {
	for _, reason := range []string{"deadline", "stale attempt"} {
		t.Run(reason, func(t *testing.T) {
			entry, j, now := testAttempt(t)
			entry.SubmitStarted = true
			entry.workerIdentity = workerIdentity{ManagerJobUID: "original", WorkerJobUID: "central", PodUID: "pod"}
			exit := 0
			result := &delivery.ServiceCIResult{
				Request: entry.Request, ManagerJobUID: entry.ManagerJobUID, WorkerJobUID: entry.WorkerJobUID, PodUID: entry.PodUID,
				ObservedJobExitCode: &exit, ObservedTestedSHA: entry.Request.TestedSHA, ObservedRecipeSHA: entry.Request.RecipeSHA,
				EvidenceSHA256: strings.Repeat("a", 64), WorkerRecordSHA256: strings.Repeat("b", 64),
				EvidenceGeneration: testEvidenceGeneration,
			}
			archiveErr := errors.New("private archive temporarily unreadable")
			git := new(testGitHub)
			var actions []string
			ctrl := controller{journal: j, github: git, now: now, worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
				actions = append(actions, op)
				if req.workerIdentity != entry.workerIdentity {
					t.Fatalf("native operation received different UIDs: %#v", req)
				}
				reply := workerReply{AttemptID: req.AttemptID, workerIdentity: req.workerIdentity, State: "terminal",
					PodPhase: "Succeeded", NativeExit: &exit, DispatchObserved: true, Result: result}
				if op == "cleanup" {
					reply.State = "absent"
				}
				return reply, nil
			}, readEvidence: func(_ context.Context, digest string, generation, _ int64) ([]byte, error) {
				if digest != result.EvidenceSHA256 || generation != testEvidenceGeneration {
					t.Fatalf("read a different private archive: digest %s, generation %d", digest, generation)
				}
				return nil, archiveErr
			}}
			if err := ctrl.reconcile(t.Context(), entry); !errors.Is(err, archiveErr) || entry.Done || entry.Receipt != nil ||
				git.created != 0 || !slices.Equal(actions, []string{"observe"}) {
				t.Fatalf("active attempt did not keep the original worker for an archive retry: %v, %v", err, actions)
			}
			if reason == "deadline" {
				ctrl.now = func() time.Time { return entry.Request.StartedAt.Add(42 * time.Minute) }
				git.findErr = errors.New("GitHub check lookup unavailable")
			} else {
				git.stale = true
			}
			if err := ctrl.reconcile(t.Context(), entry); err != nil || git.created != 0 ||
				!slices.Equal(actions, []string{"observe", "cleanup"}) {
				t.Fatalf("closed attempt did not clean up without publishing: %v, %v", err, actions)
			}
			restored, err := j.read(entry.AttemptID + ".json")
			if err != nil || !restored.Done || restored.Receipt == nil || restored.Receipt.Conclusion != "failure" ||
				!strings.Contains(restored.Receipt.Text, `"archive_unavailable":true`) ||
				strings.Contains(restored.Receipt.Text, `"reported_failure"`) {
				t.Fatalf("cleanup did not preserve the infrastructure failure: %#v, %v", restored, err)
			}
		})
	}
}

func TestStarterRecoversTheFirstTerminalFailureAfterThePodIsGone(t *testing.T) {
	testStarterFirstTerminalFailure(t, true, false)
}

func TestStarterReplaysTheFirstReportedFailureWhenItsArchiveIsUnavailable(t *testing.T) {
	testStarterFirstTerminalFailure(t, false, false)
}

func TestStarterRetainsTheFirstFailureWhenTheArchiveHasTheWrongDigest(t *testing.T) {
	testStarterFirstTerminalFailure(t, false, true)
}

func testStarterFirstTerminalFailure(t *testing.T, recovered, corrupt bool) {
	t.Helper()
	entry, journal, now := testAttempt(t)
	entry.SubmitStarted = true
	entry.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
	if err := journal.save(entry); err != nil {
		t.Fatal(err)
	}
	const record = `{"outcome":"failed"}`
	data := testZIP(t, map[string]string{"worker-record.json": record})
	exit := 1
	selection := files.SHA256([]byte("//pkg:broken\n"))
	result := &delivery.ServiceCIResult{
		Request: entry.Request, ManagerJobUID: entry.ManagerJobUID, WorkerJobUID: entry.WorkerJobUID, PodUID: entry.PodUID,
		ObservedJobExitCode: &exit, ObservedTestedSHA: entry.Request.TestedSHA, ObservedRecipeSHA: entry.Request.RecipeSHA,
		EvidenceSHA256: files.SHA256(data), WorkerRecordSHA256: files.SHA256([]byte(record)),
		EvidenceGeneration: testEvidenceGeneration,
		SelectionComplete:  true, Selection: delivery.ServiceCISelection{Patterns: 1, SHA256: selection},
		BazelBinary: "/opt/bin/bazel", SelectionFile: "/work/targets.txt",
		Build: &delivery.ServiceCIPhase{ExitCode: &exit, SelectionSHA256: selection, FailedTargets: []string{"//pkg:broken"},
			Command: []string{"/opt/bin/bazel", "build", "--config=ci", "--build_tag_filters=-manual", "--target_pattern_file=/work/targets.txt",
				"--repo_env=LEGION_BASE_KIND=merged-range", "--repo_env=REGISTRY_MODE=merged-range",
				"--repo_env=LEGION_BASE_SHA=" + entry.Request.BaseSHA, "--repo_env=REGISTRY_BASE_SHA=" + entry.Request.BaseSHA,
				"--repo_env=REGISTRY_HEAD_SHA=" + entry.Request.TestedSHA, "--build_metadata=COMMIT_SHA=" + entry.Request.TestedSHA}},
	}
	archiveErr := errors.New("original bytes temporarily unavailable")
	if corrupt {
		archiveErr = nil
		data = append(data, 0)
	}
	var operations []string
	podGone := false
	git := new(testGitHub)
	ctrl := controller{journal: journal, github: git, now: now,
		readEvidence: func(_ context.Context, digest string, generation, _ int64) ([]byte, error) {
			if digest != result.EvidenceSHA256 || generation != testEvidenceGeneration {
				t.Fatalf("read a different private archive: digest %s, generation %d", digest, generation)
			}
			return data, archiveErr
		},
		worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
			operations = append(operations, op)
			if req.workerIdentity != entry.workerIdentity {
				t.Fatalf("an operation used another allocation: %#v", req.workerIdentity)
			}
			reply := workerReply{AttemptID: req.AttemptID, workerIdentity: req.workerIdentity}
			switch {
			case op == "cleanup":
				reply.State = "absent"
			case podGone:
				reply.State = "lost"
			default:
				reply.State, reply.PodPhase, reply.NativeExit, reply.DispatchObserved, reply.Result = "terminal", "Failed", &exit, true, result
			}
			return reply, nil
		}}
	if err := ctrl.reconcile(t.Context(), entry); err == nil || (!corrupt && !errors.Is(err, archiveErr)) || git.created != 0 {
		t.Fatalf("did not wait for the first terminal observation's bytes: %v", err)
	}
	restored, err := journal.read(entry.AttemptID + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if !recovered {
		podGone = true
		ctrl.now = func() time.Time { return entry.Request.StartedAt.Add(42 * time.Minute) }
		if err := ctrl.reconcile(t.Context(), &restored); err != nil || !restored.Done || git.created != 0 {
			t.Fatalf("cutoff did not settle the original failure: %#v, %v", restored.Receipt, err)
		}
		retry := &attempt{workerRequest: workerRequest{Request: entry.Request}}
		retry.Request.RunAttempt++
		retry.Request.JobID++
		retry.Request.StartedAt = entry.Request.StartedAt.Add(time.Minute)
		retry.AttemptID = attemptID(retry.Request.RunID, retry.Request.RunAttempt, retry.Request.JobID)
		if err := ctrl.reconcile(t.Context(), retry); err != nil || !retry.Done || git.created != 1 ||
			git.published.Conclusion != "failure" || !slices.Equal(operations, []string{"observe", "cleanup"}) {
			t.Fatalf("later reporter did not retain a single original failure: %v, %v", operations, err)
		}
		var fields struct {
			ArchiveUnavailable bool `json:"archive_unavailable"`
			ReportedFailure    struct {
				Phase  string   `json:"first_failed_phase"`
				Labels []string `json:"failed_targets"`
				Exit   int      `json:"exit_code"`
			} `json:"reported_failure"`
			VerifiedPhase string `json:"first_failed_phase"`
		}
		raw := git.published.Text
		if err := json.Unmarshal([]byte(raw), &fields); err != nil || !fields.ArchiveUnavailable || fields.VerifiedPhase != "" ||
			fields.ReportedFailure.Phase != "build" || fields.ReportedFailure.Exit != 1 ||
			!slices.Equal(fields.ReportedFailure.Labels, []string{"//pkg:broken"}) ||
			strings.Contains(raw, "evidence_sha256") || strings.Contains(raw, "worker_record_sha256") {
			t.Fatalf("report did not distinguish the original cause from missing proof: %s, %v", raw, err)
		}
		return
	}
	podGone, archiveErr = true, nil
	if err := ctrl.reconcile(t.Context(), &restored); err != nil || !restored.Done || git.created != 1 ||
		git.published.Conclusion != "failure" || !strings.Contains(git.published.Text, `"first_failed_phase":"build"`) ||
		!strings.Contains(git.published.Text, result.EvidenceSHA256) || !slices.Equal(operations, []string{"observe", "cleanup"}) {
		t.Fatalf("lost the first terminal failure or repeated native work: receipt %v, operations %v, error %v", git.published, operations, err)
	}
}

func TestStarterKeepsTheFirstFailureWhileCheckedResultIsPending(t *testing.T) {
	for _, changedDigest := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed digest %t", changedDigest), func(t *testing.T) {
			first, j, now := testAttempt(t)
			first.SubmitStarted = true
			first.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
			if err := j.save(first); err != nil {
				t.Fatal(err)
			}
			exit := 1
			result := &delivery.ServiceCIResult{
				Request: first.Request, ManagerJobUID: first.ManagerJobUID, WorkerJobUID: first.WorkerJobUID, PodUID: first.PodUID,
				ObservedJobExitCode: &exit, ObservedTestedSHA: first.Request.TestedSHA, ObservedRecipeSHA: first.Request.RecipeSHA,
				EvidenceSHA256: strings.Repeat("a", 64), WorkerRecordSHA256: strings.Repeat("b", 64),
				ReportedFailure: &delivery.ServiceCIFailure{FirstFailedPhase: "test", ExitCode: 3},
			}
			var ops []string
			git := new(testGitHub)
			ctrl := controller{journal: j, github: git, now: now,
				readEvidence: func(context.Context, string, int64, int64) ([]byte, error) {
					t.Fatal("pending or substituted result opened the archive")
					return nil, nil
				},
				worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
					ops = append(ops, op)
					if req.workerIdentity != first.workerIdentity {
						t.Fatalf("an operation used another allocation: %#v", req.workerIdentity)
					}
					switch op {
					case "observe":
						return workerReply{AttemptID: req.AttemptID, workerIdentity: req.workerIdentity, State: "terminal",
							PodPhase: "Failed", NativeExit: &exit, DispatchObserved: true, Result: result}, nil
					case "cleanup":
						return workerReply{AttemptID: req.AttemptID, workerIdentity: req.workerIdentity, State: "absent"}, nil
					default:
						t.Fatalf("unexpected operation %s", op)
						return workerReply{}, nil
					}
				}}
			if err := ctrl.reconcile(t.Context(), first); err != nil || git.created != 0 || first.Receipt != nil {
				t.Fatalf("pending proof settled early: %v, %#v", err, first.Receipt)
			}
			restored, err := j.read(first.AttemptID + ".json")
			if err != nil || restored.Terminal == nil || restored.Terminal.Result.ReportedFailure == nil ||
				restored.Terminal.Result.ReportedFailure.FirstFailedPhase != "test" {
				t.Fatalf("original failure was absent at restart: %#v, %v", restored.Terminal, err)
			}
			if changedDigest {
				replacement := *result
				replacement.EvidenceGeneration = testEvidenceGeneration
				replacement.EvidenceSHA256 = strings.Repeat("c", 64)
				replacement.ReportedFailure = &delivery.ServiceCIFailure{FirstFailedPhase: "build", ExitCode: 1}
				result = &replacement
			}
			ctrl.now = func() time.Time { return first.Request.StartedAt.Add(42 * time.Minute) }
			if err := ctrl.reconcile(t.Context(), &restored); err != nil || !restored.Done || restored.Receipt == nil ||
				restored.Receipt.Conclusion != "failure" || git.created != 0 || !slices.Equal(ops, []string{"observe", "observe", "cleanup"}) {
				t.Fatalf("pending evidence did not settle at its original cutoff: %v, %#v, %v", err, restored.Receipt, ops)
			}
			raw := restored.Receipt.Text
			if !strings.Contains(raw, `"archive_unavailable":true`) ||
				!strings.Contains(raw, `"reported_failure":{"first_failed_phase":"test","exit_code":3}`) ||
				strings.Contains(raw, `"evidence_sha256"`) || strings.Contains(raw, `"worker_record_sha256"`) {
				t.Fatalf("cutoff lost the original diagnosis or granted archive proof: %s", raw)
			}
		})
	}
}

func TestRequiredControllerSettlesOnlyTheAuthenticatedInfrastructureTerminal(t *testing.T) {
	t.Run("ordinary reconciliation", func(t *testing.T) {
		testRequiredControllerInfrastructureTerminal(t, false)
	})
	t.Run("after cancellation intent is saved", func(t *testing.T) {
		testRequiredControllerInfrastructureTerminal(t, true)
	})
}

func testRequiredControllerInfrastructureTerminal(t *testing.T, resumeCancel bool) {
	t.Helper()
	entry, j, now := testAttempt(t)
	entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
	entry.SubmitStarted = true
	entry.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
	if resumeCancel {
		entry.CancelStarted = true
		if err := j.save(entry); err != nil {
			t.Fatal(err)
		}
		restored, err := j.read(entry.AttemptID + ".json")
		if err != nil {
			t.Fatal(err)
		}
		entry = &restored
	}
	checks := new(testGitHub)
	reply := workerReply{AttemptID: entry.AttemptID, State: "lost", workerIdentity: entry.workerIdentity}
	observed := 0
	ctrl := controller{journal: j, github: checks, now: now, worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
		if op != "observe" || req.workerIdentity != entry.workerIdentity {
			t.Fatalf("an unverified allocation was used for %s", op)
		}
		observed++
		return reply, nil
	}}
	if err := ctrl.reconcile(t.Context(), entry); err != nil || entry.Done || entry.Receipt != nil {
		t.Fatalf("temporary loss settled the workflow: %v", err)
	}
	reply.State, reply.workerIdentity = "absent", workerIdentity{}
	if err := ctrl.reconcile(t.Context(), entry); err != nil || entry.Done || entry.Receipt != nil {
		t.Fatalf("identity-free absence settled the workflow: %v", err)
	}
	reply.workerIdentity = entry.workerIdentity
	reply.State, reply.PodPhase = "infrastructure_lost", "Failed"
	reply.InfrastructureFailure = &workerInfrastructureFailure{Reason: "Evicted", PodResourceVersion: "32"}
	if err := ctrl.reconcile(t.Context(), entry); err != nil || !entry.Done || checks.created != 1 ||
		checks.published.Conclusion != "failure" || !strings.Contains(checks.published.Text, `"infrastructure_failure":"Evicted"`) || observed != 3 {
		t.Fatalf("eviction did not settle once without deletion: count=%d, error=%v", observed, err)
	}
	restored, err := j.read(entry.AttemptID + ".json")
	if err != nil || !restored.Done || restored.InfrastructureTerminal == nil ||
		restored.InfrastructureTerminal.InfrastructureFailure.PodResourceVersion != "32" {
		t.Fatalf("restart lost the confirmed eviction: %v", err)
	}
}

func TestRequiredCancelDoesNotSettleOnBareAbsence(t *testing.T) {
	entry, journal, now := testAttempt(t)
	entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
	entry.SubmitStarted, entry.ManagerJobUID = true, "manager"
	ctrl := controller{journal: journal, now: now,
		worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
			if op != "cancel" {
				t.Fatal("expected an original cancellation")
			}
			return workerReply{AttemptID: req.AttemptID, State: "absent"}, nil
		}}
	if err := ctrl.cancel(t.Context(), entry); err != nil || !entry.CancelStarted || entry.Done {
		t.Fatalf("bare cancellation reply settled the original: %v", err)
	}
}

func TestRequiredCancellationSettlesOnlyAnAcknowledgedOriginal(t *testing.T) {
	for _, name := range []string{"queued", "running", "unknown version", "unclaimed", "different Pod", "queued with Pod evidence"} {
		t.Run(name, func(t *testing.T) {
			entry, journal, now, unlock := testAttemptWithUnlock(t)
			defer func() { unlock() }()
			entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
			entry.SubmitStarted, entry.CancelStarted = true, name != "unclaimed"
			entry.ManagerJobUID = "manager"
			if name == "running" || name == "different Pod" {
				entry.WorkerJobUID, entry.PodUID = "worker", "pod"
			}
			if err := journal.save(entry); err != nil {
				t.Fatal(err)
			}
			unlock()
			var err error
			journal, unlock, err = openJournal(journal.dir)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := journal.read(entry.AttemptID + ".json")
			if err != nil {
				t.Fatal(err)
			}
			observations := 0
			reply := workerReply{AttemptID: restored.AttemptID, State: "absent"}
			ctrl := controller{journal: journal, now: now, github: new(testGitHub),
				worker: func(_ context.Context, op string, _ workerRequest) (workerReply, error) {
					if op != "observe" {
						t.Fatalf("recovery issued an unexpected %s", op)
					}
					observations++
					return reply, nil
				}}
			if err := ctrl.reconcile(t.Context(), &restored); err != nil || restored.Done {
				t.Fatalf("bare absence settled the original: %v", err)
			}
			reply.State, reply.workerIdentity = "cancelled", restored.workerIdentity
			reply.Cancellation = &workerCancellation{ManagerJobResourceVersion: "original-version"}
			switch name {
			case "unknown version":
				reply.Cancellation.ManagerJobResourceVersion = ""
			case "different Pod":
				reply.PodUID = "replacement"
			case "queued with Pod evidence":
				reply.PodPhase = "Running"
			}
			want := name == "queued" || name == "running"
			err = ctrl.reconcile(t.Context(), &restored)
			if (err == nil) != want || observations != 2 || restored.Done != want {
				t.Fatalf("unexpected cancellation settlement: %v, observations %d", err, observations)
			}
			saved, err := journal.read(entry.AttemptID + ".json")
			if err != nil || saved.Receipt != nil || saved.Terminal != nil ||
				(want && (saved.CancellationTerminal == nil || saved.CancellationTerminal.workerIdentity != reply.workerIdentity ||
					saved.CancellationTerminal.Cancellation.ManagerJobResourceVersion != "original-version")) ||
				(!want && saved.CancellationTerminal != nil) {
				t.Fatalf("journal did not retain exactly the accepted cancellation acknowledgement: %v", err)
			}
		})
	}
}

func TestRequiredQueuedCancellationNeedsThePreviouslyKnownOriginal(t *testing.T) {
	for _, tc := range []struct {
		name, saved, observed string
	}{
		{"manager unknown", "", ""},
		{"first observed only after cancellation", "", "first-manager"},
		{"replacement manager", "first-manager", "replacement-manager"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, journal, now := testAttempt(t)
			entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
			entry.SubmitStarted, entry.ManagerJobUID = true, tc.saved
			observations := 0
			ctrl := controller{journal: journal, now: now, github: &testGitHub{stale: true},
				worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
					if op != "observe" {
						t.Fatal("unknown or replaced queued manager authorized a mutation")
					}
					observations++
					return workerReply{AttemptID: req.AttemptID, State: "pending",
						workerIdentity: workerIdentity{ManagerJobUID: tc.observed}}, nil
				}}
			_ = ctrl.reconcile(t.Context(), entry)
			if observations == 0 || entry.CancelStarted || entry.CancellationTerminal != nil {
				t.Fatal("reconcile did not preserve its queued identity boundary")
			}
		})
	}
}
