package daemon

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestRaisedMergeNoticesKeepTheirWordsWhenThePullRequestGoesAway(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		role    claim.Role
		payload record.OutboxPayload
		words   string
	}{
		{name: "queue removal", at: phase.Merging, role: claim.RoleMerger,
			payload: record.MergeQueueRemoval{Repo: "acme/widgets", Number: 86, Head: "sha-1"}, words: "left the merge queue at head sha-1"},
		{name: "merge-forward ask", at: phase.Merging, role: claim.RoleMerger,
			payload: record.MergeForwardMessage{Repo: "acme/widgets", Role: claim.RoleMerger, Step: record.MergeForwardAsk,
				Head: "sha-1", Base: "main", Phase: phase.Merging, PullRequest: 86, Why: record.ConflictMergeNext},
			words: "at head sha-1 conflicts with its base branch main"},
		{name: "conflict notice", at: phase.Testing, role: claim.RoleTester, words: "sha-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := &holderPublisher{}
			var asked *record.MergeForward
			if tc.payload != nil && tc.payload.OutboxKind() == record.OutboxKindMergeForward {
				asked = &record.MergeForward{Head: "sha-1", Base: "main", Role: tc.role, Phase: tc.at,
					Why: record.ConflictMergeNext, AskedAt: time.Now()}
			}
			runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, tc.at, workflow.PhaseStatus(tc.at), record.PullRequestOpen, asked)
			outputs := captureNoticeOutputs(t, runner)
			token := launchedClaim(t, sup, issue, issue, tc.role)
			if tc.payload != nil {
				enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, tc.payload, time.Now()))
			} else {
				engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
					Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
					Rules: &record.BaseRules{}, ReadAt: time.Now().Add(-2 * time.Minute)}
				applyFact(t, pool, "github", "conflict-first", read, engine)
				read.ReadAt = read.ReadAt.Add(time.Minute)
				applyFact(t, pool, "github", "conflict-second", read, engine)
			}
			sent := drainAt(t, runner, 0, "store the notice with Envoy")
			_, published := publisher.snapshot()
			if len(published) != 1 || published[0].topic != notify.RoleTopicPrefix+string(token) || !strings.Contains(published[0].message, tc.words) {
				t.Fatalf("stored publishes = %+v; want the original notice saying %q", published, tc.words)
			}
			outputs.requireCount(t, issue, 0)
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return runner.records.DeletePullRequest(ctx, tx, "acme/widgets", 86)
			}); err != nil {
				t.Fatal(err)
			}
			runner.now = func() time.Time { return sent.Add(noticeBound + time.Second) }
			runNoticeRuntime(t, runner)
			posts := outputs.requireCount(t, issue, 1)
			if !strings.Contains(posts[0], tc.words) {
				t.Fatalf("after clearing the PR: posted %q; want the original notice identifying %q", posts, tc.words)
			}
			if attempts, sent := publisher.snapshot(); attempts != 1 || len(sent) != 1 {
				t.Fatalf("got %d Envoy publish attempts, delivered %+v; want only the original send", attempts, sent)
			}
		})
	}
}

func TestLostPublishReplyDoesNotLogAStoredOrKeptRoleMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer error
		kept   bool
		want   string
	}{
		{name: "the HTTP reply was lost", answer: notify.ErrAnswerLost},
		{name: "Envoy confirmed storage", want: "outbox message to a role stored by the listener"},
		{name: "Envoy confirmed keep", kept: true, want: "outbox message to a role kept by the listener"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoreRig(t, false, false)
			const issue = "LEGION-1"
			architectClaimOn(t, r.sup, issue, supervise.StateWorking, "ses_arch")
			token := mustClaimToken(t, issue, claim.RoleArchitect)
			topic := architectTopic(t, issue)
			if tc.kept {
				r.listener.unhold(topic)
			}
			r.listener.refuse(topic, tc.answer)
			id := r.queue(issue, record.RoleMessage{Role: string(token), Body: "One role message."})
			r.run()
			if sent := r.listener.to(topic); len(sent) != 1 {
				t.Fatalf("Envoy got %+v, want one publish so the response branch is exercised", sent)
			}
			if _, held := r.nextAt(id); !held {
				t.Fatal("the row ended on an HTTP answer without a take")
			}
			log := r.logged.String()
			if tc.want == "" {
				if strings.Contains(log, "outbox message to a role stored by the listener") || strings.Contains(log, "outbox message to a role kept by the listener") {
					t.Fatalf("the lost reply logged confirmation that it never received:\n%s", log)
				}
			} else if strings.Count(log, tc.want) != 1 {
				t.Fatalf("expected one %q confirmation, got:\n%s", tc.want, log)
			}
			r.notOnItsIssue(issue)
			r.untold(controllerRoleTopic)
			requireNoFallbackAlerts(t, r.alerts)
		})
	}
}

func TestIssueNoticeLeavesRoomForItsKindInDispatchsBlockLimit(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("𝄞", 16000)
	for _, reason := range []string{text, text + "x"} {
		n := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: reason}
		body := noticeOnIssueText("LEGION-208", notice.RoleTarget(""), n)
		for i, block := range strings.Split(body, "\n\n") {
			if n := len(utf16.Encode([]rune(block))); n > 32000 {
				t.Errorf("paragraph %d uses %d UTF-16 units; Dispatch accepts at most 32000, including the notice kind and trim note", i+1, n)
			}
		}
		if !strings.Contains(body, "pull-request-missing: "+strings.Repeat("𝄞", 2)) || !strings.Contains(body, "cut") {
			t.Errorf("the issue text must keep its kind, content, and truncation note")
		}
	}
}
