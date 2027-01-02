//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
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
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testnatsstream"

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
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const handoffRecordsUser = "legion-e2e"

const handoffBodyMax = 262144

const handoffRecordsCheck = "implementation-proof"

type handoffRecordsLive struct {
	liveProof
	rt                                          *fake.Runtime
	built                                       *built
	root                                        string
	dispatch                                    *handoffDispatch
	github                                      string
	cliHome                                     string
	taskClient                                  *dispatch.HTTPClient
	a6, a3, a7, renew, a10, headNamed, headNone string
	a6IDs                                       [2]string
	claimants                                   map[claim.Token]*handoffClaimant
	planned, interrupted                        store.SavedTaskLaunch
	interruptedFacts                            report.Facts
	recovered                                   report.Receipt
	recoveredWork                               string
	tested                                      report.Receipt
	testPull, roundsPull                        handoffRecordsPull
	roundsObservation                           atomic.Pointer[handoffRecordsPull]
}

// TestHandoffRecordsLive checks that Dispatch preserves handoff bodies, records reports from task
// launches under the worker's session, and recovers a pending report after Dispatch restarts
// (scripts/e2e/handoff-records.sh). It runs on Linux with Go, Git, Jujutsu 0.38 or later, awk, Bun,
// and Python 3. The role that LEGION_TEST_PG_DSN names needs permission to create and drop
// databases, and the server needs the pgvector extension for Dispatch migrations.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestHandoffRecordsLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newHandoffRecordsLive(t)
	r.step("a6-a-40kb-handoff-reads-back-byte-identical-two-writes-are-versions-1-and-2", r.a6RoundTrip)
	r.step("a6-control-a-body-one-byte-over-the-cap-is-refused", r.a6OverCap)
	r.bootHandoffWork()
	r.step("a3-a-planners-completion-with-no-report-is-refused", r.a3Refused)
	r.step("a3-control-the-planners-completion-with-its-report-is-recorded-under-its-session", r.a3Accepted)
	r.step("a7-the-testers-report-is-the-record-the-reviewers-task-carries", r.a7ReportReachesTheReviewer)
	r.step("rounds-each-round-of-the-implementer-is-a-record-of-its-own", r.rounds)
	r.step("completion head", r.completionHead)
	r.step("a10-with-dispatch-stopped-the-completion-stays-pending", r.a10Down)
	r.step("a10-control-dispatch-restarted-the-same-completion-lands", r.a10Restarted)
	r.step("retry-the-landed-completion-sent-again-changed-is-refused", r.retryChanged)
}

func TestHandoffRecordIdentityControls(t *testing.T) {
	t.Parallel()
	want := report.Receipt{
		ID: "receipt-1", Issue: "HR-1", Run: "attempt-1", Launch: 2, Session: "original-worker",
		HandoffID: "handoff-1", HandoffVersion: 1, Status: report.Accepted,
		Facts: report.Facts{Summary: "planned", Body: `{"summary":"planned"}`},
	}
	t.Run("reply and stored receipts", func(t *testing.T) {
		t.Parallel()
		for _, change := range []struct {
			field string
			apply func(*report.Receipt)
		}{
			{"receipt ID", func(r *report.Receipt) { r.ID = "another-receipt" }},
			{"handoff ID", func(r *report.Receipt) { r.HandoffID = "another-handoff" }},
			{"handoff version", func(r *report.Receipt) { r.HandoffVersion++ }},
			{"issue", func(r *report.Receipt) { r.Issue = "HR-2" }},
			{"attempt", func(r *report.Receipt) { r.Run = "another-attempt" }},
			{"launch", func(r *report.Receipt) { r.Launch++ }},
			{"worker session", func(r *report.Receipt) { r.Session = "another-worker" }},
			{"body", func(r *report.Receipt) { r.Body = `{"summary":"rewritten"}` }},
		} {
			mutant := want
			change.apply(&mutant)
			if sameHandoffReceipt(mutant, want) || sameAcceptedHandoff(mutant, want) {
				t.Errorf("a changed %s matched", change.field)
			}
		}
		if !sameHandoffReceipt(want, want) || !sameAcceptedHandoff(want, want) {
			t.Fatal("the original receipt did not match")
		}
		applied := want
		applied.Status = report.Applied
		if sameAcceptedHandoff(applied, want) || !sameHandoffReceipt(applied, want) {
			t.Fatal("the applied state must match the immutable fields only")
		}
	})
	t.Run("approval before and after", func(t *testing.T) {
		t.Parallel()
		for _, approved := range []bool{false, true} {
			spec := dispatch.WorkflowApprovalInput{ArtifactID: "spec-1", Name: "spec.md", Version: 1, Approved: approved}
			basis := dispatch.WorkflowApprovalBasis{Required: true, Approved: approved, Cited: []dispatch.WorkflowApprovalInput{spec}}
			basis.Cited[0].ArtifactID = "another-spec"
			if citesSourceSpec(basis, spec) {
				t.Fatal("another artifact with the same version and approval state matched")
			}
			basis.Cited[0] = spec
			basis.Cited[0].Version++
			if citesSourceSpec(basis, spec) {
				t.Fatal("another version of the same artifact matched")
			}
			basis.Cited[0] = spec
			if !citesSourceSpec(basis, spec) {
				t.Fatal("the original spec did not match")
			}
		}
		for _, candidate := range []handoffSpecReview{
			{ArtifactID: "another-spec", Version: 1, State: "approved"},
			{ArtifactID: "spec-1", Version: 2, State: "approved"},
		} {
			if candidate.matches("spec-1", 1) {
				t.Fatalf("the changed review matched: %+v", candidate)
			}
		}
		if !(handoffSpecReview{ArtifactID: "spec-1", Version: 1, State: "approved"}).matches("spec-1", 1) {
			t.Fatal("the original approval response did not match")
		}
	})
	t.Run("list and latest handoff identities", func(t *testing.T) {
		t.Parallel()
		var item handoffRecord
		if err := json.Unmarshal([]byte(`{"id":"handoff-1","issue_key":"HR-1","phase":"plan","version":1,"step_session":"original-worker","author":{"kind":"session","id":"original-worker","act":{"session":"legion-daemon:HR","session_proven":true}}}`), &item); err != nil {
			t.Fatal(err)
		}
		item.Author.Act.Session = dispatch.DaemonSession(want.Issue)
		for _, change := range []func(*handoffRecord){
			func(h *handoffRecord) { h.ID = "another-handoff" },
			func(h *handoffRecord) { h.Version++ },
			func(h *handoffRecord) { h.StepSession = "another-worker" },
			func(h *handoffRecord) { h.Author.ID = "another-worker" },
		} {
			mutant := item
			change(&mutant)
			if matchesHandoffRecord(mutant, want, "plan") {
				t.Fatalf("the changed handoff matched: %+v", mutant)
			}
		}
		if !matchesHandoffRecord(item, want, "plan") {
			t.Fatal("the original handoff did not match")
		}
	})
	t.Run("reviewer principal", func(t *testing.T) {
		t.Parallel()
		request := handoffHTTPRequest{Status: http.StatusOK, CallerKind: "session", Caller: "reviewer", Credential: "broker-token:operator"}
		other := request
		other.Caller = "tester"
		if other.readAs("reviewer") || !request.readAs("reviewer") {
			t.Fatal("the same HTTP response under another authenticated caller matched")
		}
	})
}

func newHandoffRecordsLive(t *testing.T) *handoffRecordsLive {
	t.Helper()
	r := startOnDispatch(t, "scripts/e2e/handoff-records.sh", "HR", "Handoff records live proof")
	r.setUpDispatch()
	return r
}

