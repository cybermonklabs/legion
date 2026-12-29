package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestEachRouteThatStoresHeadsHasItsLockBudget(t *testing.T) {
	t.Parallel()
	budgets := map[time.Duration]int{}
	unbudgetedPlans := 0
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		budget, stores := headLockBudget(route)
		plan := route.Method == http.MethodPut && (route.Pattern == "/api/v1/issues/{key}/plans/{id}" ||
			route.Pattern == "/api/v2/issues/{key}/plans/{id}")
		if plan {
			unbudgetedPlans++
			if stores || budget != 0 {
				t.Errorf("%s %s has budget %v: a plan cannot omit its binding", route.Method, route.Pattern, budget)
			}
			continue
		}
		if stores != slices.Contains(route.OwnerRules, store.OwnerStoresPullRequestHeads) {
			t.Errorf("%s %s has a lock budget: %t, against its rule to store heads", route.Method, route.Pattern, stores)
		}
		if !stores {
			continue
		}
		want := time.Second
		if route.Method == http.MethodGet {
			want = 100 * time.Millisecond
		}
		if budget != want {
			t.Errorf("%s %s waits up to %v for the locks of its heads, want %v", route.Method, route.Pattern, budget, want)
		}
		budgets[budget]++
	}
	if len(budgets) != 2 {
		t.Errorf("the lock budgets of the routes are %v, want some reads and some saves", budgets)
	}
	if unbudgetedPlans != 2 {
		t.Errorf("%d plan routes are exempt from the optional-head budget, want two", unbudgetedPlans)
	}
}

// holdHead holds pull request 61's own lock, as an open store of its head does, until release. PostgreSQL ends the hold
// after 5 s, so that a request which waits without a bound fails its test in seconds.
func holdHead(t *testing.T, rig *discoveryRig) (release func()) {
	t.Helper()
	holder, err := rig.stack.rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `set local idle_in_transaction_session_timeout = '5s'`); err != nil {
		t.Fatal(err)
	}
	if err := delivery.LockPullRequestHead(t.Context(), holder, parityRepo, 61); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// wantTheWebhookToStoreTheHead stores pull request 61's head as the intake does, once nothing holds its lock.
func wantTheWebhookToStoreTheHead(t *testing.T, rig *discoveryRig) {
	t.Helper()
	if rows := learnedHeadRows(t, rig); rows != 0 {
		t.Fatalf("%d rows of the head whose lock was held, want none", rows)
	}
	at := rig.clock.now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.stack.rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: parityRepo, Number: 61, HeadSHA: unheadedCommit, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &rig.issue, AttributionSource: "title_body", AttributionComplete: true, Title: rig.issue + " the work", EventAt: &at, CheckedAt: &at, FromEvent: true,
	}); err != nil {
		t.Fatalf("store the head as the webhook does: %v", err)
	}
	if rows := learnedHeadRows(t, rig); rows != 1 {
		t.Errorf("%d rows of the head after the webhook, want 1", rows)
	}
}

func namesHead61(issue string) string { return parityOpenPull(61, unheadedCommit, issue) }

func TestAResultsReadAnswersWhileTheHeadItStoresIsLocked(t *testing.T) {
	t.Parallel()
	rig := newStoreFailureRig(t, fixtureAppPEM(t), namesHead61)
	release := holdHead(t, rig)
	read, asked := rig.read(t, discoveryWriter, "the read behind an open store of the head")
	wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
	rig.wantStands(t, read, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
	release()
	wantTheWebhookToStoreTheHead(t, rig)
}

func TestAResultIsRecordedWhileTheHeadItStoresIsLocked(t *testing.T) {
	t.Parallel()
	rig := newStoreFailureRig(t, fixtureAppPEM(t), namesHead61)
	release := holdHead(t, rig)
	before := rig.github.snapshot()
	const second = "k1's second pass at a commit no head names"
	rig.record(t, second, "k1", "pass", unheadedCommit)
	wantAsked(t, rig.github.since(before), pullsKey(parityRepo, unheadedCommit), 1)
	var recorded int
	if err := rig.stack.rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where id = $1::uuid`, rig.ids[second]).Scan(&recorded); err != nil || recorded != 1 {
		t.Errorf("the recorded result is stored %d times, %v; want once", recorded, err)
	}
	release()
	wantTheWebhookToStoreTheHead(t, rig)
}

func TestAStatusChangeAnswersTheSameWhileTheHeadItStoresIsLocked(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	type answer struct {
		code   int
		status string
	}
	// Only the close of an issue with a merged pull request reads its checks.
	merged := func() *discoveryRig {
		t.Helper()
		rig := newStoreFailureRig(t, appKey, namesHead61)
		writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
		rig.record(t, passAtHead, "k1", "pass", headCommit)
		settleAndQuiesce(t, rig.stack.rig, rig.stack.documentClock)
		return rig
	}
	closes := func(rig *discoveryRig) answer {
		t.Helper()
		before := rig.github.snapshot()
		response := dispatchRequest(t, rig.stack.rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue, map[string]any{"status": "done"}, "alice")
		wantAsked(t, rig.github.since(before), pullsKey(parityRepo, unheadedCommit), 1)
		var status string
		if err := rig.stack.rig.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, rig.issue).Scan(&status); err != nil {
			t.Fatal(err)
		}
		t.Logf("the status change answers %d, and the issue is %s: %.300s", response.Code, status, response.Body.String())
		return answer{response.Code, status}
	}
	want := closes(merged())
	rig := merged()
	release := holdHead(t, rig)
	if got := closes(rig); got != want {
		t.Errorf("the status change behind an open store of the head answers %+v, want %+v as without it", got, want)
	}
	release()
	wantTheWebhookToStoreTheHead(t, rig)
}
