//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	dispositionCheck        = "delivered-change"
	dispositionArchiveToken = "composed-disposition-archive-read"
	dispositionOwnerToken   = "composed-disposition-owner"
)

type dispositionStep struct {
	at    time.Time
	value string
}

type dispositionSlot struct {
	dispatch.WorkflowTaskSlot
	Archive *report.TaskArchive `json:"archive"`
}

type dispositionView struct {
	dispatch.WorkflowSnapshot
	Tasks []dispositionSlot `json:"tasks"`
}

type workDisposition struct {
	t           *testing.T
	f           *composedOutside
	name        string
	began       time.Time
	mu          sync.Mutex
	tagReadAt   map[string]time.Time
	pushMints   atomic.Int32
	pullWrites  atomic.Int32
	ownerWrites atomic.Int32
	repository  string
	origin      *fixturegit.HTTPOrigin
	caFile      string
	gitHome     string
	listener    *statesListener
	issue       scratchIssue
	doc         string
	team        composedTeam
	owner       rigArchitect
}

func newWorkDisposition(t *testing.T, name string) *workDisposition {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), "cancel-last-task") {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
	d := &workDisposition{t: t, name: name, began: time.Now(), tagReadAt: map[string]time.Time{}}
	var bare atomic.Pointer[string]
	repoPath := "/repos/" + composedSourceRepo
	d.f = newComposedOutsideWithGitHub(t, name, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens" {
			body, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err != nil {
				http.Error(w, "read the token request", http.StatusBadRequest)
				return true
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var asked struct {
				Repositories []int64           `json:"repository_ids"`
				Permissions  map[string]string `json:"permissions"`
			}
			if json.Unmarshal(body, &asked) != nil {
				return false
			}
			if asked.Permissions["contents"] == "write" {
				d.pushMints.Add(1)
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"message":"The manager holds no repository push credential."}`)
				return true
			}
			if !slices.Equal(asked.Repositories, []int64{81}) || len(asked.Permissions) != 1 || asked.Permissions["contents"] != "read" {
				return false
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": dispositionArchiveToken, "expires_at": time.Now().Add(time.Hour), "repository_selection": "selected",
				"permissions":  map[string]string{"contents": "read"},
				"repositories": []map[string]any{{"id": 81, "full_name": composedSourceRepo}},
			})
			return true
		}
		if r.Method == http.MethodGet && (r.URL.Path == repoPath+"/actions/workflows/.github/workflows/ci-results.yaml" ||
			r.URL.Path == repoPath+"/actions/workflows/.github/workflows/ci-results-push.yaml") {
			http.NotFound(w, r)
			return true
		}
		if r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, repoPath+"/pulls/") {
			if r.Header.Get("Authorization") == "Bearer "+dispositionOwnerToken {
				d.ownerWrites.Add(1)
			} else {
				d.pullWrites.Add(1)
			}
			return false
		}
		tagName, isTag := strings.CutPrefix(r.URL.Path, repoPath+"/git/ref/tags/")
		rangeName, isComparison := strings.CutPrefix(r.URL.Path, repoPath+"/compare/")
		if r.Method != http.MethodGet || !isTag && !isComparison || r.Header.Get("Authorization") != "Bearer "+dispositionArchiveToken {
			return false
		}
		repo := bare.Load()
		if repo == nil {
			http.NotFound(w, r)
			return true
		}
		if isComparison {
			base, head, ok := strings.Cut(strings.SplitN(rangeName, "?", 2)[0], "...")
			mergeBase, err := exec.CommandContext(r.Context(), "git", "--git-dir", *repo, "merge-base", "--", base, head).Output()
			if !ok || err != nil {
				http.NotFound(w, r)
				return true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"merge_base_commit": map[string]string{"sha": strings.TrimSpace(string(mergeBase))}})
			return true
		}
		ref := "refs/tags/" + tagName
		head, err := exec.CommandContext(r.Context(), "git", "--git-dir", *repo, "rev-parse", "--verify", ref).Output()
		if err != nil {
			http.NotFound(w, r)
			return true
		}
		d.mu.Lock()
		d.tagReadAt[tagName] = time.Now().UTC()
		d.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": ref,
			"object": map[string]string{"type": "commit", "sha": strings.TrimSpace(string(head))}})
		return true
	})
	d.repository = d.f.gitHome.Dir()
	bare.Store(&d.repository)
	fixturegit.Isolated(t, t.TempDir()).Run(d.repository, "git", "--git-dir="+d.repository, "config", "http.receivepack", "true")
	d.origin = fixturegit.NewHTTPOrigin(t, d.repository, composedSourceRepo, composedImplementToken)
	d.caFile = filepath.Join(t.TempDir(), "origin-ca.pem")
	if err := os.WriteFile(d.caFile, d.origin.CA, 0o600); err != nil {
		t.Fatal(err)
	}
	d.gitHome = t.TempDir()
	d.issue = d.f.issue(d.f.home, "Dispose of cancelled work, then deliver the rest", "backlog", "")
	d.listener = d.f.deliveryListener()
	return d
}

func (d *workDisposition) git(label, script string, env ...string) map[string]dispositionStep {
	t := d.t
	t.Helper()
	command := exec.CommandContext(t.Context(), "bash", "-c", "set -euo pipefail\n"+
		"step() { printf '%s %s %s\\n' \"$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)\" \"$1\" \"${2:-}\"; }\n"+script)
	command.Dir = d.gitHome
	command.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + d.gitHome, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_SSL_CAINFO=" + d.caFile,
		"GIT_AUTHOR_NAME=Task worker", "GIT_AUTHOR_EMAIL=worker@example.invalid",
		"GIT_COMMITTER_NAME=Task worker", "GIT_COMMITTER_EMAIL=worker@example.invalid",
		"ORIGIN=" + strings.Replace(d.origin.Base, "https://", "https://x-access-token:"+composedImplementToken+"@", 1) + "/" + composedSourceRepo,
	}, env...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	composedCapture(t, d.name+"-git-"+label+".json", map[string]any{"stdout": string(out), "stderr": stderr.String()})
	if err != nil {
		t.Fatalf("the worker's git process %s failed: %v\n%s%s", label, err, out, stderr.String())
	}
	steps := map[string]dispositionStep{}
	var last time.Time
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			t.Fatalf("the worker's git process %s wrote an untimed line %q", label, scanner.Text())
		}
		at, err := time.Parse(time.RFC3339Nano, fields[0])
		if err != nil || at.Before(last) {
			t.Fatalf("the worker's git process %s wrote the step %q out of time order after %s: %v", label, scanner.Text(), last, err)
		}
		last = at
		steps[fields[1]] = dispositionStep{at: at, value: strings.Join(fields[2:], " ")}
	}
	return steps
}

func (d *workDisposition) remoteRef(ref string) string {
	out, err := exec.CommandContext(d.t.Context(), "git", "--git-dir", d.repository, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (d *workDisposition) reaches(commit, tip string) bool {
	return tip != "" && exec.CommandContext(d.t.Context(), "git", "--git-dir", d.repository, "merge-base", "--is-ancestor", commit, tip).Run() == nil
}

func (d *workDisposition) workerOnly(stage string) {
	d.t.Helper()
	presented := d.origin.Presented()
	if len(presented) == 0 || slices.ContainsFunc(presented, func(token string) bool { return token != composedImplementToken }) ||
		d.pushMints.Load() != 0 {
		d.t.Fatalf("%s: the origin saw %d tokens besides the worker's own, and %d requests for a repository write token",
			stage, len(slices.DeleteFunc(slices.Clone(presented), func(token string) bool { return token == composedImplementToken })), d.pushMints.Load())
	}
}

func (d *workDisposition) tagRead(tag string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tagReadAt[tag]
}

func (d *workDisposition) boot(doc string, tasks ...map[string]any) {
	t, f := d.t, d.f
	t.Helper()
	d.doc = doc
	f.selectPlan("selected-original", d.issue.Key, planwords.PlanID(d.issue.Key, 1), composedPlanBody("owner", doc, 1, tasks...))
	f.home.boot()
	f.admitWithApprovedSpec(f.home, d.issue)
	verification := f.home.uploadDocument(d.issue.Key, "verification.md",
		":::check{#"+dispositionCheck+" when=\"after_merge\"}\nVerify the delivered change on the protected merge.\n:::\n")
	f.home.approve(verification)
	d.team = f.planTeam(f.home, d.issue.Key)
	d.owner = f.home.architects[d.issue.Key]
	if status, body := d.register("registered-original", 1, nil, nil, nil); status != http.StatusOK {
		t.Fatalf("register the original plan: HTTP %d %s", status, body)
	}
}

func (d *workDisposition) register(label string, version int, cancellations []report.PlanTaskCancellation, transfers []report.PlanTaskTransfer, archives []report.TaskArchive) (int, []byte) {
	t, f := d.t, d.f
	t.Helper()
	status, body := dispatchAnswerWithClient(t, f.home.d.client, f.home.d.base, http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: sessionGrants(t, f.home.d, d.owner.session, d.owner.secret, d.issue.Key)(), Issue: d.issue.Key, ArtifactID: d.doc, Version: version, Cancellations: cancellations,
		Transfers: transfers, Archives: archives,
	}, func(req *http.Request) {
		req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
	})
	composedCapture(t, d.name+"-"+label+".json", map[string]any{"status": status, "body": json.RawMessage(body)})
	return status, body
}

func (d *workDisposition) read(label string) dispositionView {
	d.t.Helper()
	return d.readIssue(label, d.issue.Key)
}

func (d *workDisposition) readIssue(label, key string) dispositionView {
	d.t.Helper()
	var v dispositionView
	body := d.f.call(label, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(body, &v); err != nil || v.Issue != key || v.Plan == nil {
		d.t.Fatalf("read the workflow of %s: %s (%v)", key, body, err)
	}
	return v
}

func (d *workDisposition) slot(v dispositionView, id string) dispositionSlot {
	d.t.Helper()
	at := slices.IndexFunc(v.Tasks, func(slot dispositionSlot) bool { return slot.ID == id })
	if at < 0 {
		d.t.Fatalf("the workflow of %s has no slot for %s", d.issue.Key, id)
	}
	return v.Tasks[at]
}

func (d *workDisposition) edit(label string, ops ...map[string]string) int {
	d.t.Helper()
	client, session := d.f.architectClient(d.team)
	answer := d.f.callWith(client, label, http.MethodPost, "/api/v1/artifacts/"+d.doc+"/edits", map[string]any{
		"ops": ops, "actor": map[string]string{"kind": "session", "id": session},
	}, http.StatusOK)
	var saved struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(answer, &saved); err != nil || saved.Version.Number == 0 {
		d.t.Fatalf("the architect's edit %s saved no version: %s (%v)", label, answer, err)
	}
	return saved.Version.Number
}

func (d *workDisposition) launchesOf(task string) int {
	count := 0
	for _, launch := range d.f.workerRuntimes[d.f.home].launchesFor(d.issue.Key) {
		if launch.task == task {
			count++
		}
	}
	return count
}

func (d *workDisposition) reachable(stage string, ids ...string) {
	d.t.Helper()
	v := d.read("reachability-" + strings.ReplaceAll(stage, " ", "-"))
	for _, id := range ids {
		archive := d.slot(v, id).Archive
		if archive == nil {
			d.t.Fatalf("after the %s, task %s shows no stored tag", stage, id)
		}
		tip := d.remoteRef("refs/tags/" + archive.Tag)
		if tip == "" {
			tip = d.remoteRef("refs/heads/" + archive.Tag)
		}
		if !d.reaches(archive.Commit, tip) {
			d.t.Fatalf("after the %s, the stored tag %q no longer contains commit %s", stage, archive.Tag, archive.Commit)
		}
	}
}

func (d *workDisposition) elapsed() time.Duration {
	return time.Since(d.began).Round(time.Millisecond)
}

//nolint:paralleltest // The installed rig sets its broker and database environment.
func TestComposedWorkDispositionLive(t *testing.T) {
	const (
		obsoleteWhy = "A different implementation replaces the running obsolete work."
		earlierWhy  = "The remaining work supersedes the earlier run's implementation."
		remaining   = "The remaining work is planned after the earlier work is disposed of."
		opening     = "Keep every cancelled task's unmerged revision."
	)
	d := newWorkDisposition(t, "work-disposition")
	f, issue := d.f, d.issue
	obsoleteBranch, earlierBranch := claim.TaskBranch(issue.Key, "obsolete"), claim.TaskBranch(issue.Key, "earlier")
	obsoleteTag, earlierTag := "legion-cancelled/"+issue.Key+"/obsolete", "legion-cancelled/"+issue.Key+"/earlier"
	earlierRun := d.git("earlier-run", `git clone -q "$ORIGIN" earlier
cd earlier
git checkout -q -b "$BRANCH"
echo "earlier run" > earlier.txt
git add earlier.txt
git commit -q -m "Start the earlier variant"
step committed "$(git rev-parse HEAD)"
git push -q origin "HEAD:refs/heads/$BRANCH"
step pushed-head "$BRANCH"
`, "BRANCH="+earlierBranch)
	obsoletePull := f.openDeliveryPullAt(d.listener, issue.Key, earlierBranch, "main", earlierRun["committed"].value)
	pullURL := "https://github.com/" + composedSourceRepo + "/pull/" + strconv.Itoa(obsoletePull.number)
	doc := f.home.uploadDocument(issue.Key, "plan.md", opening+"\n\n"+
		":::plan_task{#obsolete role=\"implementer\" merges=\"false\"}\nImplement the obsolete guard.\n:::\n\n"+
		composedCheckMarkdown(issue.Key, "check-obsolete", "obsolete")+
		":::plan_task{#earlier role=\"implementer\" merges=\"false\" pull_request=\""+pullURL+"\"}\nImplement the earlier variant.\n:::\n\n"+
		composedCheckMarkdown(issue.Key, "check-earlier", "earlier")+remaining+"\n")
	earlierTask := composedOutsideTask("earlier")
	earlierTask["repository"], earlierTask["pull_request"] = composedSourceRepo, obsoletePull.number
	d.boot(doc, composedOutsideTask("obsolete"), composedCheckingTask("check-obsolete", "obsolete"),
		earlierTask, composedCheckingTask("check-earlier", "earlier"))

	started := d.read("original")
	obsoleteSlot, earlierSlot := d.slot(started, "obsolete"), d.slot(started, "earlier")
	obsoleteWorker := f.workerFor(f.home, issue.Key, claim.RoleImplementer, obsoleteSlot.Key)
	earlierWorker := f.workerFor(f.home, issue.Key, claim.RoleImplementer, earlierSlot.Key)
	earlierGit := d.git("earlier-commit", `cd earlier
echo "earlier variant" > earlier.txt
git commit -q -am "Implement the earlier variant"
step committed "$(git rev-parse HEAD)"
`)
	earlierHead := earlierGit["committed"].value
	earlierReceipt := f.report(earlierWorker, report.Facts{Summary: "Implemented the earlier variant; the head is not pushed yet.", Commit: earlierHead, Body: `{}`})
	earlierChecker := f.workerFor(f.home, issue.Key, claim.RoleTester, d.slot(d.read("earlier-reported"), "check-earlier").Key)

	obsoleteGit := d.git("obsolete-push", `git clone -q "$ORIGIN" obsolete
cd obsolete
git checkout -q -b "$BRANCH"
echo "obsolete guard" > obsolete.txt
git add obsolete.txt
git commit -q -m "Implement the obsolete guard"
step committed "$(git rev-parse HEAD)"
git push -q origin "HEAD:refs/heads/$BRANCH"
step pushed-head "$BRANCH"
git tag "$TAG" HEAD
git push -q origin "refs/tags/$TAG"
step pushed-tag "$TAG"
`, "BRANCH="+obsoleteBranch, "TAG="+obsoleteTag)
	obsoleteHead := obsoleteGit["committed"].value
	if d.remoteRef("refs/heads/"+obsoleteBranch) != obsoleteHead || d.remoteRef("refs/tags/"+obsoleteTag) != obsoleteHead {
		t.Fatalf("the worker's push did not reach the origin: branch %s, tag %s, want %s",
			d.remoteRef("refs/heads/"+obsoleteBranch), d.remoteRef("refs/tags/"+obsoleteTag), obsoleteHead)
	}
	if d.remoteRef(earlierHead+"^{commit}") != "" {
		t.Fatalf("the earlier head %s reached the origin before its worker pushed it", earlierHead)
	}
	d.workerOnly("after the first worker pushed")
	if running := d.read("running-obsolete"); d.slot(running, "obsolete").Attempt != obsoleteWorker.start.Attempt {
		t.Fatalf("the obsolete task is not running its original attempt: %+v", d.slot(running, "obsolete"))
	}
	launchedBefore := d.launchesOf(obsoleteSlot.Key)

	v2 := d.edit("cancel-running-obsolete", map[string]string{"op": "delete", "block": "obsolete"}, map[string]string{"op": "delete", "block": "check-obsolete"})
	beforeV2 := d.read("before-running-cancellation")
	obsoleteArchive := report.TaskArchive{Task: obsoleteSlot.Key, Repository: composedSourceRepo, Tag: obsoleteTag, Commit: obsoleteHead}
	status, body := d.register("cancel-running-obsolete", v2, []report.PlanTaskCancellation{{Task: "obsolete", Reason: obsoleteWhy},
		{Task: "check-obsolete", Reason: obsoleteWhy}}, nil, []report.TaskArchive{obsoleteArchive})
	if d.pushMints.Load() != 0 {
		t.Fatalf("%d requests for a repository write token came before the stored tag was taken: HTTP %d %s",
			d.pushMints.Load(), status, body)
	}
	var registered api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Plan.Version != v2 {
		t.Fatalf("plan version %d, which stops task obsolete while it runs, was refused: HTTP %d %s", v2, status, body)
	}
	if readAt := d.tagRead(obsoleteTag); readAt.IsZero() || !readAt.After(obsoleteGit["pushed-tag"].at) {
		t.Fatalf("Dispatch did not read the remote tag %s after the worker pushed it at %s: read at %s", obsoleteTag, obsoleteGit["pushed-tag"].at, readAt)
	}
	cancelled := d.read("cancelled-running-obsolete")
	got := d.slot(cancelled, "obsolete")
	if cancelled.Plan.Version == nil || *cancelled.Plan.Version != v2 || len(cancelled.Plan.Tasks) != 2 || cancelled.Plan.Tasks[0].ID != "earlier" ||
		got.Key != obsoleteSlot.Key || !got.Cancelled || got.CancelReason == nil || *got.CancelReason != obsoleteWhy ||
		got.Archive == nil || *got.Archive != obsoleteArchive || got.Ready || got.LaunchReady {
		t.Fatalf("version %d stored the wrong slot, reason or tag for obsolete: slot %+v, plan %+v", v2, got, cancelled.Plan)
	}
	if len(cancelled.Attempts) != len(beforeV2.Attempts) {
		t.Fatalf("stopping obsolete changed the attempt count from %d to %d", len(beforeV2.Attempts), len(cancelled.Attempts))
	}
	pid := obsoleteWorker.start.PID
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the process of the stopped task to exit", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
	if restarted := testwait.Holds(time.Second, 25*time.Millisecond, func() bool { return d.launchesOf(obsoleteSlot.Key) != launchedBefore }); restarted {
		t.Fatalf("the stopped task got a new launch: %d launches, want %d", d.launchesOf(obsoleteSlot.Key), launchedBefore)
	}
	t.Logf("cancelled the running task at version %d; process %d of attempt %s exited (%s)", v2, pid, obsoleteWorker.start.Attempt, d.elapsed())

	ref := composedOutsideRef(issue.Key, "work")
	workBlock := ":::plan_task{#work role=\"implementer\" merges=\"true\"}\nImplement the remaining change.\n:::\n\n" +
		":::plan_task{#review role=\"reviewer\" needs=\"" + ref + "\" attests=\"" + ref + "\"}\nReview the remaining change.\n:::\n"
	v3 := d.edit("remove-earlier", map[string]string{"op": "delete", "block": "earlier"}, map[string]string{"op": "delete", "block": "check-earlier"},
		map[string]string{"op": "replace", "find": remaining, "with": workBlock})
	held := d.read("earlier-held")
	kept := func(v dispositionView) []string {
		var facts []string
		for _, slot := range v.Tasks {
			facts = append(facts, fmt.Sprintf("slot %s attempt %s cancelled %t archive %+v", slot.Key, slot.Attempt, slot.Cancelled, slot.Archive))
		}
		for _, attempt := range v.Attempts {
			facts = append(facts, fmt.Sprintf("attempt %s of %s reported %t pass %t", attempt.ID, attempt.TaskKey, attempt.Report != nil, attempt.PassStands))
		}
		return facts
	}
	requireUnchanged := func(label string) {
		t.Helper()
		if after := d.read(label); !reflect.DeepEqual(after.Plan, held.Plan) || !slices.Equal(kept(after), kept(held)) {
			t.Fatalf("%s changed the plan in force: %+v %v, want %+v %v", label, *after.Plan, kept(after), *held.Plan, kept(held))
		}
	}
	earlierCancel := []report.PlanTaskCancellation{{Task: "earlier", Reason: earlierWhy}, {Task: "check-earlier", Reason: earlierWhy}}
	if status, body := d.register("earlier-without-disposition", v3, nil, nil, nil); status != http.StatusConflict ||
		!strings.Contains(string(body), "needs an explicit disposition") {
		t.Fatalf("dropping task earlier with neither a cancel nor a transfer answered HTTP %d %s", status, body)
	}
	requireUnchanged("after-missing-disposition")
	unpushed := report.TaskArchive{Task: earlierSlot.Key, Repository: composedSourceRepo, Tag: earlierTag, Commit: earlierHead}
	if status, body := d.register("earlier-unpushed-head", v3, earlierCancel, nil, []report.TaskArchive{unpushed}); status != http.StatusConflict ||
		!strings.Contains(string(body), "could not be verified") {
		t.Fatalf("a tag missing at the origin did not get the unverifiable answer for local-only commit %s: HTTP %d %s", earlierHead, status, body)
	}
	requireUnchanged("after-unpushed-head")
	unreachable := unpushed
	unreachable.Tag = obsoleteTag
	if status, body := d.register("earlier-unreachable-tag", v3, earlierCancel, nil, []report.TaskArchive{unreachable}); status != http.StatusConflict ||
		!strings.Contains(string(body), "does not reach task") {
		t.Fatalf("tag %s, which lacks commit %s, did not get the not-contained answer: HTTP %d %s", obsoleteTag, earlierHead, status, body)
	}
	requireUnchanged("after-unreachable-tag")

	earlierPush := d.git("earlier-push", `cd earlier
git push -q origin "HEAD:refs/heads/$BRANCH"
step pushed-head "$BRANCH"
git tag "$TAG" HEAD
git push -q origin "refs/tags/$TAG"
step pushed-tag "$TAG"
`, "BRANCH="+earlierBranch, "TAG="+earlierTag)
	if d.remoteRef("refs/tags/"+earlierTag) != earlierHead {
		t.Fatalf("the worker's tag %s does not point at %s in the origin", earlierTag, earlierHead)
	}
	d.workerOnly("after the earlier worker pushed")
	earlierArchive := report.TaskArchive{Task: earlierSlot.Key, Repository: composedSourceRepo, Tag: earlierTag, Commit: earlierHead}
	status, body = d.register("cancel-earlier", v3, earlierCancel, nil, []report.TaskArchive{earlierArchive})
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Plan.Version != v3 {
		t.Fatalf("cancelling earlier with a pushed tag was refused: HTTP %d %s", status, body)
	}
	if readAt := d.tagRead(earlierTag); readAt.IsZero() || !readAt.After(earlierPush["pushed-tag"].at) {
		t.Fatalf("Dispatch took the tag for earlier without reading it after the push at %s: read at %s", earlierPush["pushed-tag"].at, readAt)
	}
	held = d.read("cancelled-earlier")
	replay := func(label string) {
		t.Helper()
		again, answer := d.register(label, v3, earlierCancel, nil, []report.TaskArchive{earlierArchive})
		var replayed api.PlanRegisterResponse
		if again != http.StatusOK || json.Unmarshal(answer, &replayed) != nil || replayed.Plan.Version != v3 {
			t.Fatalf("sending the same plan again (%s) answered HTTP %d %s", label, again, answer)
		}
		after := d.read(label)
		if !reflect.DeepEqual(after.Plan, held.Plan) {
			t.Fatalf("%s changed the plan in force: %+v, want %+v", label, after.Plan, held.Plan)
		}
		for _, id := range []string{"obsolete", "check-obsolete", "earlier", "check-earlier"} {
			if was, is := d.slot(held, id), d.slot(after, id); !reflect.DeepEqual(was, is) {
				t.Fatalf("%s changed the stopped task %s: %+v, want %+v", label, id, is, was)
			}
		}
	}
	replay("cancel-earlier-replay")
	earlierDone := d.slot(held, "earlier")
	if !earlierDone.Cancelled || earlierDone.Key != earlierSlot.Key || earlierDone.Attempt != earlierWorker.start.Attempt ||
		earlierDone.CancelReason == nil || *earlierDone.CancelReason != earlierWhy || earlierDone.Archive == nil || *earlierDone.Archive != earlierArchive {
		t.Fatalf("task earlier has the wrong slot, attempt, reason or tag: %+v", earlierDone)
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the process of the stopped checker to exit", func() bool {
		return errors.Is(syscall.Kill(earlierChecker.start.PID, 0), syscall.ESRCH)
	})

	architect := f.home.architects[issue.Key].session
	notices := func() int {
		t.Helper()
		pool, err := pgxpool.New(t.Context(), f.board.database)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		var count int
		if err := pool.QueryRow(t.Context(), `select count(*) from comments c
			where c.issue_key = $1 and c.author->>'id' = 'dispatch-task-workflow'
			  and strpos(c.body, 'is still open for its owner') > 0 and strpos(c.body, $2) > 0
			  and exists (select 1 from comment_mentions m where m.comment_id = c.id and m.target = $3)`,
			issue.Key, "/pull/"+strconv.Itoa(obsoletePull.number), "session:"+architect).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	f.home.restart()
	replay("cancel-earlier-after-restart")
	d.reachable("restart", "obsolete", "earlier")
	ended, _ := taskAttemptOf(d.read("ended-obsolete").WorkflowSnapshot, obsoleteWorker.start.Attempt)
	if len(ended.Launches) != 1 || ended.Launches[0].Number != obsoleteWorker.start.Launch || ended.Launches[0].Session != obsoleteWorker.start.Session ||
		ended.Launches[0].EndedAt == nil || ended.Current || ended.Report != nil || ended.Delivered || ended.PassStands {
		t.Fatalf("the stopped attempt is not its first launch, has no end, or gained a report or pass: %+v", ended)
	}
	pullState := func() string {
		for _, pull := range f.gitHome.PullRequests() {
			if pull.Number == obsoletePull.number {
				return pull.State
			}
		}
		return ""
	}
	if state := pullState(); state != "open" || d.pullWrites.Load() != 0 || d.ownerWrites.Load() != 0 {
		t.Fatalf("pull request writes by someone other than its author before the author closed it: state %s, %d writes",
			state, d.pullWrites.Load())
	}
	if sent := notices(); sent != 1 {
		t.Fatalf("the architect got %d comments naming pull request %d, want 1", sent, obsoletePull.number)
	}
	if status, answer := dispatchAnswerWith(t, f.home.github, http.MethodPatch, obsoletePull.path(), map[string]string{"state": "closed"},
		func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+dispositionOwnerToken) }); status != http.StatusOK {
		t.Fatalf("the author could not close the pull request: HTTP %d %s", status, answer)
	}
	closedObject := maps.Clone(obsoletePull.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	closedObject["state"], closedObject["closed_at"], closedObject["updated_at"] = "closed", now, now
	f.deliveryObservation(d.listener, "closed", obsoletePull, closedObject)
	if state := pullState(); state != "closed" || d.ownerWrites.Load() != 1 || d.pullWrites.Load() != 0 {
		t.Fatalf("after the author closed it, the pull request is %s with %d author writes and %d other writes", state, d.ownerWrites.Load(), d.pullWrites.Load())
	}
	t.Logf("disposed of both tasks and the owner closed pull request %d (%s)", obsoletePull.number, d.elapsed())

	workSlot := d.slot(d.read("remaining-work"), "work")
	workWorker := f.workerFor(f.home, issue.Key, claim.RoleImplementer, workSlot.Key)
	workBranch := claim.TaskBranch(issue.Key, "work")
	first := d.git("work-first", `git clone -q "$ORIGIN" work
cd work
git checkout -q -b "$BRANCH"
echo "remaining change" > work.txt
git add work.txt
git commit -q -m "Start the remaining change"
git push -q origin "HEAD:refs/heads/$BRANCH"
step pushed "$(git rev-parse HEAD)"
`, "BRANCH="+workBranch)
	workLaunches := d.launchesOf(workSlot.Key)
	contBlock := ":::plan_task{#cont role=\"implementer\" merges=\"true\"}\nContinue the remaining change.\n:::\n\n" +
		":::plan_task{#review role=\"reviewer\" needs=\"" + composedOutsideRef(issue.Key, "cont") + "\" attests=\"" + composedOutsideRef(issue.Key, "cont") + "\"}\nReview the remaining change.\n:::\n"
	v4 := d.edit("transfer-work", map[string]string{"op": "delete", "block": "work"}, map[string]string{"op": "delete", "block": "review"},
		map[string]string{"op": "replace", "find": opening, "with": opening + "\n\n" + contBlock})
	if status, body := d.register("transfer-work", v4, nil, []report.PlanTaskTransfer{{Task: "work", Binding: "cont"}}, nil); status != http.StatusOK {
		t.Fatalf("moving task work to the block cont was refused: HTTP %d %s", status, body)
	}
	transferred := d.read("transferred-work")
	moved := d.slot(transferred, "cont")
	if moved.Key != workSlot.Key || moved.Attempt != workWorker.start.Attempt || moved.Cancelled ||
		slices.ContainsFunc(transferred.Tasks, func(slot dispositionSlot) bool {
			return slot.ID == "work" || slot.Key != workSlot.Key && slot.ID == "cont"
		}) {
		t.Fatalf("the move to cont made a new slot or attempt: %+v, want slot %s attempt %s", moved, workSlot.Key, workWorker.start.Attempt)
	}
	second := d.git("work-continued", `cd work
echo "continued under the new binding" >> work.txt
git commit -q -am "Continue the remaining change"
git push -q origin "HEAD:refs/heads/$BRANCH"
step pushed "$(git rev-parse HEAD)"
`, "BRANCH="+workBranch)
	if tip := d.remoteRef("refs/heads/" + workBranch); tip != second["pushed"].value || d.remoteRef(tip+"^") != first["pushed"].value {
		t.Fatalf("the second commit did not go on top of %[2]s on branch %[1]s: tip %[3]s", workBranch, first["pushed"].value, tip)
	}
	continued := f.report(workWorker, report.Facts{Summary: "Continued the remaining change under its new binding", Commit: second["pushed"].value, Body: `{}`})
	if launches := d.launchesOf(workSlot.Key); launches != workLaunches {
		t.Fatalf("the move to cont made a new slot or attempt: %d launches of slot %s, want %d", launches, workSlot.Key, workLaunches)
	}
	after, _ := taskAttemptOf(d.read("continued-work").WorkflowSnapshot, workWorker.start.Attempt)
	if after.Report == nil || after.Report.Commit != second["pushed"].value || after.TaskKey != workSlot.Key {
		t.Fatalf("the move to cont made a new slot or attempt: the later report is not on attempt %s: %+v", workWorker.start.Attempt, after)
	}
	d.workerOnly("after the moved task went on")
	t.Logf("transferred work to cont on slot %s and attempt %s (%s)", workSlot.Key, workWorker.start.Attempt, d.elapsed())
	f.finish([]composedWorkerStart{obsoleteWorker.start, earlierWorker.start, earlierChecker.start, workWorker.start},
		[]report.Receipt{earlierReceipt, continued})
}

//nolint:paralleltest // The installed rig sets its broker and database environment.
func TestComposedRemainingWorkDispositionLive(t *testing.T) {
	const (
		goneWhy    = "The merged change replaces the running gone work."
		deliverWhy = "The protected merge already delivers the change."
	)
	d := newWorkDisposition(t, "remaining-work-disposition")
	review := composedCheckingTask("review", "work")
	review["role"] = "reviewer"
	f, issue := d.f, d.issue
	reviewRef := composedOutsideRef(issue.Key, "work")
	doc := f.home.uploadDocument(issue.Key, "plan.md", "Deliver the change and keep the replaced revision.\n\n"+
		":::plan_task{#gone role=\"implementer\" merges=\"false\"}\nImplement the replaced variant.\n:::\n\n"+
		composedCheckMarkdown(issue.Key, "check-gone", "gone")+
		":::plan_task{#work role=\"implementer\" merges=\"true\"}\nImplement the change.\n:::\n\n"+
		":::plan_task{#review role=\"reviewer\" needs=\""+reviewRef+"\" attests=\""+reviewRef+"\"}\nReview the change.\n:::\n")
	d.boot(doc, composedOutsideTask("gone"), composedCheckingTask("check-gone", "gone"),
		map[string]any{"id": "work", "role": "implementer", "merges": true, "needs": []string{}},
		review)
	started := d.read("original")
	goneSlot, workSlot := d.slot(started, "gone"), d.slot(started, "work")
	goneWorker := f.workerFor(f.home, issue.Key, claim.RoleImplementer, goneSlot.Key)
	workWorker := f.workerFor(f.home, issue.Key, claim.RoleImplementer, workSlot.Key)
	goneBranch, goneTag := claim.TaskBranch(issue.Key, "gone"), "legion-cancelled/"+issue.Key+"/gone"
	goneGit := d.git("gone-push", `git clone -q "$ORIGIN" gone
cd gone
git checkout -q -b "$BRANCH"
echo "replaced variant" > gone.txt
git add gone.txt
git commit -q -m "Implement the replaced variant"
step committed "$(git rev-parse HEAD)"
git push -q origin "HEAD:refs/heads/$BRANCH"
git tag "$TAG" HEAD
git push -q origin "refs/tags/$TAG"
step pushed-tag "$TAG"
`, "BRANCH="+goneBranch, "TAG="+goneTag)
	goneHead := goneGit["committed"].value
	v2 := d.edit("cancel-gone", map[string]string{"op": "delete", "block": "gone"}, map[string]string{"op": "delete", "block": "check-gone"})
	goneArchive := report.TaskArchive{Task: goneSlot.Key, Repository: composedSourceRepo, Tag: goneTag, Commit: goneHead}
	if status, body := d.register("cancel-gone", v2, []report.PlanTaskCancellation{{Task: "gone", Reason: goneWhy}, {Task: "check-gone", Reason: goneWhy}},
		nil, []report.TaskArchive{goneArchive}); status != http.StatusOK {
		t.Fatalf("stopping task gone while it runs was refused: HTTP %d %s", status, body)
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the process of the stopped task to exit", func() bool {
		return errors.Is(syscall.Kill(goneWorker.start.PID, 0), syscall.ESRCH)
	})

	workBranch := claim.TaskBranch(issue.Key, "work")
	workGit := d.git("work-push", `git clone -q "$ORIGIN" work
cd work
git checkout -q -b "$BRANCH"
echo "delivered change" > work.txt
git add work.txt
git commit -q -m "Implement the change"
step committed "$(git rev-parse HEAD)"
git push -q origin "HEAD:refs/heads/$BRANCH"
git checkout -q --orphan rewrite origin/main
git reset -q --hard origin/main
echo "rewritten" > rewrite.txt
git add rewrite.txt
git commit -q -m "Rewrite the former task branch"
git push -q --force origin "HEAD:refs/heads/$FORMER"
step rewrote "$(git rev-parse HEAD)"
`, "BRANCH="+workBranch, "FORMER="+goneBranch)
	if tip := d.remoteRef("refs/heads/" + goneBranch); tip != workGit["rewrote"].value || d.reaches(goneHead, tip) {
		t.Fatalf("the force push left branch %s containing %s: tip %s", goneBranch, goneHead, tip)
	}
	d.reachable("task branch was rewritten", "gone")
	workPull := f.openDeliveryPullAt(d.listener, issue.Key, workBranch, "main", workGit["committed"].value)
	f.waitForPullOfIssue(workPull, issue.Key)
	workReceipt := f.report(workWorker, report.Facts{Summary: "The change is ready", Commit: workPull.head, Body: `{}`, PullRequest: workPull.result()})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	reviewReceipt := f.report(reviewer, report.Facts{Summary: "The change does what the plan says", Verdict: "pass", Commit: workPull.head, Body: `{}`})
	merger := f.worker(f.home, issue.Key, claim.RoleMerger)
	mergeGit := d.git("merge", `cd work
git fetch -q origin
git checkout -q -B main origin/main
git merge -q --no-ff -m "Merge the change" "origin/$BRANCH"
git push -q origin HEAD:refs/heads/main
step merged "$(git rev-parse HEAD)"
git push -q origin ":refs/heads/$BRANCH"
step deleted "$BRANCH"
`, "BRANCH="+workBranch)
	merge := mergeGit["merged"].value
	if d.remoteRef("refs/heads/"+workBranch) != "" {
		t.Fatalf("the merge left the task branch %s", workBranch)
	}
	d.reachable("merge", "gone")
	mergedObject := maps.Clone(workPull.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	mergedObject["state"], mergedObject["merged"], mergedObject["merge_commit_sha"] = "closed", true, merge
	mergedObject["merged_at"], mergedObject["closed_at"], mergedObject["updated_at"] = now, now, now
	f.deliveryObservation(d.listener, "closed", workPull, mergedObject)
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "Dispatch to record the protected merge of the change", func() bool {
		for _, event := range scratchEventsOf(t, f.board.base, issue.Key) {
			var finalized composedFinalization
			if event.Type == "pull_request.finalized" && json.Unmarshal(event.Payload, &finalized) == nil &&
				finalized.Number == workPull.number && finalized.Merge == merge && finalized.Protected {
				return true
			}
		}
		return false
	})
	d.reachable("task branch was deleted", "gone")
	mergerReceipt := f.report(merger, report.Facts{Summary: "The change is merged", Commit: workPull.head,
		PullRequest: &report.ResultPullRequest{Repository: composedSourceRepo, Number: workPull.number, MergeCommit: merge}})
	d.workerOnly("after the merge")
	t.Logf("merged the change at %s (%s)", merge, d.elapsed())

	f.home.restart()
	d.reachable("restart", "gone")
	launched := len(f.workerRuntimes[f.home].launchesFor(issue.Key))
	v3 := d.edit("cancel-all", map[string]string{"op": "delete", "block": "work"}, map[string]string{"op": "delete", "block": "review"})
	if status, body := d.register("cancel-all", v3, []report.PlanTaskCancellation{{Task: "work", Reason: deliverWhy}, {Task: "review", Reason: deliverWhy}},
		nil, nil); status != http.StatusOK {
		t.Fatalf("the empty plan version after the merge was refused: HTTP %d %s", status, body)
	}
	pendingCheck := func(state composedCloseState) bool {
		return slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Equal(blocker.Keys, []string{dispositionCheck})
		})
	}
	var pending composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the close answer to name the approved check after the empty plan", func() bool {
		pending = f.readClose("check-pending", issue.Key)
		if pending.State != "open" {
			t.Fatalf("the issue closed although its approved check had no result yet: %+v", pending)
		}
		return pendingCheck(pending)
	})
	if refused := f.closeRequest("close-while-pending", d.team, pending, uuid.NewString(), http.StatusOK, http.StatusConflict); refused.Outcome != "refused" {
		t.Fatalf("a close request before the approved check had a result answered %s: %+v", refused.Outcome, refused)
	}
	noDefault := func(stage string) {
		t.Helper()
		if got := len(f.workerRuntimes[f.home].launchesFor(issue.Key)); got != launched {
			t.Fatalf("%s, the empty plan was followed by new launches: %d, want %d", stage, got, launched)
		}
		if v := d.read("selection-" + strings.ReplaceAll(stage, " ", "-")); v.Plan.Source != "owner" || len(v.Plan.Tasks) != 0 {
			t.Fatalf("%s, the empty plan was replaced: %+v", stage, v.Plan)
		}
	}
	recordCheck := func(verdict string) {
		t.Helper()
		status, answer := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", map[string]any{
			"check": dispositionCheck, "verdict": verdict, "commit": merge, "observed": "The check read the protected merge " + merge + ".",
			"negative_control": "Record the result on the pull head instead of the protected merge. The issue must stay open.",
		}, asPerson)
		if status != http.StatusCreated {
			t.Fatalf("record the %s result of %s at %s: HTTP %d %s", verdict, dispositionCheck, merge, status, answer)
		}
	}
	if stays := testwait.Holds(time.Second, 50*time.Millisecond, func() bool { return f.readClose("pending-held", issue.Key).State != "open" }); stays {
		t.Fatalf("the issue closed although its approved check had no result yet: %+v", f.readClose("closed-while-pending", issue.Key))
	}
	noDefault("before any check result")
	recordCheck("pass")
	closed := f.readClose("check-passed", issue.Key)
	for deadline := time.Now().Add(15 * time.Second); closed.State != "closed" && time.Now().Before(deadline); closed = f.readClose("check-passed", issue.Key) {
		time.Sleep(testwait.Poll)
	}
	if closed.State != "closed" {
		noDefault("while the passed issue waited to close")
		t.Fatalf("with every task cancelled, the issue stayed open after its approved check passed at %s: %+v", merge, closed)
	}
	if closed.Disposition == nil || *closed.Disposition != "verified" {
		t.Fatalf("the issue closed with a disposition other than verified: %+v", closed)
	}
	noDefault("after the issue closed")
	d.reachable("close", "gone")
	d.workerOnly("after the issue closed")
	t.Logf("closed %s on the passing check at %s (%s)", issue.Key, merge, d.elapsed())
	f.finish([]composedWorkerStart{goneWorker.start, workWorker.start, reviewer.start, merger.start},
		[]report.Receipt{workReceipt, reviewReceipt, mergerReceipt})
}

//nolint:paralleltest // The installed rig sets its broker and database environment.
func TestComposedZeroMergeRouteLive(t *testing.T) {
	d := newWorkDisposition(t, "zero-merge-route")
	f := d.f
	notes := d.issue
	notesRef := composedOutsideRef(notes.Key, "notes")
	notesDoc := f.home.uploadDocument(notes.Key, "plan.md", "Write the operator notes; no change merges.\n\n"+
		":::plan_task{#notes role=\"implementer\" merges=\"false\"}\nWrite the operator notes.\n:::\n\n"+
		":::plan_task{#read-notes role=\"reviewer\" needs=\""+notesRef+"\" attests=\""+notesRef+"\"}\nRead the operator notes.\n:::\n")
	readNotes := composedCheckingTask("read-notes", "notes")
	readNotes["role"] = "reviewer"
	legacy := composedPlanBody("owner", notesDoc, 1, composedOutsideTask("notes"), readNotes)
	legacy["production_check_role"] = "tester"
	f.selectPlan("selected-notes", notes.Key, planwords.PlanID(notes.Key, 1), legacy)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, notes)
	f.home.approve(f.home.uploadDocument(notes.Key, "verification.md",
		":::check{#notes-read when=\"default_branch\"}\nThe default branch carries the operator notes.\n:::\n"))
	f.planTeam(f.home, notes.Key)
	notesOwner := f.home.architects[notes.Key]
	if status, body := dispatchAnswerWithClient(t, f.home.d.client, f.home.d.base, http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: sessionGrants(t, f.home.d, notesOwner.session, notesOwner.secret, notes.Key)(), Issue: notes.Key, ArtifactID: notesDoc, Version: 1,
	}, func(req *http.Request) {
		req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
	}); status != http.StatusOK {
		t.Fatalf("register the notes plan: HTTP %d %s", status, body)
	}
	duties := func(label string) []string {
		t.Helper()
		pool, err := pgxpool.New(t.Context(), f.board.database)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		rows, err := pool.Query(t.Context(), `select task_key from workflow_task_slots where issue_key = $1 and task_key like 'generated/%' order by task_key`, notes.Key)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		composedCapture(t, d.name+"-duties-"+label+".json", keys)
		return keys
	}
	if extra := duties("notes-registered"); len(extra) != 0 {
		t.Fatalf("the notes plan, which merges nothing, owes duties beyond its two tasks before any launch: %v", extra)
	}
	notesWorker := f.workerFor(f.home, notes.Key, claim.RoleImplementer, d.slot(d.readIssue("notes-start", notes.Key), "notes").Key)
	notesGit := d.git("notes-push", `git clone -q "$ORIGIN" notes
cd notes
git checkout -q -b "$BRANCH"
echo "operator notes" > NOTES.md
git add NOTES.md
git commit -q -m "Write the operator notes"
git push -q origin "HEAD:refs/heads/$BRANCH"
step pushed "$(git rev-parse HEAD)"
`, "BRANCH="+claim.TaskBranch(notes.Key, "notes"))
	notesReceipt := f.report(notesWorker, report.Facts{Summary: "Wrote the operator notes", Commit: notesGit["pushed"].value, Body: `{}`})
	notesReader := f.worker(f.home, notes.Key, claim.RoleReviewer)
	readReceipt := f.report(notesReader, report.Facts{Summary: "The operator notes cover the plan", Verdict: "pass", Commit: notesGit["pushed"].value, Body: `{}`})
	if extra := duties("notes-reviewed"); len(extra) != 0 {
		t.Fatalf("the notes plan, which merges nothing, owes duties beyond its two tasks after its review: %v", extra)
	}
	trunk := f.gitHome.Head(t, "main")
	if status, answer := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+notes.Key+"/results", map[string]any{
		"check": "notes-read", "verdict": "pass", "commit": trunk, "observed": "The default branch at " + trunk + " carries the notes.",
		"negative_control": "Remove the notes from the default branch. The check must fail.",
	}, asPerson); status != http.StatusCreated {
		t.Fatalf("record the notes check at %s: HTTP %d %s", trunk, status, answer)
	}
	notesClosed := f.readClose("notes-passed", notes.Key)
	for deadline := time.Now().Add(15 * time.Second); notesClosed.State != "closed" && time.Now().Before(deadline); notesClosed = f.readClose("notes-passed", notes.Key) {
		time.Sleep(testwait.Poll)
	}
	if notesClosed.State != "closed" || notesClosed.Disposition == nil || *notesClosed.Disposition != "verified" {
		t.Fatalf("the notes issue did not close as verified on its passing check: %+v", notesClosed)
	}
	var roles []claim.Role
	for _, launch := range f.workerRuntimes[f.home].launchesFor(notes.Key) {
		if launch.task != "" {
			roles = append(roles, launch.spec.Role)
		}
	}
	if slices.Sort(roles); !slices.Equal(roles, []claim.Role{claim.RoleImplementer, claim.RoleReviewer}) {
		t.Fatalf("the notes issue, which merges nothing, launched tasks as %v, want one implementer and one reviewer", roles)
	}
	closedNotes := d.readIssue("notes-closed", notes.Key)
	for _, attempt := range closedNotes.Attempts {
		if strings.HasPrefix(attempt.TaskKey, "generated/") || attempt.Definition.Role == "tester" {
			t.Fatalf("the notes issue holds a tester or generated attempt that its plan never asked for: %+v", attempt)
		}
	}
	if extra := duties("notes-closed"); len(extra) != 0 {
		t.Fatalf("the notes plan, which merges nothing, owes duties beyond its two tasks after its close: %v", extra)
	}
	t.Logf("closed %s with no merge on launches %v (%s)", notes.Key, roles, d.elapsed())
	f.finish([]composedWorkerStart{notesWorker.start, notesReader.start}, []report.Receipt{notesReceipt, readReceipt})
}

//nolint:paralleltest // The installed rig sets its broker and database environment.
func TestComposedCheckRepairLive(t *testing.T) {
	d := newWorkDisposition(t, "check-repair")
	f, issue := d.f, d.issue
	workRef, repairRef := composedOutsideRef(issue.Key, "work"), composedOutsideRef(issue.Key, "repair")
	doc := f.home.uploadDocument(issue.Key, "plan.md", "Deliver the change, then repair what its check finds.\n\n"+
		":::plan_task{#work role=\"implementer\" merges=\"true\"}\nImplement the change.\n:::\n\n"+
		":::plan_task{#review role=\"reviewer\" needs=\""+workRef+"\" attests=\""+workRef+"\"}\nReview the change.\n:::\n")
	review := composedCheckingTask("review", "work")
	review["role"] = "reviewer"
	d.boot(doc, map[string]any{"id": "work", "role": "implementer", "merges": true, "needs": []string{}}, review)

	var mergers []claim.Token
	var starts []composedWorkerStart
	var receipts []report.Receipt
	deliver := func(task, reviewTask, file string) (string, string) {
		t.Helper()
		v := d.read("start-" + task)
		producer := f.workerFor(f.home, issue.Key, claim.RoleImplementer, d.slot(v, task).Key)
		branch := claim.TaskBranch(issue.Key, task)
		pushed := d.git(task+"-push", `rm -rf "$TASK"
git clone -q "$ORIGIN" "$TASK"
cd "$TASK"
git checkout -q -b "$BRANCH" origin/main
echo "$TASK" > "$FILE"
git add "$FILE"
git commit -q -m "Change $FILE"
git push -q origin "HEAD:refs/heads/$BRANCH"
step pushed "$(git rev-parse HEAD)"
`, "TASK="+task, "BRANCH="+branch, "FILE="+file)
		head := pushed["pushed"].value
		pull := f.openDeliveryPullAt(d.listener, issue.Key, branch, "main", head)
		f.waitForPullOfIssue(pull, issue.Key)
		receipts = append(receipts, f.report(producer, report.Facts{Summary: "Changed " + file, Commit: head, Body: `{}`, PullRequest: pull.result()}))
		checker := f.workerFor(f.home, issue.Key, claim.RoleReviewer, d.slot(d.read("review-"+task), reviewTask).Key)
		receipts = append(receipts, f.report(checker, report.Facts{Summary: "The change of " + file + " does what the plan says", Verdict: "pass", Commit: head, Body: `{}`}))
		merger := f.worker(f.home, issue.Key, claim.RoleMerger, mergers...)
		mergers = append(mergers, merger.start.Claim)
		merged := d.git(task+"-merge", `cd "$TASK"
git fetch -q origin
git checkout -q -B main origin/main
git merge -q --no-ff -m "Merge $BRANCH" "origin/$BRANCH"
git push -q origin HEAD:refs/heads/main
step merged "$(git rev-parse HEAD)"
git push -q origin ":refs/heads/$BRANCH"
`, "TASK="+task, "BRANCH="+branch)
		merge := merged["merged"].value
		object := maps.Clone(pull.object)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, merge
		object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
		f.deliveryObservation(d.listener, "closed", pull, object)
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "Dispatch to record the protected merge of "+task, func() bool {
			for _, event := range scratchEventsOf(t, f.board.base, issue.Key) {
				var finalized composedFinalization
				if event.Type == "pull_request.finalized" && json.Unmarshal(event.Payload, &finalized) == nil &&
					finalized.Number == pull.number && finalized.Merge == merge && finalized.Protected {
					return true
				}
			}
			return false
		})
		receipts = append(receipts, f.report(merger, report.Facts{Summary: "Merged " + file, Commit: head,
			PullRequest: &report.ResultPullRequest{Repository: composedSourceRepo, Number: pull.number, MergeCommit: merge}}))
		starts = append(starts, producer.start, checker.start, merger.start)
		return head, merge
	}
	record := func(label, verdict, commit string) string {
		t.Helper()
		status, answer := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", map[string]any{
			"check": dispositionCheck, "verdict": verdict, "commit": commit, "observed": "The check read " + commit + " for " + label + ".",
			"negative_control": "Read the commit before the change. The check must fail.",
		}, asPerson)
		var recorded struct {
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
			t.Fatalf("record the %s %s of %s at %s: HTTP %d %s", label, verdict, dispositionCheck, commit, status, answer)
		}
		return recorded.Result.ID
	}
	blocked := func(state composedCloseState, rule string, keys ...string) bool {
		return slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == rule && slices.Equal(blocker.Keys, keys)
		})
	}
	issueStatus := func() string {
		t.Helper()
		var read struct {
			Status string `json:"status"`
		}
		dispatchCall(t, f.board.base, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, &read)
		return read.Status
	}
	held := func(stage string, want func(composedCloseState) bool) composedCloseState {
		t.Helper()
		var state composedCloseState
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the close answer "+stage, func() bool {
			state = f.readClose(stage, issue.Key)
			return state.State != "open" || want(state)
		})
		if state.State != "open" || issueStatus() == "done" {
			t.Fatalf("%s, the issue closed: %+v", stage, state)
		}
		if refused := f.closeRequest(stage, d.team, state, uuid.NewString(), http.StatusOK, http.StatusConflict); refused.Outcome != "refused" {
			t.Fatalf("%s, a close request answered %s: %+v", stage, refused.Outcome, refused)
		}
		return state
	}

	_, first := deliver("work", "review", "work.txt")
	if state := held("after the first merge", func(s composedCloseState) bool { return blocked(s, "CLOSE_CHECK_PENDING", dispositionCheck) }); !blocked(state, "CLOSE_CHECK_PENDING", dispositionCheck) {
		t.Fatalf("after the first merge the close answer does not name the check without a result: %+v", state)
	}
	failed := record("first merge", "fail", first)
	failedAt := func(s composedCloseState) bool {
		return blocked(s, "CLOSE_CHECK_FAILED", dispositionCheck) && blocked(s, "CLOSE_DEFECT_OPEN", failed)
	}
	if state := held("after the fail at the first merge", failedAt); !failedAt(state) {
		t.Fatalf("after the fail at the first merge the close answer does not name the failed check and its defect %s: %+v", failed, state)
	}
	record("first merge again", "pass", first)
	if stays := testwait.Holds(time.Second, 50*time.Millisecond, func() bool {
		return !blocked(f.readClose("pass-at-failed-merge", issue.Key), "CLOSE_DEFECT_OPEN", failed)
	}); stays {
		t.Fatalf("a pass at the merge that failed cleared defect %s with no repair: %+v", failed, f.readClose("cleared-without-repair", issue.Key))
	}
	if state := held("after a pass at the merge that failed", func(s composedCloseState) bool { return blocked(s, "CLOSE_DEFECT_OPEN", failed) }); !blocked(state, "CLOSE_CHECK_PENDING", dispositionCheck) {
		t.Fatalf("a pass and a fail at one merge did not leave the check unknown: %+v", state)
	}
	between := f.gitHome.Commit(t, "main", map[string]string{"between.txt": "between the merges\n"}, "Change the default branch between the merges")
	t.Logf("recorded the fail at %s and started the repair after %s (%s)", first, between, d.elapsed())

	v2 := d.edit("plan-repair", map[string]string{"op": "insert", "after": "end", "markdown": ":::plan_task{#repair role=\"implementer\" merges=\"true\" fixes_defect=\"" +
		failed + "\"}\nRepair what the check found.\n:::\n\n" +
		":::plan_task{#review-repair role=\"reviewer\" needs=\"" + repairRef + "\" attests=\"" + repairRef + "\"}\nReview the repair.\n:::\n"})
	if status, body := d.register("plan-repair", v2, nil, nil, nil); status != http.StatusOK {
		t.Fatalf("the plan version with the repair of %s was refused: HTTP %d %s", failed, status, body)
	}
	_, second := deliver("repair", "review-repair", "repair.txt")
	if !d.reaches(between, second) || d.reaches(second, between) {
		t.Fatalf("the repair merge %s does not come after %s", second, between)
	}
	record("commit before the repair merge", "pass", between)
	if state := held("after a pass before the repair merge", func(s composedCloseState) bool { return blocked(s, "CLOSE_CHECK_PENDING", dispositionCheck) }); !blocked(state, "CLOSE_CHECK_PENDING", dispositionCheck) {
		t.Fatalf("a pass at %s, before the repair merge %s, counted for the close: %+v", between, second, state)
	}
	record("repair merge", "pass", second)
	closed := f.readClose("repair-passed", issue.Key)
	for deadline := time.Now().Add(15 * time.Second); closed.State != "closed" && time.Now().Before(deadline); closed = f.readClose("repair-passed", issue.Key) {
		time.Sleep(testwait.Poll)
	}
	closes := 0
	for _, event := range scratchEventsOf(t, f.board.base, issue.Key) {
		if event.Type == "issue.closed" {
			closes++
		}
	}
	if status := issueStatus(); closed.State != "closed" || closed.Disposition == nil || *closed.Disposition != "verified" || closes != 1 || status != "done" {
		t.Fatalf("after a pass at the repair merge %s the issue is %+v with %d close events and status %s, want one verified close and done",
			second, closed, closes, status)
	}
	d.workerOnly("after the repair closed the issue")
	t.Logf("closed %s on the pass at the repair merge %s (%s)", issue.Key, second, d.elapsed())
	f.finish(starts, receipts)
}