func (r *handoffRecordsLive) bootHandoffWork() {
	t := r.t
	t.Helper()
	r.seed()
	r.dispatch.env = append(r.dispatch.env, "DISPATCH_GITHUB_API_BASE="+r.github,
		"DISPATCH_APP_CLIENT_ID=Iv1.scratch", "DISPATCH_APP_PEM_B64="+scratchAppKey(t))
	r.dispatch.natsURL = r.cfg.NatsURLs[0]
	if _, err := testnatsstream.Provision([]string{r.dispatch.natsURL}, testnatsstream.Settings{Environment: environLookup(r.dispatch.env)}); err != nil {
		t.Fatalf("provision the scratch Dispatch event stream: %v", err)
	}
	r.dispatch.acceptProofsAt(r.dispatch.base)
	r.cfg.ControllerWakeInterval = time.Second
	r.taskClient = typedPlanDispatchClient(t, r.cfg)
	r.dispatch.seedCheckPull(t.Context(), r.cfg.Project, r.a7, r.testPull)
	r.dispatch.approveTesterCheck(r.a7, handoffRecordsCheck)
	r.boot()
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
	r.dispatch.user(http.MethodPost, "/api/v2/projects", map[string]string{"key": r.cfg.Project, "name": name}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
	return r
}

func (r *handoffRecordsLive) boot() {
	r.t.Helper()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
	r.note("Dispatch %s with its own database, project %s with default repository %s; daemon at dispatch_url %s",
		r.dispatch.base, r.cfg.Project, liveRepo, r.cfg.DispatchURL)
}

func (r *handoffRecordsLive) setUpDispatch() {
	r.t.Helper()
	r.a6 = r.createIssue("A6: a 40 KB handoff round trip", "backlog", []string{})
	r.a3 = r.createIssue("A3: the planner's completion and its report", "in_progress", []string{})
	r.a7 = r.createIssue("A7: the tester's report reaches the reviewer", "in_progress", []string{})
	r.renew = r.createIssue("Rounds: the implementer's second round", "in_progress", []string{})
	r.a10 = r.createIssue("A10: Dispatch stops under a completion", "in_progress", []string{})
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

func (r *handoffRecordsLive) approveSourceSpec(issue, artifact string) handoffSpecReview {
	t := r.t
	t.Helper()
	if artifact == "" {
		t.Fatalf("Dispatch has no primary spec for %s", issue)
	}
	var review handoffSpecReview
	r.dispatch.user(http.MethodPost, "/api/v2/artifacts/"+artifact+"/reviews",
		map[string]any{"state": "approved", "version": 1}, http.StatusCreated, &review)
	if review.ID == "" || !review.matches(artifact, 1) {
		t.Fatalf("the review of %s's spec = %+v, want approval of %s at version 1", issue, review, artifact)
	}
	return review
}

type handoffSpecReview struct {
	ID         string `json:"id"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	State      string `json:"state"`
}

func (review handoffSpecReview) matches(artifact string, version int) bool {
	return artifact != "" && review.ArtifactID == artifact && review.Version == version && review.State == "approved"
}

func citesSourceSpec(basis dispatch.WorkflowApprovalBasis, spec dispatch.WorkflowApprovalInput) bool {
	return spec.ArtifactID != "" && basis.Required && basis.Approved == spec.Approved && slices.Contains(basis.Cited, spec)
}

func (r *handoffRecordsLive) seed() {
	t := r.t
	t.Helper()
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r.testPull = handoffRecordsPull{number: int(number) + 1, branch: claim.IssueBranch(r.a7),
		head: headCommit(r.a7, "test round"), base: headCommit(r.a7, "base tip")}
	r.roundsPull = handoffRecordsPull{number: r.testPull.number + 1, branch: claim.IssueBranch(r.renew),
		head: headCommit(r.renew, "round 1"), base: r.testPull.base}
	r.roundsObservation.Store(&r.roundsPull)
	r.github = handoffRecordsDaemonGitHub(t, "", 0, nil, r.testPull, r.roundsObservation.Load)
	r.seedLegacyWorker(r.a3, phase.Planning, claim.RolePlanner)
	r.seedLegacyWorker(r.a10, phase.Planning, claim.RolePlanner)
	r.seedLegacyWorker(r.a7, phase.Testing, claim.RoleTester)
	r.seedLegacyWorker(r.renew, phase.Implementing, claim.RoleImplementer)
}

func (d *handoffDispatch) seedCheckPull(ctx context.Context, project, issue string, pull handoffRecordsPull) {
	t := d.t
	t.Helper()
	db, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	if _, err := db.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		values ($1, $2, 3570) on conflict (project, repo) do nothing`, project, liveRepo); err != nil {
		t.Fatalf("record the scratch GitHub repository identity: %v", err)
	}
	tag, err := db.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
		 attribution_source, attribution_complete, event_at, checked_at, verified_head_repository,
		 verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id,
		 verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ($1, $2, $3, $4, 'main', $5, 'open', $6, $7, $8, 'title_body', true, now(), now(),
		 $1, $3, now(), 3570, $9, 3570, $9)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, event_at = excluded.event_at,
		 checked_at = excluded.checked_at, verified_repository_head_sha = excluded.verified_repository_head_sha,
		 verified_repository_event_at = excluded.verified_repository_event_at,
		 verified_repository_pull_repository_id = excluded.verified_repository_pull_repository_id,
		 verified_repository_pull_request_id = excluded.verified_repository_pull_request_id
		where pull_request_heads.issue_key = excluded.issue_key`, liveRepo, pull.number, pull.head, pull.branch, pull.base, issue,
		issue+" handoff fixture", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull.number), int64(pull.number))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the scratch GitHub pull request #%d at %s: %d rows, %v", pull.number, pull.head, tag.RowsAffected(), err)
	}
	if _, err := db.Exec(ctx, `select check_states_owe($1)`, issue); err != nil {
		t.Fatalf("queue the check projection of the scratch GitHub head: %v", err)
	}
}

func (d *handoffDispatch) seedTaskPullBinding(ctx context.Context, issue, task string, number int) {
	d.t.Helper()
	db, err := pgx.Connect(ctx, d.database)
	if err != nil {
		d.t.Fatal(err)
	}
	defer db.Close(ctx)
	tag, err := db.Exec(ctx, `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
		select repo, number, issue_key, $4, head_ref, pull_repository_id, pull_request_id
		from pull_request_heads where repo = $1 and number = $2 and issue_key = $3`,
		liveRepo, number, issue, task)
	if err != nil || tag.RowsAffected() != 1 {
		d.t.Fatalf("bind the scratch GitHub pull #%d to %s on %s: %d rows, %v", number, task, issue, tag.RowsAffected(), err)
	}
}

func (d *handoffDispatch) approveTesterCheck(issue, check string) {
	d.t.Helper()
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	d.user(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
		"name": "verification.md",
		"content": ":::check{#" + check + " when=\"before_merge\" surface=\"cli\" run=\"check implementation\"}\n" +
			"The implementation passes its independent check.\n:::\n",
	}, http.StatusCreated, &created)
	d.user(http.MethodPost, "/api/v2/artifacts/"+created.Artifact.ID+"/reviews",
		map[string]any{"state": "approved", "version": 1}, http.StatusCreated, nil)
}

func (r *handoffRecordsLive) seedLegacyWorker(issue string, at phase.Phase, role claim.Role) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	const entry = 1
	listed := r.dispatch.issue(issue)
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: issue, Project: r.cfg.Project,
			Title: listed.Title, Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: listed.Rank,
			LastDispatchSeq: listed.LastSeq,
		}, at); err != nil {
			return err
		}
		var pull handoffRecordsPull
		switch issue {
		case r.a7:
			pull = r.testPull
		case r.renew:
			pull = r.roundsPull
		}
		if pull.number > 0 {
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: issue, Repo: liveRepo, Number: pull.number,
				Branch: pull.branch, HeadSHA: pull.head, Failing: []string{},
			}); err != nil {
				return err
			}
		}
		if _, err := recordtest.SeedEntry(ctx, tx, r.records, issue, role, record.RunEntry{Entry: entry}, time.Time{}); err != nil {
			return err
		}
		return r.admit(ctx, tx, issue)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", issue, err)
	}
	token := r.token(issue, role)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, Generation: 1, State: supervise.StateLaunching,
		BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		GivenEntry: entry, ServedEntry: entry,
	}); err != nil {
		t.Fatalf("record the %s's unfinished launch on %s: %v", role, issue, err)
	}
	writePrompt(t, r.cfg, token)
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
	r.a6IDs = [2]string{two.id, one.id}
	r.note("handoff-write: %s", one.line)
	r.note("handoff-write: %s", two.line)
	for _, c := range []struct {
		write handoffWritten
		body  []byte
		args  []string
	}{
		{two, second, nil},
		{one, first, []string{"--version", "1"}},
	} {
		meta, body := r.read(session, r.a6, "implement", c.args...)
		if !cliHandoffMeta(meta, r.a6, "implement", c.write.id, c.write.version, session) || !bytes.Equal(body, c.body) {
			t.Fatalf("handoff-read gave %q with %d bytes (sha256 %s), want version %d (id %s) by %s and the %d bytes written (sha256 %s)",
				meta, len(body), digest(body), c.write.version, c.write.id, session, len(c.body), digest(c.body))
		}
		r.note("handoff-read version %d: %s", c.write.version, meta)
		r.note("   body %d bytes, sha256 %s, byte-identical to the file written", len(body), digest(body))
	}
	latest := r.dispatch.latest(r.a6, "implement")
	if latest.ID != two.id || latest.Version != two.version || latest.Author.ID != session || latest.Body != string(second) {
		t.Fatalf("the v2 latest handoff = version %d (id %s) by %s with %d bytes, want version %d (id %s) by %s and the body byte for byte",
			latest.Version, latest.ID, latest.Author.ID, len(latest.Body), two.version, two.id, session)
	}
	r.note("v2 latest read kept version %d (id %s) and the exact %d-byte body", latest.Version, latest.ID, len(latest.Body))
}

func (r *handoffRecordsLive) a6OverCap() {
	t := r.t
	const session = "ses_a6_writer"
	body := capBody(handoffBodyMax + 1)
	file := r.bodyFile("over-cap", body)
	mark := len(r.dispatch.output.String())
	out, code := r.cli(session, "handoff-write", "--issue", r.a6, "--phase", "implement", "--body-file", file)
	over := fmt.Sprintf("1 bytes over the %d-byte limit", handoffBodyMax)
	if code == 0 || !strings.Contains(out, "REQUEST_TOO_LARGE") || !strings.Contains(out, over) {
		t.Fatalf("handoff-write of %d bytes exited %d: %q, want a refusal naming REQUEST_TOO_LARGE and %q", len(body), code, out, over)
	}
	post := r.dispatch.awaitHandoffRequests(mark, http.MethodPost, "/api/v2/issues/"+r.a6+"/handoffs")
	if post[0].Status != http.StatusRequestEntityTooLarge || post[0].Code != "REQUEST_TOO_LARGE" || post[0].Caller != session {
		t.Fatalf("Dispatch logged the CLI write as %+v, want HTTP 413 REQUEST_TOO_LARGE for %s", post[0], session)
	}
	r.note("Dispatch logged the CLI POST for %s with status %d %s", r.a6, post[0].Status, post[0].Code)
	r.note("handoff-write of a %d-byte body exited %d: %s", len(body), code, strings.Join(strings.Fields(out), " "))
	status, answer := r.dispatch.agentPost("/api/v2/issues/"+r.a6+"/handoffs", map[string]any{
		"actor": map[string]string{"kind": "session", "id": session},
		"phase": "implement", "body": string(body),
	})
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &refusal); err != nil {
		t.Fatalf("decode Dispatch's answer %s: %v", answer, err)
	}
	if status != http.StatusRequestEntityTooLarge || refusal.Code != "REQUEST_TOO_LARGE" || !strings.Contains(refusal.Error, over) {
		t.Fatalf("Dispatch answered the raw %d-byte write %d %s, want 413 REQUEST_TOO_LARGE naming %q", len(body), status, answer, over)
	}
	r.note("POST /api/v2/issues/%s/handoffs with the same body, raw: %d %s: %s", r.a6, status, refusal.Code, refusal.Error)
	listed := r.dispatch.handoffs(r.a6)
	if len(listed) != 2 || listed[0].Version != 2 || listed[1].Version != 1 {
		t.Fatalf("after the refusals %s lists %+v, want versions 2 and 1 only", r.a6, listed)
	}
	matchesIDs := func(records []handoffRecord) bool {
		return [2]string{records[0].ID, records[1].ID} == r.a6IDs
	}
	for i := range listed {
		changed := slices.Clone(listed)
		changed[i].ID = uuid.NewString()
		if matchesIDs(changed) {
			t.Fatalf("the identity check accepted a different ID at version %d", changed[i].Version)
		}
	}
	r.note("control: substituting either ID while keeping versions 2 and 1 fails the identity check")
	if !matchesIDs(listed) {
		t.Fatalf("after the refusals %s lists IDs %q and %q, want the original IDs %q", r.a6, listed[0].ID, listed[1].ID, r.a6IDs)
	}
	r.note("GET /api/v2/issues/%s/handoffs kept version 2 (id %s) and version 1 (id %s)", r.a6, listed[0].ID, listed[1].ID)
}

func (r *handoffRecordsLive) a3Refused() {
	t := r.t
	planner := r.claimant(claim.RolePlanner, r.a3, "ses_a3_planner")
	status, failure := planner.complete(api.HandoffCompleteRequest{Summary: "planned"})
	if status != http.StatusConflict || failure.Code != "HANDOFF_NO_RUN" {
		t.Fatalf("the unimported planner's completion = %d %+v, want 409 HANDOFF_NO_RUN", status, failure)
	}
	r.holdNoPlannerReport(planner.issue, "")
	r.note("unimported planner %s: %d %s", planner.session, status, failure.Code)
	r.planned = r.importPlanner(planner)

	status, failure = planner.complete(api.HandoffCompleteRequest{Summary: "planned"})
	if status != http.StatusBadRequest || failure.Code != "HANDOFF_REPORT_REQUIRED" {
		t.Fatalf("the planner's completion with no report = %d %+v, want 400 HANDOFF_REPORT_REQUIRED", status, failure)
	}
	r.holdNoPlannerReport(planner.issue, r.planned.Attempt)
	r.note("imported planner %s, attempt %s: %d %s", planner.session, r.planned.Attempt, status, failure.Code)
}

func (r *handoffRecordsLive) a3Accepted() {
	t := r.t
	planner := r.claimants[r.token(r.a3, claim.RolePlanner)]
	facts := r.plannerFacts(r.a3, "the planner's report")
	r.stageImportedReport(planner, facts)
	receipt := r.awaitImportedReport(r.planned, facts, "plan", 1)
	spec := dispatch.WorkflowApprovalInput{ArtifactID: r.dispatch.issue(r.a3).PrimaryArtifactID, Name: "spec.md", Version: 1}
	testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		before := readTypedPlan(t, r.taskClient, r.a3)
		plan, found := taskAttemptOf(before, receipt.Run)
		work := typedPlanSlot(t, before, "work")
		if !found || !plan.PassStands || plan.Report == nil || !sameHandoffReceipt(*plan.Report, receipt) ||
			!citesSourceSpec(before.Approval, spec) ||
			work.Ready || work.LaunchReady || work.Attempt != "" || len(r.plannerSuccessors(r.a3)) != 0 {
			t.Fatalf("before approval of %+v, planner pass=%t, approval=%+v, work=%+v, want the passing plan with no work ready or started",
				spec, found && plan.PassStands, before.Approval, work)
		}
		return false
	})
	r.note("before approval of spec %s version %d, planner receipt %s stands and work has no attempt", spec.ArtifactID, spec.Version, receipt.ID)
	review := r.approveSourceSpec(r.a3, spec.ArtifactID)
	spec.Approved = true
	_, successor, _ := r.awaitNativeHandoff(r.a3, "work", claim.RoleImplementer, "implementer", "")
	r.assertWorkStartedAfterApproval(successor, review)
	after := readTypedPlan(t, r.taskClient, r.a3)
	plan, found := taskAttemptOf(after, receipt.Run)
	if !citesSourceSpec(after.Approval, spec) || !found || !plan.PassStands || plan.Report == nil ||
		!sameHandoffReceipt(*plan.Report, receipt) {
		t.Fatalf("after approval of %+v, approval=%+v, planner=%+v, want the original passing receipt %s and handoff %s",
			spec, after.Approval, plan, receipt.ID, receipt.HandoffID)
	}
	r.note("after approval of spec %s version %d, planner receipt %s and handoff %s still stand",
		spec.ArtifactID, spec.Version, receipt.ID, receipt.HandoffID)
	r.assertPlannerSuccessor(r.a3, successor.Attempt)
}

func (r *handoffRecordsLive) assertWorkStartedAfterApproval(work store.SavedTaskLaunch, review handoffSpecReview) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var approved, started time.Time
	err = db.QueryRow(ctx, `select review.recorded_at, attempt.started_at
		from artifact_reviews review cross join workflow_task_attempts attempt
		where review.id = $1::uuid and review.artifact_id = $2::uuid and review.version = $3
		  and review.state = 'approved'
		  and attempt.issue_key = $4 and attempt.id = $5::uuid and attempt.task_key = $6`,
		review.ID, review.ArtifactID, review.Version, work.Issue, work.Attempt, work.Task).
		Scan(&approved, &started)
	if err != nil || approved.IsZero() || !started.After(approved) {
		t.Fatalf("work attempt %s started at %s, primary spec approval %s was recorded at %s: %v",
			work.Attempt, started, review.ID, approved, err)
	}
	r.note("Dispatch recorded spec approval %s at %s before work attempt %s started at %s",
		review.ID, approved.UTC().Format(time.RFC3339Nano), work.Attempt, started.UTC().Format(time.RFC3339Nano))
}

func (r *handoffRecordsLive) a7ReportReachesTheReviewer() {
	t := r.t
	tester := r.claimant(claim.RoleTester, r.a7, "ses_a7_imported_tester")
	start := r.awaitClaimantLaunch(tester.token, tester.generation-1)
	workspace, err := rolestart.WorkspaceDir(start.Repository, start.Issue)
	if err != nil || start.Generation != tester.generation {
		t.Fatalf("read the original tester's workspace from launch %d: %s, %v", start.Generation, workspace, err)
	}
	head := r.testPull.head
	body := headBody(r.a7, "test", head)
	_, completion := r.completionReport(supervise.Claim{Token: tester.token, Issue: r.a7,
		Session: tester.session, Role: claim.RoleTester, ServingGeneration: 1}, phase.Testing, phase.Testing, body,
		"LEGION_WORKSPACE="+workspace)
	if completion.Commit == nil || *completion.Commit != head || completion.Report == nil || *completion.Report != string(body) {
		t.Fatalf("tester completion helper produced %+v, want the exact report naming %s", completion, head)
	}
	test := dispatch.WorkflowTask{ID: "test", Role: "tester", Agent: "tester", Type: "testing",
		Merges: new(false), Needs: []string{}, Repository: liveRepo, PullRequest: r.testPull.number}
	reviewTask := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Agent: "reviewer", Type: "review",
		Merges: new(false), Needs: []string{"test"}, Attests: []string{"test"}}
	launch := r.importHandoffWorker(tester, test, reviewTask)
	r.testerCheck(tester, head, "pass")
	testwait.Eventually(t, "the tester's recorded check to pass at the pull head", func() bool {
		return handoffCheckPasses(readTypedPlan(t, r.taskClient, r.a7), head)
	})
	r.awaitImportedHandoffPrompt(tester, launch)
	facts := report.Facts{Summary: "Every criterion holds.", Verdict: "pass", Commit: *completion.Commit, Body: *completion.Report}
	r.stageImportedReport(tester, facts)
	tester.endTurn()
	r.tested = r.awaitImportedReport(launch, facts, "test", 1)

	reviewer, review, prompt := r.awaitNativeHandoff(r.a7, "review", claim.RoleReviewer, "reviewer", "")
	args := r.assertNativeHandoffInput(review, prompt, r.tested, "test")
	credential := r.handoffReader(reviewer.session, reviewer.session)
	mark := len(r.dispatch.output.String())
	meta, read := r.readCLI(credential, args...)
	paths := []string{"/api/v2/issues/" + r.a7 + "/handoffs", "/api/v2/handoffs/" + r.tested.HandoffID}
	for _, request := range r.dispatch.awaitHandoffRequests(mark, http.MethodGet, paths...) {
		if !request.readAs(reviewer.session) {
			t.Fatalf("Dispatch logged the reviewer read as %+v, want HTTP 200 authenticated as %s", request, reviewer.session)
		}
	}
	if !cliHandoffMeta(meta, r.a7, "test", r.tested.HandoffID, r.tested.HandoffVersion, tester.session) || !bytes.Equal(read, body) {
		t.Fatalf("reviewer's handoff-read printed %q and %q, want tester %s's exact handoff %s and body",
			meta, read, tester.session, r.tested.HandoffID)
	}
	other := r.handoffReader(reviewer.session, tester.session)
	mark = len(r.dispatch.output.String())
	otherMeta, otherBody := r.readCLI(other, args...)
	if otherMeta != meta || !bytes.Equal(otherBody, read) {
		t.Fatal("changing the credential principal changed the report used by the caller control")
	}
	for _, request := range r.dispatch.awaitHandoffRequests(mark, http.MethodGet, paths...) {
		if !request.readAs(tester.session) || request.readAs(reviewer.session) {
			t.Fatalf("Dispatch logged the wrong-principal control as %+v, want %s despite CLI session %s", request, tester.session, reviewer.session)
		}
	}
	r.note("control: Dispatch identified %s when the same CLI session used the tester's credential", tester.session)
	r.note("reviewer %s received report %s and read its original handoff %s (tested revision %s)",
		reviewer.session, r.tested.ID, r.tested.HandoffID, head)
}

func (r *handoffRecordsLive) rounds() {
	t := r.t
	firstWorker := r.claimant(claim.RoleImplementer, r.renew, "ses_rounds_imported_implementer")
	r.approveSourceSpec(r.renew, r.dispatch.issue(r.renew).PrimaryArtifactID)
	r.dispatch.approveTesterCheck(r.renew, handoffRecordsCheck)
	pull := r.roundsPull
	firstHead := pull.head
	r.dispatch.seedCheckPull(t.Context(), r.cfg.Project, r.renew, pull)
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer", Agent: "implementer", Type: "implementation",
		Merges: new(false), Needs: []string{}, Repository: liveRepo, PullRequest: pull.number}
	check := dispatch.WorkflowTask{ID: "test", Role: "tester", Agent: "tester", Type: "testing",
		Merges: new(false), Needs: []string{"work"}, Attests: []string{"work"}}
	first := r.importHandoffWorker(firstWorker, work, check)
	r.dispatch.seedTaskPullBinding(t.Context(), r.renew, first.Task, pull.number)
	r.awaitImportedHandoffPrompt(firstWorker, first)
	facts := report.Facts{Summary: "Implemented round 1.", Commit: firstHead, Body: string(headBody(r.renew, "implement", firstHead))}
	r.stageImportedReport(firstWorker, facts)
	firstWorker.endTurn()
	one := r.awaitImportedReport(first, facts, "implement", 1)
	tester, test, prompt := r.awaitNativeHandoff(r.renew, "test", claim.RoleTester, "tester", "")
	r.assertNativeHandoffInput(test, prompt, one, "implement")
	r.testerCheck(tester, firstHead, "fail")
	failed := r.submitNativeHandoff(test, "test", 1, report.Facts{
		Summary: "Round 1 fails.", Verdict: "fail", Commit: firstHead, FailedTasks: []string{"work"},
		Body: string(r.smallBody(r.renew, "test", "round 1 fails")),
	})
	tester.endTurn()
	r.awaitTesterDecision(failed, "fail")

	secondWorker, second, prompt := r.awaitNativeHandoff(r.renew, "work", claim.RoleImplementer, string(firstWorker.token), first.Attempt)
	if !strings.Contains(prompt, failed.ID) || !strings.Contains(prompt, strings.TrimSpace(failed.Body)) {
		t.Fatalf("the second implementation did not receive the original failure %s: %q", failed.ID, prompt)
	}
	secondHead := headCommit(r.renew, "round 2")
	pull.head = secondHead
	r.roundsObservation.Store(new(pull))
	r.dispatch.seedCheckPull(t.Context(), r.cfg.Project, r.renew, pull)
	two := r.submitNativeHandoff(second, "implement", 2, report.Facts{
		Summary: "Implemented round 2.", Commit: secondHead, Body: string(headBody(r.renew, "implement", secondHead)),
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull.number, RepositoryID: 3570, PullID: int64(pull.number)},
	})
	secondWorker.endTurn()
	if one.ID == two.ID || one.HandoffID == two.HandoffID || one.Commit == two.Commit {
		t.Fatalf("the two rounds share a receipt, handoff, or revision: %+v and %+v", one, two)
	}
	nextTester, next, prompt := r.awaitNativeHandoff(r.renew, "test", claim.RoleTester, "tester", test.Attempt)
	r.assertNativeHandoffInput(next, prompt, two, "implement")
	r.assertHandoffDetail(one, "implement")
	r.assertHandoffDetail(two, "implement")
	if strings.Contains(prompt, strings.TrimSpace(one.Body)) {
		t.Fatalf("the second tester received the superseded result %s", one.ID)
	}
	r.testerCheck(nextTester, secondHead, "pass")
	passed := r.submitNativeHandoff(next, "test", 2, report.Facts{
		Summary: "Round 2 passes.", Commit: secondHead, Body: string(headBody(r.renew, "test", secondHead)),
	})
	nextTester.endTurn()
	r.awaitTesterDecision(passed, "pass")
}

func (r *handoffRecordsLive) awaitTesterDecision(receipt report.Receipt, want string) {
	t := r.t
	t.Helper()
	var a dispatch.WorkflowAttempt
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		view := readTypedPlan(t, r.taskClient, receipt.Issue)
		a, _ = taskAttemptOf(view, receipt.Run)
		if a.Decision != want || a.TestedCommit != receipt.Commit || a.CheckSerial == 0 {
			return false
		}
		if want == "fail" {
			return slices.Contains(a.ChecksNotPassed, handoffRecordsCheck)
		}
		return a.PassStands && handoffCheckPasses(view, receipt.Commit)
	}) {
		t.Fatalf("test report %s at %s: decision %q from checks at %s with serial %d, want %s",
			receipt.ID, receipt.Commit, a.Decision, a.TestedCommit, a.CheckSerial, want)
	}
	r.note("Dispatch decided %s for test report %s from the checks at %s", want, receipt.ID, receipt.Commit)
}

func handoffCheckPasses(view dispatch.WorkflowSnapshot, head string) bool {
	return slices.ContainsFunc(view.Checks, func(set dispatch.WorkflowCheckSet) bool {
		return set.Repository == liveRepo && set.Head == head && set.Serial > 0 && set.Current &&
			slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
				return check.ID == handoffRecordsCheck && check.State == "yes" && check.Cursor > 0
			})
	})
}

func (r *handoffRecordsLive) testerCheck(tester *handoffClaimant, head, verdict string) {
	r.t.Helper()
	shell := cliShell{t: r.t, dir: r.cliHome, session: tester.session, base: r.dispatch.base, token: r.dispatch.token}
	shell.recordTesterCheck(r.root, tester.issue, handoffRecordsCheck, head, verdict)
}

func (r *handoffRecordsLive) awaitImportedHandoffPrompt(worker *handoffClaimant, launch store.SavedTaskLaunch) {
	t := r.t
	t.Helper()
	testwait.WithinPolling(t, 2*time.Minute, testwait.Poll, "the original imported "+launch.Task+" prompt", func() bool {
		select {
		case prompt := <-worker.prompts:
			if prompt.TaskLaunch == nil {
				worker.endTurn()
				return false
			}
			if *prompt.TaskLaunch != launch.TaskLaunch {
				t.Fatalf("session %s received launch %+v, want the original imported launch %+v",
					worker.session, prompt.TaskLaunch, launch.TaskLaunch)
			}
			r.note("session %s received the original imported prompt for attempt %s launch %d",
				worker.session, launch.Attempt, launch.Launch)
			return true
		default:
			return false
		}
	})
}

func (r *handoffRecordsLive) awaitNativeHandoff(issue, task string, role claim.Role, agent, previous string) (*handoffClaimant, store.SavedTaskLaunch, string) {
	t := r.t
	t.Helper()
	var worker *handoffClaimant
	var saved store.SavedTaskLaunch
	var text string
	testwait.WithinPolling(t, 2*time.Minute, testwait.Poll, "the native "+task+" prompt for "+issue, func() bool {
		for _, call := range r.rt.Calls() {
			spawn := call.Spec
			if (call.Method != "Spawn" && call.Method != "Resume") || spawn.Issue != issue || spawn.Role != role {
				continue
			}
			c := r.claimants[spawn.Claim]
			if c != nil && c.generation > spawn.Generation {
				continue
			}
			if c == nil || c.generation < spawn.Generation {
				if c != nil && r.built.connected(c.token) {
					c.letGo()
					continue
				}
				c = r.registerClaimant(spawn, "ses_handoff_"+uuid.NewString())
			}
			select {
			case prompt := <-c.prompts:
				start := prompt.TaskLaunch
				if start == nil {
					c.endTurn()
					continue
				}
				if start.Issue != issue || start.Attempt == previous {
					t.Fatalf("worker %s received the wrong launch for the next %s task: %+v", c.session, task, start)
				}
				binding, err := composedReportBinding(prompt.Message, composedWorkerStart{
					Issue: issue, Attempt: start.Attempt, Launch: start.Launch,
				})
				if err != nil {
					t.Fatal(err)
				}
				view := readTypedPlan(t, r.taskClient, issue)
				a, found := taskAttemptOf(view, start.Attempt)
				if !found || !a.Current || a.TaskKey != start.Task || a.Definition.ID != task ||
					a.Definition.Role != string(role) || a.Previous != previous ||
					!slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
						return l.Number == start.Launch && l.Session == c.session && l.Agent == agent &&
							!l.Retired && l.BindingID == "" && l.ReportWriteRoute == report.DurableWriteRoute
					}) {
					t.Fatalf("Dispatch has no current %s attempt for prompt %+v with agent %s after %q: %+v", task, start, agent, previous, a)
				}
				saved, found, err = r.st.LatestTaskLaunch(t.Context(), issue, a.TaskKey, a.ID)
				if err != nil || !found || saved.Claim != c.token || saved.Session != c.session || saved.Launch != start.Launch ||
					saved.BindingID != binding || saved.ProcessGeneration != c.generation || saved.ProcessLocator == nil {
					t.Fatalf("the %s prompt did not join the saved launch: %+v, %v", task, saved, err)
				}
				worker, text = c, prompt.Message
				return true
			default:
			}
		}
		return false
	})
	return worker, saved, text
}

func (r *handoffRecordsLive) submitNativeHandoff(launch store.SavedTaskLaunch, word string, version int, facts report.Facts) report.Receipt {
	t := r.t
	t.Helper()
	got, err := r.taskClient.SubmitRunReport(t.Context(), launch.Issue, launch.Attempt, report.Submission{
		Launch: launch.Launch, BindingID: launch.BindingID, Session: launch.Session, Facts: facts,
	})
	if err != nil || !got.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, launch.Session) || !got.Facts.SameAs(facts) {
		t.Fatalf("report on the actual %s launch = %+v, %v, want original launch %+v and facts %+v", word, got, err, launch, facts)
	}
	r.assertReportHandoff(got, word, version)
	return got
}

func (r *handoffRecordsLive) assertNativeHandoffInput(launch store.SavedTaskLaunch, prompt string, receipt report.Receipt, word string) []string {
	t := r.t
	t.Helper()
	view := readTypedPlan(t, r.taskClient, launch.Issue)
	a, found := taskAttemptOf(view, launch.Attempt)
	source, hasSource := taskAttemptOf(view, receipt.Run)
	ref := fmt.Sprintf("Input report %s (attempt %s, launch %d).", receipt.ID, receipt.Run, receipt.Launch)
	if !found || !slices.Contains(a.Inputs, dispatch.WorkflowInput{Attempt: receipt.Run, Attests: true}) ||
		!hasSource || source.Report == nil || !sameHandoffReceipt(*source.Report, receipt) ||
		!slices.ContainsFunc(source.Launches, func(l dispatch.WorkflowLaunch) bool {
			return l.Number == receipt.Launch && l.Session == receipt.Session
		}) || !strings.Contains(prompt, ref) || !strings.Contains(prompt, receipt.Commit) ||
		!strings.Contains(prompt, receipt.Body) {
		t.Fatalf("attempt %s consumed inputs %+v with prompt %q, want receipt %s at %s with the original body",
			launch.Attempt, a.Inputs, prompt, receipt.ID, receipt.Commit)
	}
	identity := fmt.Sprintf("Handoff %s from session %s. Read it with `", receipt.HandoffID, receipt.Session)
	_, commandTail, found := strings.Cut(prompt, identity)
	command, _, closed := strings.Cut(commandTail, "`")
	args := strings.Fields(command)
	want := []string{"dispatch", "handoff-read", "--issue", receipt.Issue, "--phase", word,
		"--version", strconv.Itoa(receipt.HandoffVersion)}
	if !found || !closed || !slices.Equal(args, want) {
		t.Fatalf("attempt %s has handoff command %q in %q, want %q for %s", launch.Attempt, command, prompt, want, receipt.Session)
	}
	return args[1:]
}

func (r *handoffRecordsLive) completionHead() {
	t := r.t
	kept, err := r.taskClient.RunReportReceipt(t.Context(), r.a7, r.tested.Run, r.tested.ID)
	if err != nil || kept.Commit != r.testPull.head || !sameHandoffReceipt(kept, r.tested) {
		t.Fatalf("the tester's actual completion receipt = %+v, %v, want the original launch at %s", kept, err, r.testPull.head)
	}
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
		line, report := r.completionReport(c, phase.Done, each.phase, body)
		r.note("the completion findHandoffReport builds as the %s of %s completing %s from a report naming head %s: %s", each.role, r.headNamed, each.phase, head, line)
		if report.Commit == nil || *report.Commit != head || report.Report == nil || *report.Report != string(body) {
			t.Fatalf("the %s's completion of %s is %s, want its commit to be the head its %s report names, %s, beside the report itself", each.role, r.headNamed, line, each.word, head)
		}
	}
	for _, each := range roles {
		c := none[each.role]
		body := r.smallBody(r.headNone, each.word, "a report naming no head")
		line, report := r.completionReport(c, phase.Done, each.phase, body)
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
				Generation: 1, State: supervise.StateQueued, Session: session, SessionFile: handoffSessionFile(session),
				ServingGeneration: run.Ref.Generation(), GivenEntry: run.Entry.Entry, ServedEntry: run.Entry.Entry,
				PluginContract: api.DaemonAPIVersion(),
			}
			claims[role] = c
			r.note("%s's retained %s claim %s owns task %s, %s place %d run %d, entry %d",
				key, role, c.Token, run.Ref.Task(), run.Ref.Kind(), run.Ref.Position(), run.Ref.Starts(), run.Entry.Entry)
		}
		return nil
	}); err != nil {
		r.t.Fatalf("seed the completed runs of %s: %v", key, err)
	}
	for role, c := range claims {
		if _, err := r.st.PutClaim(ctx, c); err != nil {
			r.t.Fatalf("write %s's retained %s claim: %v", key, role, err)
		}
	}
	return claims
}

