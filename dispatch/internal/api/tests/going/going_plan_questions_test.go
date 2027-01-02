//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/going"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/goingplan"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
)

func e4Claim(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	args, err := json.Marshal(map[string]string{"issue": issue})
	if err != nil {
		t.Fatal(err)
	}
	return agentwire.PlanChange{Tool: "dispatch_claim", Arguments: args}
}

const questionClaimSQL = `update issues set
	claimed_by = case when $2::text = '' then null else jsonb_build_object('kind', split_part($2, ':', 1), 'id', split_part($2, ':', 2)) end,
	claimed_at = case when $2::text = '' then null else now() end where key = $1`

const failingListenerWords = "ghs_" + "canaryOfTheListenersFailure"

type claimQuestionListener struct {
	url   string
	asked chan string
	hook  atomic.Pointer[func(context.Context, string) error]
	free  atomic.Int32
}

func newClaimQuestionListener(t *testing.T) *claimQuestionListener {
	t.Helper()
	listener := &claimQuestionListener{asked: make(chan string, 64)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if r.Method != http.MethodGet || !found {
			http.NotFound(w, r)
			return
		}
		listener.asked <- session
		if hook := listener.hook.Load(); hook != nil {
			if err := (*hook)(r.Context(), session); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if session == "s-failing" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"`+failingListenerWords+`"}`)
			return
		}
		apitest.WriteSessionRecord(t, w, `[{"session_id":"s-live","title":"working"},{"session_id":"s-live-2","title":"working"},{"session_id":"s-live-3","title":"working"}]`, session)
	}))
	testcleanup.Add(t, server.Close)
	listener.url = server.URL
	return listener
}

func (l *claimQuestionListener) watch(t *testing.T, database *store.Store, run, issue string, moves []string) {
	t.Helper()
	var moved atomic.Int32
	hook := func(ctx context.Context, _ string) error {
		if _, err := database.Pool.Exec(ctx, `select 1 from going_runs where id = $1::uuid for no key update nowait`, run); err != nil {
			t.Errorf("lock the run's row while the listener is asked: %v", err)
		} else {
			l.free.Add(1)
		}
		var readErr error
		var open []string
		testwait.Until(t, "the listener question to hold no open transaction", func() ([]string, bool) {
			if ctx.Err() != nil {
				return open, true
			}
			readErr = database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state || ': ' || left(query, 120)), '{}')
				from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
					and backend_type = 'client backend' and xact_start is not null`).Scan(&open)
			return open, readErr != nil || len(open) == 0
		})
		if readErr != nil {
			t.Errorf("look for an open transaction while the listener is asked: %v", readErr)
			return readErr
		}
		if len(open) != 0 {
			t.Errorf("the listener was asked while transactions stood open: %q", open)
			return ctx.Err()
		}
		if next := int(moved.Add(1)) - 1; next < len(moves) {
			_, err := database.Pool.Exec(ctx, questionClaimSQL, issue, moves[next])
			return err
		}
		return nil
	}
	l.hook.Store(&hook)
}

func (l *claimQuestionListener) requireAsked(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for len(l.asked) > 0 {
		got = append(got, <-l.asked)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the listener was asked about %v, want %v", got, want)
	}
	if free := int(l.free.Load()); free != len(want) {
		t.Errorf("the run's row was free at %d of %d listener questions", free, len(want))
	}
}

