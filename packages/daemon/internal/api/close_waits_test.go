package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheStateRouteAndEventsAgreeOnWhichClosesWait(t *testing.T) {
	st := testpg.CloneStore(t, "legion_api_test")
	records := record.NewStore()
	records.PublishState("5e0c8a7d-2b4f-4d61-9c3e-8f1a6b2d7e94", nil)
	engine := workflow.New(records, workflow.Config{Project: pullRequestsProject}, nil, workflowtest.Core)
	st.Pool().ObserveIssueWrites(engine.RefreshCloseWaits)
	handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool(), OperatorToken: pullRequestsOperator}).Handler
	ctx := pg.InClass(t.Context(), pg.ClassFacts)

	contract := api.NumberedEntries()
	current := contract[len(contract)-1].Number
	assertView := func(t *testing.T, key, want string, caller int) {
		t.Helper()
		var state struct {
			Issues map[string]map[string]json.RawMessage `json:"issues"`
		}
		body := stateServedAt(t, handler, "/legion/v1/state?view=observed", caller)
		if err := json.Unmarshal(body, &state); err != nil {
			t.Fatal(err)
		}
		issue, found := state.Issues[key]
		if !found || string(issue["closeWaits"]) != want {
			t.Fatalf("contract %d: %s found=%t, closeWaits=%q, want %q", caller, key, found, issue["closeWaits"], want)
		}
	}
	assertRequester := func(t *testing.T, key, want string, caller int) {
		t.Helper()
		var state struct {
			Issues map[string]struct {
				Requester string `json:"closeWaitRequester"`
			} `json:"issues"`
		}
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/state?view=observed", caller), &state); err != nil {
			t.Fatal(err)
		}
		if issue, ok := state.Issues[key]; !ok || issue.Requester != want {
			t.Fatalf("%s's closeWaitRequester = %q (present %t), want %q at contract %d", key, issue.Requester, ok, want, caller)
		}
	}
	assertChanges := func(t *testing.T, key, want string) {
		t.Helper()
		var changes string
		err := st.Pool().QueryRow(ctx, `select coalesce(string_agg((change->'old')::text || '->' || (change->'new')::text, ',' order by id), '')
			from outbox cross join lateral jsonb_array_elements(payload->'changes') change
			where kind = $1 and payload->>'issue' = $2 and change->>'field' = 'closeWaits'`, record.OutboxKindStateChange, key).Scan(&changes)
		if err != nil || changes != want {
			t.Fatalf("%s's closeWaits changes = %q, %v; want %q", key, changes, err, want)
		}
	}
	commit := func(t *testing.T, write func(context.Context, pgx.Tx) error) {
		t.Helper()
		if err := store.TransactScoped(ctx, st.Pool(), "write the close-wait inputs", treelock.Exclusive(), write); err != nil {
			t.Fatal(err)
		}
	}

	for i, tc := range []struct {
		name            string
		verifying, next bool
		at              phase.Phase
		pull            record.PullRequestState
		request         claim.Role
		person          string
		waits           bool
		boot            bool
		legacy          bool
	}{
		{name: "ordinary issue"},
		{name: "verifying", verifying: true, waits: true},
		{name: "own merge before verifying", pull: record.PullRequestMerged, waits: true},
		{name: "a closed issue does not wait for its own merge", at: phase.Done, pull: record.PullRequestMerged},
		{name: "controller's next change before a pull request", next: true, request: claim.RoleController},
		{name: "controller's next change after a pull request opens", next: true, request: claim.RoleController, pull: record.PullRequestOpen, waits: true},
		{name: "the person's next change before a pull request", next: true, request: record.RequesterPerson, person: "the-asker", waits: true},
		{name: "a held change still names its requester", at: phase.Held, next: true, request: record.RequesterPerson, person: "the-asker", waits: true},
		{name: "the operator's unnamed request before a pull request", next: true, request: record.RequesterPerson, waits: true},
		{name: "next change with no requester or pull request", next: true},
		{name: "boot backfills a change with a recorded initiator", boot: true, next: true, request: record.RequesterPerson, person: "the-asker", waits: true},
		{name: "boot backfills a legacy change without naming a carried requester", boot: true, next: true, request: record.RequesterPerson, person: "the-asker", waits: true, legacy: true},
		{name: "boot backfills a next change with no requester or pull request", boot: true, next: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := fmt.Sprintf("LEGION-%d", 570+i)
			issue := record.Issue{Key: key, Tree: key, Project: pullRequestsProject, Title: key, Phase: phase.Implementing,
				Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
			if tc.at != "" {
				issue.Phase = tc.at
			}
			if tc.at == phase.Done {
				issue.Status, issue.DispatchStatus = "done", "done"
			}
			if tc.next {
				issue.NextChange = issue.Generation
			}
			commit(t, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
			})
			assertView(t, key, "", current)
			assertChanges(t, key, "")
			write := func(ctx context.Context, tx pgx.Tx) error {
				if tc.verifying {
					issue.OwnState = record.IssueVerifying
					return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Verifying})
				}
				if tc.request != "" {
					request := record.Defect{Issue: key, Generation: issue.Generation, Kind: record.DefectKindRequest,
						Text: "Please revise the change.", Role: tc.request, Person: tc.person, CarriedBy: issue.Generation, ReportedAt: pullRequestsNow}
					id, err := records.PutDefect(ctx, tx, request)
					if err != nil {
						return err
					}
					if !tc.legacy {
						issue.NextChangeRequestID = id
						if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase}); err != nil {
							return err
						}
					}
				}
				if tc.pull == "" {
					return nil
				}
				pr := record.PullRequest{Issue: key, Repo: issue.Repo, Number: i + 1, Base: "main", Branch: claim.IssueBranch(key),
					HeadSHA: "head", State: tc.pull, Generation: int64(issue.Generation), HeadUpdatedAt: pullRequestsNow}
				if tc.pull == record.PullRequestMerged {
					pr.MergedAsOwn, pr.MergeSHA, pr.MergedAt = true, "merge", pullRequestsNow
				}
				return records.PutPullRequest(ctx, tx, pr)
			}
			if tc.boot {
				if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "update issues set observed_close_waits = null where key = $1", key); err != nil {
						return err
					}
					return write(ctx, tx)
				}); err != nil {
					t.Fatal(err)
				}
				assertView(t, key, "", current)
				assertChanges(t, key, "")
				commit(t, func(ctx context.Context, tx pgx.Tx) error {
					return engine.BackfillCloseWaits(ctx, tx, issue.Project)
				})
			} else {
				commit(t, write)
			}
			want, changes := "", ""
			if tc.waits {
				want, changes = "true", "null->true"
			}
			assertView(t, key, want, current)
			assertChanges(t, key, changes)
			wantRequester := tc.person
			if tc.legacy {
				wantRequester = ""
			}
			assertRequester(t, key, wantRequester, current)
			if wantRequester != "" {
				var published string
				if err := st.Pool().QueryRow(ctx, `select change->>'new'
					from outbox cross join lateral jsonb_array_elements(payload->'changes') change
					where kind = $1 and payload->>'issue' = $2 and change->>'field' = 'closeWaitRequester'`,
					record.OutboxKindStateChange, key).Scan(&published); err != nil || published != tc.person {
					t.Fatalf("%s's requester state event names %q, %v; want %q", key, published, err, tc.person)
				}
			}
			for _, entry := range contract {
				if entry.Slug == "close-waits" {
					assertView(t, key, "", entry.Number-1)
					assertRequester(t, key, "", entry.Number-1)
				}
			}
			if tc.request == record.RequesterPerson {
				closer := tc.person
				if closer == "" {
					closer = "another-person"
				} else {
					commit(t, func(ctx context.Context, tx pgx.Tx) error {
						_, _, err := records.CloseDefectsByPerson(ctx, tx, key, "another-person", pullRequestsNow)
						return err
					})
					assertView(t, key, "true", current)
					assertChanges(t, key, "null->true")
				}
				commit(t, func(ctx context.Context, tx pgx.Tx) error {
					_, _, err := records.CloseDefectsByPerson(ctx, tx, key, closer, pullRequestsNow)
					return err
				})
				assertView(t, key, "", current)
				assertChanges(t, key, "null->true,true->null")
				assertRequester(t, key, "", current)
			}
		})
	}
}

