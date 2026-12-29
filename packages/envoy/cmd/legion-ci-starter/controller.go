package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

const maxWireBytes = 256 << 10

// workerIdentity is assigned by the manager and central worker APIs, never by test code.
type workerIdentity struct {
	ManagerJobUID string `json:"manager_job_uid,omitempty"`
	WorkerJobUID  string `json:"worker_job_uid,omitempty"`
	PodUID        string `json:"pod_uid,omitempty"`
}

type workerRequest struct {
	AttemptID string                            `json:"attempt_id"`
	Request   delivery.AdmittedServiceCIRequest `json:"request"`
	Labels    []string                          `json:"labels,omitempty"`
	workerIdentity
}

type workerReply struct {
	AttemptID string `json:"attempt_id"`
	State     string `json:"state"`
	workerIdentity
	PodPhase         string                    `json:"pod_phase,omitempty"`
	NativeExit       *int                      `json:"native_exit,omitempty"`
	DispatchObserved bool                      `json:"dispatch_observed,omitempty"`
	Result           *delivery.ServiceCIResult `json:"result,omitempty"`
}

type attempt struct {
	workerRequest
	SubmitStarted  bool                    `json:"submit_started"`
	CancelStarted  bool                    `json:"cancel_started"`
	Terminal       *workerReply            `json:"terminal,omitempty"`
	Receipt        *githubapp.CheckRunPost `json:"receipt,omitempty"`
	PublishStarted bool                    `json:"publish_started"`
	CheckID        int64                   `json:"check_id,omitempty"`
	Done           bool                    `json:"done"`
}

func attemptID(runID int64, runAttempt int, jobID int64) string {
	return files.SHA256([]byte(fmt.Sprintf("legion-ci/1146927990/%d/%d/%d", runID, runAttempt, jobID)))[:32]
}

type nativeWorker func(context.Context, string, workerRequest) (workerReply, error)

func execWorker(bin string) nativeWorker {
	return func(ctx context.Context, op string, request workerRequest) (workerReply, error) {
		var reply workerReply
		payload, err := json.Marshal(request)
		if err != nil || len(payload) > maxWireBytes {
			return reply, errors.New("invalid worker request envelope")
		}
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		child := exec.CommandContext(ctx, bin, op)
		child.Stdin = bytes.NewReader(payload)
		child.Stderr = os.Stderr
		out := boundedOutput{remaining: maxWireBytes}
		child.Stdout = &out
		if err := child.Run(); err != nil {
			return reply, fmt.Errorf("native worker %s: %w", op, err)
		}
		if err := json.Unmarshal(out.body.Bytes(), &reply); err != nil {
			return reply, fmt.Errorf("decode native worker %s reply: %w", op, err)
		}
		return reply, nil
	}
}

type boundedOutput struct {
	body      bytes.Buffer
	remaining int
}

func (out *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > out.remaining {
		return 0, errors.New("native worker reply exceeds its size limit")
	}
	out.remaining -= len(p)
	return out.body.Write(p)
}

type verdictGitHub interface {
	recheck(context.Context, delivery.AdmittedServiceCIRequest) error
	findReceipt(context.Context, githubapp.CheckRunPost) (int64, error)
	createReceipt(context.Context, githubapp.CheckRunPost) (int64, error)
}

type controller struct {
	journal      *journal
	worker       nativeWorker
	github       verdictGitHub
	readEvidence func(ctx context.Context, sha string, generation, limit int64) ([]byte, error)
	now          func() time.Time
}

func (c *controller) workerCall(ctx context.Context, entry *attempt, op string) (workerReply, error) {
	reply, err := c.worker(ctx, op, entry.workerRequest)
	if err != nil {
		return reply, err
	}
	if reply.AttemptID != entry.AttemptID {
		return reply, errors.New("native worker replied for another attempt")
	}
	if reply.State == "absent" {
		if reply.workerIdentity != entry.workerIdentity && reply.workerIdentity != (workerIdentity{}) {
			return reply, errors.New("native worker reported an unrelated absent allocation")
		}
		return reply, nil
	}
	if op == "observe" && reply.State == "pending" && entry.workerIdentity == (workerIdentity{}) &&
		reply.workerIdentity == (workerIdentity{}) {
		return reply, nil
	}
	switch reply.State {
	case "pending", "running", "terminal", "lost":
	default:
		return reply, errors.New("native worker reported an unknown state")
	}
	if reply.ManagerJobUID == "" || reply.WorkerJobUID == reply.ManagerJobUID ||
		(entry.ManagerJobUID != "" && entry.ManagerJobUID != reply.ManagerJobUID) ||
		(entry.WorkerJobUID != "" && entry.WorkerJobUID != reply.WorkerJobUID) ||
		(entry.PodUID != "" && entry.PodUID != reply.PodUID) ||
		(reply.PodUID != "" && reply.WorkerJobUID == "") {
		return reply, errors.New("native worker replied with a missing or replaced allocation")
	}
	if op == "observe" {
		return reply, nil
	}
	return reply, c.retainWorkerIdentity(entry, reply.workerIdentity)
}

