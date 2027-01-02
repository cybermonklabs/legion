package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	exchangePullEight = "https://github.com/acme/widgets/pull/8"
	exchangePullNine  = "https://github.com/acme/widgets/pull/9"
)

func showExchangeLinks(rig *issueReconcileRig, key string, urls ...string) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	if rig.client.links == nil {
		rig.client.links = map[string][]dispatch.IssueLink{}
	}
	rig.client.links[key] = nil
	for _, url := range urls {
		rig.client.links[key] = append(rig.client.links[key], dispatch.IssueLink{URL: url})
	}
}

func exchangeLinkNumbers(t *testing.T, rig *issueReconcileRig, key string) []int {
	var n []int
	for _, l := range linksOf(t, rig, key) {
		n = append(n, l.Number)
	}
	slices.Sort(n)
	return n
}

// TestTwoIssuesExchangeTheirPullRequests replays three writes that swap two links.
// Dispatch never shows one link on both issues and every event reaches the daemon.
func TestTwoIssuesExchangeTheirPullRequests(t *testing.T) {
	none := func(*dispatch.IssueSummary) {}
	for _, c := range []struct {
		name            string
		between, boot   bool
		chain, unlinkIt bool
	}{
		{name: "control: a pass after each event", between: true},
		{name: "control: one pull request moves, the other leaves", chain: true},
		{name: "the pass runs after all three events"},
		{name: "the events wait, then a boot", boot: true},
		{name: "after all three events, then one of them unlinks", unlinkIt: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			a, b := reconcileRunning, reconcileWaiting
			for range 20 {
				rig.client.move(t, b, "title", none)
			}
			pass := func() {
				rig.w.payLinkDebt(t.Context(), true)
				for rig.w.linkDebtYielded {
					select {
					case <-rig.w.issueReconcileWake:
					default:
					}
					rig.w.payLinkDebt(t.Context(), false)
				}
			}
			write := func(key string, urls ...string) func() {
				showExchangeLinks(rig, key, urls...)
				event := rig.client.move(t, key, "external_links", none)
				return func() {
					rig.receiveWithTaskWorker(t, event)
					if c.between {
						pass()
					}
				}
			}
			write(a, exchangePullEight)()
			write(b, exchangePullNine)()
			pass()
			if x, y := exchangeLinkNumbers(t, rig, a), exchangeLinkNumbers(t, rig, b); !slices.Equal(x, []int{8}) || !slices.Equal(y, []int{9}) {
				t.Fatalf("before the exchange: %v and %v", x, y)
			}
			wantA, wantB := []int{9}, []int{8}
			one := write(a)
			if c.between {
				one()
			}
			two := write(b, exchangePullEight)
			if c.between {
				two()
			}
			three := func() {}
			if c.chain {
				wantA = nil
			} else {
				three = write(a, exchangePullNine)
				if c.between {
					three()
				}
			}
			if !c.between {
				if c.boot {
					if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				one()
				two()
				three()
			}
			for range 4 {
				pass()
			}
			rig.w.wakeIssueRelist()
			rig.w.reconcileOwed(t.Context())
			rig.settleTaskAdmission(t)
			pass()
			if c.unlinkIt {
				write(a)()
				pass()
				wantA = nil
			}
			x, y := exchangeLinkNumbers(t, rig, a), exchangeLinkNumbers(t, rig, b)
			if !slices.Equal(x, wantA) || !slices.Equal(y, wantB) {
				t.Errorf("after reconciliation, %s has %v and %s has %v, want %v and %v", a, x, b, y, wantA, wantB)
			}
		})
	}
}

func TestAHeldLinkReopensDebtAtThePaidRevision(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	attach := func(key, url string) {
		t.Helper()
		event := rig.client.linkPullRequest(t, key, url)
		result, _, err := rig.w.readOwnLinks(t.Context(), record.OwedLinks{Key: key, Through: event.Seq})
		if err != nil || result.Stale || len(result.Held)+len(result.Freed) != 0 {
			t.Fatalf("seed %s's paid link: %+v, %v", key, result, err)
		}
	}
	attach(a, exchangePullEight)
	attach(b, exchangePullNine)
	showExchangeLinks(rig, b)
	rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {})
	showExchangeLinks(rig, a, exchangePullNine, "https://github.com/acme/widgets/pull/10")
	event := rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})

	seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		claimed, err := records.ClaimOwnRowLinks(ctx, tx, a, event.Seq)
		if err == nil && !claimed {
			return fmt.Errorf("could not seed the paid link revision for %s", a)
		}
		return err
	})
	result, _, err := rig.w.readOwnLinks(t.Context(), record.OwedLinks{Key: a, Through: event.Seq})
	if err != nil || result.Stale || len(result.Freed) != 0 || len(result.Held) != 1 || result.Held[0].Issue != b {
		t.Fatalf("read %s at its paid revision: %+v, %v", a, result, err)
	}
	if got := exchangeLinkNumbers(t, rig, a); len(got) != 0 {
		t.Errorf("%s still has links %v after the held read, want none", a, got)
	}
	if got := exchangeLinkNumbers(t, rig, b); !slices.Equal(got, []int{9}) {
		t.Errorf("%s has links %v after the other issue's held read, want [9]", b, got)
	}
	var freed int64
	if err := rig.w.pool.QueryRow(t.Context(), `select link_freed_seq from processed_events
		where source = 'pull-request-link-freed' and event_id = 'acme/widgets#8'`).Scan(&freed); err != nil || freed <= 0 {
		t.Errorf("the removed link has free order %d, %v", freed, err)
	}
	assertLinkDebt(t, rig, a, event.Seq-1, event.Seq)
}