// An opened next-change pull request holds the close. If a later close arrived first,
// the open replays it before committing; observers must never see that intermediate wait.
func TestCloseWaitsPublishesThePullRequestStateAfterKeptReplay(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keep    bool
		state   record.PullRequestState
		waits   string
		changes int
	}{
		{name: "open without a kept close", state: record.PullRequestOpen, waits: "true", changes: 1},
		{name: "open replays a kept close", keep: true, state: record.PullRequestClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testpg.CloneStore(t, "legion_api_test")
			records := record.NewStore()
			records.PublishState("5e0c8a7d-2b4f-4d61-9c3e-8f1a6b2d7e94", nil)
			engine := workflow.New(records, workflow.Config{Project: pullRequestsProject, Clock: func() time.Time {
				return pullRequestsNow
			}}, nil, workflowtest.Core)
			st.Pool().ObserveIssueWrites(engine.RefreshCloseWaits)
			handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool(), OperatorToken: pullRequestsOperator}).Handler
			ctx := pg.InClass(t.Context(), pg.ClassFacts)
			const key, repo, number = "LEGION-590", "acme/widgets", 590
			issue := record.Issue{Key: key, Tree: key, Project: pullRequestsProject, Title: key, Phase: phase.Implementing,
				Generation: 2, NextChange: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
				Repo: repo, GitHubRepo: repo, DefaultBranch: "main"}
			if err := store.TransactScoped(ctx, st.Pool(), "record a next change", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
			}); err != nil {
				t.Fatal(err)
			}

			stream := pullRequestsNow.Add(-time.Hour)
			deliver := func(seq uint64, id string, fact intake.Fact) {
				t.Helper()
				delivery := intake.WithStreamPositionForTests(ctx, pullRequestsProject, intake.StreamPoint{Created: stream, Seq: seq}, pullRequestsNow)
				if _, err := intake.ApplyFact(delivery, st.Pool(), "github", id, fact, engine); err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
			}
			keptCount := func(want int) {
				t.Helper()
				var got int
				if err := st.Pool().QueryRow(ctx, `select count(*) from kept_pull_request_facts where number = $1`, number).Scan(&got); err != nil || got != want {
					t.Fatalf("kept facts for #%d = %d, %v; want %d", number, got, err, want)
				}
			}
			if tc.keep {
				deliver(2, "close-590", intake.PullRequestClosed{Repo: repo, Number: number, HeadSHA: "head", UpdatedAt: pullRequestsNow})
				keptCount(1)
			}
			deliver(1, "open-590", intake.PullRequestOpened{Repo: repo, Number: number, HeadSHA: "head",
				Branch: claim.IssueBranch(key), Base: "main", UpdatedAt: pullRequestsNow.Add(-time.Minute)})
			keptCount(0)
			var state record.PullRequestState
			if err := st.Pool().QueryRow(ctx, `select state from pull_requests where repo = $1 and number = $2`, repo, number).Scan(&state); err != nil || state != tc.state {
				t.Fatalf("committed pull request #%d = %q, %v; want %q", number, state, err, tc.state)
			}

			var view struct {
				Issues map[string]map[string]json.RawMessage `json:"issues"`
			}
			contract := api.NumberedEntries()
			body := stateServedAt(t, handler, "/legion/v1/state?view=observed", contract[len(contract)-1].Number)
			if err := json.Unmarshal(body, &view); err != nil {
				t.Fatal(err)
			}
			if issue, found := view.Issues[key]; !found || string(issue["closeWaits"]) != tc.waits {
				t.Errorf("published issue %s found=%t, closeWaits=%q after #%d committed %s; want %q", key, found, issue["closeWaits"], number, state, tc.waits)
			}
			var changes int
			if err := st.Pool().QueryRow(ctx, `select count(*) from outbox cross join lateral jsonb_array_elements(payload->'changes') change
				where kind = $1 and payload->>'issue' = $2 and change->>'field' = 'closeWaits'`,
				record.OutboxKindStateChange, key).Scan(&changes); err != nil || changes != tc.changes {
				t.Errorf("published %d closeWaits changes for %s, %v; want %d", changes, key, err, tc.changes)
			}
		})
	}
}
