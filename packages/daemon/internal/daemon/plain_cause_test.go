package daemon

import (
	"cmp"
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type toldNotice struct {
	outbox, kind string
	failure      *record.NoticeFailure
}

func TestPlainCauseTheNoticesOfAClaimItsDeathsFailSayWhatKilledIt(t *testing.T) {
	t.Parallel()
	const detail = "pod legion-legion-legion-208 (uid uid-pod-1) Failed: container roles terminated (OOMKilled, exit code 137)"
	const death = "the pod's roles container, which runs every role of this issue, was killed because it used more than its 19 GiB " +
		"memory limit. The runtime's detail: gone: " + detail
	for _, tc := range []struct {
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		name  string
		role  claim.Role
		ended supervise.ClaimState
		want  []toldNotice
	}{
		{name: "a phase worker, whose failure holds nothing", role: claim.RolePlanner, ended: supervise.StateExhausted, want: []toldNotice{
			{outbox: string(record.OutboxKindNotice), kind: "worker-died"},
		}},
		// An architect that dies in its turn charges its deaths, not its failed launches, and the daemon launches
		// it again. Its deaths at the limit queue one notice, which for the tree's own architect stays on its issue.
		{name: "the tree's own architect, which the daemon keeps launching", role: claim.RoleArchitect, ended: supervise.StateLaunching, want: []toldNotice{
			{outbox: string(record.OutboxKindNotice), kind: "worker-died"},
=======
		name string
		role claim.Role
		want []toldNotice
		// asks reports whether the failure asks the root's assignee a question in place of any notice.
		asks bool
	}{
		{name: "a phase worker, whose failure holds nothing", role: claim.RolePlanner, want: []toldNotice{
			{outbox: "notice", kind: "worker-died"},
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		}},
		// The tree's own architect is its root's architect, and a root has no architect above it: its end with a
		// failure budget spent asks the root's assignee one question, and no worker-died notice goes beside it
		// (workflow's askRootRanOut). The question's cause says what killed it.
		{name: "the tree's own architect", role: claim.RoleArchitect, asks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			w := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}
			sup.OnDurableState(w.claimDurableState)
			st := outboxTreeStore(t, pool, issue.Tree)
			onTheClaimsStore(sup, st, false)
			st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
			token, err := claim.NewToken("legion", issue.Key, tc.role)
			if err != nil {
				t.Fatal(err)
			}
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: tc.role, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
				t.Fatalf("spawn the %s: %v", tc.role, err)
			}
			for death := 1; death <= sup.deps.Limits.LaunchFailures; death++ {
				generation := machine.Claim().Generation
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: token, Generation: generation},
					supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-1", SessionFile: "/tmp/ses-1.jsonl", CapabilityHash: []byte("capability")},
					supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-1"},
					supervise.StreamTurnStart{Claim: token},
				} {
					if err := machine.Handle(ctx, ev); err != nil {
						t.Fatalf("death %d: bring the %s into a turn: handle %T: %v", death, tc.role, ev, err)
					}
				}
				if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now(), Detail: detail, OutOfMemory: true,
					Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 19 << 30},
				}}); err != nil {
					t.Fatalf("death %d of the %s: %v", death, tc.role, err)
				}
			}
			if got := machine.Claim(); got.State != tc.ended || cmp.Or(got.FailureCause, got.PendingCause) != supervise.CauseDied {
				t.Fatalf("after its deaths ran out the %s is %s with cause %q and pending cause %q, want %s for its deaths",
					tc.role, got.State, got.FailureCause, got.PendingCause, tc.ended)
			}
			if got := machine.Claim(); got.LastDeathCause != death || got.ArchitectExitStreak != 0 {
				t.Fatalf("after its deaths the %s keeps the death %q and the exit streak %d, want %q and no streak",
					tc.role, got.LastDeathCause, got.ArchitectExitStreak, death)
			}
			if tc.asks {
				var asked []string
				testwait.Eventually(t, "the failure's question to be written", func() bool {
					asked = plainCauseQuestions(t, pool)
					return len(asked) > 0
				})
				if told := plainCauseNotices(t, pool); len(asked) != 1 || !strings.Contains(asked[0], death) || len(told) != 0 {
					t.Fatalf("the failure wrote the questions %q and the notices %+v, want one question whose cause says %q and no notice",
						asked, told, death)
				}
				return
			}

			told := plainCauseNotices(t, pool)
			if len(tc.want) > 0 {
				testwait.Eventually(t, "the failure's notices to be written", func() bool {
					told = plainCauseNotices(t, pool)
					return len(told) >= len(tc.want)
				})
			}
			if len(told) != len(tc.want) {
				t.Fatalf("the failure wrote %+v, want the notices %+v", told, tc.want)
			}
			for i, want := range tc.want {
				got := told[i]
				if got.outbox != want.outbox || got.kind != want.kind {
					t.Errorf("notice %d is a %s %s, want a %s %s", i, got.outbox, got.kind, want.outbox, want.kind)
					continue
				}
				if got.failure == nil || got.failure.Death != death {
					t.Errorf("the %s %s carries the failure %+v, want failure.death %q", got.outbox, got.kind, got.failure, death)
				}
			}
		})
	}
}

func plainCauseNotices(t *testing.T, pool *store.Pool) []toldNotice {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id, kind, issue, payload from outbox where kind in ($1, $2) order by id",
		string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	var told []toldNotice
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a notice row: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		var notice record.Notice
		switch p := payload.(type) {
		case record.Notice:
			notice = p
		case record.ControllerNotice:
			notice = record.Notice(p)
		default:
			t.Fatalf("notice row %d decodes as %T", row.ID, payload)
		}
		if notice.Kind == "held" || notice.Kind == "worker-died" {
			told = append(told, toldNotice{outbox: string(row.Kind), kind: string(notice.Kind), failure: notice.Failure})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	return told
}

// plainCauseQuestions answers the bodies of the questions to an issue's assignee the outbox holds.
func plainCauseQuestions(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id, kind, issue, payload from outbox where kind = $1 order by id",
		string(record.OutboxKindDispatchMessage))
	if err != nil {
		t.Fatalf("read the message rows: %v", err)
	}
	defer rows.Close()
	var asked []string
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a message row: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode message row %d: %v", row.ID, err)
		}
		if post, ok := payload.(record.MessagePost); ok && post.AssigneeDelivery != nil {
			asked = append(asked, post.Body)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the message rows: %v", err)
	}
	return asked
}