func (c *controller) retainWorkerIdentity(entry *attempt, identity workerIdentity) error {
	if entry.workerIdentity == identity {
		return nil
	}
	next := *entry
	next.workerIdentity = identity
	if err := c.journal.save(&next); err != nil {
		return err
	}
	*entry = next
	return nil
}

func (c *controller) active(ctx context.Context, request delivery.AdmittedServiceCIRequest) (bool, error) {
	active, _, err := c.activity(ctx, request)
	return active, err
}

func (c *controller) withinReportingWindow(request delivery.AdmittedServiceCIRequest) bool {
	minutes := 100
	if request.Mode == "exact-target" {
		minutes = 45
	}
	return !request.StartedAt.IsZero() && c.now().Before(request.StartedAt.Add(time.Duration(minutes-3)*time.Minute))
}

func (c *controller) activity(ctx context.Context, request delivery.AdmittedServiceCIRequest) (active, canReplay bool, err error) {
	if !c.withinReportingWindow(request) {
		return false, false, nil
	}
	err = c.github.recheck(ctx, request)
	if errors.Is(err, delivery.ErrServiceCIAttemptRetried) || errors.Is(err, delivery.ErrServiceCIReporterFailed) {
		return false, true, nil
	}
	if errors.Is(err, delivery.ErrServiceCIAttemptStale) {
		return false, false, nil
	}
	return err == nil, false, err
}

func (c *controller) reconcile(ctx context.Context, entry *attempt) error {
	if entry.Receipt != nil {
		return c.finish(ctx, entry)
	}
	if entry.CancelStarted {
		return c.remove(ctx, entry, "cancel")
	}
	if entry.Terminal != nil && entry.Terminal.Result.EvidenceGeneration > 0 {
		return c.finishTerminal(ctx, entry)
	}
	if entry.SubmitStarted {
		reply, err := c.workerCall(ctx, entry, "observe")
		if err != nil {
			if entry.Terminal != nil {
				return c.finishTerminal(ctx, entry)
			}
			if !c.withinReportingWindow(entry.Request) {
				return c.retainReceipt(ctx, entry, unavailableCheck(entry.Request))
			}
			active, canReplay, activityErr := c.activity(ctx, entry.Request)
			if activityErr == nil && !active && !canReplay && entry.ManagerJobUID != "" {
				return c.cancel(ctx, entry)
			}
			return errors.Join(err, activityErr)
		}
		if reply.State == "terminal" {
			if err := c.retainTerminal(entry, reply); err != nil {
				return err
			}
			if entry.Terminal == nil {
				return c.retainReceipt(ctx, entry, unavailableCheck(entry.Request))
			}
		}
		if entry.Terminal != nil {
			return c.finishTerminal(ctx, entry)
		}
		if reply.State == "absent" {
			return c.retainReceipt(ctx, entry, unavailableCheck(entry.Request))
		}
		if err := c.retainWorkerIdentity(entry, reply.workerIdentity); err != nil {
			return err
		}
		if reply.State == "lost" {
			return c.retainReceipt(ctx, entry, unavailableCheck(entry.Request))
		}
	}
	active, canReplay, err := c.activity(ctx, entry.Request)
	if err != nil {
		return err
	}
	if canReplay && entry.SubmitStarted {
		return nil
	}
	if !active {
		if entry.ManagerJobUID == "" {
			entry.Done = true
			return c.journal.save(entry)
		}
		return c.cancel(ctx, entry)
	}
	if entry.SubmitStarted || entry.ManagerJobUID != "" {
		return nil
	}
	original, err := c.journal.original(entry)
	if err != nil {
		return err
	}
	if original != nil {
		if original.Receipt == nil && !original.Done {
			return nil
		}
		check, err := replayReceipt(entry, original)
		if err != nil {
			return err
		}
		return c.retainReceipt(ctx, entry, check)
	}
	entry.SubmitStarted = true
	if err := c.journal.save(entry); err != nil {
		return err
	}
	reply, err := c.workerCall(ctx, entry, "submit")
	if err == nil && (reply.State == "absent" || reply.ManagerJobUID == "") {
		return errors.New("native submit did not identify a manager job")
	}
	return err
}

