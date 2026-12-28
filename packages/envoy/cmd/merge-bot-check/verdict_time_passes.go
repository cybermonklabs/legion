package main

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

const verdictPassPageSize = 100

const verdictPassProcessSkew = 2 * labelProcessDatabaseSkew

type verdictCommittedInput struct {
	Input     string    `json:"input"`
	DecidedAt time.Time `json:"decided_at"`
	Judgement int64     `json:"judgement"`
	PassID    int64     `json:"pass_id,omitempty"`
}

type verdictPassPage struct {
	Number     int           `json:"number"`
	ObservedAt time.Time     `json:"observed_at"`
	Through    int64         `json:"through_pass_id,omitempty"`
	Next       int64         `json:"next_after_pass_id,omitempty"`
	Passes     []verdictPass `json:"passes"`
}

type verdictPass struct {
	ID            int64                `json:"pass_id"`
	Previous      int64                `json:"previous_pass_id,omitempty"`
	Input         string               `json:"input"`
	DecidedAt     time.Time            `json:"decided_at"`
	RecordedAt    time.Time            `json:"recorded_at"`
	DecisionCount *int64               `json:"decision_count"`
	Complete      bool                 `json:"complete"`
	Decision      *verdictPassDecision `json:"decision,omitempty"`
}

type verdictPassDecision struct {
	Head          string     `json:"head"`
	Verdict       string     `json:"verdict"`
	Holders       []pullHead `json:"holders"`
	Mergeable     string     `json:"mergeable"`
	PeerReadUntil *time.Time `json:"peer_read_until,omitempty"`
}

func (i *verdictCommittedInput) hasPin() bool {
	return i != nil && i.PassID > 0 && i.Input != "" && !i.DecidedAt.IsZero()
}

func (c *apiClient) collectVerdictPasses(ctx context.Context, r *verdictTimeRecord, day time.Time) {
	if !r.LatestCommittedInput.hasPin() || r.LabelWrites == nil || len(r.SourceManifest) == 0 {
		return
	}
	end := day.AddDate(0, 0, 1)
	pulls := make(map[int]*dayPull, len(r.PullRequests))
	for i := range r.PullRequests {
		p := &r.PullRequests[i]
		pulls[p.Number] = p
	}
	needed := map[int]bool{}
	for key, answer := range r.labelDecisions(day, end, pulls, true) {
		if answer.closerCouldDecide {
			needed[key.number] = true
		}
	}
	for _, p := range r.PullRequests {
		if !needed[p.Number] {
			continue
		}
		pages, err := c.readVerdictPassHistory(ctx, r.Repo, day, p.Number, r.LatestCommittedInput)
		if err != nil {
			r.DecisionPassNotes = append(r.DecisionPassNotes, err.Error())
			continue
		}
		if r.DecisionPassPages == nil {
			r.DecisionPassPages = map[int][]verdictPassPage{}
		}
		r.DecisionPassPages[p.Number] = pages
	}
}

func (c *apiClient) readVerdictPassHistory(ctx context.Context, repo string, day time.Time, number int, pin *verdictCommittedInput) ([]verdictPassPage, error) {
	if !pin.hasPin() {
		return nil, fmt.Errorf("merge window passes for #%d have no observed tip", number)
	}
	query := verdictDayQuery(repo, day)
	query.Set("pull_request", strconv.Itoa(number))
	query.Set("through_pass_id", strconv.FormatInt(pin.PassID, 10))
	var pages []verdictPassPage
	for after := int64(0); ; {
		var answer struct {
			History verdictPassPage `json:"pass_history"`
		}
		if err := c.dispatchRead(ctx, "merge-window/decisions", query, &answer); err != nil {
			return nil, fmt.Errorf("merge window passes for #%d through %d: %w", number, pin.PassID, err)
		}
		page := answer.History
		if !page.validAfter(number, pin.PassID, after) {
			return nil, fmt.Errorf("merge window passes for #%d through %d have missing or incomplete evidence after %d", number, pin.PassID, after)
		}
		pages = append(pages, page)
		if page.Next == 0 {
			break
		}
		after = page.Next
		query.Set("after_pass_id", strconv.FormatInt(after, 10))
	}
	if verifiedVerdictPasses(pages, number, pin) == nil {
		return nil, fmt.Errorf("merge window passes for #%d do not reach the pinned input %d", number, pin.PassID)
	}
	return pages, nil
}

func (p verdictPassPage) validAfter(number int, tip, after int64) bool {
	if p.Number != number || p.Through != tip || p.ObservedAt.IsZero() || len(p.Passes) == 0 || len(p.Passes) > verdictPassPageSize {
		return false
	}
	for _, pass := range p.Passes {
		if pass.ID <= after || pass.ID > tip || pass.Previous < 0 || pass.Previous >= pass.ID || after != 0 && pass.Previous != after ||
			!pass.Complete || pass.Input == "" || pass.DecidedAt.IsZero() || pass.RecordedAt.IsZero() || pass.RecordedAt.After(p.ObservedAt) ||
			pass.DecisionCount == nil || *pass.DecisionCount < 0 || pass.Decision != nil && (*pass.DecisionCount == 0 || !pass.Decision.hasVerdict()) {
			return false
		}
		after = pass.ID
	}
	if p.Next == 0 {
		return after == tip
	}
	return p.Next == after && after < tip
}

func (d verdictPassDecision) hasVerdict() bool {
	return d.Verdict == "held" || d.Verdict == "free" || d.Verdict == "unread"
}

func verifiedVerdictPasses(pages []verdictPassPage, number int, pin *verdictCommittedInput) []verdictPass {
	if !pin.hasPin() || len(pages) == 0 {
		return nil
	}
	var passes []verdictPass
	var after int64
	for i, page := range pages {
		if !page.validAfter(number, pin.PassID, after) || (page.Next == 0) != (i == len(pages)-1) {
			return nil
		}
		passes = append(passes, page.Passes...)
		after = page.Next
	}
	tip := passes[len(passes)-1]
	if tip.Input != pin.Input || !tip.DecidedAt.Equal(pin.DecidedAt) {
		return nil
	}
	return passes
}

func recordedVerdictCloser(row journalRow, passes []verdictPass) time.Time {
	if len(passes) < 3 || passes[0].DecidedAt.Add(verdictPassProcessSkew).After(*row.DecidedAt) {
		return time.Time{}
	}
	tip := passes[len(passes)-1].DecidedAt.Add(-verdictPassProcessSkew)
	subjectGap := row.inPeerGap()
	var closer time.Time
	for _, pass := range passes[1 : len(passes)-1] {
		d := pass.Decision
		if d == nil || d.Head == "" || !pass.DecidedAt.Add(-verdictPassProcessSkew).After(*row.DecidedAt) {
			continue
		}
		gap := d.Verdict == "unread" && d.PeerReadUntil != nil && pass.DecidedAt.Before(*d.PeerReadUntil)
		gapChanged := gap != subjectGap || gap && subjectGap && !d.PeerReadUntil.Equal(*row.PeerReadUntil)
		if gapChanged || (row.Verdict == "held") != (d.Verdict == "held") || row.Head != "" && d.Head != row.Head {
			latest := pass.DecidedAt.Add(verdictPassProcessSkew)
			if latest.Before(tip) && (closer.IsZero() || latest.Before(closer)) {
				closer = latest
			}
		}
	}
	return closer
}