func (r *handoffRecordsLive) a10Down() {
	t := r.t
	planner := r.claimant(claim.RolePlanner, r.a10, "ses_a10_planner")
	r.interrupted = r.importPlanner(planner)
	r.interruptedFacts = r.plannerFacts(r.a10, "written once Dispatch answers")
	r.approveSourceSpec(r.a10, r.dispatch.issue(r.a10).PrimaryArtifactID)
	r.assertNoPlannerReport(r.a10, r.interrupted.Attempt)
	if !r.dispatch.stop() {
		t.Fatal("scratch Dispatch did not stop")
	}
	if response, err := r.dispatch.client.Get(r.dispatch.base + "/api/v2/openapi"); err == nil {
		response.Body.Close()
		t.Fatalf("the stopped scratch Dispatch still answered HTTP %d", response.StatusCode)
	}
	r.stageImportedReport(planner, r.interruptedFacts)
	testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		pending := r.pendingPlannerReports(r.a10)
		if len(pending) != 1 || pending[0].Attempt != r.interrupted.Attempt ||
			pending[0].Launch != r.interrupted.Launch || pending[0].Session != r.interrupted.Session ||
			!pending[0].Facts.SameAs(r.interruptedFacts) {
			t.Fatalf("with Dispatch stopped, pending reports are %+v, want only the original completion of %+v", pending, r.interrupted)
		}
		if r.issue(r.a10).Phase != phase.Planning || len(r.plannerSuccessors(r.a10)) != 0 {
			t.Fatal("the stopped Dispatch allowed the planner's successor to start")
		}
		return false
	})
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("read the still-running Dispatch store: %v", err)
	}
	defer db.Close(t.Context())
	var reports, handoffs int
	if err := db.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_reports where issue_key = $1),
		(select count(*) from handoffs where issue_key = $1)`, r.a10).
		Scan(&reports, &handoffs); err != nil || reports != 0 || handoffs != 0 {
		t.Fatalf("the stopped Dispatch store holds %d reports and %d handoffs for %s: %v", reports, handoffs, r.a10, err)
	}
	r.note("the original completion of attempt %s launch %d remains staged without a Dispatch receipt", r.interrupted.Attempt, r.interrupted.Launch)
}

func (r *handoffRecordsLive) a10Restarted() {
	r.dispatch.start()
	r.recovered = r.awaitImportedReport(r.interrupted, r.interruptedFacts, "plan", 1)
	r.assertOnlyRecoveredReport()
	_, successor, _ := r.awaitNativeHandoff(r.a10, "work", claim.RoleImplementer, "implementer", "")
	r.recoveredWork = successor.Attempt
	r.assertPlannerSuccessor(r.a10, r.recoveredWork)
}

func (r *handoffRecordsLive) retryChanged() {
	t := r.t
	launch := r.interrupted
	planner := r.claimants[r.token(r.a10, claim.RolePlanner)]
	if planner == nil || planner.session != launch.Session {
		t.Fatalf("retry requires the original planner session %s", launch.Session)
	}
	changed := r.interruptedFacts
	changed.Body = string(r.smallBody(r.a10, "plan", "the same completion with another report"))
	status, failure := planner.completeReport(r.interruptedFacts)
	if status != http.StatusOK {
		t.Fatalf("the original planner's unchanged completion retry = %d %+v, want 200", status, failure)
	}
	r.assertRecoveredReport()
	r.note("planner %s retried the original completion through the daemon: %d", planner.session, status)
	status, failure = planner.completeReport(changed)
	if status != http.StatusConflict || failure.Code != "HANDOFF_RETRY_CHANGED" {
		t.Fatalf("the original planner's changed completion retry = %d %+v, want 409 HANDOFF_RETRY_CHANGED", status, failure)
	}
	r.assertRecoveredReport()
	r.note("planner %s retried with a changed report through the daemon: %d %s", planner.session, status, failure.Code)

	write := report.Submission{Launch: launch.Launch, BindingID: launch.BindingID, Session: launch.Session, Facts: r.interruptedFacts}
	got, err := r.taskClient.SubmitRunReport(t.Context(), r.a10, launch.Attempt, write)
	if err != nil || !sameAcceptedHandoff(got, r.recovered) {
		t.Fatalf("replay of the original report = %+v, %v, want original reply %+v", got, err, r.recovered)
	}
	r.assertRecoveredReport()
	r.note("unchanged replay returned %s receipt %s for handoff %s version %d",
		got.Status, got.ID, got.HandoffID, got.HandoffVersion)
	write.Facts = changed
	_, err = r.taskClient.SubmitRunReport(t.Context(), r.a10, launch.Attempt, write)
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("changed facts for the original launch = %v, want 409 RUN_REPORT_CONFLICT", err)
	}
	r.assertRecoveredReport()
	r.note("changed replay returned %d %s and kept the original receipt %s", refusal.Status, refusal.Code, r.recovered.ID)
	testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		r.assertPlannerSuccessor(r.a10, r.recoveredWork)
		return false
	})
}

func (r *handoffRecordsLive) assertRecoveredReport() {
	r.t.Helper()
	kept := r.awaitImportedReport(r.interrupted, r.interruptedFacts, "plan", 1)
	if !sameAcceptedHandoff(kept, r.recovered) {
		r.t.Fatalf("after replay, the durable and projected report is %+v, want the original %+v", kept, r.recovered)
	}
	r.assertHandoffDetail(kept, "plan")
	r.assertOnlyRecoveredReport()
	r.assertPlannerSuccessor(r.a10, r.recoveredWork)
}

func (r *handoffRecordsLive) assertOnlyRecoveredReport() {
	t := r.t
	t.Helper()
	handoffs := r.dispatch.handoffs(r.a10)
	if len(handoffs) != 1 || !matchesHandoffRecord(handoffs[0], r.recovered, "plan") {
		t.Fatalf("%s lists handoffs %+v, want only the original planner handoff %s", r.a10, handoffs, r.recovered.HandoffID)
	}

	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	var ids []string
	err = db.QueryRow(t.Context(), `select coalesce(array_agg(id::text), '{}') from workflow_run_reports
		where issue_key = $1`, r.a10).Scan(&ids)
	if err != nil || !slices.Equal(ids, []string{r.recovered.ID}) {
		t.Fatalf("%s has report IDs %v, %v, want only %s", r.a10, ids, err, r.recovered.ID)
	}
	var raw []byte
	err = db.QueryRow(t.Context(), `select original_reply from workflow_run_report_acceptances
		where receipt_id = $1::uuid and convert_from(original_reply, 'UTF8')::jsonb->>'status' = 'accepted'`, r.recovered.ID).Scan(&raw)
	var original report.Receipt
	if err != nil {
		t.Fatalf("read the original accepted reply for %s: %v", r.recovered.ID, err)
	}
	if err := json.Unmarshal(raw, &original); err != nil || !sameAcceptedHandoff(r.recovered, original) {
		t.Fatalf("the retained original reply = %+v, %v, want the exact durable reply %+v", original, err, r.recovered)
	}
}

func sameHandoffReceipt(got, want report.Receipt) bool {
	return got.ID == want.ID && got.HandoffID != "" && got.HandoffID == want.HandoffID &&
		got.HandoffVersion > 0 && got.HandoffVersion == want.HandoffVersion &&
		got.ForLaunch(want.Issue, want.Run, want.Launch, want.Session) && got.Facts.SameAs(want.Facts)
}

func sameAcceptedHandoff(got, want report.Receipt) bool {
	return sameHandoffReceipt(got, want) && got.Status == want.Status && got.Reason == want.Reason
}

func (r *handoffRecordsLive) importPlanner(c *handoffClaimant) store.SavedTaskLaunch {
	plan := dispatch.WorkflowTask{ID: "plan", Role: "planner", Agent: "planner", Type: "planning",
		Merges: new(false), Needs: []string{}}
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer", Agent: "implementer", Type: "implementation",
		Merges: new(false), Needs: []string{"plan"}}
	return r.importHandoffWorker(c, plan, work)
}

func (r *handoffRecordsLive) importHandoffWorker(c *handoffClaimant, current, next dispatch.WorkflowTask) store.SavedTaskLaunch {
	t := r.t
	t.Helper()
	ctx := t.Context()
	rows, err := r.st.Pool().Query(ctx, `select to_jsonb(run.*), to_jsonb(plan_row.*),
		jsonb_build_object('token', worker.token, 'session', worker.session, 'generation', worker.generation,
			'role', worker.role, 'state', worker.state, 'locator', worker.locator,
			'serving_generation', worker.serving_generation, 'served_entry', worker.served_entry,
			'ended_at', worker.process_ended_at, 'ended_generation', worker.process_ended_generation)
		from retained_runs run
		join retained_tasks plan_row on plan_row.issue = run.issue and plan_row.generation = run.generation and plan_row.task = run.task
		join claims worker on worker.issue = run.issue and worker.token = run.claim
		where run.issue = $1 and run.claim = $2 and run.role = $3 and run.kind = 'step' and run.run = 'open'
		  and worker.session = $4 and worker.generation = $5`, c.issue, c.token, current.Role, c.session, c.generation)
	if err != nil {
		t.Fatalf("read the original retained run of %s: %v", c.session, err)
	}
	var run store.LegacyTaskRun
	var task store.LegacyTaskState
	var worker store.LegacyTaskClaim
	_, err = pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (struct{}, error) {
		return struct{}{}, row.Scan(&run, &task, &worker)
	})
	if err != nil || !run.Counted() || run.Entry <= 0 || run.Place <= 0 || task.Position != run.Place ||
		worker.ServingGeneration != run.Generation || worker.ServedEntry != run.Entry || worker.Locator == nil {
		t.Fatalf("read the original retained run of %s: run %+v, task %+v, worker %+v, error %v",
			c.session, run, task, worker, err)
	}
	var process runtime.Locator
	if err := json.Unmarshal(*worker.Locator, &process); err != nil {
		t.Fatalf("decode the retained process locator of %s: %v", c.session, err)
	}
	source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{
		Runs:   []store.LegacyTaskRun{run},
		Claims: []store.LegacyTaskClaim{worker},
		Tasks:  []store.LegacyTaskState{task},
	}}
	source.Issue.Repo, source.Issue.GitHubRepo = liveRepo, liveRepo
	captured, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	current.BlockID, next.BlockID = task.BlockID, task.BlockID
	tasks, err := json.Marshal([]legacyTaskDefinition{
		{WorkflowTask: current, Generation: run.Generation, LegacyTask: run.Task, Place: run.Place, Kind: run.Kind},
		{WorkflowTask: next, Generation: run.Generation, LegacyTask: run.Task, Place: run.Place + 1, Kind: run.Kind},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := r.st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, $2, $3::uuid, $4, $5::jsonb, $6::jsonb)`, c.issue, r.cfg.Project, id, run.Generation, tasks, captured); err != nil {
		t.Fatalf("keep the captured legacy %s of %s: %v", current.Role, c.issue, err)
	}
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	var stage store.TaskWorkflowImportStage
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, time.Second), testwait.Poll,
		"the daemon to authenticate and complete the captured import of "+c.issue, func() bool {
			var err error
			stage, err = store.ReadTaskWorkflowImport(ctx, r.st.Pool(), c.issue)
			if err != nil {
				t.Fatal(err)
			}
			return stage.Imported
		})
	if stage.ID != id || stage.Generation != run.Generation {
		t.Fatalf("completed import %+v, want the %s capture %s generation %d", stage, current.Role, id, run.Generation)
	}
	view := readTypedPlan(t, r.taskClient, c.issue)
	attempt, found := taskAttemptOf(view, run.ID(c.issue))
	if !found || !attempt.Current || attempt.Definition.ID != current.ID || attempt.Definition.Role != run.Role || attempt.Report != nil ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Session != c.session ||
		attempt.Launches[0].Number != c.generation || attempt.Launches[0].Agent != string(c.token) || attempt.Launches[0].Retired {
		t.Fatalf("Dispatch holds %+v, want the original imported attempt %s of %s generation %d session %s",
			attempt, run.ID(c.issue), c.token, c.generation, c.session)
	}
	saved, found, err := r.st.LatestTaskLaunch(ctx, c.issue, attempt.TaskKey, attempt.ID)
	if err != nil || !found || saved.ProcessGeneration != c.generation || saved.Launch != c.generation ||
		saved.Claim != c.token || saved.Session != c.session || saved.BindingID == "" ||
		!reflect.DeepEqual(saved.ProcessLocator, &process) || saved.EndedAt != nil {
		t.Fatalf("the daemon holds launch %+v, %v, want the imported attempt's original claim and session", saved, err)
	}
	r.note("imported %s kept task %s place %d run %d entry %d, attempt %s, launch %d, process generation %d and session %s",
		run.Role, run.Task, run.Place, run.Starts, run.Entry, saved.Attempt, saved.Launch, saved.ProcessGeneration, saved.Session)
	return saved
}