func TestE4PlanJudgesASessionHoldersClaimByTheListenersAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, holder string
		moves, asked []string
		refusal      string
	}{
		{"a live holder keeps the issue", "s-live", nil, []string{"s-live"}, "the issue's claim is held by someone else"},
		{"a gone holder holds nothing", "s-gone", nil, []string{"s-gone"}, ""},
		{"a holder that releases while the listener is asked holds nothing", "s-live", []string{""}, []string{"s-live"}, ""},
		{"a holder that moves once is judged again", "s-live", []string{"session:s-gone"}, []string{"s-live", "s-gone"}, ""},
		{"a holder that moves twice is refused as contended", "s-live", []string{"session:s-live-2", "session:s-live-3"}, []string{"s-live", "s-live-2"}, "the issue's claim changed while the plan was checked"},
		{"a holder that moves to a person is refused", "s-live", []string{"user:carol"}, []string{"s-live"}, "the issue's claim is held by someone else"},
		{"a holder that moves to the caller permits the claim", "s-live", []string{"user:bob"}, []string{"s-live"}, ""},
		{"a failed read of a former holder does not refuse the next holder", "s-failing", []string{"session:s-gone"}, []string{"s-failing", "s-gone"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			mux, db, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			issue := testserver.CreateTestIssue(t, mux, "TAKE", "Held by a session")
			testserver.SeedMember(t, db, deps, "bob", "full", "")
			apitest.SeedExec(t, db, "give the issue's claim to a session", questionClaimSQL, issue, "session:"+tc.holder)
			id := e4StartRun(t, mux, db, "bob")
			listener.watch(t, db, id, issue, tc.moves)
			client, req := testserver.E4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim the held issue", Changes: []agentwire.PlanChange{e4Claim(t, issue)}}
			reply, err := client.Call(testwait.Context(t), req)
			if tc.refusal != "" {
				e4RequirePlanRefusal(t, reply, err, apicode.AgentCallRefused.FrameName(), "")
				var refused *agentwire.Error
				if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
					t.Errorf("refusal %v, want %q", err, tc.refusal)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			} else {
				if err != nil || reply.Status != http.StatusOK {
					t.Fatalf("status=%d body=%s err=%v, want the stored plan", reply.Status, reply.Body, err)
				}
				apitest.SeedExec(t, db, "change the holder before replaying the saved step", questionClaimSQL, issue, "session:s-live")
				replayed, err := client.Call(testwait.Context(t), req)
				if err != nil || replayed.Status != http.StatusOK || !slices.Equal(replayed.Body, reply.Body) {
					t.Errorf("saved step replay = %+v, %v; want the original answer without another listener question", replayed, err)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
			}
			listener.requireAsked(t, tc.asked...)
		})
	}
}

func TestTheApprovalAsksTheListenerWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		moves, asked []string
		contended    bool
	}{
		{"the holder stays gone", nil, []string{"s-gone"}, false},
		{"the holder moves once", []string{"session:s-gone-2"}, []string{"s-gone", "s-gone-2"}, false},
		{"the holder moves twice", []string{"session:s-gone-2", "session:s-gone-3"}, []string{"s-gone", "s-gone-2"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Held by a session that is gone")
			apitest.SeedExec(t, w.Db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-gone")
			path, _ := w.Propose(t, "Claim the issue", e4Claim(t, issue))
			plan := w.ReadPlan(t, path)
			<-listener.asked
			listener.watch(t, w.Db, plan.Run, issue, tc.moves)
			review := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			if tc.contended {
				apitest.RequireCommandStatus(t, "refuse a twice-moved claim", review, http.StatusBadRequest)
				if !strings.Contains(review.Body.String(), "the issue's claim changed while the plan was checked") {
					t.Errorf("refusal = %s, want the contended claim", review.Body)
				}
				stored := w.ReadPlan(t, path)
				if stored.Version != plan.Version || stored.State != "waiting" {
					t.Errorf("the contended approval changed its plan: %+v", stored)
				}
			} else {
				apitest.RequireCommandStatus(t, "review the claim", review, http.StatusOK)
				stored := w.ReadPlan(t, path)
				want := "approved"
				if len(tc.moves) > 0 {
					want = "waiting"
					if stored.Rows[0].Claim == nil || stored.Rows[0].Claim.ID != "s-gone-2" {
						t.Errorf("the refreshed claim = %+v, want s-gone-2", stored.Rows[0].Claim)
					}
				}
				if stored.State != want {
					t.Errorf("reviewed plan state = %s, want %s", stored.State, want)
				}
			}
			listener.requireAsked(t, tc.asked...)
		})
	}
}

func TestAnApprovedClaimAsksTheListenerWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	const renamed = "Renamed while the listener is asked"
	for _, tc := range []struct {
		name   string
		moves  []string
		lands  bool
		holder string
	}{
		{"the holder stays gone", nil, true, apitest.CommandWitnessAlice},
		{"the holder releases the issue", []string{""}, false, ""},
		{"a live session takes the issue", []string{"session:s-live"}, false, "s-live"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Held by a session that is gone")
			apitest.SeedExec(t, w.Db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-gone")
			path, client := w.Propose(t, "Claim the issue", e4Claim(t, issue))
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the claim", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			<-listener.asked
			<-listener.asked
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			listener.watch(t, w.Db, plan.Run, issue, tc.moves)
			watched := *listener.hook.Load()
			hook := func(ctx context.Context, session string) error {
				rename := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]string{"title": renamed}, "")
				answer := httptest.NewRecorder()
				w.Alice.ServeHTTP(answer, rename.WithContext(ctx))
				if answer.Code != http.StatusOK {
					t.Errorf("rename the issue while the listener is asked: HTTP %d %s", answer.Code, answer.Body)
				}
				return watched(ctx, session)
			}
			listener.hook.Store(&hook)
			row := run.Rows[0]
			answer, err := client.Call(testwait.Context(t), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			if !tc.lands {
				apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
			} else if err != nil || answer.Status != http.StatusOK {
				t.Fatalf("run the approved claim: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			var title, holder string
			if err := w.Db.Pool.QueryRow(t.Context(), `select title, coalesce(claimed_by->>'id', '') from issues where key = $1`, issue).Scan(&title, &holder); err != nil {
				t.Fatal(err)
			}
			if title != renamed || holder != tc.holder {
				t.Errorf("the issue is %q with the holder %q, want %q with %q", title, holder, renamed, tc.holder)
			}
			listener.requireAsked(t, "s-gone")
		})
	}
}

func TestE4PlanAnswersAFailedHolderReadOverAClaimThatMoved(t *testing.T) {
	t.Parallel()
	listener := newClaimQuestionListener(t)
	mux, db, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.url})
	first := testserver.CreateTestIssue(t, mux, "TAKE", "Its holder moves while the listener is asked")
	second := testserver.CreateProjectIssue(t, mux, "TAKE", "Its holder cannot be read", "")
	testserver.SeedMember(t, db, deps, "bob", "full", "")
	apitest.SeedExec(t, db, "give the first claim to a session", questionClaimSQL, first, "session:s-gone")
	apitest.SeedExec(t, db, "give the second claim to a session", questionClaimSQL, second, "session:s-failing")
	id := e4StartRun(t, mux, db, "bob")
	listener.watch(t, db, id, first, []string{"session:s-live"})
	client, req := testserver.E4Lease(t, served, id)
	req.Proposal = &agentwire.PlanProposal{Summary: "Claim the two held issues", Changes: []agentwire.PlanChange{e4Claim(t, first), e4Claim(t, second)}}
	reply, err := client.Call(testwait.Context(t), req)
	e4RequirePlanRefusal(t, reply, err, apicode.AgentCallRefused.FrameName(), "")
	var refused *agentwire.Error
	if !errors.As(err, &refused) || !strings.Contains(refused.Message, "change 0 (dispatch_claim): the issue's claim is held by someone else") {
		t.Errorf("refusal %v, want the first row's held claim before the second row's failed read", err)
	}
	e4RequirePlanCounts(t, db, id, e4PlanCounts{})
	listener.requireAsked(t, "s-gone", "s-failing", "s-live")
}

