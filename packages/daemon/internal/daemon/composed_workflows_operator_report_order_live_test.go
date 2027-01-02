//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type operatorWrite struct {
	At               time.Time
	Route, Key, Code string
	Signed           bool
	Status           int
	Body             json.RawMessage
}

type operatorWrites struct {
	mu   sync.Mutex
	rows []operatorWrite
}

func recordOperatorWrites(t *testing.T, f *composedOutside) *operatorWrites {
	t.Helper()
	upstream, err := url.Parse(f.board.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(out *httputil.ProxyRequest) { out.SetURL(upstream) }, FlushInterval: -1}
	writes := &operatorWrites{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPut || !strings.Contains(req.URL.Path, "/runs/") ||
			(!strings.Contains(req.URL.Path, "/launches/") && !strings.HasSuffix(req.URL.Path, "/reports")) {
			proxy.ServeHTTP(w, req)
			return
		}
		data, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			http.Error(w, "read the operator scenario's run write", http.StatusBadGateway)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
		row := operatorWrite{At: time.Now(), Route: req.URL.RequestURI(), Key: req.Header.Get("Idempotency-Key"),
			Body: data, Signed: strings.HasPrefix(req.Header.Get("Authorization"), "DPoP ")}
		answer := &answerRecorder{ResponseWriter: w}
		proxy.ServeHTTP(answer, req)
		row.Status = answer.status
		if row.Status >= http.StatusBadRequest {
			var refusal struct{ Code string }
			_ = json.Unmarshal(answer.plain(), &refusal)
			row.Code = refusal.Code
		}
		writes.mu.Lock()
		writes.rows = append(writes.rows, row)
		writes.mu.Unlock()
	}))
	f.proxy.forward(server.URL)
	t.Cleanup(server.Close)
	return writes
}

func (w *operatorWrites) since(mark int) []operatorWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.rows[mark:])
}