func (r *handoffRecordsLive) pendingPlannerReports(issue string) []store.StagedTaskWorkflowReport {
	r.t.Helper()
	pending, err := store.ReadTaskWorkflowReports(r.t.Context(), r.st.Pool(), issue)
	if err != nil {
		r.t.Fatalf("read pending reports of %s: %v", issue, err)
	}
	return pending
}

func (r *handoffRecordsLive) assertNoPlannerReport(issue, attempt string) {
	t := r.t
	t.Helper()
	if pending := r.pendingPlannerReports(issue); len(pending) != 0 {
		t.Fatalf("%s staged a refused completion: %+v", issue, pending)
	}
	if got := r.dispatch.handoffs(issue); len(got) != 0 {
		t.Fatalf("%s recorded a refused completion: %+v", issue, got)
	}
	if got := r.issue(issue).Phase; got != phase.Planning {
		t.Fatalf("%s stood in %s after refusing completion, want planning", issue, got)
	}
	if attempt != "" {
		view := readTypedPlan(t, r.taskClient, issue)
		a, found := taskAttemptOf(view, attempt)
		next := typedPlanSlot(t, view, "work")
		if !found || !a.Current || a.Report != nil || next.Ready || next.LaunchReady || next.Attempt != "" {
			t.Fatalf("a refusal changed the planner or released its successor: %+v, %+v", a, next)
		}
	}
	if got := r.plannerSuccessors(issue); len(got) != 0 {
		t.Fatalf("%s launched a successor before recording the plan: %+v", issue, got)
	}
}