func TestPlanAndApprovalAnswerTheFirstClaimsFailedReadBeforeALaterRefusal(t *testing.T) {
	t.Parallel()
	for _, approval := range []bool{false, true} {
		t.Run(map[bool]string{false: "plan call", true: "approval"}[approval], func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			document := testserver.SeedCommandDocument(t, w)
			first := testserver.CreateProjectIssue(t, w.Alice, apitest.CommandWitnessProject, "The first row's listener read fails", "")
			args := document.DirectEdit()
			args["artifact"] = document.Artifact
			edit := agentwire.PlanChange{Tool: testserver.CommandDocumentEditTool, Arguments: apitest.CommandJSON(t, args)}
			apitest.SeedExec(t, w.Db, "give the first claim to a session", questionClaimSQL, first, "session:s-gone")
			if approval {
				path, _ := w.Propose(t, "Claim the first issue and edit the second", e4Claim(t, first), edit)
				plan := w.ReadPlan(t, path)
				<-listener.asked
				apitest.SeedExec(t, w.Db, "the first row's holder can no longer be read", questionClaimSQL, first, "session:s-failing")
				apitest.SeedExec(t, w.Db, "close the second row's issue", `update issues set closed_at = now() where key = $1`, document.Issue)
				listener.watch(t, w.Db, plan.Run, "", nil)
				review := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true})
				apitest.RequireCommandStatus(t, "answer the first row's unavailable listener", review, http.StatusServiceUnavailable)
				if code, text := testserver.RefusalOf(t, review); code != "ENVOY_UNAVAILABLE" || text != "the Envoy listener did not say whether session s-failing is still working" {
					t.Errorf("refusal = %s, want ENVOY_UNAVAILABLE in Dispatch's own words", review.Body)
				}
				if stored := w.ReadPlan(t, path); stored.Version != plan.Version {
					t.Errorf("the failed approval changed its plan: %+v", stored)
				}
			} else {
				apitest.SeedExec(t, w.Db, "the first row's holder cannot be read", questionClaimSQL, first, "session:s-failing")
				apitest.SeedExec(t, w.Db, "close the second row's issue", `update issues set closed_at = now() where key = $1`, document.Issue)
				id := e4StartRun(t, w.Alice, w.Db, apitest.CommandWitnessAlice)
				listener.watch(t, w.Db, id, "", nil)
				client, req := testserver.E4Lease(t, w.Server, id)
				req.Proposal = &agentwire.PlanProposal{Summary: "Claim the first issue and edit the second", Changes: []agentwire.PlanChange{e4Claim(t, first), edit}}
				reply, err := client.Call(testwait.Context(t), req)
				e4RequirePlanRefusal(t, reply, err, apicode.AgentCallFailed.FrameName(), "")
				if answered := fmt.Sprintf("%+v %#v", reply, err); strings.Contains(answered, failingListenerWords) {
					t.Errorf("the plan call's refusal repeats the listener's words: %s", answered)
				}
				e4RequirePlanCounts(t, w.Db, id, e4PlanCounts{})
			}
			listener.requireAsked(t, "s-failing")
		})
	}
}

func TestClaimPermittedAsksTheTakingRuleBeforeItUsesAHolderRead(t *testing.T) {
	t.Parallel()
	claim := model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-unread"}, At: time.Now()}
	b := going.NewPlanBackendForTest(going.PlanBackendFieldsForTest{
		Writer: core.IssueWriter{Actor: model.Actor{Kind: "user", ID: "bob"}, Credential: core.PersonCredentialForTest},
		Holders: map[string]going.PlanHolder{"TAKE-1": *going.NewPlanHolderForTest(issuekit.PlanHolderFieldsForTest{
			Judged: issuekit.Judgement{Holder: &claim}, Err: errors.New("the listener did not answer"),
		})},
	})
	if err := going.PlanBackendClaimPermittedForTest(b, model.Issue{Key: "TAKE-1", Claim: &claim}, true); err != nil {
		t.Errorf("a person-scope release whose holder read failed: %v, want it permitted", err)
	}
}

