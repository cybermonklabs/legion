package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type priorityPlan struct {
	ID          string
	Title       string
	Description string
	Owner       string
	Rank        string
	MadeAt      time.Time
}

const priorityDescriptionBytes = 400

const advancesPerIssue = 2

var (
	priorityInFlightStatuses = store.QuoteLiterals(model.IssueStatusesInFlight)
	priorityBacklogStatuses  = store.QuoteLiterals(model.IssueStatusesParked)
)

var priorityMemberTerms = `stated as (
		select newest.from_id as key, newest.to_id as priority
		from (
			` + prioritystore.AdvancesTupleRead(`, t.asserted`, ``) + `
		) newest
		join priority_nodes n on n.kind = '` + prioritystore.KindPriority + `' and n.id = newest.to_id
			and n.state = '` + prioritystore.StateLive + `'
		where newest.asserted
	), members_spread as (
		select key, priority, 0 as depth from stated
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m join issues c on c.parent_key = m.key
		where m.depth < ` + fmt.Sprint(parentChainCap) + `
	), members as (
		select distinct key, priority from members_spread
	)`

func (r *seedRun) writePriorities(ctx context.Context) error {
	priorities := r.priorityPlans()
	if err := r.inBatches(ctx, "priorities", len(priorities), batchRows,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			for index := from; index < to; index++ {
				priority := priorities[index]
				traced, end := traceStatement(ctx, "P1", "S")
				err := prioritystore.Create(traced, tx, priority.ID, prioritystore.Attributes{
					Title:       priority.Title,
					Description: priority.Description,
					Owner:       priority.Owner,
					Rank:        priority.Rank,
				}, seedAuthor, priority.MadeAt)
				end()
				if err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
		return err
	}
	links := r.plan.advancesLinks(len(priorities))
	return r.inBatches(ctx, "advances relations", len(links), batchRows,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			tuples := make([]prioritystore.Tuple, 0, to-from)
			for _, link := range links[from:to] {
				issue := r.plan.issues[link[0]]
				priority := priorities[link[1]]
				tuples = append(tuples, prioritystore.Tuple{
					FromKind: prioritystore.KindIssue, FromID: issue.Key,
					Kind:   prioritystore.RelationAdvances,
					ToKind: prioritystore.KindPriority, ToID: priority.ID,
					At:          later(issue.CreatedAt, priority.MadeAt),
					Who:         seedAuthor,
					SourceEvent: prioritystore.NoEvent,
					Asserted:    true,
				})
			}
			traced, end := traceStatement(ctx, "P2", "S;W@commit")
			defer end()
			return prioritystore.Write(traced, tx, nil, tuples)
		})
}

func later(first, second time.Time) time.Time {
	if second.After(first) {
		return second
	}
	return first
}

func (r *seedRun) priorityPlans() []priorityPlan {
	priorities := make([]priorityPlan, r.sizes.Priorities)
	order := ""
	for index := range priorities {
		var description strings.Builder
		description.WriteString("# " + r.plan.vocabulary.phrase(r.random, 4) + "\n\n")
		r.plan.vocabulary.paragraph(&description, r.random, priorityDescriptionBytes)
		order = rank.Between(order, "")
		priorities[index] = priorityPlan{
			ID:          fmt.Sprintf("priority-%03d", index+1),
			Title:       r.plan.vocabulary.phrase(r.random, 5),
			Description: description.String(),
			Owner:       seedAuthor.ID,
			Rank:        order,
			MadeAt:      timeAt(index, len(priorities)),
		}
	}
	return priorities
}

func (p *seedPlan) advancesLinks(priorities int) [][2]int {
	total := p.sizes.Advances
	if total <= 0 || priorities <= 0 || len(p.issues) == 0 {
		return nil
	}
	links := make([][2]int, 0, total)
	seen := make(map[[2]int]struct{}, total)
	held := make([]int, len(p.issues))
	add := func(issue, priority int) {
		if len(links) >= total || issue < 0 || issue >= len(p.issues) ||
			held[issue] >= contracts.MaxIssueAdvances {
			return
		}
		pair := [2]int{issue, priority}
		if _, stated := seen[pair]; stated {
			return
		}
		seen[pair] = struct{}{}
		held[issue]++
		links = append(links, pair)
	}
	add(p.hub, 0)
	stride := max(1, advancesPerIssue*len(p.issues)/total)
	if stride%len(issueStatuses) == 0 {
		stride++
	}
	for pass, stalled := 0, 0; len(links) < total && stalled < stride*advancesPerIssue; pass++ {
		stated := len(links)
		offset := pass / advancesPerIssue % stride
		for index := offset; index < len(p.issues) && len(links) < total; index += stride {
			add(index, (index/stride+pass)%priorities)
		}
		if len(links) == stated {
			stalled++
			continue
		}
		stalled = 0
	}
	return links
}