func (r *handoffRecordsLive) holdNoPlannerReport(issue, attempt string) {
	r.t.Helper()
	testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		r.assertNoPlannerReport(issue, attempt)
		return false
	})
}

func (r *handoffRecordsLive) plannerFacts(issue, summary string) report.Facts {
	return report.Facts{Summary: summary, Body: string(r.smallBody(issue, "plan", summary))}
}

func (r *handoffRecordsLive) stageImportedReport(c *handoffClaimant, facts report.Facts) {
	r.t.Helper()
	status, failure := c.completeReport(facts)
	if status != http.StatusOK {
		r.t.Fatalf("stage the completion of %s = %d %+v, want 200", c.session, status, failure)
	}
}

func (r *handoffRecordsLive) awaitImportedReport(launch store.SavedTaskLaunch, facts report.Facts, word string, version int) report.Receipt {
	t := r.t
	t.Helper()
	var receipt report.Receipt
	testwait.Eventually(t, "the imported completion of "+launch.Issue+" to settle", func() bool {
		view := readTypedPlan(t, r.taskClient, launch.Issue)
		a, found := taskAttemptOf(view, launch.Attempt)
		if !found || a.Report == nil || len(r.pendingPlannerReports(launch.Issue)) != 0 {
			return false
		}
		receipt = *a.Report
		return true
	})
	if !receipt.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, launch.Session) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("Dispatch receipt %+v does not hold the original imported launch %+v and facts %+v", receipt, launch, facts)
	}
	var durable report.Receipt
	var storedSession string
	var storedFacts report.Facts
	err := r.st.Pool().QueryRow(t.Context(), `select session, facts, receipt from task_workflow_import_reports
		where issue = $1 and attempt = $2::uuid and launch = $3`, launch.Issue, launch.Attempt, launch.Launch).
		Scan(&storedSession, &storedFacts, &durable)
	if err != nil || storedSession != launch.Session || !storedFacts.SameAs(facts) || !sameHandoffReceipt(durable, receipt) {
		t.Fatalf("the daemon kept %s's facts %+v and receipt %+v, %v, want launch %+v and receipt %+v",
			storedSession, storedFacts, durable, err, launch, receipt)
	}
	kept, err := r.taskClient.RunReportReceipt(t.Context(), launch.Issue, launch.Attempt, durable.ID)
	if err != nil || !sameHandoffReceipt(kept, durable) {
		t.Fatalf("the stored Dispatch receipt = %+v, %v, want the receipt of the original launch %+v", kept, err, durable)
	}
	r.assertReportHandoff(durable, word, version)
	return durable
}

