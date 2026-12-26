package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestDaemonPublishesArchitectNoticesForEnvoy(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_ARCHITECT_NOTICE_DELIVERY") != "1" {
		t.Skip("run the architect notice proof in scripts/e2e/docs/daemon-go-job.md")
	}
	artifacts := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if !filepath.IsAbs(artifacts) {
		t.Fatal("the proof needs the Go Job's absolute artifact directory")
	}
	t.Run("merge-unread", func(t *testing.T) {
		r := newMergeReadRig(t)
		r.runner.engine = workflow.New(r.records, workflow.Config{Project: "ACME", Clock: r.clock}, quietLogger(), workflowtest.Core)
		r.withWorkflow()
		r.productionCheck(70, "m70")
		r.queue()
		r.drain(5)
		r.toldWhatTheRecordLacks()
		r.runner.supervisor, _ = newOutboxSupervisor(t, "acme", t.TempDir())
		captureArchitectNotice(t, artifacts, r.runner, "ACME-1", "merge-unread", "legion-acme-acme-1-architect", "acme/widgets#70", false, true)
	})
	t.Run("production-check-held", func(t *testing.T) {
		r := newBuilderRig(t)
		issue := checkRoot()
		r.put(issue)
		r.openTree(issue.Key)
		r.sup.store = r.st
		r.sup.deps.Runtime = podFacts{lacks: map[claim.Role]string{claim.RoleTester: "old-pod"}}.over(r.rt)
		now := time.Now().UTC().Truncate(time.Microsecond)
		seedCheckPodWithUnpushedWork(t, r, issue.Key, now)
		clock := func() time.Time { return now }
		engine := workflow.New(r.records, workflow.Config{Project: builderProject, Clock: clock}, quietLogger(), workflowtest.Core)
		r.runner.handlers, r.runner.now = []intake.Handler{engine}, clock
		check := openCheck(issue, "a1b2c3d4")
		check.Role, check.LookOpen, check.WakeAt, check.BoundAt = claim.RoleTester, false, &now, now.Add(6*time.Hour)
		putProductionCheck(t, r.pool, r.records, check)
		runProductionLookWake(t, r, check)
		r.run()
		wantOneHeldNotice(t, r, check)
		captureArchitectNotice(t, artifacts, r.runner, issue.Key, "production-check-held", "legion-legion-legion-208-architect", "acme/widgets#42", true)
	})
	t.Run("event-given-up", func(t *testing.T) {
		now := time.Now().UTC()
		runner, _ := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
		noticeTree(t, runner.pool, runner.records, true)
		runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
		enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-2", record.Notice{
			Kind: record.EventGivenUpNotice, Role: claim.RoleArchitect, Reason: "Legion could not process event dispatch-27.",
		}, now))
		captureArchitectNotice(t, artifacts, runner, "LEGION-2", "event-given-up", "legion-legion-legion-2-architect", "dispatch-27", true)
	})
	t.Run("closed-check-failed", func(t *testing.T) {
		now := time.Now().UTC()
		runner, _ := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
		issue := checkRoot()
		issue.Key, issue.Tree = "LEGION-1", "LEGION-1"
		issue.ClosedOnChecksAt = &now
		putOutboxIssue(t, runner.pool, runner.records, issue)
		runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
		engine := workflow.New(runner.records, workflow.Config{Project: runner.dispatchProject, Clock: runner.now}, quietLogger(), workflowtest.Core)
		if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.Apply(ctx, tx, intake.DispatchResultChanged{Key: issue.Key, Seq: 20, ResultID: "result-9", Check: "c-after", Verdict: "fail"})
			return err
		}); err != nil {
			t.Fatalf("apply the result that arrives after closure: %v", err)
		}
		captureArchitectNotice(t, artifacts, runner, issue.Key, "closed-check-failed", "legion-legion-legion-1-architect", "result-9", true)
	})
}

func captureArchitectNotice(t *testing.T, artifacts string, runner *outbox, issue, kind, role, text string, wantKeeps ...bool) {
	t.Helper()
	var id int64
	var due time.Time
	if err := runner.pool.QueryRow(t.Context(), `select id, next_at from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = $2`, issue, kind).Scan(&id, &due); err != nil || due.After(runner.now()) {
		t.Fatalf("no due %s notice for %s: row %d due %v, error %v", kind, issue, id, due, err)
	}
	var mu sync.Mutex
	var attempts []listenerRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"the role has no holder","reason":"unclaimed","claim_revision":0}`)
			return
		}
		body, err := io.ReadAll(req.Body)
		var wire listenerwire.PublishRequest
		if err != nil || req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" || json.Unmarshal(body, &wire) != nil {
			t.Errorf("unexpected request %s %s: %v", req.Method, req.URL.Path, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		attempts = append(attempts, listenerRequest{method: req.Method, path: req.URL.Path, header: req.Header.Clone(), body: body})
		mu.Unlock()
		if wire.Keep != nil && *wire.Keep {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"kept":true,"kept_reason":"unclaimed"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"the role has no holder","reason":"unclaimed","claim_revision":0}`)
	}))
	t.Cleanup(server.Close)
	broker := newCredentialBroker(t, mintsTheDaemonsToken)
	cfg := listenerBrokerConfig(server.URL)
	cfg.Project = runner.dispatchProject
	credentials, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("configure the daemon's listener credential: %v", err)
	}
	runner.notices = credentials.listener.publisher(server.URL)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != len(wantKeeps) {
		t.Fatalf("row %d: %d publish requests, want keep sequence %v", id, len(attempts), wantKeeps)
	}
	var key string
	for i, req := range attempts {
		var got listenerwire.PublishRequest
		if err := json.Unmarshal(req.body, &got); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			key = got.DedupeKey
		}
		if got.Topic != "notifications.role."+role || got.Message != kind+" on "+issue || got.Payload == nil || !strings.Contains(*got.Payload, text) ||
			key == "" || got.DedupeKey != key || got.Keep == nil || *got.Keep != wantKeeps[i] {
			t.Fatalf("row %d attempt %d: wrong address, content, key or keep: %s", id, i+1, req.body)
		}
		name := kind + ".json"
		if !wantKeeps[i] {
			name = kind + "-direct.json"
		}
		if err := os.WriteFile(filepath.Join(artifacts, name), req.body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, req := range attempts {
		requireDPoP(t, server.URL, req, daemonBrokerToken)
	}
	t.Logf("captured %s outbox row %d to %s, keep=%v", kind, id, role, wantKeeps)
}

