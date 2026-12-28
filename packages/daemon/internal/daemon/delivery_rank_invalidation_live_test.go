//go:build e2e

package daemon

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (p *deliveryRankProof) scopeExpiry() {
	board, credentials := p.scopedRankBoard(p.earlierServer())
	board.note("the earlier release %s serves the step's database at %s", p.builds.commit, board.server.base)
	a, b := board.project("A", 1), board.project("B", 1)
	private := board.project("P", 1)
	d, e := a.file("Borrowing start", 2, nil), a.file("Independent start", 2, nil)
	lender := private.file("Private P1 lender", 1, map[string]any{"blocked_by": []string{d.Key}})
	board.order(lender, e, d)
	if _, err := board.pool.Exec(p.t.Context(), `update projects set visibility='private' where key=$1`, private.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	token, sign := credentials.scoped(a.cfg.Project)
	aProxy := newRankProxy(p.t, a.baseURL, func(req *http.Request) {
		if req.Header.Get("Authorization") == "Bearer "+token {
			sign(req)
		}
	})
	board.server.acceptProofsAt(aProxy.url)
	a.cfg.DispatchURL = aProxy.url
	var bReads atomic.Int64
	bProxy := newRankProxy(p.t, b.baseURL, func(req *http.Request) {
		if rankRequest(req) {
			bReads.Add(1)
		}
	})
	board.server.acceptProofsAt(bProxy.url)
	b.cfg.DispatchURL = bProxy.url
	b.boot()
	b.putHolder("Visible line occupant")
	visible := b.file("Visible waiting start", 2, nil)
	b.todo(visible)
	visibleAt := *b.priorityLine(visible).Admission.Rank.ReadAt
	if p.rankAt(bProxy, visibleAt).HiddenInputs {
		p.t.Fatal("B's comparison decision has hidden inputs")
	}
	baseline := bReads.Load()

	a.boot()
	a.putHolder("Hidden line occupant")
	a.todo(d, e)
	initial := p.rankAt(aProxy, *a.priorityLine(d, e).Admission.Rank.ReadAt)
	if !initial.HiddenInputs {
		p.t.Fatal("A's initial decision does not set hidden_inputs")
	}
	p.note("A read hidden inputs at %s; B read only visible inputs at %s (%d requests)", initial.ReadAt, visibleAt, baseline)

	const earliest, latest = 55 * time.Second, 75 * time.Second
	var next record.RankDecision
	checked := 0
	if !testwait.Holds(time.Until(initial.ReadAt.Add(latest)), 100*time.Millisecond, func() bool {
		if got := bReads.Load(); got != baseline {
			p.t.Fatalf("the no-hidden decision was read again: B had %d rank requests, now %d", baseline, got)
		}
		exchanges := aProxy.exchanges()
		for _, exchange := range exchanges[checked:] {
			read := p.rankDecision(exchange)
			if read.ReadAt.After(initial.ReadAt) {
				next = read
				return true
			}
		}
		checked = len(exchanges)
		return false
	}) {
		p.t.Fatalf("no read follows within 75 s of A's decision with hidden inputs at %s", initial.ReadAt)
	}
	refreshed := next.ReadAt
	if delay := refreshed.Sub(initial.ReadAt); delay < earliest || delay > latest {
		p.t.Fatalf("A read again after %s, want 55–75 s", delay)
	}
	if !next.HiddenInputs || !maps.Equal(initial.ReadSet.Issues, next.ReadSet.Issues) || !maps.Equal(initial.ReadSet.Projects, next.ReadSet.Projects) {
		p.t.Fatalf("A's rank inputs changed between the two reads: before %+v, after %+v", initial.ReadSet, next.ReadSet)
	}
	a.wait("A to apply the expiry reread", func(s api.State) bool {
		rank := s.Admission.Rank
		return rank != nil && rank.Setting == record.PriorityFirst && rank.Unread == nil && slices.Equal(rank.Order, []string{d.Key, e.Key}) && rank.ReadAt != nil && rank.ReadAt.Equal(refreshed)
	})
	rank := p.rankFromCLI(a)
	if rank.ReadAt == nil || !rank.ReadAt.Equal(refreshed) || rank.Unread != nil {
		p.t.Fatalf("legion state does not show A's later readAt %s: %+v", refreshed, rank)
	}
	if got := bReads.Load(); got != baseline {
		p.t.Fatalf("the no-hidden decision was read again: B had %d rank requests, now %d", baseline, got)
	}
	p.note("legion state shows A's later readAt %s (%s after the previous read); B's proxy still counts %d reads", refreshed, refreshed.Sub(initial.ReadAt), baseline)
}

func (p *deliveryRankProof) rankDecision(exchange rankExchange) record.RankDecision {
	p.t.Helper()
	var decision record.RankDecision
	if err := json.Unmarshal(exchange.body, &decision); err != nil || exchange.status != http.StatusOK || decision.ReadAt.IsZero() || decision.Setting == "" {
		p.t.Fatalf("expected a Dispatch decision: HTTP %d %s (%v)", exchange.status, exchange.body, err)
	}
	return decision
}

func (p *deliveryRankProof) rankAt(proxy *rankProxy, at time.Time) record.RankDecision {
	p.t.Helper()
	for _, exchange := range proxy.exchanges() {
		decision := p.rankDecision(exchange)
		if decision.ReadAt.Equal(at) {
			return decision
		}
	}
	p.t.Fatalf("proxy has no Dispatch decision at %s", at)
	return record.RankDecision{}
}

func (p *deliveryRankProof) rankFromCLI(project *rankProject) record.AdmissionRank {
	p.t.Helper()
	var rank record.AdmissionRank
	if err := json.Unmarshal(p.cliRank(project), &rank); err != nil {
		p.t.Fatalf("read legion state's rank: %v", err)
	}
	return rank
}

func legionPlanted97() {
	x := 97
	x = x // planted 97
	_ = x
}