func (r *handoffRecordsLive) plannerSuccessors(issue string) []fake.Call {
	var successors []fake.Call
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer {
			successors = append(successors, call)
		}
	}
	return successors
}

func (r *handoffRecordsLive) assertPlannerSuccessor(issue, want string) {
	t := r.t
	t.Helper()
	view := readTypedPlan(t, r.taskClient, issue)
	count := 0
	for _, a := range view.Attempts {
		if a.Definition.ID == "work" {
			count++
		}
	}
	starts := len(r.plannerSuccessors(issue))
	if want == "" || count != 1 || typedPlanSlot(t, view, "work").Attempt != want || starts != 1 {
		t.Fatalf("%s has %d work attempts and %d implementation starts, want only %s: %+v", issue, count, starts, want, view.Attempts)
	}
	r.note("Dispatch and the runtime kept one work successor %s for %s", want, issue)
}

func (r *handoffRecordsLive) assertReportHandoff(receipt report.Receipt, word string, version int) {
	r.t.Helper()
	key, session := receipt.Issue, receipt.Session
	latest := r.dispatch.latest(key, word)
	of := 0
	var listed handoffRecord
	for _, h := range r.dispatch.handoffs(key) {
		if h.Phase == word {
			of++
			if h.Version == version {
				listed = h
			}
		}
	}
	if of != version || latest.Version != version || !matchesHandoffRecord(latest, receipt, word) ||
		!matchesHandoffRecord(listed, receipt, word) || latest.Body != receipt.Body {
		r.t.Fatalf("Dispatch holds %d %s records of %s, latest %+v, listed %+v; want version %d from worker %s and receipt %s",
			of, word, key, latest, listed, version, session, receipt.ID)
	}
	r.note("Dispatch kept receipt %s for launch %d of %s, handoff %s version %d, worker %s, body SHA-256 prefix %s",
		receipt.ID, receipt.Launch, receipt.Run, latest.ID, version, session, digest([]byte(latest.Body)))
}