func TestAnOverduePostMergeCheckNotifiesOnlyItsArchitectOnce(t *testing.T) {
	if fixture := os.Getenv(overdueReadFixture); fixture != "" {
		var input overdueReadInput
		if err := json.Unmarshal([]byte(fixture), &input); err != nil {
			t.Fatal(err)
		}
		input.read(t)
		return
	}
	t.Parallel()
	for _, tc := range []struct {
		name string
		gate config.DesignGate
	}{
		{"design approval required", config.DesignGateRootIssues},
		{"no design step", config.DesignGateOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const overdue, passed, recent, foreign = "LEGION-1", "LEGION-2", "LEGION-3", "CIVIC-1"
			const noticeKind = "post-merge-check-overdue"
			const repo, firstSHA, secondSHA = "acme/widgets", "4444444444444444444444444444444444444444", "6666666666666666666666666666666666666666"
			now := time.Now().UTC().Truncate(time.Microsecond)
			var logged bytes.Buffer
			runner, _ := routedOutbox(t, &logged, func() time.Time { return now })
			runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
			listener := newNoticeListener()
			listener.holds(legionController, "ses_controller")
			listener.holds(string(mustClaimToken(t, overdue, claim.RoleArchitect)), "ses_architect")
			listener.refuseUnheldRoles()
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			runner.notices = notify.New(server.URL, "")
			ctx := t.Context()
			const addressed = "Explicit controller message."
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, overdue, record.RoleMessage{
				Role: legionController, Body: addressed,
			}, now))
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if got := listener.acceptedOn(controllerRoleTopic); len(got) != 1 || got[0].Message != addressed {
				t.Fatalf("the controller observer did not see the explicit message: %+v", got)
			}
			answers := make(map[string]record.CheckReadAnswer, 4)
			block := dispatch.DocumentBlock{Type: "check", ID: "c-after", Text: "The widgets respond."}
			linkedBlock := dispatch.DocumentBlock{Type: "check", ID: "c-linked", Text: "The tools respond."}
			wireCheck := func(check dispatch.CheckBlock, version, approved int) dispatch.CheckBlock {
				t.Helper()
				check.ApprovedVerificationVersion = approved
				raw, err := json.Marshal(struct {
					dispatch.CheckBlock
					Version int `json:"version"`
				}{check, version})
				if err != nil {
					t.Fatal(err)
				}
				var decoded dispatch.CheckBlock
				if err := json.Unmarshal(raw, &decoded); err != nil {
					t.Fatal(err)
				}
				return decoded
			}
			seedMerge := func(issue string, merge record.Merge) {
				t.Helper()
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					wrote, err := runner.records.PutMergeSnapshot(ctx, tx, issue, merge)
					if err != nil || !wrote {
						return fmt.Errorf("seed the merge of %s (written %t): %v", issue, wrote, err)
					}
					stored, err := runner.records.Issue(ctx, tx, issue)
					if err != nil || stored == nil || stored.Merge != merge {
						return fmt.Errorf("the fixture for %s did not read back merge %+v: %v", issue, merge, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			linkedMerge := func(merge record.Merge) record.PullRequest {
				return record.PullRequest{Repo: merge.Repo, Number: merge.Number, Base: merge.Base, Branch: "fix/deploy",
					HeadSHA: merge.Head, MergeSHA: merge.SHA, MergedAt: merge.MergedAt, State: record.PullRequestMerged}
			}
			seedLinkedPulls := func(issue string, pulls ...record.PullRequest) {
				t.Helper()
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					links := make([]record.PullRequestLink, 0, len(pulls))
					for _, pull := range pulls {
						pull.Issue, pull.Linked = issue, true
						links = append(links, record.PullRequestLink{Repo: pull.Repo, Number: pull.Number})
						if err := runner.records.PutPullRequest(ctx, tx, pull); err != nil {
							return err
						}
					}
					return runner.records.ReplacePullRequestLinks(ctx, tx, issue, links)
				}); err != nil {
					t.Fatal(err)
				}
			}
			for _, issue := range []struct {
				key, project string
				age          time.Duration
				passed       bool
			}{
				{overdue, "LEGION", 24 * time.Hour, false},
				{passed, "LEGION", 25 * time.Hour, true},
				{recent, "LEGION", 24*time.Hour - time.Minute, false},
				{foreign, "CIVIC", 25 * time.Hour, false},
			} {
				merged := now.Add(-issue.age)
				wait, err := json.Marshal(record.StoredWait{Entered: merged.Add(time.Minute), EnteredGeneration: 1})
				if err != nil {
					t.Fatal(err)
				}
				putOutboxIssue(t, runner.pool, runner.records, record.Issue{
					Key: issue.key, Tree: issue.key, Project: issue.project, Title: issue.key,
					Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Generation: 1, Rank: "U",
					Phase: phase.Verifying, Status: "testing", DispatchStatus: "testing", CloseWait: wait,
				})
				verdict := dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}
				if issue.passed {
					verdict = dispatch.PassStands{Answer: dispatch.PassStandsYes}
				}
				answers[issue.key] = record.CheckReadAnswer{
					Results: dispatch.IssueResults{Issue: issue.key, VerificationArtifactID: "verification", Checks: []dispatch.CheckBlock{wireCheck(dispatch.CheckBlock{
						BlockID: block.ID, ArtifactID: "verification", When: dispatch.CheckAfterMerge, PassStands: verdict,
						ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: firstSHA}},
					}, 1, 1)}},
					Approval: &record.CheckApproval{Version: 1, Approved: []dispatch.DocumentBlock{block}, Current: []dispatch.DocumentBlock{block}},
				}
				seedMerge(issue.key, record.Merge{Repo: repo, Base: "main", Number: 42, Head: strings.Repeat("3", 40), SHA: firstSHA, MergedAt: merged})
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					if tc.gate == config.DesignGateRootIssues {
						return runner.records.PutGate(ctx, tx, record.DesignGate{
							Issue: issue.key, ArtifactID: "spec-" + issue.key, LatestVersion: 1, ApprovedVersion: new(1),
						})
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := runner.records.MarkProcessed(ctx, tx, noticeKind+":CIVIC", overdue+":acme/widgets#42:"+firstSHA)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var rename [2]string
			sweep := func(project, id string, issues ...string) {
				t.Helper()
				overdueReadInput{DSN: runner.pool.Config().ConnString(), Project: project, ID: id, WantIssues: issues,
					Now: now, Design: tc.gate, Answers: answers, Rename: rename}.runAndKill(t)
			}
			runNotices := func() {
				t.Helper()
				rows, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice, record.OutboxKindRoleMessage}, now)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if err := runner.runRow(ctx, row); err != nil {
						t.Fatal(err)
					}
				}
			}
			foreignCount := func(want int) {
				t.Helper()
				var reads, notices int
				if err := runner.pool.QueryRow(ctx, `select
					(select count(*) from close_reads join issues on issues.key = close_reads.issue where issues.project = upper($1)),
					(select count(*) from outbox where project = upper($1) and payload->>'kind' = $2)`,
					"CIVIC", noticeKind).Scan(&reads, &notices); err != nil {
					t.Fatal(err)
				}
				if reads != want || notices != want {
					t.Errorf("CIVIC's one eligible issue has %d reads and %d overdue notices, want %d of each", reads, notices, want)
				}
			}
			wantOnlyOverdue := func(sweep string, wantMerges ...string) {
				t.Helper()
				var recipients []string
				want := make([]string, len(wantMerges))
				for i := range want {
					want[i] = architectTopic(t, overdue) + " " + noticeKind + " on " + overdue
				}
				listener.mu.Lock()
				published := slices.Clone(listener.accepted)
				listener.mu.Unlock()
				for _, sent := range published {
					if sent.Topic == controllerRoleTopic && sent.Message != addressed {
						t.Errorf("%s: controller got %q", sweep, sent.Message)
					}
					if !strings.HasPrefix(sent.Message, noticeKind+" on ") {
						continue
					}
					recipients = append(recipients, sent.Topic+" "+sent.Message)
					if i := len(recipients) - 1; i < len(wantMerges) {
						merge := wantMerges[i]
						if !strings.Contains(sent.Payload, "after the merge of "+merge+".") {
							t.Errorf("%s: notice %d does not name merge %s: %s", sweep, i+1, merge, sent.Payload)
						}
						checkID := block.ID
						if merge == "acme/tools#43" {
							checkID = linkedBlock.ID
						}
						if !strings.Contains(sent.Payload, checkID) || sent.DedupeKey == "" {
							t.Errorf("%s: notice lacks the check %s or its delivery key: %+v", sweep, checkID, sent)
						}
					}
				}
				if !slices.Equal(recipients, want) {
					t.Errorf("%s: got %d overdue notices, want %d (got %v, want %v)", sweep, len(recipients), len(want), recipients, want)
				}
				t.Logf("%s: %d overdue notices received for %s, expected merges %v", sweep, len(recipients), overdue, wantMerges)
			}
			agreed := answers[overdue]
			draft := agreed
			draft.Results.Checks = []dispatch.CheckBlock{wireCheck(agreed.Results.Checks[0], 2, 0)}
			draft.Approval = &record.CheckApproval{Version: 1, Approved: []dispatch.DocumentBlock{block},
				Current: []dispatch.DocumentBlock{{Type: "check", ID: block.ID, Text: "The widgets return 206."}}}
			answers[overdue] = draft
			sweep("LEGION", "stable-id-draft-v2", overdue, passed, recent)
			if got := readIssue(t, runner.pool, passed); got.Phase != phase.Done {
				t.Fatalf("the control with a valid pass did not close: %s stands in %s", passed, got.Phase)
			}
			runNotices()
			wantOnlyOverdue("stable-ID draft v2")
			draftOnly := draft
			draftOnly.Approval = &record.CheckApproval{Current: draft.Approval.Current}
			answers[overdue] = draftOnly
			now = now.Add(time.Second)
			sweep("LEGION", "no-approved-version", overdue, recent)
			runNotices()
			wantOnlyOverdue("draft-only v2")
			if tc.gate == config.DesignGateOff {
				draft.ApprovedResults = &agreed.Results
				answers[overdue] = draft
				now = now.Add(time.Second)
				sweep("LEGION", "approved-v1-behind-draft-v2", overdue, recent)
				runNotices()
				wantOnlyOverdue("approved v1 behind draft v2", "acme/widgets#42")
			}
			answers[overdue] = agreed
			now = now.Add(time.Second)
			sweep("LEGION", "first-agreed-v1", overdue, recent)
			runNotices()
			wantOnlyOverdue("first sweep", "acme/widgets#42")
			foreignCount(0)
			now = now.Add(time.Second)
			sweep("LEGION", "after-restart", overdue, recent)
			runNotices()
			wantOnlyOverdue("restarted first merge sweep", "acme/widgets#42")
			foreignCount(0)
			now = now.Add(30 * time.Second)
			second := record.Merge{Repo: repo, Base: "main", Number: 43, Head: strings.Repeat("5", 40), SHA: secondSHA, MergedAt: now.Add(-24 * time.Hour)}
			seedMerge(overdue, second)
			answers[overdue].Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: second.SHA}}
			sweep("LEGION", "second", overdue, recent)
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				read, err := runner.records.NewestCheckRead(ctx, tx, overdue)
				if err != nil || read == nil || !read.ReadAt.Equal(now) || read.Failure != "" {
					return fmt.Errorf("the second merge's boundary read did not commit: %+v, %v", read, err)
				}
				answer, ok := record.DecodeCheckAnswer(read.Answer)
				if !ok || len(answer.Results.Checks) != 1 || len(answer.Results.Checks[0].ComparedWith) != 1 ||
					answer.Results.Checks[0].ComparedWith[0].MergeCommit != second.SHA ||
					answer.Results.Checks[0].PassStands.Reason != dispatch.PassStandsReasonNoResult {
					return fmt.Errorf("the second merge's boundary read did not record its missing pass: %+v", answer)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			t.Logf("second merge %s#%d of %s: boundary read committed with no pass", second.Repo, second.Number, overdue)
			runNotices()
			wantOnlyOverdue("second merge", "acme/widgets#42", "acme/widgets#43")
			now = now.Add(time.Second)
			sweep("LEGION", "second-after-restart", overdue, recent)
			runNotices()
			wantOnlyOverdue("restarted second merge sweep", "acme/widgets#42", "acme/widgets#43")
			foreignCount(0)
			const linkedRepo = "acme/tools"
			linked := second
			linked.Repo = linkedRepo
			seedLinkedPulls(overdue, linkedMerge(linked))
			scoped := answers[overdue]
			scoped.Results.Checks = append(scoped.Results.Checks, wireCheck(dispatch.CheckBlock{
				BlockID: linkedBlock.ID, ArtifactID: "verification", When: dispatch.CheckAfterMerge, CIRepo: linkedRepo,
				PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
				ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: linkedRepo, Branch: "main", MergeCommit: second.SHA}},
			}, 1, 1))
			scoped.Approval = &record.CheckApproval{Version: 1, Approved: []dispatch.DocumentBlock{block, linkedBlock}, Current: []dispatch.DocumentBlock{block, linkedBlock}}
			answers[overdue] = scoped
			now = now.Add(time.Second)
			sweep("LEGION", "shared-id-linked-merge", overdue, recent)
			var wait record.StoredWait
			if err := json.Unmarshal(readIssue(t, runner.pool, overdue).CloseWait, &wait); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{block.ID, linkedBlock.ID} {
				if !slices.ContainsFunc(wait.Checks, func(check record.WaitCheck) bool {
					return check.ID == id && check.Answer == dispatch.PassStandsNo && check.Reason == dispatch.PassStandsReasonNoResult
				}) {
					t.Fatalf("the read did not count %s as missing a pass at the shared commit: %+v", id, wait.Checks)
				}
			}
			t.Logf("both repository checks counted at shared commit %s", second.SHA)
			runNotices()
			wantOnlyOverdue("distinct repository at shared commit", "acme/widgets#42", "acme/widgets#43", "acme/tools#43")
			now = now.Add(time.Second)
			sweep("LEGION", "shared-id-linked-after-restart", overdue, recent)
			runNotices()
			wantOnlyOverdue("restarted shared commit sweep", "acme/widgets#42", "acme/widgets#43", "acme/tools#43")
			foreignCount(0)
			sweep("CIVIC", "foreign", foreign)
			foreignCount(1)
			for _, receipt := range []struct{ project, issue, merge string }{
				{"LEGION", overdue, "acme/widgets#42:" + firstSHA}, {"LEGION", overdue, "acme/widgets#43:" + secondSHA},
				{"LEGION", overdue, "acme/tools#43:" + secondSHA}, {"CIVIC", foreign, "acme/widgets#42:" + firstSHA},
			} {
				var told bool
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
					told, err = runner.records.Processed(ctx, tx, noticeKind+":"+receipt.project, receipt.issue+":"+receipt.merge)
					return err
				}); err != nil || !told {
					t.Errorf("the overdue notice has no durable receipt for %s/%s at merge %s: %v", receipt.project, receipt.issue, receipt.merge, err)
				}
			}
			const renamedRepo = "acme/gizmos"
			rename = [2]string{repo, renamedRepo}
			beforeRename := readIssue(t, runner.pool, overdue).Merge
			pass := renamePass{pool: runner.pool, project: "LEGION", renames: ghrepo.MustRenames(ghrepo.MustRename(repo, renamedRepo)),
				transferred: func(context.Context, ghrepo.Rename) (ghrepo.Repository, string) {
					return ghrepo.MustParse(renamedRepo), ""
				},
				keep:    func(string, []string) string { return "" },
				written: func() {},
				log:     quietLogger()}
			pass.run(ctx, nil)
			beforeRename.Repo = renamedRepo
			if renamed := readIssue(t, runner.pool, overdue); renamed.Merge != beforeRename || renamed.Repo != renamedRepo {
				t.Fatalf("the rename did not preserve the merge under %s: got %+v, want %+v", renamedRepo, renamed.Merge, beforeRename)
			}
			if left, err := pass.candidates(ctx, repo, nil); err != nil || len(left) != 0 {
				t.Fatalf("the rename pair is not ready to remove: %+v, %v", left, err)
			}
			renamedAnswer := answers[overdue]
			renamedAnswer.Results.Checks = slices.Clone(renamedAnswer.Results.Checks)
			renamedAnswer.Results.Checks[0].CIRepo = renamedRepo
			renamedAnswer.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{
				Kind: dispatch.CheckBasisBranch, Repo: renamedRepo, Branch: beforeRename.Base, MergeCommit: beforeRename.SHA,
			}}
			answers[overdue] = renamedAnswer
			for i, state := range []string{"retained", "removed"} {
				if i == 1 {
					rename = [2]string{}
				}
				now = now.Add(time.Second)
				sweep("LEGION", "renamed-pair-"+state, overdue, recent)
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					read, err := runner.records.NewestCheckRead(ctx, tx, overdue)
					if err != nil || read == nil || !read.ReadAt.Equal(now) || read.Failure != "" {
						return fmt.Errorf("the qualifying read with the pair %s did not commit: %+v, %v", state, read, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(readIssue(t, runner.pool, overdue).CloseWait, &wait); err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(wait.Checks, func(check record.WaitCheck) bool {
					return check.ID == block.ID && check.Answer == dispatch.PassStandsNo && check.Reason == dispatch.PassStandsReasonNoResult
				}) {
					t.Fatalf("the read with the pair %s did not count the renamed repository's check: %+v", state, wait.Checks)
				}
				var moved, old bool
				event := fmt.Sprintf("#%d:%s", beforeRename.Number, beforeRename.SHA)
				if err := runner.pool.QueryRow(ctx, `select
					exists(select 1 from processed_events where source = $1 and event_id = $2),
					exists(select 1 from processed_events where source = $1 and event_id = $3)`,
					noticeKind+":LEGION", overdue+":"+renamedRepo+event, overdue+":"+repo+event).Scan(&moved, &old); err != nil {
					t.Fatal(err)
				}
				if !moved || old {
					t.Errorf("completed rename with pair %s: new receipt=%t old receipt=%t, want only the new receipt", state, moved, old)
				}
				runNotices()
				wantOnlyOverdue("completed rename pair "+state, "acme/widgets#42", "acme/widgets#43", "acme/tools#43")
				t.Logf("pair %s: qualifying scoped read for %s#%d, moved receipt %t, old receipt %t", state, renamedRepo, beforeRename.Number, moved, old)
			}
			acceptedFor := func(issue string) []listenerPublish {
				var notices []listenerPublish
				for _, notice := range listener.acceptedOn(architectTopic(t, issue)) {
					if notice.Message == noticeKind+" on "+issue {
						notices = append(notices, notice)
					}
				}
				return notices
			}
			preReuse := len(acceptedFor(overdue))
			rename = [2]string{repo, renamedRepo}
			now = now.Add(time.Second)
			reused := beforeRename
			reused.Repo, reused.Head, reused.MergedAt = repo, strings.Repeat("9", 40), now.Add(-24*time.Hour)
			seedLinkedPulls(overdue, linkedMerge(linked), linkedMerge(reused))
			scoped.Results.Checks[0].CIRepo = repo
			scoped.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: repo, Branch: "main", MergeCommit: reused.SHA}}
			answers[overdue] = scoped
			sweep("LEGION", "real-repository-at-old-name", overdue, recent)
			runNotices()
			notices := acceptedFor(overdue)[preReuse:]
			if len(notices) != 1 || !strings.Contains(notices[0].Payload, "after the merge of acme/widgets#43.") {
				t.Errorf("real repository at retained pair's old name: got %d new notices, want 1 naming its own merge: %+v", len(notices), notices)
			}
			t.Logf("real repository at retained pair's old name: %d new notices accepted", len(notices))
			rename = [2]string{}
			const child, childCheck, childArtifact = "LEGION-4", "c-parent-approved", "verification-child"
			now = now.Add(time.Second)
			childMerge := record.Merge{Repo: repo, Base: "main", Number: 44, Head: strings.Repeat("7", 40),
				SHA: strings.Repeat("8", 40), MergedAt: now.Add(-24 * time.Hour)}
			childWait, err := json.Marshal(record.StoredWait{Entered: childMerge.MergedAt.Add(time.Minute), EnteredGeneration: 1})
			if err != nil {
				t.Fatal(err)
			}
			putOutboxIssue(t, runner.pool, runner.records, record.Issue{
				Key: child, Parent: new(overdue), Tree: overdue, Project: "LEGION", Title: child,
				Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Generation: 1, Rank: "U",
				Phase: phase.Verifying, Status: "testing", DispatchStatus: "testing", CloseWait: childWait,
			})
			seedMerge(child, childMerge)
			childTopic := architectTopic(t, child)
			listener.holds(string(mustClaimToken(t, child, claim.RoleArchitect)), "ses_child_architect")
			var reviewed dispatch.IssueResults
			raw := fmt.Sprintf(`{"issue":%q,"verification_artifact_id":%q,"checks":[{
				"block_id":%q,"artifact_id":%q,"version":1,"approved_verification_version":1,"when":"after_merge",
				"compared_with":[{"kind":"branch","branch":"main","merge_commit":%q}],
				"pass_stands":{"answer":"no","reason":"no_result"}}]}`, child, childArtifact, childCheck, childArtifact, childMerge.SHA)
			if err := json.Unmarshal([]byte(raw), &reviewed); err != nil {
				t.Fatal(err)
			}
			answers[child] = record.CheckReadAnswer{Results: reviewed, Approval: &record.CheckApproval{}}
			sweep("LEGION", "parent-approved-child", child)
			runNotices()
			checkChild := func(when string) {
				t.Helper()
				listener.mu.Lock()
				got := slices.Clone(listener.accepted)
				listener.mu.Unlock()
				var accepted int
				for _, notice := range got {
					if notice.Message != noticeKind+" on "+child {
						continue
					}
					if notice.Topic != childTopic || !strings.Contains(notice.Payload, childCheck) {
						t.Errorf("%s: child notice has the wrong recipient or check: %+v", when, notice)
						continue
					}
					accepted++
				}
				if accepted != 1 {
					t.Errorf("%s: accepted %d overdue notices, want 1", when, accepted)
				}
			}
			checkChild("parent-approved child")
			now = now.Add(time.Second)
			sweep("LEGION", "parent-approved-child-restart", child)
			runNotices()
			checkChild("parent-approved child after restart")
			seedScopedMerge := func(issue string, merge record.Merge) {
				t.Helper()
				initialWait, err := json.Marshal(record.StoredWait{Entered: merge.MergedAt.Add(time.Minute), EnteredGeneration: 1})
				if err != nil {
					t.Fatal(err)
				}
				putOutboxIssue(t, runner.pool, runner.records, record.Issue{
					Key: issue, Tree: issue, Project: "LEGION", Title: issue, Repo: merge.Repo,
					GitHubRepo: merge.Repo, DefaultBranch: merge.Base, Generation: 1, Rank: "U",
					Phase: phase.Verifying, Status: "testing", DispatchStatus: "testing", CloseWait: initialWait,
				})
				if tc.gate == config.DesignGateRootIssues {
					if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
						return runner.records.PutGate(ctx, tx, record.DesignGate{
							Issue: issue, ArtifactID: "spec-" + issue, LatestVersion: 1, ApprovedVersion: new(1),
						})
					}); err != nil {
						t.Fatal(err)
					}
				}
				seedMerge(issue, merge)
				listener.holds(string(mustClaimToken(t, issue, claim.RoleArchitect)), "ses_scoped_architect")
			}
			for i, state := range []string{"pair removed", "pair retained"} {
				rename = [2]string{}
				if i == 1 {
					rename = [2]string{repo, renamedRepo}
				}
				now = now.Add(time.Second)
				primary := record.Merge{Repo: renamedRepo, Base: "main", Number: 43, Head: second.Head,
					SHA: secondSHA, MergedAt: now.Add(-24 * time.Hour)}
				openIssue := fmt.Sprintf("LEGION-%d", 7+i)
				seedScopedMerge(openIssue, primary)
				open := record.PullRequest{Repo: repo, Number: 47 + i, Base: "trunk", Branch: "fix/deploy",
					HeadSHA: reused.Head, State: record.PullRequestOpen}
				seedLinkedPulls(openIssue, open)
				readBranch := func(id, scope, branch, commit string) {
					t.Helper()
					agreed := dispatch.DocumentBlock{Type: "check", ID: id, Text: "The repository responds."}
					answers[openIssue] = record.CheckReadAnswer{
						Results: dispatch.IssueResults{Issue: openIssue, VerificationArtifactID: "verification",
							Checks: []dispatch.CheckBlock{wireCheck(dispatch.CheckBlock{
								BlockID: id, ArtifactID: "verification", When: dispatch.CheckDefaultBranch, CIRepo: scope,
								PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
								ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: scope, Branch: branch, MergeCommit: commit}},
							}, 1, 1)}},
						Approval: &record.CheckApproval{Version: 1, Approved: []dispatch.DocumentBlock{agreed}, Current: []dispatch.DocumentBlock{agreed}},
					}
					sweep("LEGION", id+"-"+openIssue, openIssue)
					runNotices()
				}
				readBranch("reused-trunk", open.Repo, open.Base, "")
				var openWait record.StoredWait
				if err := json.Unmarshal(readIssue(t, runner.pool, openIssue).CloseWait, &openWait); err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(openWait.PullRequests, func(pull record.WaitPullRequest) bool {
					return pull.Repo == open.Repo && pull.Number == open.Number && pull.Hold == record.PullRequestHoldOpen
				}) {
					t.Fatalf("%s: close wait did not read back the open link %s#%d: %+v", state, open.Repo, open.Number, openWait.PullRequests)
				}
				eventID := fmt.Sprintf("%s:acme/gizmos#43:%s", openIssue, primary.SHA)
				primaryReceipt := func() bool {
					t.Helper()
					var receipt bool
					if err := runner.pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = $1 and event_id = $2)`,
						noticeKind+":LEGION", eventID).Scan(&receipt); err != nil {
						t.Fatal(err)
					}
					return receipt
				}
				earlyReceipt, earlyNotices := primaryReceipt(), acceptedFor(openIssue)
				t.Logf("%s with a real open link: primary receipt %t, %d notices accepted", state, earlyReceipt, len(earlyNotices))
				if earlyReceipt || len(earlyNotices) != 0 {
					t.Errorf("%s: the open link must not spend the primary merge's notice; receipt %t, notices %+v", state, earlyReceipt, earlyNotices)
				}
				now = now.Add(time.Second)
				readBranch("own-main", primary.Repo, primary.Base, primary.SHA)
				delivered := acceptedFor(openIssue)[len(earlyNotices):]
				receipt := primaryReceipt()
				t.Logf("%s after the primary read: receipt %t, %d new notices accepted", state, receipt, len(delivered))
				if !receipt || len(delivered) != 1 || !strings.Contains(delivered[0].Payload, "merge of acme/gizmos#43.") ||
					!strings.Contains(delivered[0].Payload, "own-main") || strings.Contains(delivered[0].Payload, "reused-trunk") {
					t.Errorf("%s: expected the primary receipt and one new notice for the primary check; receipt %t, notices %+v", state, receipt, delivered)
				}
				now = now.Add(time.Second)
				pairedIssue := fmt.Sprintf("LEGION-%d", 5+i)
				to := record.Merge{Repo: renamedRepo, Base: "main", Number: 45 + i, Head: second.Head,
					SHA: secondSHA, MergedAt: now.Add(-24 * time.Hour)}
				from := to
				from.Repo, from.Head, from.MergedAt = repo, reused.Head, to.MergedAt.Add(-time.Second)
				seedScopedMerge(pairedIssue, to)
				seedLinkedPulls(pairedIssue, linkedMerge(from))
				checks := []dispatch.CheckBlock{
					wireCheck(dispatch.CheckBlock{BlockID: linkedBlock.ID, ArtifactID: "verification", When: dispatch.CheckAfterMerge, CIRepo: to.Repo,
						PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
						ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: to.Repo, Branch: to.Base, MergeCommit: to.SHA}}}, 1, 1),
					wireCheck(dispatch.CheckBlock{BlockID: block.ID, ArtifactID: "verification", When: dispatch.CheckAfterMerge, CIRepo: from.Repo,
						PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
						ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: from.Repo, Branch: from.Base, MergeCommit: from.SHA}}}, 1, 1),
				}
				answers[pairedIssue] = record.CheckReadAnswer{
					Results:  dispatch.IssueResults{Issue: pairedIssue, VerificationArtifactID: "verification", Checks: checks},
					Approval: scoped.Approval,
				}
				sweep("LEGION", "first-read-"+pairedIssue, pairedIssue)
				var pairedWait record.StoredWait
				if err := json.Unmarshal(readIssue(t, runner.pool, pairedIssue).CloseWait, &pairedWait); err != nil {
					t.Fatal(err)
				}
				for _, want := range checks {
					if !slices.ContainsFunc(pairedWait.Checks, func(check record.WaitCheck) bool {
						return check.ID == want.BlockID && check.Answer == dispatch.PassStandsNo && check.Reason == dispatch.PassStandsReasonNoResult
					}) {
						t.Fatalf("%s: the first read did not count %s in %s: %+v", state, want.BlockID, want.CIRepo, pairedWait.Checks)
					}
				}
				runNotices()
				var keys []string
				if err := runner.pool.QueryRow(ctx, `select coalesce(array_agg(event_id order by event_id), '{}')
					from processed_events where source = $1 and event_id like $2`, noticeKind+":LEGION", pairedIssue+":%").Scan(&keys); err != nil {
					t.Fatal(err)
				}
				notices := acceptedFor(pairedIssue)
				t.Logf("%s: %d distinct receipt keys, %d accepted notices for two qualifying checks (%v)", state, len(keys), len(notices), keys)
				wantKeys := []string{
					fmt.Sprintf("%s:acme/gizmos#%d:%s", pairedIssue, to.Number, secondSHA),
					fmt.Sprintf("%s:acme/widgets#%d:%s", pairedIssue, from.Number, secondSHA),
				}
				if !slices.Equal(keys, wantKeys) || len(notices) != 2 {
					t.Errorf("%s: want two distinct merge receipts and two accepted notices; want keys %v, got %v and notices %+v", state, wantKeys, keys, notices)
					continue
				}
				for j, check := range checks {
					merge := fmt.Sprintf("after the merge of %s#%d.", check.CIRepo, to.Number)
					if !slices.ContainsFunc(notices, func(sent listenerPublish) bool {
						return strings.Contains(sent.Payload, merge) && strings.Contains(sent.Payload, check.BlockID) &&
							!strings.Contains(sent.Payload, checks[1-j].BlockID) && sent.DedupeKey != ""
					}) {
						t.Errorf("%s: no notice for only %s %s: %+v", state, check.BlockID, merge, notices)
					}
				}
			}
		})
	}
}

func TestFirstOverdueNoticeAcrossRepositoryTransfer(t *testing.T) {
	const project, issue, oldRepo, newRepo, checkID = "LEGION", "LEGION-1", "acme/widgets", "acme/gizmos", "c-transfer"
	for _, tc := range []struct {
		name, recorded, scope string
		keep, verified        bool
		want                  int
	}{
		{"moved before first read", newRepo, oldRepo, false, true, 1},
		{"kept workspace", oldRepo, newRepo, true, true, 1},
		{"pair alone", oldRepo, newRepo, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			merge := record.Merge{Repo: oldRepo, Base: "main", Number: 43, SHA: strings.Repeat("6", 40),
				Head: strings.Repeat("7", 40), MergedAt: now.Add(-25 * time.Hour)}
			wait, err := json.Marshal(record.StoredWait{Entered: merge.MergedAt.Add(time.Minute), EnteredGeneration: 1})
			if err != nil {
				t.Fatal(err)
			}
			r, _ := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			r.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
			listener := newNoticeListener()
			listener.holds(string(mustClaimToken(t, issue, claim.RoleArchitect)), "ses_architect")
			listener.refuseUnheldRoles()
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			r.notices = notify.New(server.URL, "")
			putOutboxIssue(t, r.pool, r.records, record.Issue{Key: issue, Tree: issue, Project: project,
				Repo: oldRepo, GitHubRepo: oldRepo, DefaultBranch: "main", Title: issue, Generation: 1,
				Rank: "U", Phase: phase.Verifying, Status: "testing", DispatchStatus: "testing", CloseWait: wait})
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				written, err := r.records.PutMergeSnapshot(ctx, tx, issue, merge)
				if err != nil || !written {
					return fmt.Errorf("seed pre-transfer merge: written=%t, err=%v", written, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			block := dispatch.DocumentBlock{Type: "check", ID: checkID, Text: "The repository responds.",
				Attributes: map[string]string{"ci_repo": tc.scope, "when": dispatch.CheckAfterMerge}}
			answer := record.CheckReadAnswer{
				Results: dispatch.IssueResults{Issue: issue, VerificationArtifactID: "verification", Checks: []dispatch.CheckBlock{{
					BlockID: checkID, ArtifactID: "verification", CIRepo: tc.scope, When: dispatch.CheckAfterMerge,
					ApprovedVerificationVersion: 1,
					ComparedWith:                []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: tc.scope, Branch: "main", MergeCommit: merge.SHA}},
					PassStands:                  dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
				}}},
				Approval: &record.CheckApproval{Version: 1, Approved: []dispatch.DocumentBlock{block}, Current: []dispatch.DocumentBlock{block}},
			}
			renames := ghrepo.MustRenames(ghrepo.MustRename(oldRepo, newRepo))
			repos := newRepositories(project, renames)
			answerInstalled(repos, oldRepo, !tc.verified)
			answerInstalled(repos, newRepo, true)
			repos.recordRepository(newRepo, ghbranch.Repository{Name: ghrepo.MustParse(newRepo)})
			runtime := &workflowRuntime{repositories: repos}
			pass := renamePass{pool: r.pool, project: project, renames: renames, transferred: runtime.renameTransfer,
				keep: func(string, []string) string {
					if tc.keep {
						return "kept workspace"
					}
					return ""
				},
				written: func() {}, log: quietLogger()}
			pass.run(ctx, nil)
			merge.Repo = tc.recorded
			if got := readIssue(t, r.pool, issue); got.Repo != tc.recorded || got.Merge != merge {
				t.Fatalf("record after transfer: repo=%s merge=%+v, want repo=%s merge=%+v", got.Repo, got.Merge, tc.recorded, merge)
			}
			var pair [2]string
			if tc.recorded == oldRepo {
				pair = [2]string{oldRepo, newRepo}
			}
			const noticeKind = "post-merge-check-overdue"
			wantMerge := tc.recorded + "#43"
			receiptCount := func() int {
				t.Helper()
				var receipts int
				err := r.pool.QueryRow(ctx, `select count(*) from processed_events where source = $1 and event_id in ($2, $3)`,
					noticeKind+":"+project, issue+":"+oldRepo+"#43:"+merge.SHA, issue+":"+newRepo+"#43:"+merge.SHA).Scan(&receipts)
				if err != nil {
					t.Fatal(err)
				}
				return receipts
			}
			if got := receiptCount(); got != 0 {
				t.Fatalf("before the first read: %d receipts, want 0", got)
			}
			wantReason := fmt.Sprintf("Agreed checks of %s still have no pass 24 hours after the merge of %s.\n- %s: no (no_result), since %s.\nRead their results in Dispatch.",
				issue, wantMerge, checkID, now.Add(time.Second).Format(time.RFC3339))
			for _, stage := range []string{"first read", "restarted read"} {
				now = now.Add(time.Second)
				overdueReadInput{DSN: r.pool.Config().ConnString(), Project: project, ID: stage, WantIssues: []string{issue},
					Now: now, Design: config.DesignGateOff, Answers: map[string]record.CheckReadAnswer{issue: answer}, Rename: pair}.runAndKill(t)
				rows, err := r.listDue(ctx, "", []record.OutboxKind{record.OutboxKindNotice}, now)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if err := r.runRow(ctx, row); err != nil {
						t.Fatal(err)
					}
				}
				var notices []listenerPublish
				for _, got := range listener.acceptedOn(architectTopic(t, issue)) {
					if got.Message == noticeKind+" on "+issue {
						notices = append(notices, got)
					}
				}
				receipts := receiptCount()
				t.Logf("%s: scope=%s merge=%s receipts=%d accepted=%d", stage, tc.scope, wantMerge, receipts, len(notices))
				if receipts != tc.want || len(notices) != tc.want {
					t.Fatalf("%s: got %d receipts and %d accepted notices, want %d of each", stage, receipts, len(notices), tc.want)
				}
				if tc.want != 0 {
					var receipt bool
					err := r.pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = $1 and event_id = $2)`,
						noticeKind+":"+project, issue+":"+wantMerge+":"+merge.SHA).Scan(&receipt)
					if err != nil || !receipt {
						t.Fatalf("%s: exact receipt for %s not written: %t, %v", stage, wantMerge, receipt, err)
					}
					sent := notices[0]
					var payload record.Notice
					if err := json.Unmarshal([]byte(sent.Payload), &payload); err != nil {
						t.Fatalf("%s: invalid architect payload: %v", stage, err)
					}
					if payload.Kind != noticeKind || payload.Role != claim.RoleArchitect || payload.Reason != wantReason || sent.DedupeKey == "" {
						t.Fatalf("%s: got payload %q, want one architect notice with reason %q and a delivery key", stage, sent.Payload, wantReason)
					}
					t.Logf("%s: exact accepted payload %s", stage, sent.Payload)
				}
			}
		})
	}
}