func composedOperatorReportOrder(t *testing.T, order string) {
	const task, check = "work", "delivery-proof"
	r := &operatorScenario{t: t, tasks: []string{task}, stage: "boot the isolated Dispatch and daemon rig"}
	defer r.timeline(order, "One worker report sent by the installed launcher and one signed pull observation.")
	r.bootRig("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1h")
	f := r.f
	issue := f.issue(f.home, "Operator signed report order: "+order, "backlog", "")
	r.issue = issue.Key
	f.sourceApp(f.home)
	listener := f.deliveryListener()
	f.home.approve(f.home.uploadDocument(issue.Key, "verification.md", ":::check{#"+check+" when=\"after_merge\"}\nVerify protected delivery.\n:::\n"))
	work := composedOutsideTask(task)
	work["merges"], work["workspace"] = true, "worktree"
	doc := f.home.uploadDocument(issue.Key, "plan.md", ":::plan_task{#"+task+" merges=\"true\" workspace=\"worktree\"}\nDeliver the reported work.\n:::\n")
	planID := f.ownerPlan("order-plan", issue.Key, doc, 1, work)
	r.note(r.now(), "Dispatch plan response", "Selected single-delivery plan `%s`", planID)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	worker := r.start(task, claim.RoleImplementer, f.gitHome.Head(t, "main"), nil)
	branch := claim.IssueBranch(issue.Key) + "-work"
	head := f.gitHome.Commit(t, branch, map[string]string{"work.txt": "signed report order\n"}, "Produce the work")
	pull := f.createDeliveryPull(issue.Key, branch, "main", head)
	identity := swapPullIdentity(t, pull)
	want := report.ResultPullRequest{Repository: identity.Repository, Number: identity.Number, RepositoryID: identity.RepositoryID, PullID: identity.PullID}
	observe := func() time.Time {
		f.deliveryObservation(listener, "opened", pull, pull.object)
		return r.awaitPull(pull)
	}
	var observed time.Time
	if order == "signed-event-first" {
		r.stage = "record the signed pull before the worker saves its report"
		observed = observe()
	}

	r.stage = "send the worker's saved report from the installed launcher"
	volume := t.TempDir()
	state := filepath.Join(volume, "scratch", "state", string(claim.RoleImplementer))
	savedDir := filepath.Join(state, "agent", "saved")
	if err := worker.input.Encode(composedWorkerReportInput{LauncherSavedDir: savedDir, Facts: report.Facts{
		Summary: "Deliver the work on its own pull", Commit: head, Body: "{}", PullRequest: &want,
	}}); err != nil {
		t.Fatal(err)
	}
	key := worker.read(t).ReportKey
	if uuid.Validate(key) != nil {
		r.fail("The worker did not leave a valid saved report key: `%s`.", key)
	}
	data, err := os.ReadFile(filepath.Join(savedDir, key+launcherwire.SavedRequestSuffix))
	if err != nil {
		t.Fatal(err)
	}
	var saved launcherwire.SavedReport
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	r.note(saved.SavedAt, "Worker report spool", "Saved report `%s` for attempt `%s`, launch %d and session `%s`", key, saved.Attempt, saved.Launch, saved.Session)
	mark := len(r.writes.since(0))
	r.launchSavedReporter(worker, volume, state, saved.SavedAt)
	first := r.launcherWrite(mark, saved, false)
	r.note(first.At, "Installed launcher request", "Report `%s` returned HTTP %d `%s`", key, first.Status, first.Code)
	if order == "report-first" {
		r.stage = "wait with no accepted report before signed pull attribution"
		if first.Status != http.StatusServiceUnavailable || first.Code != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" || r.launchReportCount(worker) != 0 {
			r.fail("Before the signed pull event, launcher report `%s` returned HTTP %d `%s` with %d receipts. Expected HTTP 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE and zero receipts.", key, first.Status, first.Code, r.launchReportCount(worker))
		}
		if a := r.attempt(r.snapshot("before-signed-pull"), worker.start.Attempt); a.Report != nil {
			r.fail("Dispatch had a report before signed intake: `%+v`.", a.Report)
		}
		observed = observe()
		if !first.At.Before(observed) {
			r.fail("First launcher request at %s did not precede signed intake at %s.", first.At, observed)
		}
	} else if !observed.Before(first.At) || !observed.Before(saved.SavedAt) || first.Status != http.StatusOK {
		r.fail("Signed intake at %s, worker save at %s and HTTP %d request at %s did not record event-first acceptance.", observed, saved.SavedAt, first.Status, first.At)
	}

	r.stage = "accept the same signed launcher report on the observed pull"
	accepted := first
	if order == "report-first" {
		accepted = r.launcherWrite(mark, saved, true)
		r.note(accepted.At, "Installed launcher retry", "Original report `%s` returned HTTP %d with unchanged bytes", key, accepted.Status)
		if !first.At.Before(accepted.At) {
			r.fail("The accepted report write was not a retry of the pre-intake request.")
		}
	}
	var answer launcherwire.SavedAnswer
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "installed launcher to save the accepted answer", func() bool {
		answer, err = readOperatorLauncherAnswer(savedDir, key)
		return err == nil && answer.Status == http.StatusOK
	})
	if err := worker.input.Encode(struct{}{}); err != nil {
		t.Fatal(err)
	}
	message := worker.read(t)
	receipt := message.Receipt
	if receipt == nil || receipt.ID == "" || message.ReportKey != key || receipt.Status != report.Accepted ||
		!receipt.ForLaunch(issue.Key, worker.start.Attempt, worker.start.Launch, worker.start.Session) || receipt.Commit != head ||
		receipt.PullRequest == nil || *receipt.PullRequest != want || r.launchReportCount(worker) != 1 {
		r.fail("Launcher report `%s` saved receipt `%+v` and %d stored reports. Expected one accepted receipt for that launch at `%s` on `%+v`.", key, receipt, r.launchReportCount(worker), head, want)
	}
	var identityChecked bool
	if err := r.board.QueryRow(t.Context(), `select pull_identity_checked from workflow_run_reports where id = $1`, receipt.ID).Scan(&identityChecked); err != nil || !identityChecked {
		r.fail("Dispatch did not mark launcher receipt `%s` as checked against signed pull identity: checked `%t`, error `%v`.", receipt.ID, identityChecked, err)
	}
	composedCapture(t, f.name+"-launcher-answer.json", answer)
	r.recordReceipt(task, *receipt)

	r.stage = "deliver the pull from the accepted report"
	landed := f.landDeliveryPull(listener, "ordered-protected", pull, true)
	protectedAt := r.merge(landed)
	retro := r.startRetro(receipt.Run, landed, protectedAt)
	status, result := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", map[string]any{
		"check": check, "verdict": "pass", "commit": landed.Merge, "observed": "The tested merge contains the exact reported pull.",
		"negative_control": "Record the pass on the pull head and verify that Close remains held.",
	}, asPerson)
	if status != http.StatusCreated {
		r.fail("Protected verification returned HTTP %d `%s`.", status, result)
	}
	r.closeAndReplay(retro, receipt.Run, landed)
}

