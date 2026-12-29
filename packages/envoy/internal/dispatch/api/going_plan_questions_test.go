package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
			http.Error(w, "the registry cannot be read", http.StatusInternalServerError)
			return
		}
		writeSessionRecord(t, w, `[{"session_id":"s-live","title":"working"},{"session_id":"s-live-2","title":"working"},{"session_id":"s-live-3","title":"working"}]`, session)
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
			mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
			issue := createTestIssue(t, mux, "TAKE", "Held by a session")
			seedMember(t, db, deps, "bob", "full", "")
			seedExec(t, db, "give the issue's claim to a session", questionClaimSQL, issue, "session:"+tc.holder)
			id := e4StartRun(t, mux, db, "bob")
			listener.watch(t, db, id, issue, tc.moves)
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim the held issue", Changes: []agentwire.PlanChange{e4Claim(t, issue)}}
			reply, err := client.Call(testwait.Context(t), req)
			if tc.refusal != "" {
				e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
				var refused *agentwire.Error
				if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
					t.Errorf("refusal %v, want %q", err, tc.refusal)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			} else {
				if err != nil || reply.Status != http.StatusOK {
					t.Fatalf("status=%d body=%s err=%v, want the stored plan", reply.Status, reply.Body, err)
				}
				seedExec(t, db, "change the holder before replaying the saved step", questionClaimSQL, issue, "session:s-live")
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
			w := newHeaderCommandWitnessWithOptions(t, testServerOptions{envoyURL: listener.url})
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Held by a session that is gone")
			seedExec(t, w.db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-gone")
			path, _ := w.propose(t, "Claim the issue", e4Claim(t, issue))
			plan := w.readPlan(t, path)
			<-listener.asked
			listener.watch(t, w.db, plan.Run, issue, tc.moves)
			review := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			if tc.contended {
				requireCommandStatus(t, "refuse a twice-moved claim", review, http.StatusBadRequest)
				if !strings.Contains(review.Body.String(), "the issue's claim changed while the plan was checked") {
					t.Errorf("refusal = %s, want the contended claim", review.Body)
				}
				stored := w.readPlan(t, path)
				if stored.Version != plan.Version || stored.State != "waiting" {
					t.Errorf("the contended approval changed its plan: %+v", stored)
				}
			} else {
				requireCommandStatus(t, "review the claim", review, http.StatusOK)
				stored := w.readPlan(t, path)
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

func TestE4PlanAnswersAFailedHolderReadOverAClaimThatMoved(t *testing.T) {
	t.Parallel()
	listener := newClaimQuestionListener(t)
	mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	first := createTestIssue(t, mux, "TAKE", "Its holder moves while the listener is asked")
	second := createProjectIssue(t, mux, "TAKE", "Its holder cannot be read", "")
	seedMember(t, db, deps, "bob", "full", "")
	seedExec(t, db, "give the first claim to a session", questionClaimSQL, first, "session:s-gone")
	seedExec(t, db, "give the second claim to a session", questionClaimSQL, second, "session:s-failing")
	id := e4StartRun(t, mux, db, "bob")
	listener.watch(t, db, id, first, []string{"session:s-live"})
	client, req := e4Lease(t, served, id)
	req.Proposal = &agentwire.PlanProposal{Summary: "Claim the two held issues", Changes: []agentwire.PlanChange{e4Claim(t, first), e4Claim(t, second)}}
	reply, err := client.Call(testwait.Context(t), req)
	e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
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
			w := newHeaderCommandWitnessWithOptions(t, testServerOptions{envoyURL: listener.url})
			document := seedCommandDocument(t, w)
			first := createProjectIssue(t, w.alice, commandWitnessProject, "The first row's listener read fails", "")
			args := document.directEdit()
			args["artifact"] = document.artifact
			edit := agentwire.PlanChange{Tool: commandDocumentEditTool, Arguments: commandJSON(t, args)}
			seedExec(t, w.db, "give the first claim to a session", questionClaimSQL, first, "session:s-gone")
			if approval {
				path, _ := w.propose(t, "Claim the first issue and edit the second", e4Claim(t, first), edit)
				plan := w.readPlan(t, path)
				<-listener.asked
				seedExec(t, w.db, "the first row's holder can no longer be read", questionClaimSQL, first, "session:s-failing")
				seedExec(t, w.db, "close the second row's issue", `update issues set closed_at = now() where key = $1`, document.issue)
				listener.watch(t, w.db, plan.Run, "", nil)
				review := w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true})
				requireCommandStatus(t, "answer the first row's unavailable listener", review, http.StatusServiceUnavailable)
				if !strings.Contains(review.Body.String(), "ENVOY_UNAVAILABLE") {
					t.Errorf("refusal = %s, want ENVOY_UNAVAILABLE", review.Body)
				}
				if stored := w.readPlan(t, path); stored.Version != plan.Version {
					t.Errorf("the failed approval changed its plan: %+v", stored)
				}
			} else {
				seedExec(t, w.db, "the first row's holder cannot be read", questionClaimSQL, first, "session:s-failing")
				seedExec(t, w.db, "close the second row's issue", `update issues set closed_at = now() where key = $1`, document.issue)
				id := e4StartRun(t, w.alice, w.db, commandWitnessAlice)
				listener.watch(t, w.db, id, "", nil)
				client, req := e4Lease(t, w.server, id)
				req.Proposal = &agentwire.PlanProposal{Summary: "Claim the first issue and edit the second", Changes: []agentwire.PlanChange{e4Claim(t, first), edit}}
				reply, err := client.Call(testwait.Context(t), req)
				e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallFailed, "")
				e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
			}
			listener.requireAsked(t, "s-failing")
		})
	}
}

func TestClaimPermittedAsksTheTakingRuleBeforeItUsesAHolderRead(t *testing.T) {
	t.Parallel()
	claim := model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-unread"}, At: time.Now()}
	b := &planBackend{
		writer:  issueWriter{actor: model.Actor{Kind: "user", ID: "bob"}, credential: personCredential},
		holders: map[string]planHolder{"TAKE-1": {judged: judgement{holder: &claim}, err: errors.New("the listener did not answer")}},
	}
	if err := b.claimPermitted(t.Context(), model.Issue{Key: "TAKE-1", Claim: &claim}, true); err != nil {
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
		{"a private issue", planTargetRefusal().Reason, nil,
			func(t *testing.T, _, private string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, private)}
			}},
		{"a key no issue has", planTargetRefusal().Reason, nil,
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
			mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
			visible := createTestIssue(t, mux, "TAKE", "Held by a session")
			private := createTestIssue(t, mux, "VAULT", "Private and held by a session")
			seedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
			seedMember(t, db, deps, "bob", "full", "")
			for _, issue := range []string{visible, private} {
				seedExec(t, db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-live")
			}
			id := e4StartRun(t, mux, db, "bob")
			listener.watch(t, db, id, "", nil)
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim held issues", Changes: tc.changes(t, visible, private)}
			reply, err := client.Call(testwait.Context(t), req)
			e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
			var refused *agentwire.Error
			if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
				t.Errorf("refusal %v, want %q", err, tc.refusal)
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			listener.requireAsked(t, tc.asked...)
		})
	}
}