func (c *controller) cancel(ctx context.Context, entry *attempt) error {
	next := *entry
	next.CancelStarted = true
	if err := c.journal.save(&next); err != nil {
		return err
	}
	*entry = next
	return c.remove(ctx, entry, "cancel")
}

func (c *controller) retainTerminal(entry *attempt, reply workerReply) error {
	next := *entry
	next.workerIdentity = reply.workerIdentity
	if !boundTerminalResult(&next, reply) {
		return nil
	}
	if first := entry.Terminal; first != nil {
		original, checked := first.Result, *reply.Result
		if checked.EvidenceGeneration <= 0 || *first.NativeExit != *reply.NativeExit ||
			original.EvidenceSHA256 != checked.EvidenceSHA256 || original.WorkerRecordSHA256 != checked.WorkerRecordSHA256 {
			return nil
		}
		checked.ReportedFailure = original.ReportedFailure
		reply.Result = &checked
	}
	next.Terminal = &reply
	if err := c.journal.save(&next); err != nil {
		return err
	}
	*entry = next
	return nil
}

func (c *controller) finishTerminal(ctx context.Context, entry *attempt) error {
	if entry.Terminal.Result.EvidenceGeneration <= 0 {
		return c.finishUnavailable(ctx, entry, nil)
	}
	check, err := c.terminalReceipt(ctx, entry, *entry.Terminal)
	if err != nil {
		return c.finishUnavailable(ctx, entry, err)
	}
	if check.Conclusion == "success" && !c.withinReportingWindow(entry.Request) {
		check.Conclusion = "failure"
		check.Summary = "The service verified the original result after its reporting deadline."
	}
	return c.retainReceipt(ctx, entry, check)
}

func (c *controller) finishUnavailable(ctx context.Context, entry *attempt, cause error) error {
	active, canReplay, err := c.activity(ctx, entry.Request)
	if err != nil || active || canReplay {
		return errors.Join(cause, err)
	}
	check, err := delivery.ServiceCIArchiveUnavailableCheck(entry.Request, entry.ManagerJobUID, *entry.Terminal.Result)
	if err != nil {
		check = unavailableCheck(entry.Request)
	}
	return c.retainReceipt(ctx, entry, check)
}

var evidenceDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func boundTerminalResult(entry *attempt, reply workerReply) bool {
	result := reply.Result
	if result == nil || reply.NativeExit == nil || result.ObservedJobExitCode == nil || !reply.DispatchObserved ||
		*reply.NativeExit < 0 || *reply.NativeExit > 255 ||
		*reply.NativeExit != *result.ObservedJobExitCode || (*reply.NativeExit == 0 && reply.PodPhase != "Succeeded") ||
		(*reply.NativeExit != 0 && reply.PodPhase != "Failed") {
		return false
	}
	digests := evidenceDigest.MatchString(result.EvidenceSHA256) && evidenceDigest.MatchString(result.WorkerRecordSHA256)
	expectedEvidence := digests && result.EvidenceGeneration > 0
	if result.EvidenceGeneration == 0 && *reply.NativeExit > 0 {
		expectedEvidence = digests || (result.EvidenceSHA256 == "" && result.WorkerRecordSHA256 == "")
	}
	return expectedEvidence && result.Request == entry.Request && result.ManagerJobUID != "" && result.ManagerJobUID == entry.ManagerJobUID &&
		result.WorkerJobUID != "" && result.WorkerJobUID == entry.WorkerJobUID && result.PodUID != "" && result.PodUID == entry.PodUID &&
		result.ObservedTestedSHA == entry.Request.TestedSHA && result.ObservedBaseSHA == entry.Request.BaseSHA &&
		result.ObservedRecipeSHA == entry.Request.RecipeSHA
}

