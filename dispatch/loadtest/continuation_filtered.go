package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

const (
	continuationFilteredRequests   = 50
	continuationFilteredUnanswered = 2
)

type continuationFilteredGroup struct {
	Form          string             `json:"form"`
	Target        string             `json:"target"`
	Caller        string             `json:"caller"`
	Pages         relationVisibility `json:"issues_pages_at_start"`
	Limit         int                `json:"limit"`
	Counted       int                `json:"keys_before_timing"`
	Keys          int                `json:"keys"`
	Totals        []int              `json:"totals,omitempty"`
	Sent          int                `json:"sent"`
	Unanswered    int                `json:"unanswered"`
	Continuations int                `json:"continuations"`
	Unlinked      int                `json:"unlinked"`
	PlainTotal    *int               `json:"total_without_continuation,omitempty"`
	PlainUnread   string             `json:"total_without_continuation_unread,omitempty"`
}

func (g continuationFilteredGroup) judged() bool {
	return g.Counted > g.Limit || g.Keys > g.Limit || g.Unanswered > 0
}

func (s *continuationCostSummary) countedKeys(form string) int {
	form = strings.TrimSuffix(form, continuationDirtySuffix)
	for _, counted := range s.Counted {
		if counted.Form == form {
			return counted.Keys
		}
	}
	return 0
}

type continuationLimitedCaller struct {
	Caller     string `json:"caller"`
	Readable   int    `json:"readable"`
	Unreadable int    `json:"unreadable"`
}