func TestE4PlanReadsAHolderOnlyOfAVisibleIssueOnceAndForAnAcceptedProposal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refusal string
		asked         []string
		changes       func(t *testing.T, visible, private string) []agentwire.PlanChange
	}{
		{"a private issue", going.PlanTargetRefusal().Reason, nil,
			func(t *testing.T, _, private string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, private)}
			}},
		{"a key no issue has", going.PlanTargetRefusal().Reason, nil,
			func(t *testing.T, _, _ string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, "TAKE-999")}
			}},
		{"more changes than a plan holds", "a plan needs 1 to 50 changes; got 51", nil,
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				changes := make([]agentwire.PlanChange, 51)
				for index := range changes {
					changes[index] = e4Claim(t, visible)
				}
				return changes
			}},
		{"an argument Build refuses", `unknown argument "bogus"`, nil,
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				args, err := json.Marshal(map[string]any{"issue": visible, "bogus": true})
				if err != nil {
					t.Fatal(err)
				}
				return []agentwire.PlanChange{e4Claim(t, visible), {Tool: "dispatch_claim", Arguments: args}}
			}},
		{"two changes naming one issue", "the issue's claim is held by someone else", []string{"s-live"},
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, visible), e4Claim(t, visible)}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			mux, db, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			visible := testserver.CreateTestIssue(t, mux, "TAKE", "Held by a session")
			private := testserver.CreateTestIssue(t, mux, "VAULT", "Private and held by a session")
			apitest.SeedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
			testserver.SeedMember(t, db, deps, "bob", "full", "")
			for _, issue := range []string{visible, private} {
				apitest.SeedExec(t, db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-live")
			}
			id := e4StartRun(t, mux, db, "bob")
			listener.watch(t, db, id, "", nil)
			client, req := testserver.E4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim held issues", Changes: tc.changes(t, visible, private)}
			reply, err := client.Call(testwait.Context(t), req)
			e4RequirePlanRefusal(t, reply, err, apicode.AgentCallRefused.FrameName(), "")
			var refused *agentwire.Error
			if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
				t.Errorf("refusal %v, want %q", err, tc.refusal)
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			listener.requireAsked(t, tc.asked...)
		})
	}
}

func TestThePlansRefusalOfAClearedPriorityNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	hidden := testserver.CreateTestIssue(t, w.Alice, "VAULT", "At once, in a private project")
	seen := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "At once, in a public project")
	between := w.NewChild(t, "Between the private issue and the one to clear", hidden)
	apitest.SeedExec(t, w.Db, "give both roots the priority zero", `update issues set priority = 0 where parent_key is null`)
	apitest.SeedExec(t, w.Db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessAlice)
	token := apitest.MintPersonalToken(t, w.Bob, "", "a token without p0", []string{model.ScopePerson}).Token
	for _, row := range []struct {
		title, parent string
		detaches      bool
		named         string
	}{
		{"below the private issue, the priority alone", hidden, false, "an ancestor"},
		{"below the private issue, the parent too", hidden, true, "an ancestor"},
		{"two below the private issue, the priority alone", between, false, "an ancestor"},
		{"below the public issue, the priority alone", seen, false, seen},
	} {
		issue := apitest.CreatedIssue(t, row.title, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.CommandWitnessProject, "title": row.title, "parent": row.parent, "priority": 2, "force": true}, "")).Key
		propose := func(priority any) (string, error) {
			fields := map[string]any{"issue": issue, "priority": priority}
			if row.detaches {
				fields["parent"] = nil
			}
			arguments, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			run, _, err := proposeChange(t, w, token, agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: arguments})
			return apitest.CommandBarRuns + "/" + run, err
		}
		stop := func(path string) {
			apitest.RequireTaken(t, "stop the run", apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
		}
		requireNamed := func(what, said string) {
			if !strings.Contains(said, "would take priority 0 from "+row.named+",") || strings.Contains(said, hidden) {
				t.Errorf("%s: %s is refused by %q, want it to name %s and never %s", row.title, what, said, row.named, hidden)
			}
		}

		path, err := propose(nil)
		apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
		requireNamed("the proposed clear", err.Error())
		stop(path)

		path, err = propose(1)
		if err != nil {
			t.Fatalf("%s: propose the priority 1: %v", row.title, err)
		}
		plan := apitest.DecodeBody[goingplan.Plan](t, apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, ""))
		edited := apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/plan-review", map[string]any{
			"decision": "approve", "plan": plan.Number, "version": plan.Version,
			"rows": []any{map[string]any{"row": 0, "tick": true, "values": map[string]any{"priority": nil}}},
		}, "")
		apitest.RequireRefused(t, edited, http.StatusBadRequest, apicode.GoingPlanReviewInput.Name())
		requireNamed("the clear of a review", edited.Body.String())
		stop(path)
	}
}