func (c *controller) terminalReceipt(ctx context.Context, entry *attempt, reply workerReply) (githubapp.CheckRunPost, error) {
	if !boundTerminalResult(entry, reply) {
		return unavailableCheck(entry.Request), nil
	}
	result := reply.Result
	readContext, cancel := context.WithTimeout(ctx, files.OpenTimeout)
	defer cancel()
	data, err := c.readEvidence(readContext, result.EvidenceSHA256, result.EvidenceGeneration, mergebotgithub.ServiceCIEvidenceLimit)
	if err != nil {
		return githubapp.CheckRunPost{}, err
	}
	archive, err := verifyArchive(data, result.EvidenceSHA256, result.WorkerRecordSHA256)
	if err != nil {
		return githubapp.CheckRunPost{}, err
	}
	if entry.Request.IsRequiredPackageCI() && verifyRequiredPackageArchive(archive, result) != nil {
		unverified := *result
		unverified.ReportedFailure = nil
		return delivery.ServiceCIArchiveUnavailableCheck(entry.Request, entry.ManagerJobUID, unverified)
	}
	check, err := delivery.ServiceCICheck(entry.Request, entry.ManagerJobUID, *result)
	if err == nil && check.Conclusion == "success" && entry.Request.Mode == "exact-target" {
		if err := verifyExactTargetArchive(archive, entry); err != nil {
			return unavailableCheck(entry.Request), nil
		}
	}
	return check, err
}

