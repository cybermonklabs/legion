//go:build e2e

// in its own pod, is driven over the daemon's worker stream as its pane's shim drives it, and
// takes each task the daemon publishes to its role from that listener as its agent takes the
// card (handoffClaimant). The issues, their pull requests, their trees' slots and the claims the
// boot relaunches are seeded through the store, as every daemon test seeds its fixture; every
// Dispatch's own routes, or of the task the daemon published to a started worker's role.
package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const handoffRecordsUser = "legion-e2e"

const handoffBodyMax = 262144

type handoffRecordsLive struct {
	liveProof
	rt                                          *fake.Runtime
	built                                       *built
	root                                        string
	dispatch                                    *handoffDispatch
	github                                      string
	cliHome                                     string
	a6, a3, a7, renew, a10, headNamed, headNone string
	claimants                                   map[claim.Token]*handoffClaimant
	a10Report                                   string
	renewHead                                   handoffRecordsHead
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestHandoffRecordsLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newHandoffRecordsLive(t)
	r.step("a6-a-40kb-handoff-reads-back-byte-identical-two-writes-are-versions-1-and-2", r.a6RoundTrip)
	r.step("a6-control-a-body-one-byte-over-the-cap-is-refused", r.a6OverCap)
	r.step("a3-a-planners-completion-with-no-report-is-refused", r.a3Refused)
	r.step("a3-control-the-planners-completion-with-its-report-is-recorded-under-its-session", r.a3Accepted)
	r.step("a7-the-testers-report-is-the-record-the-reviewers-task-carries", r.a7ReportReachesTheReviewer)
	r.step("rounds-each-round-of-the-implementer-is-a-record-of-its-own", r.rounds)
	r.step("completion head", r.completionHead)
	r.step("a10-with-dispatch-stopped-the-completion-is-refused", r.a10Down)
	r.step("a10-control-dispatch-restarted-the-same-completion-lands", r.a10Restarted)
	r.step("retry-the-landed-completion-sent-again-changed-is-refused", r.retryChanged)
}

func newHandoffRecordsLive(t *testing.T) *handoffRecordsLive {
	t.Helper()
	r := startOnDispatch(t, "scripts/e2e/handoff-records.sh", "HR", "Handoff records live proof")
	r.setUpDispatch()
	r.seed()
	r.boot()
	return r
}

func startOnDispatch(t *testing.T, script, prefix, name string) *handoffRecordsLive {
	t.Helper()
	proof := newLiveProof(t, script)
	proof.cfg.Project = prefix + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	root := liveCLICheckout(t)
	r := &handoffRecordsLive{
		liveProof: proof, rt: fake.NewRuntime(), built: &built{}, root: root,
		cliHome: t.TempDir(), claimants: map[claim.Token]*handoffClaimant{},
	}
	r.rt.InPod = true
	r.dispatch = startHandoffDispatch(t, root)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": name}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	return r
}

func (r *handoffRecordsLive) boot() {
	r.t.Helper()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
	r.note("Dispatch %s (database of its own, NATS off), project %s with default repository %s; daemon at dispatch_url %s",
		r.dispatch.base, r.cfg.Project, liveRepo, r.cfg.DispatchURL)
}

func (r *handoffRecordsLive) setUpDispatch() {
	r.t.Helper()
	r.a6 = r.createIssue("A6: a 40 KB handoff round trip", "backlog", []string{})
	r.a3 = r.createIssue("A3: the planner's completion and its report", "in_progress", []string{"legion"})
	r.a7 = r.createIssue("A7: the tester's report reaches the reviewer", "in_progress", []string{"legion"})
	r.renew = r.createIssue("Rounds: the implementer's second round", "in_progress", []string{"legion"})
	r.a10 = r.createIssue("A10: Dispatch stops under a completion", "in_progress", []string{"legion"})
	r.headNamed = r.createIssue("completion head: reports naming the commit their work was done against", "backlog", []string{})
	r.headNone = r.createIssue("the control for bodies carrying no such field", "backlog", []string{})
}

func (r *handoffRecordsLive) createIssue(title, status string, labels []string) string {
	r.t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title}, http.StatusCreated, &created)
	if created.Key == "" {
		r.t.Fatalf("Dispatch created the issue %q with no key", title)
	}
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": labels}, http.StatusOK, nil)
	return created.Key
}

func (r *handoffRecordsLive) seed() {
	t := r.t
	t.Helper()
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	renew := handoffRecordsPull{number: int(number) + 2, branch: claim.IssueBranch(r.renew), head: "head-" + r.renew}
	r.renewHead.pushed(renew.head)
	a7 := handoffRecordsPull{number: int(number) + 1, branch: claim.IssueBranch(r.a7), head: headCommit(r.a7, "test round"), base: headCommit(r.a7, "base tip")}
	r.github = handoffRecordsDaemonGitHub(t, renew.branch, renew.number, &r.renewHead, a7)
	r.seedIssues([]dispatchSeed{
		{key: r.a3, phase: phase.Planning, role: claim.RolePlanner},
		{key: r.a7, phase: phase.Testing, role: claim.RoleTester, pr: a7.number, head: a7.head},
		{key: r.renew, phase: phase.Implementing, role: claim.RoleImplementer, pr: renew.number, head: renew.head},
		{key: r.a10, phase: phase.Planning, role: claim.RolePlanner},
	})
}

type dispatchSeed struct {
	key   string
	phase phase.Phase
	role  claim.Role
	pr    int
	head  string
}