func (r *continuationCost) filteredGroups(ctx context.Context) error {
	for _, p := range r.plans {
		if err := r.sendFilteredGroup(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (r *continuationCost) sendFilteredGroup(ctx context.Context, p filteredPlan) error {
	if _, err := r.quiet(ctx, p.form); err != nil {
		return err
	}
	pages, err := r.db.issuesPages(ctx)
	if err != nil {
		return fmt.Errorf("before %s: %w", p.form, err)
	}
	g := continuationFilteredGroup{Form: p.form, Target: p.target, Caller: p.caller, Pages: pages, Limit: p.limit, Counted: r.summary.countedKeys(p.form)}
	check := newContinuationPageCheck(p.form, 0, p.limit, g.Counted)
	for range continuationFilteredRequests {
		page, err := p.client.get(ctx, p.target, p.form)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			g.Sent++
			g.Unanswered++
			if g.Unanswered == continuationFilteredUnanswered {
				break
			}
			continue
		}
		if err != nil {
			return err
		}
		g.Sent++
		check.read(page)
		if page.Status == http.StatusOK {
			g.Keys = max(g.Keys, page.Total)
			if !slices.Contains(g.Totals, page.Total) {
				g.Totals = append(g.Totals, page.Total)
			}
			switch {
			case page.Next != "":
				g.Continuations++
			case page.Total > p.limit || g.Counted > p.limit:
				g.Unlinked++
			}
		}
	}
	slices.Sort(g.Totals)
	fmt.Printf("continuation-cost: %s: %d first pages, %d unanswered, %d made a continuation, %d made none of a list that holds more keys than a page, totals %v\n",
		g.Form, g.Sent, g.Unanswered, g.Continuations, g.Unlinked, g.Totals)
	r.summary.addWrongPages(&check)
	if p.filter.compared {
		if err := r.readPlainTotal(ctx, p, &g); err != nil {
			return err
		}
	}
	r.summary.FilteredGroups = append(r.summary.FilteredGroups, g)
	return r.writeSummary("filtered-" + p.form)
}

func (r *continuationCost) windowDirtyGroups(ctx context.Context) error {
	total := r.summary.Lists[0].FirstTotal
	half := total/2 + total%2
	for _, filter := range r.summary.Filters {
		form := filteredForm(continuationIssues.Name, "status", filter.Name)
		i := slices.IndexFunc(r.summary.FilteredGroups, func(g continuationFilteredGroup) bool { return g.Form == form })
		if !filter.dirtied || i < 0 || r.summary.FilteredGroups[i].Keys < half {
			continue
		}
		phase := form + continuationDirtySuffix
		err := r.dirtyIssues(ctx, phase, nil)
		if err == nil {
			err = r.sendFilteredGroup(ctx, filteredPlan{
				form: phase, target: r.summary.FilteredGroups[i].Target, caller: r.summary.Caller, client: r.client, limit: continuationLimit, filter: filter,
			})
		}
		if rerr := r.restore(ctx, continuationAutovacuumResetStatement); rerr != nil {
			err = errors.Join(err, rerr)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (v *continuationVerdict) addFilteredGroups(lines []accessLine, groups []continuationFilteredGroup) {
	byForm := map[string][]accessLine{}
	for _, l := range lines {
		if form, ok := strings.CutPrefix(l.UserAgent, continuationAgent); ok {
			byForm[form] = append(byForm[form], l)
		}
	}
	for _, fg := range groups {
		delete(v.Outside, fg.Form)
		delete(v.Outside, continuationPlainTotalPrefix+fg.Form)
		g := newContinuationGroup(fg.Form, byForm[fg.Form])
		answered := fg.Sent - fg.Unanswered
		if g.Lines < answered || g.Lines > fg.Sent {
			g.Failures = append(g.Failures, fmt.Sprintf("access lines: %d for its %d first pages sent, %d of them answered", g.Lines, fg.Sent, answered))
		}
		if len(fg.Totals) > 1 {
			totals := make([]string, len(fg.Totals))
			for i, total := range fg.Totals {
				totals[i] = strconv.Itoa(total)
			}
			g.Failures = append(g.Failures, fmt.Sprintf("its first pages answer %d totals: %s", len(fg.Totals), strings.Join(totals, ", ")))
		}
		if fg.Unlinked > 0 {
			g.Failures = append(g.Failures, fmt.Sprintf("%d of its first pages made no continuation of a list that holds more keys than a page", fg.Unlinked))
		}
		if fg.judged() {
			g.judgeLatency()
			if fg.Unanswered > 0 {
				g.Failures = append(g.Failures, fmt.Sprintf("%d of its first pages did not answer within %s", fg.Unanswered, continuationClientTimeout))
			}
		}
		if refused := refusedAnswers(byForm[fg.Form]); refused != "" {
			g.Failures = append(g.Failures, refused)
		}
		switch {
		case fg.PlainUnread != "":
			g.Failures = append(g.Failures, "its request without continuation=true gave no total: "+fg.PlainUnread)
		case fg.PlainTotal != nil && *fg.PlainTotal != fg.Keys:
			g.Failures = append(g.Failures, fmt.Sprintf("its first pages answer a total of %d and the same request without continuation=true %d", fg.Keys, *fg.PlainTotal))
		}
		v.Groups = append(v.Groups, g)
	}
	v.settle()
}

func refusedAnswers(lines []accessLine) string {
	counts := map[int]int{}
	refused := 0
	for _, l := range lines {
		if l.Status != http.StatusOK {
			counts[l.Status]++
			refused++
		}
	}
	if refused == 0 {
		return ""
	}
	var each []string
	for _, status := range slices.Sorted(maps.Keys(counts)) {
		each = append(each, fmt.Sprintf("%d of status %d", counts[status], status))
	}
	return fmt.Sprintf("%d of its %d first pages answered a status other than 200: %s", refused, len(lines), strings.Join(each, ", "))
}

const continuationPlainTotalPrefix = "total-"

func (r *continuationCost) readPlainTotal(ctx context.Context, p filteredPlan, g *continuationFilteredGroup) error {
	target, err := withoutContinuation(p.target)
	if err != nil {
		return err
	}
	form := continuationPlainTotalPrefix + p.form
	page, err := p.client.get(ctx, target, form)
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		g.PlainUnread = fmt.Sprintf("no answer within %s", continuationClientTimeout)
	case err != nil:
		return err
	case page.Status != http.StatusOK:
		g.PlainUnread = "it answered " + page.answer()
	default:
		if err := newContinuationPageCheck(form, 0, p.limit, page.Total).hold(page); err != nil {
			return err
		}
		total := page.Total
		g.PlainTotal = &total
		fmt.Printf("continuation-cost: %s: %d keys without continuation=true\n", g.Form, total)
		return nil
	}
	fmt.Printf("continuation-cost: %s: without continuation=true no total: %s\n", g.Form, g.PlainUnread)
	return nil
}
