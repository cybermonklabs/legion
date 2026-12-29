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

func TestE4PlanJudgesASessionHoldersClaimByTheListenersAnswer(t *testing.T) {
	t.Parallel()
	const (
		heldElsewhere = "the issue's claim is held by someone else"
		contended     = "the issue's claim changed while the plan was checked"
	)
	for _, tc := range []struct {
		name, holder string
		moves, asked []string
		refusal      string
	}{
		{"a live holder keeps the issue", "s-live", nil, []string{"s-live"}, heldElsewhere},
		{"a gone holder holds nothing", "s-gone", nil, []string{"s-gone"}, ""},
		{"a holder that releases while the listener is asked holds nothing", "s-live", []string{""}, []string{"s-live"}, ""},
		{"a holder that moves to another session once is judged again", "s-live", []string{"session:s-gone"}, []string{"s-live", "s-gone"}, ""},
		{"a holder that moves twice is refused as contended", "s-live", []string{"session:s-live-2", "session:s-live-3"}, []string{"s-live", "s-live-2"}, contended},
		{"a holder that moves to a person is refused", "s-live", []string{"user:carol"}, []string{"s-live"}, heldElsewhere},
		{"a holder that moves to the caller permits the claim", "s-live", []string{"user:bob"}, []string{"s-live"}, ""},
		{"a failed read of a former holder does not refuse the next holder", "s-failing", []string{"session:s-gone"}, []string{"s-failing", "s-gone"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := make(chan string, 8)
			var move atomic.Pointer[func(context.Context) error]
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
				if r.Method != http.MethodGet || !found {
					http.NotFound(w, r)
					return
				}
				asked <- session
				if hand := move.Load(); hand != nil {
					if err := (*hand)(r.Context()); err != nil {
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
			testcleanup.Add(t, listener.Close)
			mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createTestIssue(t, mux, "TAKE", "Held by a session")
			seedMember(t, db, deps, "bob", "full", "")
			seedExec(t, db, "give the issue's claim to a session", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, issue, tc.holder)
			var run atomic.Pointer[string]
			var moved, free atomic.Int32
			hand := func(ctx context.Context) error {
				if id := run.Load(); id != nil {
					if _, err := db.Pool.Exec(ctx, `select 1 from going_runs where id = $1::uuid for no key update nowait`, *id); err != nil {
						t.Errorf("lock the run's row while the listener is asked: %v", err)
					} else {
						free.Add(1)
					}
				}
				next := int(moved.Add(1)) - 1
				if next >= len(tc.moves) {
					return nil
				}
				kind, id, held := strings.Cut(tc.moves[next], ":")
				if !held {
					_, err := db.Pool.Exec(ctx, `update issues set claimed_by = null, claimed_at = null where key = $1`, issue)
					return err
				}
				_, err := db.Pool.Exec(ctx, `update issues set claimed_by = jsonb_build_object('kind', $2::text, 'id', $3::text) where key = $1`, issue, kind, id)
				return err
			}
			move.Store(&hand)
			id := e4StartRun(t, mux, db, "bob")
			run.Store(&id)
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim the held issue", Changes: []agentwire.PlanChange{e4Claim(t, issue)}}
			reply, err := client.Call(testwait.Context(t), req)
			var sessions []string
			for len(asked) > 0 {
				sessions = append(sessions, <-asked)
			}
			if !slices.Equal(sessions, tc.asked) {
				t.Errorf("the listener was asked about %v, want %v", sessions, tc.asked)
			}
			if got := int(free.Load()); got != len(tc.asked) {
				t.Errorf("the run's row was free at %d of %d listener questions", got, len(tc.asked))
			}
			if tc.refusal != "" {
				e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
				var refused *agentwire.Error
				if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
					t.Errorf("refusal %v, want %q", err, tc.refusal)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{})
				return
			}
			if err != nil || reply.Status != http.StatusOK {
				t.Fatalf("status=%d body=%s err=%v, want the stored plan", reply.Status, reply.Body, err)
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
		})
	}
}

func TestTheApprovalAsksTheListenerWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	var check atomic.Pointer[func(context.Context)]
	var asked atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if r.Method != http.MethodGet || !found {
			http.NotFound(w, r)
			return
		}
		if probe := check.Load(); probe != nil {
			asked.Add(1)
			(*probe)(r.Context())
		}
		writeSessionRecord(t, w, `[]`, session)
	}))
	testcleanup.Add(t, listener.Close)
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{envoyURL: listener.URL})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Held by a session that is gone")
	seedExec(t, w.db, "give the issue's claim to a session", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', 's-gone'), claimed_at = now() where key = $1`, issue)
	path, _ := w.propose(t, "Claim the issue", e4Claim(t, issue))
	plan := w.readPlan(t, path)
	probe := func(ctx context.Context) {
		if _, err := w.db.Pool.Exec(ctx, `select 1 from going_runs where id = $1::uuid for no key update nowait`, plan.Run); err != nil {
			t.Errorf("lock the run's row while the approval asks the listener: %v", err)
		}
	}
	check.Store(&probe)
	review := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
	requireCommandStatus(t, "approve the claim", review, http.StatusOK)
	if asked.Load() == 0 {
		t.Fatal("the approval asked the listener nothing")
	}
}