func (r *handoffRecordsLive) seedIssues(issues []dispatchSeed) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, s := range issues {
			listed := r.dispatch.issue(s.key)
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: s.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: s.key, Project: r.cfg.Project,
				Title: listed.Title, Phase: s.phase, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: listed.Rank,
				LastDispatchSeq: listed.LastSeq,
			}, s.phase); err != nil {
				return err
			}
			if s.pr != 0 {
				if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
					State: record.PullRequestOpen, Issue: s.key, Repo: liveRepo, Number: s.pr, Branch: claim.IssueBranch(s.key), HeadSHA: s.head, Failing: []string{},
				}); err != nil {
					return err
				}
			}
			if err := r.admit(ctx, tx, s.key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, s := range issues {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, s.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", s.key, err)
		}
		token := r.token(s.key, s.role)
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: s.key, Issue: s.key, Role: s.role, Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the %s's unfinished launch on %s: %v", s.role, s.key, err)
		}
		writePrompt(t, r.cfg, token)
	}
}

func (r *handoffRecordsLive) a6RoundTrip() {
	t := r.t
	const session = "ses_a6_writer"
	first, second := r.bigBody(r.a6, 1), r.bigBody(r.a6, 2)
	r.note("bodies of %d and %d bytes, each a JSON object with a proof list, non-ASCII text and literal escapes, ending in a newline", len(first), len(second))
	one := r.write(session, r.a6, "implement", first)
	two := r.write(session, r.a6, "implement", second)
	if one.version != 1 || two.version != 2 {
		t.Fatalf("the two writes are versions %d and %d, want 1 and 2", one.version, two.version)
	}
	r.note("handoff-write: %s", one.line)
	r.note("handoff-write: %s", two.line)
	for _, c := range []struct {
		version string
		body    []byte
		args    []string
	}{
		{"2 (newest)", second, nil},
		{"1", first, []string{"--version", "1"}},
	} {
		meta, body := r.read(session, r.a6, "implement", c.args...)
		if !bytes.Equal(body, c.body) {
			t.Fatalf("handoff-read of version %s gave %d bytes (sha256 %s), want the %d written (sha256 %s)",
				c.version, len(body), digest(body), len(c.body), digest(c.body))
		}
		r.note("handoff-read version %s: %s", c.version, meta)
		r.note("   body %d bytes, sha256 %s, byte-identical to the file written", len(body), digest(body))
	}
}

func (r *handoffRecordsLive) a6OverCap() {
	t := r.t
	const session = "ses_a6_writer"
	body := capBody(handoffBodyMax + 1)
	file := r.bodyFile("over-cap", body)
	out, code := r.cli(session, "handoff-write", "--issue", r.a6, "--phase", "implement", "--body-file", file)
	over := fmt.Sprintf("1 bytes over the %d-byte limit", handoffBodyMax)
	if code == 0 || !strings.Contains(out, "CAP_EXCEEDED") || !strings.Contains(out, over) {
		t.Fatalf("handoff-write of %d bytes exited %d: %q, want a refusal naming CAP_EXCEEDED and %q", len(body), code, out, over)
	}
	r.note("handoff-write of a %d-byte body exited %d: %s", len(body), code, strings.Join(strings.Fields(out), " "))
	status, answer := r.dispatch.agentPost("/api/v1/issues/"+r.a6+"/handoffs/implement", map[string]any{
		"actor": map[string]string{"kind": "session", "id": session}, "body": string(body),
	})
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &refusal); err != nil {
		t.Fatalf("decode Dispatch's answer %s: %v", answer, err)
	}
	if status != http.StatusRequestEntityTooLarge || refusal.Code != "CAP_EXCEEDED" {
		t.Fatalf("Dispatch answered the raw %d-byte write %d %s, want 413 CAP_EXCEEDED", len(body), status, answer)
	}
	r.note("POST /api/v1/issues/%s/handoffs/implement with the same body, raw: %d %s: %s", r.a6, status, refusal.Code, refusal.Error)
	listed := r.dispatch.handoffs(r.a6)
	if len(listed) != 2 || listed[0].Version != 2 {
		t.Fatalf("after the refusals %s lists %+v, want versions 2 and 1 only", r.a6, listed)
	}
	r.note("GET /api/v1/issues/%s/handoffs still lists versions %d and %d", r.a6, listed[0].Version, listed[1].Version)
}

