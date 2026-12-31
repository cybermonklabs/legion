package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestScratchTester2AnOldHookPromptOnceTheWorkCameBackAgain(t *testing.T) {
	t.Parallel()
	const implement, fail = "implement", "fail"
	both := func(implementer, tester bool) map[claim.Role]bool {
		return map[claim.Role]bool{claim.RoleImplementer: implementer, claim.RoleTester: tester}
	}
	for _, tc := range []struct {
		name  string
		after []string
		sent  []map[claim.Role]bool
	}{
		{"back once", nil, []map[claim.Role]bool{both(true, true)}},
		{"back twice", []string{implement, fail}, []map[claim.Role]bool{both(false, false), both(true, true)}},
		{"back three times", []string{implement, fail, implement, fail}, []map[claim.Role]bool{both(false, false), both(false, false), both(true, true)}},
		{"back twice, then the implementer finished", []string{implement, fail, implement}, []map[claim.Role]bool{both(false, false), both(false, true)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, pool, records := context.Background(), isolatedOutboxPool(t), record.NewStore()
			listener := newListenerStandIn(t, 0, "")
			logs := &syncBuffer{}
			runner, _ := runnerOn(t, pool, records, phase.Implementing, "in_progress", listener.publisher, slog.New(slog.NewTextHandler(logs, nil)))
			holdSlot(t, pool, "LEGION-208")
			clock := time.Now().UTC().Truncate(time.Microsecond)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.MarkRunStarted(ctx, tx, "LEGION-208", 1, "LEGION-208", clock.Add(-3*time.Hour), false); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets", Number: 86,
					Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: clock, Failing: []string{}, CheckRuns: []record.AttemptRun{}, Generation: 1})
			}); err != nil {
				t.Fatal(err)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Clock: func() time.Time { return clock },
				Hooks: []workflow.Hook{{Name: "back", On: workflow.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer, claim.RoleTester}, Prompt: "Read the failing check first."}},
			}, quietLogger(), workflowtest.Core)
			n := 0
			finish := func(role claim.Role, verdict string) {
				t.Helper()
				n++
				clock = clock.Add(time.Minute)
				applyCompletion(t, pool, fmt.Sprintf("done-%d", n), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: role,
					Claim: mustClaimToken(t, "LEGION-208", role), Summary: "work", Verdict: verdict, Commit: "sha-1",
					HandoffRecord: fmt.Sprintf("r-%d", n), HandoffVersion: n}, engine)
			}
			at := func() phase.Phase { return readIssue(t, pool, "LEGION-208").Phase }
			finish(claim.RoleImplementer, "")
			if at() != phase.Testing {
				t.Fatalf("UNKNOWN: the issue stands in %s, want testing", at())
			}
			finish(claim.RoleTester, "fail")
			if at() != phase.Implementing {
				t.Fatalf("UNKNOWN: the issue stands in %s, want implementing", at())
			}
			for _, step := range tc.after {
				if step == implement {
					finish(claim.RoleImplementer, "")
				} else {
					finish(claim.RoleTester, "fail")
				}
			}

			type prompt struct {
				id    int64
				role  claim.Role
				round int
			}
			var prompts []prompt
			rounds := map[claim.Role]int{}
			rows, err := pool.Query(ctx, `select id, payload->>'role' from outbox where issue = 'LEGION-208' and kind = $1 order by id`, string(record.OutboxKindHookPrompt))
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id int64
				var role string
				if err := rows.Scan(&id, &role); err != nil {
					t.Fatal(err)
				}
				prompts = append(prompts, prompt{id, claim.Role(role), rounds[claim.Role(role)]})
				rounds[claim.Role(role)]++
			}
			if len(prompts) != 2*len(tc.sent) || rounds[claim.RoleImplementer] != len(tc.sent) || rounds[claim.RoleTester] != len(tc.sent) {
				t.Fatalf("UNKNOWN: the hook queued %v, want one prompt for each of the two roles in each of %d rounds", prompts, len(tc.sent))
			}
			service := listener.answersAsRoleService(answeredTaken)
			service.holderTakes()
			base := clock
			for _, p := range prompts {
				token := string(mustClaimToken(t, "LEGION-208", p.role))
				listener.holds(token, "ses_live")
				count := func() int {
					n := 0
					for _, sent := range listener.publishes() {
						if sent.Topic == notify.RoleTopicPrefix+token {
							n++
						}
					}
					return n
				}
				before, logged := count(), len(logs.String())
				runner.now = func() time.Time { return base }
				runRowAt(t, runner, p.id, time.Minute)
				sent := count() - before
				_, waits := outboxRowOf(t, pool, p.id)
				line := logs.String()[logged:]
				t.Logf("MARK %s / round %d / %s: sent %d, waits %t", tc.name, p.round+1, p.role, sent, waits)
				want := 0
				if tc.sent[p.round][p.role] {
					want = 1
				}
				if sent != want || waits {
					t.Errorf("round %d: the %s's prompt went out %d times and waits: %t, want %d and finished; log %s", p.round+1, p.role, sent, waits, want, line)
				}
				if want == 0 && sent == 0 && !strings.Contains(line, "the "+string(p.role)+" finished a run of its step that started after the hook fired") {
					t.Errorf("round %d: the log does not name why the %s's prompt ended: %s", p.round+1, p.role, line)
				}
			}
		})
	}
}