func TestE4PlanAnswersAFailedHolderReadOverAClaimThatMoved(t *testing.T) {
	t.Parallel()
	next := map[string]string{"s-moving-1": "s-moving-2", "s-moving-2": "s-moving-3"}
	asked := make(chan string, 8)
	var move atomic.Pointer[func(context.Context, string) error]
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if r.Method != http.MethodGet || !found {
			http.NotFound(w, r)
			return
		}
		asked <- session
		if session == "s-failing" {
			http.Error(w, "the registry cannot be read", http.StatusInternalServerError)
			return
		}
		if hand := move.Load(); hand != nil && next[session] != "" {
			if err := (*hand)(r.Context(), next[session]); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		writeSessionRecord(t, w, `[{"session_id":"`+session+`","title":"working"}]`, session)
	}))
	testcleanup.Add(t, listener.Close)
	mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	moving := createTestIssue(t, mux, "TAKE", "Its holder moves while the listener is asked")
	failing := createProjectIssue(t, mux, "TAKE", "Its holder cannot be read", "")
	later := createProjectIssue(t, mux, "TAKE", "Its holder is never asked about", "")
	seedMember(t, db, deps, "bob", "full", "")
	for issue, holder := range map[string]string{moving: "s-moving-1", failing: "s-failing", later: "s-later"} {
		seedExec(t, db, "give the issue's claim to a session", `update issues
			set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, issue, holder)
	}
	hand := func(ctx context.Context, holder string) error {
		_, err := db.Pool.Exec(ctx, `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text) where key = $1`, moving, holder)
		return err
	}
	move.Store(&hand)
	id := e4StartRun(t, mux, db, "bob")
	client, req := e4Lease(t, served, id)
	req.Proposal = &agentwire.PlanProposal{Summary: "Claim the three held issues", Changes: []agentwire.PlanChange{
		e4Claim(t, moving), e4Claim(t, failing), e4Claim(t, later),
	}}
	reply, err := client.Call(testwait.Context(t), req)
	e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallFailed, "")
	e4RequirePlanCounts(t, db, id, e4PlanCounts{})
	var sessions []string
	for len(asked) > 0 {
		sessions = append(sessions, <-asked)
	}
	if want := []string{"s-moving-1", "s-failing"}; !slices.Equal(sessions, want) {
		t.Errorf("the listener was asked about %v, want %v", sessions, want)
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
		{"two changes naming one issue", "the issue's claim is held by someone else", []string{"/v1/registry/s-live"},
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, visible), e4Claim(t, visible)}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := make(chan string, 64)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked <- r.URL.Path
				session, _ := strings.CutPrefix(r.URL.Path, "/v1/registry/")
				writeSessionRecord(t, w, `[{"session_id":"s-live","title":"working"}]`, session)
			}))
			testcleanup.Add(t, listener.Close)
			mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			visible := createTestIssue(t, mux, "TAKE", "Held by a session")
			private := createTestIssue(t, mux, "VAULT", "Private and held by a session")
			seedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
			seedMember(t, db, deps, "bob", "full", "")
			for _, issue := range []string{visible, private} {
				seedExec(t, db, "give the issue's claim to a session", `update issues
					set claimed_by = jsonb_build_object('kind', 'session', 'id', 's-live'), claimed_at = now() where key = $1`, issue)
			}
			id := e4StartRun(t, mux, db, "bob")
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim held issues", Changes: tc.changes(t, visible, private)}
			reply, err := client.Call(testwait.Context(t), req)
			e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
			var refused *agentwire.Error
			if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
				t.Errorf("refusal %v, want %q", err, tc.refusal)
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			var requests []string
			for len(asked) > 0 {
				requests = append(requests, <-asked)
			}
			if !slices.Equal(requests, tc.asked) {
				t.Errorf("the listener was asked %v, want %v", requests, tc.asked)
			}
		})
	}
}