func (r *handoffRecordsLive) assertHandoffDetail(receipt report.Receipt, word string) {
	r.t.Helper()
	var got handoffRecord
	r.dispatch.agentGet("/api/v2/handoffs/"+receipt.HandoffID, &got)
	if !matchesHandoffRecord(got, receipt, word) || got.Body != receipt.Body {
		r.t.Fatalf("Dispatch handoff detail %+v does not hold the report %+v", got, receipt)
	}
}

func matchesHandoffRecord(got handoffRecord, receipt report.Receipt, phase string) bool {
	return got.ID != "" && got.ID == receipt.HandoffID && got.Version == receipt.HandoffVersion &&
		got.IssueKey == receipt.Issue && got.Phase == phase && got.StepSession == receipt.Session &&
		got.Author.Kind == "session" && got.Author.ID == receipt.Session && got.Author.Act != nil &&
		got.Author.Act.Session == dispatch.DaemonSession(receipt.Issue) && got.Author.Act.SessionProven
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
	args := append([]string{"handoff-read", "--issue", issue, "--phase", word}, extra...)
	return r.readCLI(cliShell{t: r.t, dir: r.cliHome, session: session, base: r.dispatch.base, token: r.dispatch.token}, args...)
}

func (r *handoffRecordsLive) readCLI(shell cliShell, args ...string) (string, []byte) {
	r.t.Helper()
	out, code := shell.bun(nil, dispatchCLI(r.root), args...)
	meta, body, found := bytes.Cut(out.stdout, []byte("\n"))
	if code != 0 || !found {
		r.t.Fatalf("handoff-read exited %d: %s%s", code, out.stdout, out.stderr)
	}
	return string(meta), body
}

func cliHandoffMeta(meta, issue, word, id string, version int, author string) bool {
	prefix := fmt.Sprintf("%s %s handoff, version %d (id %s), written by session %s", issue, word, version, id, author)
	return id != "" && (strings.HasPrefix(meta, prefix+" at ") || strings.HasPrefix(meta, prefix+" for session "))
}

func (r *handoffRecordsLive) handoffReader(session, principal string) cliShell {
	t := r.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tokenFile, keyFile := filepath.Join(dir, "token"), filepath.Join(dir, "key.pem")
	token := sharedScratchBroker().mint(principal, r.cfg.Project, false, keyThumbprint(t, key))
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return cliShell{t: t, dir: dir, session: session, base: r.dispatch.base,
		env: []string{"DISPATCH_BROKER_TOKEN_FILE=" + tokenFile, "DISPATCH_BROKER_DPOP_KEY_FILE=" + keyFile}}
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
	env                       []string
	bound                     context.Context
	cut                       func(why string)
}

func (s cliShell) bun(extra []string, program string, args ...string) (cliOutput, int) {
	s.t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		s.t.Fatalf("the shell runs %s under bun: %v", program, err)
	}
	return s.run(extra, bun, append([]string{program}, args...)...)
}

func (s cliShell) recordTesterCheck(root, issue, check, head, verdict string) {
	s.t.Helper()
	out, code := s.bun(nil, dispatchCLI(root), "result", "--issue", issue, "--check", check,
		"--verdict", verdict, "--commit", head, "--surface", "cli", "--run", "check implementation",
		"--observed", "The implementation check returned "+verdict+".",
		"--negative-control", "The implementation with the original defect fails the check.")
	if code != 0 {
		s.t.Fatalf("record %s for %s's check %s at %s from %s: exit %d: %s%s",
			verdict, issue, check, head, s.session, code, out.stdout, out.stderr)
	}
}

