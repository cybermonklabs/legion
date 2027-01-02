//go:build testhooks

package mergebot_test

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// A ruleset wake that has dropped the members' rules and not yet committed holds a staging's start:
// the start waits for the wake, then reads the dropped rules and starts nothing. The wake is the
// intake's own (delivery.ApplyWindowEnvelope of a repository_ruleset delivery), held before its
// commit by a transaction that holds the repository's fence row, the wake's write after it drops
// the rules.
//
// Fails where the start reads the members' facts unlocked, as they were before the wake.
func TestMergeBotStagingStartWaitsForARulesetWakeOfAMember(t *testing.T) {
	ctx := t.Context()
	r := newStagingRig(t)
	judgedFacts(t, r)
	owner, name, _ := strings.Cut(stagingRepo, "/")
	envelope, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "repository_ruleset",
		Delivery: "ruleset-delivery", EventID: "ruleset-event", TraceID: "ruleset-trace",
		Body: map[string]any{"action": "edited", "repository_ruleset": map[string]any{"id": float64(71), "target": "branch"},
			"repository": map[string]any{"full_name": stagingRepo, "name": name, "owner": map[string]any{"login": owner}}}})
	if !ok {
		t.Fatal("setup: the ruleset delivery made no readiness envelope")
	}
	if _, err := r.p.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ($1, $2, clock_timestamp() - interval '1 hour', '{}')`, stagingRepo, mergewindow.RulesetWakeFenceID); err != nil {
		t.Fatal(err)
	}
	fence, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := fence.Exec(ctx, `select from merge_window_readiness_policy_fences where repo = $1 and ruleset_id = $2 for update`,
		stagingRepo, mergewindow.RulesetWakeFenceID); err != nil {
		t.Fatal(err)
	}
	woke := make(chan error, 1)
	go func() { woke <- delivery.ApplyWindowEnvelope(ctx, r.p, []string{stagingRepo}, envelope) }()
	queued := testwait.Until(t, "the ruleset wake to queue behind the held fence row, or to end (the count of waiters)", func() (int, bool) {
		if len(woke) > 0 {
			return 0, true
		}
		n, err := storetest.LockWaiters(ctx, fence)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	if queued == 0 {
		t.Fatalf("setup: the ruleset wake ended without waiting for the held fence row: %v", <-woke)
	}
	r.evaluate(t, r.b)
	stepped := make(chan struct{})
	go func() {
		defer close(stepped)
		mergebot.StagingStepForTest(ctx, r.b, r.group.Repo)
	}()
	waiting := testwait.Until(t, "the staging step to queue behind the wake, or to end (the count of waiters behind the fence row)", func() (int, bool) {
		select {
		case <-stepped:
			return 0, true
		default:
		}
		n, err := storetest.LockWaiters(ctx, fence)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 1
	})
	if waiting < 2 {
		t.Fatalf("the staging step ended without waiting for the uncommitted ruleset wake, and started %+v: logs=%s", r.all(t), r.logs.String())
	}
	if err := fence.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the fence row is released", woke); err != nil {
		t.Fatalf("the ruleset wake: %v", err)
	}
	testwait.Receive(t, "the staging step after the wake commits", stepped)
	var dropped int
	if err := r.p.QueryRow(ctx, `select count(*) from pull_request_window_facts where repo = $1 and github_readiness->'rules' = 'null'::jsonb`,
		stagingRepo).Scan(&dropped); err != nil || dropped != len(r.group.Members) {
		t.Fatalf("control: the wake dropped the rules of %d members' facts (%v), want each of the %d", dropped, err, len(r.group.Members))
	}
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("a start that met an uncommitted ruleset wake started %+v: logs=%s", all, r.logs.String())
	}
}