func verifyArchive(data []byte, digest, original string) (*zip.Reader, error) {
	if len(data) > mergebotgithub.ServiceCIEvidenceLimit || files.SHA256(data) != digest {
		return nil, errors.New("worker archive length or digest differs from the terminal record")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	err = delivery.VisitArtifactEntry(archive, "worker-record.json", 64<<10, func(input io.Reader) error {
		body, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		if files.SHA256(body) != original {
			return errors.New("archived supervisor record differs from the original bytes")
		}
		return nil
	})
	return archive, err
}

func verifyRequiredPackageArchive(archive *zip.Reader, result *delivery.ServiceCIResult) error {
	var original struct {
		Request      delivery.AdmittedServiceCIRequest   `json:"request"`
		WorkerJobUID string                              `json:"worker_job_uid"`
		PodUID       string                              `json:"pod_uid"`
		Selection    delivery.ServiceCISelection         `json:"selection"`
		VetFailure   *delivery.ServiceCIModuleVetFailure `json:"vet_failure"`
		StopReason   string                              `json:"stop_reason"`
		Timeout      int                                 `json:"timeout_seconds"`
		Preparation  int                                 `json:"prepare_budget_seconds"`
		Phases       []struct {
			Name string `json:"phase"`
			delivery.ServiceCIPhase
		} `json:"phases"`
	}
	if err := delivery.VisitArtifactEntry(archive, "worker-record.json", 64<<10, func(input io.Reader) error {
		return json.NewDecoder(input).Decode(&original)
	}); err != nil {
		return err
	}
	request := result.Request
	request.BaseRef, request.Ref, request.StartedAt = "", "", time.Time{}
	if original.Request != request || original.WorkerJobUID != result.WorkerJobUID || original.PodUID != result.PodUID {
		return errors.New("required package record differs from the original admitted job")
	}
	var reportedVet *delivery.ServiceCIModuleVetFailure
	if result.ReportedFailure != nil {
		reportedVet = result.ReportedFailure.ModuleVet
	}
	if !sameComparablePointer(original.VetFailure, reportedVet) {
		return errors.New("required vet failure differs from the original selector")
	}
	if result.StopReason != "" && (original.StopReason != result.StopReason ||
		original.Timeout != result.TimeoutSeconds || original.Preparation != result.PrepareBudgetSeconds) {
		return errors.New("required deadline differs from the original supervisor record")
	}
	if test := result.Test; test != nil {
		if !result.SelectionComplete || result.Selection.Patterns <= 0 ||
			len(original.Phases) != 1 || original.Phases[0].Name != "test" {
			return errors.New("required test lacks an original phase and complete selection")
		}
		phase := original.Phases[0].ServiceCIPhase
		if phase.ExitCode == nil || test.ExitCode == nil || *phase.ExitCode != *test.ExitCode ||
			!sameComparablePointer(phase.StoppedBEPBytes, test.StoppedBEPBytes) ||
			phase.SelectionSHA256 != test.SelectionSHA256 || !slices.Equal(phase.Command, test.Command) {
			return errors.New("required test result differs from the original phase")
		}
	} else if len(original.Phases) != 0 {
		return errors.New("required package result omitted an original phase")
	}
	if !result.SelectionComplete {
		if original.Selection != (delivery.ServiceCISelection{}) || result.Selection != (delivery.ServiceCISelection{}) ||
			slices.ContainsFunc(archive.File, func(member *zip.File) bool { return member.Name == "affected-targets.txt" }) {
			return errors.New("an incomplete required selection contains an original selector result")
		}
		return nil
	}
	if original.Selection.Scope != result.Selection.Scope || original.Selection.SHA256 != result.Selection.SHA256 ||
		original.Selection.Patterns != result.Selection.Patterns {
		return errors.New("required package scope or digest differs from the original selection")
	}
	return delivery.VisitArtifactEntry(archive, "affected-targets.txt", mergebotgithub.ServiceCIEvidenceLimit, func(input io.Reader) error {
		selected, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		if !result.Selection.MatchesRequiredLabels(selected) {
			return errors.New("required package selector file differs from the checked selection")
		}
		labels := strings.Fields(string(selected))
		unselected := func(label string) bool {
			_, found := slices.BinarySearch(labels, label)
			return !found
		}
		if result.Test != nil && slices.ContainsFunc(result.Test.FailedTargets, unselected) ||
			result.ReportedFailure != nil && slices.ContainsFunc(result.ReportedFailure.FailedTargets, unselected) {
			return errors.New("required package report names a failure outside the original selection")
		}
		return verifyRequiredTestEvents(archive, result, labels)
	})
}

func sameComparablePointer[T comparable](left, right *T) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

func unavailableCheck(request delivery.AdmittedServiceCIRequest) githubapp.CheckRunPost {
	return githubapp.CheckRunPost{Name: "legion-build-service", HeadSHA: request.SourceSHA, Conclusion: "failure",
		ExternalID: fmt.Sprintf("legion-ci:%d:%d:%s", request.RunID, request.RunAttempt, request.Mode),
		Title:      "Legion build service", Summary: "The service could not substantiate the native worker result."}
}

func replayReceipt(entry, original *attempt) (githubapp.CheckRunPost, error) {
	receipt := unavailableCheck(entry.Request)
	first, retry := original.Request, entry.Request
	receipt.Summary = fmt.Sprintf("The original execution belongs to Actions run %d, attempt %d, job %d.", first.RunID, first.RunAttempt, first.JobID)
	same := retry
	same.RunID, same.RunAttempt, same.JobID, same.StartedAt = first.RunID, first.RunAttempt, first.JobID, first.StartedAt
	fields := map[string]json.RawMessage{}
	if same == first && original.Receipt != nil && original.Receipt.Text != "" {
		if err := json.Unmarshal([]byte(original.Receipt.Text), &fields); err != nil {
			return githubapp.CheckRunPost{}, err
		}
		receipt.Conclusion = original.Receipt.Conclusion
		receipt.Summary += " " + original.Receipt.Summary
	}
	originalAttempt := map[string]any{"run_id": first.RunID, "run_attempt": first.RunAttempt, "job_id": first.JobID}
	binding := map[string]any{
		"run_id": retry.RunID, "run_attempt": retry.RunAttempt, "job_id": retry.JobID,
		"original_attempt": originalAttempt,
	}
	if retry.IsRequiredPackageCI() && same == first {
		binding["started_at"] = retry.StartedAt
		originalAttempt["started_at"] = first.StartedAt
	}
	identity, err := json.Marshal(binding)
	if err != nil {
		return githubapp.CheckRunPost{}, err
	}
	if err := json.Unmarshal(identity, &fields); err != nil {
		return githubapp.CheckRunPost{}, err
	}
	data, err := json.Marshal(fields)
	receipt.Text = string(data)
	return receipt, err
}

func (c *controller) retainReceipt(ctx context.Context, entry *attempt, check githubapp.CheckRunPost) error {
	next := *entry
	next.Receipt = &check
	if err := c.journal.save(&next); err != nil {
		return err
	}
	*entry = next
	return c.finish(ctx, entry)
}

func (c *controller) finish(ctx context.Context, entry *attempt) error {
	if entry.CheckID == 0 {
		id, err := c.github.findReceipt(ctx, *entry.Receipt)
		if err != nil {
			active, recheckErr := c.active(ctx, entry.Request)
			if recheckErr != nil || active {
				return errors.Join(err, recheckErr)
			}
			return c.remove(ctx, entry, "cleanup")
		}
		if id == 0 {
			active, err := c.active(ctx, entry.Request)
			if err != nil {
				return err
			}
			if !active {
				return c.remove(ctx, entry, "cleanup")
			}
			if entry.PublishStarted {
				return errors.New("check creation is uncertain; waiting for the existing receipt to appear")
			}
			entry.PublishStarted = true
			if err := c.journal.save(entry); err != nil {
				return err
			}
			created, err := c.github.createReceipt(ctx, *entry.Receipt)
			if err != nil {
				return err
			}
			id, err = c.github.findReceipt(ctx, *entry.Receipt)
			if err != nil || id == 0 || id != created {
				return errors.New("the published check has not been read back at the same identity")
			}
		}
		entry.CheckID = id
		if err := c.journal.save(entry); err != nil {
			return err
		}
	}
	return c.remove(ctx, entry, "cleanup")
}

func (c *controller) remove(ctx context.Context, entry *attempt, op string) error {
	if entry.ManagerJobUID == "" {
		entry.Done = true
		return c.journal.save(entry)
	}
	reply, err := c.workerCall(ctx, entry, op)
	if err != nil || reply.State != "absent" {
		return err
	}
	entry.Done = true
	return c.journal.save(entry)
}

type githubBoundary struct {
	client      *githubapp.Client
	appID       int64
	stagingBase stagingBaseReader
}

func (g githubBoundary) recheck(ctx context.Context, request delivery.AdmittedServiceCIRequest) error {
	if request.Mode == "pr" {
		return delivery.RecheckServiceCIPullRequest(ctx, g.client, request)
	}
	err := delivery.RecheckProtectedServiceCI(ctx, g.client, request)
	if err != nil && !errors.Is(err, delivery.ErrServiceCIAttemptRetried) {
		return err
	}
	if request.Mode == "staging" {
		if g.stagingBase == nil {
			return errors.New("cannot recheck staging without its protected journal")
		}
		base, err := g.stagingBase(ctx, request.TestedSHA, request.Ref, request.RunID)
		if err != nil {
			return err
		}
		if base != request.BaseSHA {
			return delivery.ErrServiceCIAttemptStale
		}
	}
	return err
}

func (g githubBoundary) findReceipt(ctx context.Context, wanted githubapp.CheckRunPost) (int64, error) {
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return 0, err
	}
	checks, err := g.client.CheckRunsAt(ctx, token, owner, repo, wanted.HeadSHA, wanted.Name)
	if err != nil {
		return 0, err
	}
	var matched int64
	for _, check := range checks {
		if check.AppID != g.appID || check.ExternalID != wanted.ExternalID {
			continue
		}
		if matched != 0 || check.Status != "completed" || check.Conclusion != wanted.Conclusion {
			return 0, errors.New("the GitHub App published a conflicting result for this CI attempt")
		}
		body, status, err := g.client.CheckRunJSON(ctx, token, owner, repo, check.ID)
		if err != nil || status != http.StatusOK {
			return 0, fmt.Errorf("read back the existing CI check: HTTP %d, %v", status, err)
		}
		var result struct {
			ID     int64                                 `json:"id"`
			Output struct{ Title, Summary, Text string } `json:"output"`
		}
		if err := json.Unmarshal(body, &result); err != nil || result.ID != check.ID ||
			result.Output.Title != wanted.Title || result.Output.Summary != wanted.Summary || result.Output.Text != wanted.Text {
			return 0, errors.New("GitHub readback differs from the retained worker verdict")
		}
		matched = check.ID
	}
	return matched, nil
}

func (g githubBoundary) createReceipt(ctx context.Context, receipt githubapp.CheckRunPost) (int64, error) {
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return 0, err
	}
	return g.client.CreateCheckRun(ctx, token, owner, repo, receipt)
}