func (s cliShell) run(extra []string, name string, args ...string) (cliOutput, int) {
	s.t.Helper()
	home := filepath.Join(s.dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		s.t.Fatal(err)
	}
	bound := s.bound
	if bound == nil {
		bound = testwait.Context(s.t)
	}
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
	}
	if s.token != "" {
		command.Env = append(command.Env, "DISPATCH_TOKEN="+s.token)
	}
	command.Env = append(command.Env, s.env...)
	command.Env = append(command.Env, extra...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if bound.Err() != nil {
		why := fmt.Sprintf("run %s %s: gave up waiting for it to exit when its bound ended: %v", name, strings.Join(args, " "), err)
		if s.cut != nil {
			s.cut(why)
		}
		s.t.Fatal(why)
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

func (r *handoffRecordsLive) completionReport(c supervise.Claim, standing, want phase.Phase, given []byte, extra ...string) (string, completionHeadReport) {
	r.t.Helper()
	path := "/legion/v1/issues/" + c.Issue + "/record?claim=" + string(c.Token)
	status, body := r.d.request(http.MethodGet, path, nil, true)
	var current api.Issue
	if err := json.Unmarshal(body, &current); err != nil || status != http.StatusOK ||
		current.Key != c.Issue || current.Generation != c.ServingGeneration || current.Phase != standing || current.CompletionPhase != want {
		r.t.Fatalf("GET %s = %d %s, decode %v; want %s generation %d in %s with completionPhase %s",
			path, status, body, err, c.Issue, c.ServingGeneration, standing, want)
	}
	r.note("GET %s: issue %s generation %d stands in %s; this claim completes %s", path, current.Key, current.Generation, current.Phase, current.CompletionPhase)
	env := append([]string{"LEGION_ISSUE=" + c.Issue, "LEGION_E2E_DAEMON_TOKEN_FILE=" + r.cfg.OperatorTokenFile}, extra...)
	out, code := r.bun(c.Session, env,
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

type handoffClaimant struct {
	r          *handoffRecordsLive
	token      claim.Token
	issue      string
	session    string
	generation uint64
	secret     string
	boot       string
	sh         *shim
	mu         sync.Mutex
	turnSince  time.Time
	promptID   string
	replaced   bool
	prompts    chan shimwire.Prompt
}

func (r *handoffRecordsLive) claimant(role claim.Role, issue, session string) *handoffClaimant {
	r.t.Helper()
	launch := r.awaitClaimantLaunch(r.token(issue, role), 0)
	return r.registerClaimant(launch, session)
}

func (c *handoffClaimant) letGo() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.replaced {
		return
	}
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

func (r *handoffRecordsLive) registerClaimant(launch runtime.SpawnSpec, session string) *handoffClaimant {
	t := r.t
	t.Helper()
	token := launch.Claim
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &handoffClaimant{
		r: r, token: token, issue: launch.Issue, session: session, generation: launch.Generation,
		boot: launch.BootToken,
		sh:   dialShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8),
	}
	testwait.Eventually(t, "the shim of "+string(token)+" connected", func() bool {
		return claimHeldIn(r.d.claim(token), supervise.StateShimConnected, func() supervise.ClaimState {
			return storedClaimState(t, r.st.Pool(), token)
		})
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
		case shimwire.Prompt:
			if f.TaskLaunch != nil {
				status, body := c.r.d.request(http.MethodPost, "/legion/v1/claims/task", claim.TaskDeliveryRequest{
					BootCaller: claim.BootCaller{BootToken: c.boot}, Generation: c.generation,
					DeliveryID: f.DeliveryID, TaskLaunch: *f.TaskLaunch,
				}, false)
				var confirmed api.ClaimTaskResponse
				if status != http.StatusOK || json.Unmarshal(body, &confirmed) != nil || confirmed.DeliveryID != f.DeliveryID {
					c.r.t.Errorf("authorize the native prompt %s of %s: %d %s", f.DeliveryID, c.token, status, body)
					return
				}
			}
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			c.mu.Lock()
			c.turnSince = time.Now()
			c.promptID = f.ID
			c.mu.Unlock()
			c.send(shimwire.AgentStart{DeliveryID: f.DeliveryID})
			select {
			case c.prompts <- f:
			case <-c.sh.stopping:
				return
			}
		}
	}
}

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
	since, promptID := c.turnSince, c.promptID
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
	c.turnSince, c.promptID = time.Time{}, ""
	c.mu.Unlock()
	c.send(shimwire.AgentEnd{})
	c.send(shimwire.PromptResult{ID: promptID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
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

func (c *handoffClaimant) completeReport(facts report.Facts) (int, api.Failure) {
	c.r.t.Helper()
	return c.complete(api.HandoffCompleteRequest{Summary: facts.Summary, Report: facts.Body,
		Commit: facts.Commit, Verdict: facts.Verdict, ReturnTo: facts.ReturnTo, FailedTasks: facts.FailedTasks})
}

type handoffDispatch struct {
	*scratchDispatch
	client *http.Client
}

type handoffHTTPRequest struct {
	Message    string `json:"message"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	Code       string `json:"code"`
	Caller     string `json:"caller"`
	CallerKind string `json:"caller_kind"`
	Credential string `json:"credential"`
}

func (request handoffHTTPRequest) readAs(session string) bool {
	return request.Status == http.StatusOK && request.CallerKind == "session" && request.Caller == session &&
		strings.HasPrefix(request.Credential, "broker-token:")
}

func (d *handoffDispatch) awaitHandoffRequests(mark int, method string, paths ...string) []handoffHTTPRequest {
	d.t.Helper()
	var matched []handoffHTTPRequest
	testwait.Eventually(d.t, fmt.Sprintf("Dispatch access log %s %v after byte %d", method, paths, mark), func() bool {
		matched = nil
		for line := range strings.Lines(d.output.String()[mark:]) {
			var request handoffHTTPRequest
			if json.Unmarshal([]byte(line), &request) == nil && request.Message == "dispatch: request" &&
				request.Method == method && slices.Contains(paths, request.Path) {
				matched = append(matched, request)
			}
		}
		return len(matched) >= len(paths)
	})
	if len(matched) != len(paths) {
		d.t.Fatalf("Dispatch logged %+v, want one %s for each of %v", matched, method, paths)
	}
	for i, path := range paths {
		if matched[i].Path != path {
			d.t.Fatalf("Dispatch logged %+v, want %s requests in order %v", matched, method, paths)
		}
	}
	return matched
}

func startHandoffDispatch(t *testing.T, root string) *handoffDispatch {
	t.Helper()
	return startHandoffDispatchOn(t, scratchDispatchOptions{root: root})
}

func startHandoffDispatchOn(t *testing.T, options scratchDispatchOptions) *handoffDispatch {
	t.Helper()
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
		Act  *struct {
			Session       string `json:"session"`
			SessionProven bool   `json:"session_proven"`
		} `json:"act"`
	} `json:"author"`
}

func writtenForStep(kind, author, stepSession, key, session string) bool {
	return kind == "session" && author == dispatch.DaemonSession(key) && stepSession == session
}

func (d *handoffDispatch) handoffs(key string) []handoffRecord {
	d.t.Helper()
	path := "/api/v2/issues/" + key + "/handoffs"
	var page struct {
		Items []handoffRecord `json:"items"`
		Total int             `json:"total"`
	}
	d.agentGet(path, &page)
	if page.Items == nil || len(page.Items) != page.Total {
		d.t.Fatalf("GET %s: received %d handoffs in the fixture list, want all %d in items", path, len(page.Items), page.Total)
	}
	return page.Items
}

func (d *handoffDispatch) latest(key, word string) handoffRecord {
	d.t.Helper()
	path := "/api/v2/issues/" + key + "/handoffs?phase=" + word + "&sort=-version&limit=1&include=body"
	var page struct {
		Items []handoffRecord `json:"items"`
	}
	d.agentGet(path, &page)
	if len(page.Items) != 1 || page.Items[0].IssueKey != key || page.Items[0].Phase != word {
		d.t.Fatalf("GET %s: received %+v, want one handoff of %s in phase %s", path, page.Items, key, word)
	}
	return page.Items[0]
}

func handoffRecordsDaemonGitHub(t *testing.T, branch string, number int, head *handoffRecordsHead, reviewed handoffRecordsPull, additional ...func() *handoffRecordsPull) string {
	t.Helper()
	repository := "/repos/" + liveRepo
	core := newRigGitHubCore(t, reviewed.base)
	core.parents[reviewed.head] = []string{reviewed.base}
	core.refs[reviewed.branch] = reviewed.head
	routes := http.NewServeMux()
	core.registerRoutes(routes, repository)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if head == nil && r.Method == http.MethodGet {
			for _, read := range additional {
				pull := read()
				path := repository + "/pulls/" + strconv.Itoa(pull.number)
				switch r.URL.Path {
				case path:
					issue := strings.ToUpper(strings.TrimPrefix(pull.branch, "legion/"))
					_, _ = fmt.Fprintf(w, `{"id":%d,"number":%d,"state":"open","title":%q,"body":%q,"html_url":%q,"updated_at":%q,"user":{"login":"worker"},"head":{"ref":%q,"sha":%q,"repo":{"id":3570,"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"id":3570,"full_name":%q}},"mergeable":true,"mergeable_state":"clean"}`,
						pull.number, pull.number, issue, "Dispatch: "+issue, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull.number), time.Now().UTC().Format(time.RFC3339Nano),
						pull.branch, pull.head, liveRepo, pull.base, liveRepo)
					return
				case path + "/commits":
					_, _ = fmt.Fprintf(w, `[{"sha":%q}]`, pull.head)
					return
				}
			}
		}
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		switch parts := strings.Split(rest, "/"); {
		case head == nil && r.Method == http.MethodGet && r.URL.Path == "/app":
			_, _ = io.WriteString(w, `{"id":77,"slug":"dispatch-scratch"}`)
		case head == nil && r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
			_, _ = io.WriteString(w, "[]")
		case head == nil && r.Method == http.MethodGet && r.URL.Path == repository+"/actions/workflows":
			_, _ = io.WriteString(w, `{"total_count":0,"workflows":[]}`)
		case r.Method == http.MethodGet && isRepository && len(parts) == 2:
			if head != nil {
				_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, parts[0]+"/"+parts[1])
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":3570,"full_name":%q,"default_branch":"main"}`, parts[0]+"/"+parts[1])
		case r.Method == http.MethodGet && isRepository && len(parts) == 3 && parts[2] == "pulls":
			if head == nil {
				_, _ = io.WriteString(w, "[]")
				return
			}
			repo := parts[0] + "/" + parts[1]
			_, _ = fmt.Fprintf(w, `[{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":"2026-10-28T00:00:00Z"}]`,
				number, branch, head.at(), repo, repo)
		case r.Method == http.MethodGet && isRepository && len(parts) == 4 && parts[2] == "pulls" && parts[3] == strconv.Itoa(reviewed.number):
			if head == nil {
				_, _ = fmt.Fprintf(w, `{"id":%d,"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"id":3570,"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"id":3570,"full_name":%q}},"mergeable":true,"mergeable_state":"clean"}`,
					reviewed.number, reviewed.number, reviewed.branch, reviewed.head, liveRepo, reviewed.base, liveRepo)
				return
			}
			writeOpenPull(w, parts[0]+"/"+parts[1], reviewed.number, reviewed.branch, reviewed.head, reviewed.base)
		case head == nil && r.Method == http.MethodGet && r.URL.Path == repository+"/pulls/"+strconv.Itoa(reviewed.number)+"/commits":
			_, _ = fmt.Fprintf(w, `[{"sha":%q}]`, reviewed.head)
		default:
			if answerRoleFileRead(w, r) {
				return
			}
			if head != nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			routes.ServeHTTP(w, r)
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