func (r *operatorScenario) launcherWrite(mark int, saved launcherwire.SavedReport, accept bool) operatorWrite {
	r.t.Helper()
	var got operatorWrite
	testwait.WithinPolling(r.t, 30*time.Second, testwait.Poll, "installed launcher write for report "+saved.Key, func() bool {
		for _, write := range r.writes.since(mark) {
			if write.Route != saved.Path || write.Key != saved.Key {
				continue
			}
			if !write.Signed || !bytes.Equal(write.Body, []byte(saved.Body)) {
				r.fail("Report `%s` did not use the worker proof and unchanged saved bytes.", saved.Key)
			}
			if !accept || write.Status == http.StatusOK {
				got = write
				return true
			}
		}
		return false
	})
	return got
}

func (r *operatorScenario) launchReportCount(worker composedWorker) int {
	r.t.Helper()
	var count int
	if err := r.board.QueryRow(r.t.Context(), `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2 and launch = $3`,
		worker.start.Issue, worker.start.Attempt, worker.start.Launch).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func (r *operatorScenario) launchSavedReporter(worker composedWorker, volume, state string, savedAt time.Time) {
	r.t.Helper()
	t := r.t
	binary := buildLegion(t)
	fixed := t.TempDir()
	token := filepath.Join(fixed, "launcher-token")
	if err := os.WriteFile(token, []byte(uuid.NewString()), 0o600); err != nil {
		t.Fatal(err)
	}
	login, err := json.Marshal(map[string]any{"dispatch_url": r.f.origin, "agent_secrets_url": r.f.broker.URL, "made": savedAt.Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worker.role.keyDir, "dispatch-login.json"), login, 0o600); err != nil {
		t.Fatal(err)
	}
	kept, err := journal.Open(filepath.Join(state, "agent", "journal"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(kept.NewRun(shimwire.GenerationDir(worker.start.Generation)),
		kept.SetConversation(journal.Conversation{ID: worker.start.Session, Directory: launcher.RoleStateHome(string(claim.RoleImplementer))}), kept.Close()); err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), "bwrap", "--unshare-user", "--die-with-parent", "--clearenv",
		"--tmpfs", "/", "--ro-bind", "/usr", "/usr", "--ro-bind", "/etc", "/etc", "--symlink", "usr/bin", "/bin",
		"--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev",
		"--dir", "/run", "--symlink", "../run", "/var/run", "--bind", fixed, "/run/legion", "--bind", volume, launcher.VolumeRoot,
		"--ro-bind", worker.role.keyDir, filepath.Join(launcher.FixedRoot, launcher.RoleAgentSecretsDir),
		"--ro-bind", worker.role.subject, filepath.Join(launcher.AgentSecretsExchangeDir, launcher.AgentSecretsExchangeFile),
		"--ro-bind", binary, "/legion-test", "--chdir", launcher.VolumeRoot, "--setenv", "PATH", "/usr/bin:/bin",
		"--", "/legion-test", "launcher", "--connect", "unix:///run/legion/no-daemon", "--sandbox", "operator-scenario",
		"--role", string(claim.RoleImplementer), "--pod-uid", worker.role.pod, "--private-dir", "/run/legion/private",
		"--token-file", "/run/legion/launcher-token")
	log := evidenceFile(t, filepath.Join(composedEvidence(t), r.f.name+"-installed-launcher.log"))
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
}

func saveOperatorLauncherReport(directory string, start composedWorkerStart, facts report.Facts) (string, error) {
	key := uuid.NewString()
	body, err := json.Marshal(report.Submission{Launch: start.Launch, BindingID: start.BindingID, Facts: facts})
	if err != nil {
		return "", err
	}
	file, err := json.Marshal(launcherwire.SavedReport{
		Key: key, Method: http.MethodPut, Path: fmt.Sprintf("/api/v2/issues/%s/runs/%s/reports", start.Issue, start.Attempt),
		Body: string(body), Issue: start.Issue, Attempt: start.Attempt, Launch: start.Launch, BindingID: start.BindingID,
		Session: start.Session, SavedAt: time.Now().UTC().Truncate(time.Millisecond), Number: 1,
	})
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	return key, os.WriteFile(filepath.Join(directory, key+launcherwire.SavedRequestSuffix), file, 0o600)
}

func readOperatorLauncherAnswer(dir, key string) (launcherwire.SavedAnswer, error) {
	var answer launcherwire.SavedAnswer
	data, err := os.ReadFile(filepath.Join(dir, key+launcherwire.SavedAnswerSuffix))
	if err != nil {
		return answer, err
	}
	err = json.Unmarshal(data, &answer)
	return answer, err
}