const overdueReadFixture = "LEGION_TEST_OVERDUE_CHECK_READ"
const overdueReadCommitted = "post-merge check reads committed"

type overdueReadInput struct {
	DSN, Project, ID string
	WantIssues       []string
	Now              time.Time
	Design           config.DesignGate
	Answers          map[string]record.CheckReadAnswer
	Rename           [2]string
}

func (input overdueReadInput) read(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(ctx, input.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pool := db.Pool()
	pool.UseProject(input.Project)
	var renames ghrepo.Renames
	if input.Rename[0] != "" {
		renames = ghrepo.MustRenames(ghrepo.MustRename(input.Rename[0], input.Rename[1]))
	}
	engine := workflow.New(record.NewStore(), workflow.Config{
		Project: input.Project, Clock: func() time.Time { return input.Now }, Steps: input.Design.Steps(), RepositoryRenames: renames,
	}, quietLogger(), workflowtest.Core)
	applyFact(t, pool, "test", input.ID, intake.ReconcileTick{}, engine)
	rows, err := pool.Query(ctx, `select issue from outbox where project = upper($1) and kind = 'close_read' order by issue`, input.Project)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range input.WantIssues {
		if !slices.Contains(issues, want) {
			t.Fatalf("%s sweep queued reads for %v, want to read %s", input.Project, issues, want)
		}
	}
	for _, issue := range issues {
		answer, ok := input.Answers[issue]
		if !ok {
			t.Fatalf("a read was queued for unseeded issue %s", issue)
		}
		applyFact(t, pool, "test", input.ID+":"+issue, intake.CloseChecksRead{
			Issue: issue, Generation: 1, ReadAt: input.Now, Answer: &answer,
		}, engine)
	}
	fmt.Println(overdueReadCommitted)
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func (input overdueReadInput) runAndKill(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestAnOverduePostMergeCheckNotifiesOnlyItsArchitectOnce$", "-test.v")
	cmd.Env = append(os.Environ(), overdueReadFixture+"="+string(fixture))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	var output []string
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if lines.Text() == overdueReadCommitted {
			if err := cmd.Process.Kill(); err != nil {
				t.Fatalf("kill the process after its reads committed: %v", err)
			}
			if err := cmd.Wait(); cmd.ProcessState.ExitCode() != -1 {
				t.Fatalf("the read process did not exit by signal: %v", err)
			}
			t.Logf("%s: killed process %d after its reads committed", input.ID, cmd.Process.Pid)
			return
		}
		output = append(output, lines.Text())
	}
	t.Fatalf("read process did not commit: %v, output %q", lines.Err(), output)
}