func (r *handoffRecordsLive) a3Refused() {
	t := r.t
	planner := r.claimant(claim.RolePlanner, r.a3, "ses_a3_planner")
	status, failure := planner.complete(api.HandoffCompleteRequest{Summary: "planned"})
	if status != http.StatusBadRequest || failure.Code != "HANDOFF_REPORT_REQUIRED" {
		t.Fatalf("the planner's completion with no report = %d %+v, want 400 HANDOFF_REPORT_REQUIRED", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with no report: %d %s: %s", planner.session, status, failure.Code, failure.Error)
	r.holdPhase(r.a3, phase.Planning)
	if listed := r.dispatch.handoffs(r.a3); len(listed) != 0 {
		t.Fatalf("after the refusal GET /api/v1/issues/%s/handoffs = %+v, want no record", r.a3, listed)
	}
	r.note("GET /api/v1/issues/%s/handoffs lists no record", r.a3)
}

func (r *handoffRecordsLive) a3Accepted() {
	t := r.t
	planner := r.claimants[r.token(r.a3, claim.RolePlanner)]
	report := string(r.smallBody(r.a3, "plan", "the planner's report"))
	status, failure := planner.complete(api.HandoffCompleteRequest{Summary: "planned", Report: report})
	if status != http.StatusOK {
		t.Fatalf("the planner's completion with its report = %d %+v, want 200", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with its report: %d", planner.session, status)
	got := r.waitPhase(r.a3, phase.Implementing)
	r.note("read back: %s is in %s", r.a3, got.Phase)
	r.recorded(r.a3, "plan", 1, planner.session, report)
}

// published a task that names that version, the tester's session and the report itself
func (r *handoffRecordsLive) a7ReportReachesTheReviewer() {
	t := r.t
	tester := r.claimant(claim.RoleTester, r.a7, "ses_a7_tester")
	// The tester's completion ends the turn of the task the boot's relaunch gave it, so that turn
	// has begun before the turn ends (endTurn ends none where no task was taken).
	tester.awaitTask()
	report := string(r.smallBody(r.a7, "test", "every criterion holds"))
	status, failure := tester.complete(api.HandoffCompleteRequest{Summary: "tested", Verdict: "pass", Report: report})
	if status != http.StatusOK {
		t.Fatalf("the tester's passing completion with its report = %d %+v, want 200", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with its report (verdict pass): %d", tester.session, status)
	written := r.recorded(r.a7, "test", 1, tester.session, report)
	tester.endTurn()
	got := r.waitPhase(r.a7, phase.Reviewing)
	r.note("read back: %s is in %s", r.a7, got.Phase)

	reviewer := r.claimant(claim.RoleReviewer, r.a7, "ses_a7_reviewer")
	task := reviewer.awaitTask(handoffLine(r.a7, "test", written.Version))
	if !strings.Contains(task.Message, tester.session) || !strings.Contains(task.Message, strings.TrimSpace(report)) {
		t.Fatalf("the reviewer's task is %q, want it to name the tester's session %s and carry the report %q", task.Message, tester.session, report)
	}
	r.note("the reviewer took its task: %q", task.Message)
	meta, body := r.read(reviewer.session, r.a7, "test", "--version", strconv.Itoa(written.Version))
	if !strings.Contains(meta, fmt.Sprintf("version %d (id %s)", written.Version, written.ID)) || !strings.Contains(meta, tester.session) || string(body) != report {
		t.Fatalf("the reviewer's handoff-read printed %q and a body of %d bytes, want version %d (id %s) by %s and the report byte for byte",
			meta, len(body), written.Version, written.ID, tester.session)
	}
	r.note("handoff-read as %s: %s", reviewer.session, meta)
}

// version 1 of the issue's implement record; the tester the daemon starts is given a task naming
// that version and carrying that report, and fails the round with a report of its own, which sends
// the issue back to implementing; the implementer's round-2 completion, at its new head and with
// its new report, is written as version 2, and the tester's next task names version 2 and carries
// that report.
func (r *handoffRecordsLive) rounds() {
	t := r.t
	implementer := r.claimant(claim.RoleImplementer, r.renew, "ses_renew_implementer")
	// Each round completes inside the turn of its own task: the agent takes each task as it
	// arrives (listen), so a round that waited for no task could end its turn before that task's
	// turn began, which would then run on, and the tester's next task would wait behind it
	// (supervise's sendPending).
	task := implementer.awaitTask()
	r.note("the implementer took its task: %q", task.Message)
	first := string(r.smallBody(r.renew, "implement", "round 1"))
	r.renewHead.pushed("round-1-" + r.renew)
	status, failure := implementer.complete(api.HandoffCompleteRequest{Summary: "implemented round 1", Commit: "round-1-" + r.renew, Report: first})
	if status != http.StatusOK {
		t.Fatalf("the implementer's round-1 completion = %d %+v, want 200", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with its round-1 report: %d", implementer.session, status)
	r.recorded(r.renew, "implement", 1, implementer.session, first)
	implementer.endTurn()
	r.waitPhase(r.renew, phase.Testing)
	r.note("read back: %s is in testing", r.renew)

	tester := r.claimant(claim.RoleTester, r.renew, "ses_renew_tester")
	task = tester.awaitTask(handoffLine(r.renew, "implement", 1), strings.TrimSpace(first))
	r.note("the tester took its task: %q", task.Message)
	failed := string(r.smallBody(r.renew, "test", "round 1 fails"))
	status, failure = tester.complete(api.HandoffCompleteRequest{Summary: "a criterion fails", Verdict: "fail", Report: failed})
	if status != http.StatusOK {
		t.Fatalf("the tester's failing completion = %d %+v, want 200", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with its report (verdict fail): %d", tester.session, status)
	r.recorded(r.renew, "test", 1, tester.session, failed)
	tester.endTurn()
	r.waitPhase(r.renew, phase.Implementing)
	r.note("read back: %s is back in implementing", r.renew)
	task = implementer.awaitTask()
	r.note("the implementer took its task: %q", task.Message)

	second := string(r.smallBody(r.renew, "implement", "round 2"))
	r.renewHead.pushed("round-2-" + r.renew)
	status, failure = implementer.complete(api.HandoffCompleteRequest{Summary: "implemented round 2", Commit: "round-2-" + r.renew, Report: second})
	if status != http.StatusOK {
		t.Fatalf("the implementer's round-2 completion = %d %+v, want 200", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with its round-2 report: %d", implementer.session, status)
	r.recorded(r.renew, "implement", 2, implementer.session, second)
	implementer.endTurn()
	r.waitPhase(r.renew, phase.Testing)
	task = tester.awaitTask(handoffLine(r.renew, "implement", 2), strings.TrimSpace(second))
	r.note("read back: %s is in testing again; the tester took its task: %q", r.renew, task.Message)
}

func (r *handoffRecordsLive) completionHead() {
	t := r.t
	roles := []struct {
		phase phase.Phase
		word  string
		role  claim.Role
	}{
		{phase.Testing, "test", claim.RoleTester},
		{phase.Planning, "plan", claim.RolePlanner},
		{phase.Reviewing, "review", claim.RoleReviewer},
	}
	named := r.completionHeadClaims(r.headNamed)
	none := r.completionHeadClaims(r.headNone)
	for _, each := range roles {
		c := named[each.role]
		head := headCommit(r.headNamed, each.word)
		body := headBody(r.headNamed, each.word, head)
		line, report := r.completionReport(c, each.phase, body)
		r.note("the completion findHandoffReport builds as the %s of %s completing %s from a report naming head %s: %s", each.role, r.headNamed, each.phase, head, line)
		if report.Commit == nil || *report.Commit != head || report.Report == nil || *report.Report != string(body) {
			t.Fatalf("the %s's completion of %s is %s, want its commit to be the head its %s report names, %s, beside the report itself", each.role, r.headNamed, line, each.word, head)
		}
	}
	for _, each := range roles {
		c := none[each.role]
		body := r.smallBody(r.headNone, each.word, "a report naming no head")
		line, report := r.completionReport(c, each.phase, body)
		r.note("control: the completion findHandoffReport builds as the %s of %s completing %s from a report naming no head: %s", each.role, r.headNone, each.phase, line)
		if report.Commit != nil || strings.Contains(line, `"commit":`) || report.Report == nil || *report.Report != string(body) {
			t.Fatalf("the %s's completion of %s, whose %s report names no head, is %s, want no commit in it at all, beside the report itself", each.role, r.headNone, each.word, line)
		}
	}
	c := none[claim.RoleTester]
	out, code := r.bun(c.Session, []string{"LEGION_ISSUE=" + r.headNamed, "LEGION_E2E_DAEMON_TOKEN_FILE=" + r.cfg.OperatorTokenFile},
		filepath.Join(r.root, "scripts", "e2e", "completion-head.ts"), r.d.base, string(c.Token), string(c.Role),
		r.bodyFile("cross-issue-report", r.smallBody(r.headNamed, "test", "a report of another issue's claim")))
	if code != 1 || len(out.stdout) != 0 || !strings.Contains(string(out.stderr), "names no completionPhase for this claim") {
		t.Fatalf("completion-head.ts on %s naming %s's claim exited %d: %s%s, want no report and the missing completionPhase refusal",
			r.headNamed, r.headNone, code, out.stdout, out.stderr)
	}
	r.note("control: %s's claim cannot select a completion phase on %s: %s", r.headNone, r.headNamed, strings.TrimSpace(string(out.stderr)))
}

func (r *handoffRecordsLive) completionHeadClaims(key string) map[claim.Role]supervise.Claim {
	r.t.Helper()
	ctx := context.Background()
	listed := r.dispatch.issue(key)
	claims := make(map[claim.Role]supervise.Claim, 3)
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seeded, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
			Title: listed.Title, Generation: 1, Status: "done", DispatchStatus: listed.Status, Rank: listed.Rank,
			LastDispatchSeq: listed.LastSeq,
		}, phase.Reviewing)
		if err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, r.records, seeded, phase.Done); err != nil {
			return err
		}
		for _, role := range []claim.Role{claim.RoleTester, claim.RolePlanner, claim.RoleReviewer} {
			run, err := recordtest.SeedEntry(ctx, tx, r.records, key, role, record.RunEntry{Entry: 1}, time.Time{})
			if err != nil {
				return err
			}
			session := "ses_head_" + strings.ToLower(key) + "_" + string(role)
			c := supervise.Claim{
				Token: run.Claim, Project: r.project, Tree: key, Issue: key, Role: run.Role,
				Generation: 1, State: supervise.StateRetired, Session: session, SessionFile: handoffSessionFile(session),
				ServingGeneration: run.Ref.Generation(), GivenEntry: run.Entry.Entry, ServedEntry: run.Entry.Entry,
				PluginContract: api.DaemonAPIVersion(),
			}
			if err := r.st.PutClaimTx(ctx, tx, c); err != nil {
				return err
			}
			claims[role] = c
			r.note("%s's retained %s claim %s owns task %s, %s place %d run %d, entry %d",
				key, role, c.Token, run.Ref.Task(), run.Ref.Kind(), run.Ref.Position(), run.Ref.Starts(), run.Entry.Entry)
		}
		return nil
	}); err != nil {
		r.t.Fatalf("seed the completed runs of %s: %v", key, err)
	}
	return claims
}

func (r *handoffRecordsLive) a10Down() {
	t := r.t
	planner := r.claimant(claim.RolePlanner, r.a10, "ses_a10_planner")
	r.a10Report = string(r.smallBody(r.a10, "plan", "written once Dispatch answers"))
	r.dispatch.stop()
	r.note("stopped the Dispatch process (SIGINT); %s refuses connections", r.dispatch.base)
	status, failure := planner.complete(api.HandoffCompleteRequest{Summary: "planned", Report: r.a10Report})
	if status != http.StatusBadGateway || failure.Code != "DISPATCH_WRITE_FAILED" {
		t.Fatalf("the completion with Dispatch stopped = %d %+v, want 502 DISPATCH_WRITE_FAILED", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with its report: %d %s: %s", planner.session, status, failure.Code, failure.Error)
	r.holdPhase(r.a10, phase.Planning)
}

func (r *handoffRecordsLive) a10Restarted() {
	t := r.t
	planner := r.claimants[r.token(r.a10, claim.RolePlanner)]
	r.dispatch.start()
	r.note("started Dispatch again on the same database at %s", r.dispatch.base)
	status, failure := planner.complete(api.HandoffCompleteRequest{Summary: "planned", Report: r.a10Report})
	if status != http.StatusOK {
		t.Fatalf("the same completion with Dispatch back = %d %+v, want 200", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with the same report: %d", planner.session, status)
	got := r.waitPhase(r.a10, phase.Implementing)
	r.note("read back: %s is in %s", r.a10, got.Phase)
	r.recorded(r.a10, "plan", 1, planner.session, r.a10Report)
	for _, h := range r.dispatch.handoffs(r.a10) {
		r.note("GET /api/v1/issues/%s/handoffs: %s version %d (id %s) by %s %s at %s", r.a10, h.Phase, h.Version, h.ID, h.Author.Kind, h.Author.ID, h.CreatedAt)
	}
}

func (r *handoffRecordsLive) retryChanged() {
	t := r.t
	planner := r.claimants[r.token(r.a10, claim.RolePlanner)]
	status, failure := planner.complete(api.HandoffCompleteRequest{Summary: "planned", Report: r.a10Report})
	if status != http.StatusConflict || failure.Code != "HANDOFF_ALREADY_RECORDED" {
		t.Fatalf("the taken completion sent again with its report = %d %+v, want 409 HANDOFF_ALREADY_RECORDED", status, failure)
	}
	r.note("control: POST /legion/v1/handoff/complete as %s with the same report again: %d %s: %s", planner.session, status, failure.Code, failure.Error)
	changed := string(r.smallBody(r.a10, "plan", "the same completion with another report"))
	status, failure = planner.complete(api.HandoffCompleteRequest{Summary: "planned", Report: changed})
	if status != http.StatusConflict || failure.Code != "HANDOFF_RETRY_CHANGED" {
		t.Fatalf("the taken completion sent again with another report = %d %+v, want 409 HANDOFF_RETRY_CHANGED", status, failure)
	}
	r.note("POST /legion/v1/handoff/complete as %s with another report: %d %s: %s", planner.session, status, failure.Code, failure.Error)
	r.recorded(r.a10, "plan", 1, planner.session, r.a10Report)
	r.holdPhase(r.a10, phase.Implementing)
}

func (r *handoffRecordsLive) recorded(key, word string, version int, session, report string) handoffRecord {
	r.t.Helper()
	latest := r.dispatch.latest(key, word)
	of := 0
	for _, h := range r.dispatch.handoffs(key) {
		if h.Phase == word {
			of++
		}
	}
	if of != version || latest.Version != version || !writtenForStep(latest.Author.Kind, latest.Author.ID, latest.StepSession, key, session) ||
		latest.Body != report {
		r.t.Fatalf("Dispatch holds %d %s records of %s, the newest %+v; want version %d the newest of %d, written by %s for session %s, its body the report %q",
			of, word, key, latest, version, version, dispatch.DaemonSession(key), session, report)
	}
	r.note("Dispatch's %s record of %s: version %d (id %s) of %d, written by %s for session %s, its body the report byte for byte (sha256 %s)",
		word, key, latest.Version, latest.ID, of, latest.Author.ID, latest.StepSession, digest([]byte(latest.Body)))
	return latest
}

func (r *handoffRecordsLive) holdPhase(key string, want phase.Phase) {
	r.t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if got := r.issue(key).Phase; got != want {
			r.t.Fatalf("%s moved to %s after the refusal, want it to stay in %s", key, got, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.note("read back: %s is still in %s", key, want)
}

func (r *handoffRecordsLive) waitPhase(key string, want phase.Phase) api.Issue {
	r.t.Helper()
	var last api.Issue
	testwait.Eventually(r.t, fmt.Sprintf("%s in %s", key, want), func() bool {
		last = r.issue(key)
		return last.Phase == want
	})
	return last
}

func (r *handoffRecordsLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

type handoffWritten struct {
	id      string
	version int
	line    string
}

func (r *handoffRecordsLive) write(session, issue, word string, body []byte) handoffWritten {
	r.t.Helper()
	out, code := r.cli(session, "handoff-write", "--issue", issue, "--phase", word, "--body-file", r.bodyFile(session+"-"+word, body))
	return parseWritten(r.t, out, code)
}

func parseWritten(t *testing.T, out string, code int) handoffWritten {
	t.Helper()
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	var word, key, id string
	var version int
	if _, err := fmt.Sscanf(line, "Recorded the %s handoff of %s version %d (id %s", &word, &key, &version, &id); code != 0 || err != nil {
		t.Fatalf("handoff-write exited %d printing %q (%v), want `Recorded the <phase> handoff of <KEY>, version <n> (id <uuid>)`", code, out, err)
	}
	return handoffWritten{id: strings.TrimSuffix(id, ")"), version: version, line: line}
}

func (r *handoffRecordsLive) read(session, issue, word string, extra ...string) (string, []byte) {
	r.t.Helper()
	out, code := r.cliOut(session, append([]string{"handoff-read", "--issue", issue, "--phase", word}, extra...)...)
	meta, body, found := bytes.Cut(out.stdout, []byte("\n"))
	if code != 0 || !found {
		r.t.Fatalf("handoff-read exited %d: %s%s", code, out.stdout, out.stderr)
	}
	return string(meta), body
}

func (r *handoffRecordsLive) bodyFile(name string, body []byte) string {
	r.t.Helper()
	path := filepath.Join(r.cliHome, "bodies", name+".json")
	if body == nil {
		return path
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

type cliOutput struct {
	stdout, stderr []byte
}

func (r *handoffRecordsLive) cli(session string, args ...string) (string, int) {
	r.t.Helper()
	out, code := r.cliOut(session, args...)
	return string(out.stdout) + string(out.stderr), code
}

func (r *handoffRecordsLive) cliOut(session string, args ...string) (cliOutput, int) {
	r.t.Helper()
	return r.bun(session, nil, dispatchCLI(r.root), args...)
}

func (r *handoffRecordsLive) bun(session string, extra []string, program string, args ...string) (cliOutput, int) {
	r.t.Helper()
	return cliShell{t: r.t, dir: r.cliHome, session: session, base: r.dispatch.base, token: r.dispatch.token}.bun(extra, program, args...)
}

func liveCheckout(t *testing.T) string {
	t.Helper()
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func liveCLICheckout(t *testing.T) string {
	t.Helper()
	root := liveCheckout(t)
	if _, err := exec.LookPath("bun"); err != nil {
		t.Fatalf("bun is not on PATH, and the dispatch CLI runs under it: %v", err)
	}
	return root
}

func dispatchCLI(root string) string {
	if plugins := proofPluginsDir(); plugins != "" {
		return filepath.Join(plugins, "claude-envoy", "dist", "dispatch.js")
	}
	return filepath.Join(root, "packages", "envoy-client", "bin", "dispatch.ts")
}

type cliShell struct {
	t                         *testing.T
	dir, session, base, token string
}

func (s cliShell) bun(extra []string, program string, args ...string) (cliOutput, int) {
	s.t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		s.t.Fatalf("the shell runs %s under bun: %v", program, err)
	}
	return s.run(extra, bun, append([]string{program}, args...)...)
}

func (s cliShell) run(extra []string, name string, args ...string) (cliOutput, int) {
	s.t.Helper()
	home := filepath.Join(s.dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		s.t.Fatal(err)
	}
	bound := testwait.Context(s.t)
	command := exec.CommandContext(bound, name, args...)
	command.WaitDelay = time.Second
	command.Dir = s.dir
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + s.dir,
		"XDG_CONFIG_HOME=" + filepath.Join(s.dir, "config"),
		"XDG_STATE_HOME=" + filepath.Join(s.dir, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(s.dir, "cache"),
		"ENVOY_CONFIG_FILE=" + filepath.Join(s.dir, "envoy.json"),
		"DISPATCH_STATE_DIR=" + filepath.Join(s.dir, "dispatch-state"),
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + s.session,
		"DISPATCH_URL=" + s.base,
		"DISPATCH_TOKEN=" + s.token,
	}
	command.Env = append(command.Env, extra...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if bound.Err() != nil {
		s.t.Fatalf("run %s %s: gave up waiting for it to exit when its bound (testwait.Context) ended: %v", name, strings.Join(args, " "), err)
	}
	code := 0
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			s.t.Fatalf("run %s %s: %v", name, strings.Join(args, " "), err)
		}
		code = exit.ExitCode()
	}
	return cliOutput{stdout: stdout.Bytes(), stderr: stderr.Bytes()}, code
}

type completionHeadReport struct {
	Commit *string `json:"commit"`
	Report *string `json:"report"`
}

func (r *handoffRecordsLive) completionReport(c supervise.Claim, want phase.Phase, given []byte) (string, completionHeadReport) {
	r.t.Helper()
	path := "/legion/v1/issues/" + c.Issue + "/record?claim=" + string(c.Token)
	status, body := r.d.request(http.MethodGet, path, nil, true)
	var current api.Issue
	if err := json.Unmarshal(body, &current); err != nil || status != http.StatusOK ||
		current.Key != c.Issue || current.Generation != c.ServingGeneration || current.Phase != phase.Done || current.CompletionPhase != want {
		r.t.Fatalf("GET %s = %d %s, decode %v; want %s generation %d done with completionPhase %s",
			path, status, body, err, c.Issue, c.ServingGeneration, want)
	}
	r.note("GET %s: issue %s generation %d stands in %s; this claim completes %s", path, current.Key, current.Generation, current.Phase, current.CompletionPhase)
	out, code := r.bun(c.Session, []string{"LEGION_ISSUE=" + c.Issue, "LEGION_E2E_DAEMON_TOKEN_FILE=" + r.cfg.OperatorTokenFile},
		filepath.Join(r.root, "scripts", "e2e", "completion-head.ts"), r.d.base, string(c.Token), string(c.Role),
		r.bodyFile(c.Session+"-report", given))
	line := strings.TrimSpace(string(out.stdout))
	if code != 0 || line == "" {
		r.t.Fatalf("completion-head.ts %s %s on %s exited %d: %s%s", c.Token, c.Role, c.Issue, code, out.stdout, out.stderr)
	}
	var report completionHeadReport
	if err := json.Unmarshal([]byte(line), &report); err != nil {
		r.t.Fatalf("decode the completion %q that completion-head.ts printed: %v", line, err)
	}
	return line, report
}

func (r *handoffRecordsLive) bigBody(issue string, n int) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "{\n  \"schemaVersion\": 1,\n  \"phase\": \"implement\",\n  \"issue\": %q,\n", issue)
	b.WriteString("  \"note\": \"naïve café — 𝄞 <tag> & \\u003c\\u00e9\\/ kept as written\",\n  \"proof\": [\n")
	for i := 0; b.Len() < 40*1024; i++ {
		if i > 0 {
			b.WriteString(",\n")
		}
		fmt.Fprintf(&b, "    {\"criterion\": \"A6.%d.%d\", \"command\": \"go test ./... -run TestCase%d\", \"observed\": \"ok %s\"}", n, i, i, strings.Repeat("x", 40))
	}
	b.WriteString("\n  ]\n}\n")
	return []byte(b.String())
}

func (r *handoffRecordsLive) smallBody(issue, word, what string) []byte {
	return []byte(fmt.Sprintf("{\"schemaVersion\": 1, \"phase\": %q, \"issue\": %q, \"summary\": %q, \"proof\": [{\"criterion\": \"live\", \"observed\": %q}]}\n", word, issue, what, what))
}

func headBody(issue, word, head string) []byte {
	return []byte(fmt.Sprintf("{\"schemaVersion\": 1, \"phase\": %q, \"issue\": %q, \"summary\": %q, \"head\": %q, \"proof\": [{\"criterion\": \"live\", \"observed\": %q}]}\n",
		word, issue, "worked against "+head, head, "the head this report names"))
}

func headCommit(issue, word string) string {
	sum := sha256.Sum256([]byte(issue + " " + word))
	return hex.EncodeToString(sum[:])[:40]
}

func capBody(size int) []byte {
	const opening, closing = `{"pad":"`, `"}`
	return []byte(opening + strings.Repeat("a", size-len(opening)-len(closing)) + closing)
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// boot token, the session registered and ready, a reader that answers what the daemon asks of the
// shim, and a listener that takes each task the daemon publishes to the claim's role, starting its
// turn as the agent would, and hands it to the step (listen).
type handoffClaimant struct {
	r          *handoffRecordsLive
	token      claim.Token
	issue      string
	session    string
	generation uint64
	secret     string
	sh         *shim
	mu         sync.Mutex
	turnSince  time.Time
	replaced   bool
	tasks      chan rigTask
}

func (r *handoffRecordsLive) claimant(role claim.Role, issue, session string) *handoffClaimant {
	r.t.Helper()
	launch := r.awaitClaimantLaunch(r.token(issue, role), 0)
	return r.registerClaimant(launch, session)
}

// reads the end of the stream and closes its side. The new pane's take of the claim's role (listen)
// closes the queue the old pane's listener read, so a task the daemon published while the old pane
// held the role still reaches the old pane's tasks (sentNothingMore).
func (r *handoffRecordsLive) relaunchClaimant(previous *handoffClaimant) *handoffClaimant {
	r.t.Helper()
	launch := r.awaitClaimantLaunch(previous.token, previous.generation)
	previous.letGo()
	testwait.Eventually(r.t, "the old shim of "+string(previous.token)+" to disconnect", func() bool {
		return !r.built.connected(previous.token)
	})
	return r.registerClaimant(launch, previous.session)
}

// replaced, so nothing its reader or its listener writes goes out after it.
func (c *handoffClaimant) letGo() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replaced = true
	half, ok := c.sh.conn.(interface{ CloseWrite() error })
	if !ok {
		c.r.t.Fatalf("the shim of %s's generation %d dialled a %T, which has no write half to shut", c.token, c.generation, c.sh.conn)
	}
	if err := half.CloseWrite(); err != nil {
		c.r.t.Fatalf("shut the write half of %s's generation %d: %v", c.token, c.generation, err)
	}
}

func (r *handoffRecordsLive) awaitClaimantLaunch(token claim.Token, after uint64) runtime.SpawnSpec {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("a launch of %s after generation %d", token, after), func() (runtime.SpawnSpec, bool) {
		for _, call := range slices.Backward(launchesSince(r.rt, token, 0)) {
			if call.Spec.Generation > after {
				return call.Spec, true
			}
		}
		return runtime.SpawnSpec{}, false
	})
}

// registerClaimant starts the launch's shim, registers its session, which then takes the claim's
// role for the tasks the daemon publishes there (listen), and reports ready.
func (r *handoffRecordsLive) registerClaimant(launch runtime.SpawnSpec, session string) *handoffClaimant {
	t := r.t
	t.Helper()
	token := launch.Claim
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &handoffClaimant{
		r: r, token: token, issue: launch.Issue, session: session, generation: launch.Generation,
		sh: dialShim(t, address, launch.BootToken), tasks: make(chan rigTask, 8),
	}
	testwait.Eventually(t, "the shim of "+string(token)+" connected", func() bool {
		return r.d.claim(token).State == string(supervise.StateShimConnected)
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: handoffSessionFile(session),
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	c.secret = registered.Secret
	c.sh.serve(c.serve)
	c.listen()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	r.claimants[token] = c
	r.note("%s's %s is registered and ready as session %s", launch.Issue, launch.Role, session)
	return c
}

func handoffSessionFile(session string) string {
	return "/sessions/" + session + ".jsonl"
}

// while a turn runs). A task reaches the pane over Envoy, not over this stream (listen).
func (c *handoffClaimant) serve() {
	reader := c.sh.lines
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			c.mu.Lock()
			streaming := !c.turnSince.IsZero()
			c.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		}
	}
}

// listen makes c's session the holder of its claim's role for the tasks the daemon publishes
// there (noticeListener.takeTasks), as its plugin claims the role once the session registers, and
// takes each task the listener stores for it as it arrives (take), then hands it to the step,
// until a later pane's session takes the role, which closes the queue, or the test ends. It runs
// among the goroutines that answer the daemon on c's connection (shim.serve), so the test's end
// waits for it.
func (c *handoffClaimant) listen() {
	queue := c.r.notices.takeTasks(c.token, c.session)
	c.sh.serve(func() {
		for {
			select {
			case task, held := <-queue:
				if !held {
					return
				}
				c.take(task)
				select {
				case c.tasks <- task:
				case <-c.sh.stopping:
					return
				}
			case <-c.sh.stopping:
				return
			}
		}
	})
}

// take is the agent taking task as Oh My Pi takes a card Envoy hands a session in no turn, which
// every task finds, since the daemon publishes none while the claim is in a turn: the card, which
// is the take the daemon reads (stream.CardTaken), the start of the run that reads it, and its
// model's answer (workedAnswer), so the turn's end (endTurn) settles the task as worked.
func (c *handoffClaimant) take(task rigTask) {
	c.mu.Lock()
	c.turnSince = time.Now()
	c.mu.Unlock()
	c.send(envoyCard(task.EventID))
	c.send(shimwire.AgentStart{})
	c.send(workedAnswer())
}

// send writes one frame to the daemon; the reader, the listener and the step all write. A pane a
// relaunch let go (letGo) writes nothing: its write half is shut, as a process that has exited
// writes nothing.
func (c *handoffClaimant) send(frame shimwire.Frame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.replaced {
		return
	}
	if err := c.sh.writer.WriteFrame(frame); err != nil {
		c.r.t.Errorf("send %s for %s: %v", frame.FrameType(), c.token, err)
	}
}

func (c *handoffClaimant) endTurn() {
	c.r.t.Helper()
	c.mu.Lock()
	since := c.turnSince
	c.mu.Unlock()
	if since.IsZero() {
		return
	}
	bound := testwait.Bounded(c.r.t, 2*time.Minute, time.Second)
	testwait.WithinPolling(c.r.t, bound, testwait.Poll, "the daemon to record the start of "+string(c.token)+"'s turn", func() bool {
		return c.r.turnStartRecorded(c.token, since)
	})
	if err := c.r.d.reportActivity(c.token, c.session, c.secret, claim.BackgroundWork{}); err != nil {
		c.r.t.Logf("the turn-end report of %s was not sent: %v", c.token, err)
	}
	c.mu.Lock()
	c.turnSince = time.Time{}
	c.mu.Unlock()
	c.send(shimwire.AgentEnd{})
}

// awaitTask waits for the next task this claim took whose message holds each of want, and returns
// it. A task before it that does not is noted and passed over, so a caller that names its round's
// task reads that task and no other task the daemon published to the claim; a caller naming
// nothing takes the next task. It waits two minutes, or what is left of the test binary's deadline
// less a second when that is sooner (testwait.Bounded), and its failure names the bound it waited.
func (c *handoffClaimant) awaitTask(want ...string) rigTask {
	c.r.t.Helper()
	bound := testwait.Bounded(c.r.t, 2*time.Minute, time.Second)
	deadline := time.After(bound)
	for {
		select {
		case task := <-c.tasks:
			if holdsAll(task.Message, want) {
				return task
			}
			c.r.note("%s first took another task: %q", c.token, task.Message)
		case <-deadline:
			c.r.t.Fatalf("%s took no task holding %q within %s", c.token, want, bound)
			return rigTask{}
		}
	}
}

func holdsAll(text string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}

func handoffLine(key, word string, version int) string {
	return fmt.Sprintf("dispatch handoff-read --issue %s --phase %s --version %d", key, word, version)
}

func (c *handoffClaimant) grant() string {
	t := c.r.t
	t.Helper()
	status, body := c.r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: c.session, Secret: c.secret, Tree: c.issue, Issue: c.issue}, false)
	if status != http.StatusOK {
		t.Fatalf("the grant of %s = %d %s, want 200", c.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the grant of %s: %v", c.token, err)
	}
	return granted.GrantID
}

func (c *handoffClaimant) complete(req api.HandoffCompleteRequest) (int, api.Failure) {
	t := c.r.t
	t.Helper()
	req.GrantID = c.grant()
	status, body := c.r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
	var failure api.Failure
	if status != http.StatusOK {
		if err := json.Unmarshal(body, &failure); err != nil {
			t.Fatalf("decode the refusal %s: %v", body, err)
		}
	}
	return status, failure
}

type handoffDispatch struct {
	*scratchDispatch
	client *http.Client
}

func startHandoffDispatch(t *testing.T, root string) *handoffDispatch {
	t.Helper()
	options := scratchDispatchOptions{root: root}
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		options.log = evidenceFile(t, filepath.Join(filepath.Dir(daemonLog), "dispatch.log"))
	}
	return &handoffDispatch{scratchDispatch: startScratchDispatchOn(t, options), client: &http.Client{Timeout: 10 * time.Second}}
}

func (d *handoffDispatch) user(method, path string, body any, want int, into any) {
	d.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		d.t.Fatal(err)
	}
	request, err := http.NewRequest(method, d.base+path, bytes.NewReader(encoded))
	if err != nil {
		d.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	status, answer := d.do(request)
	if status != want {
		d.t.Fatalf("Dispatch %s %s = %d %s, want %d", method, path, status, answer, want)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			d.t.Fatalf("decode Dispatch's answer to %s %s: %v", method, path, err)
		}
	}
}

func (d *handoffDispatch) agentPost(path string, body any) (int, []byte) {
	d.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		d.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, d.base+path, bytes.NewReader(encoded))
	if err != nil {
		d.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+d.token)
	return d.do(request)
}

func (d *handoffDispatch) agentGet(path string, into any) {
	d.t.Helper()
	request, err := http.NewRequest(http.MethodGet, d.base+path, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+d.token)
	status, answer := d.do(request)
	if status != http.StatusOK {
		d.t.Fatalf("Dispatch GET %s = %d %s, want 200", path, status, answer)
	}
	if err := json.Unmarshal(answer, into); err != nil {
		d.t.Fatalf("decode Dispatch's answer to GET %s: %v", path, err)
	}
}

func (d *handoffDispatch) do(request *http.Request) (int, []byte) {
	d.t.Helper()
	response, err := d.client.Do(request)
	if err != nil {
		d.t.Fatalf("Dispatch %s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		d.t.Fatalf("read Dispatch's answer to %s %s: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, answer
}

type handoffDispatchIssue struct {
	Title             string `json:"title"`
	Status            string `json:"status"`
	Rank              string `json:"rank"`
	LastSeq           int64  `json:"last_seq"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func (d *handoffDispatch) issue(key string) handoffDispatchIssue {
	var issue handoffDispatchIssue
	d.agentGet("/api/v1/issues/"+key, &issue)
	return issue
}

type handoffRecord struct {
	ID          string `json:"id"`
	IssueKey    string `json:"issue_key"`
	Phase       string `json:"phase"`
	Version     int    `json:"version"`
	Body        string `json:"body"`
	CreatedAt   string `json:"created_at"`
	StepSession string `json:"step_session"`
	Author      struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"author"`
}

func writtenForStep(kind, author, stepSession, key, session string) bool {
	return kind == "session" && author == dispatch.DaemonSession(key) && stepSession == session
}

func (d *handoffDispatch) handoffs(key string) []handoffRecord {
	var listed []handoffRecord
	d.agentGet("/api/v1/issues/"+key+"/handoffs", &listed)
	return listed
}

func (d *handoffDispatch) latest(key, word string) handoffRecord {
	var latest handoffRecord
	d.agentGet("/api/v1/issues/"+key+"/handoffs/"+word+"/latest", &latest)
	return latest
}

func handoffRecordsDaemonGitHub(t *testing.T, branch string, number int, head *handoffRecordsHead, reviewed handoffRecordsPull) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		switch parts := strings.Split(rest, "/"); {
		case r.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && isRepository && len(parts) == 3 && parts[2] == "pulls":
			repo := parts[0] + "/" + parts[1]
			_, _ = fmt.Fprintf(w, `[{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":"2026-10-28T00:00:00Z"}]`,
				number, branch, head.at(), repo, repo)
		case r.Method == http.MethodGet && isRepository && len(parts) == 4 && parts[2] == "pulls" && parts[3] == strconv.Itoa(reviewed.number):
			writeOpenPull(w, parts[0]+"/"+parts[1], reviewed.number, reviewed.branch, reviewed.head, reviewed.base)
		default:
			if answerRoleFileRead(w, r) {
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

func writeOpenPull(w io.Writer, repo string, number int, branch, head, base string) {
	_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"full_name":%q}},"updated_at":"2026-10-28T00:00:00Z","mergeable":true,"mergeable_state":"clean"}`,
		number, branch, head, repo, base, repo)
}

type handoffRecordsPull struct {
	number             int
	branch, head, base string
}

type handoffRecordsHead struct {
	mu  sync.Mutex
	sha string
}

func (h *handoffRecordsHead) pushed(sha string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sha = sha
}

func (h *handoffRecordsHead) at() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sha
}
