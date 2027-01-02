package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

func (c *HTTPClient) projectWork(ctx context.Context, project string) (issues.ProjectWork, error) {
	var work issues.ProjectWork
	if err := c.request(ctx, http.MethodGet, internalProjectPath(project)+"/work", nil, &work); err != nil {
		return issues.ProjectWork{}, err
	}
	if work.Project != project || work.Unread == nil && (work.Keys == nil || work.Revision < 0) {
		return issues.ProjectWork{}, fmt.Errorf("Dispatch returned an invalid committed order for %s", project)
	}
	return work, nil
}

// RankOrderUnread is the error of RankOrder where Dispatch answers that it can read no order of the project.
type RankOrderUnread struct {
	Project string
	Unread  issues.RankUnread
}

func (e *RankOrderUnread) Error() string {
	return fmt.Sprintf("Dispatch could not read the committed order of %s: %s", e.Project, NoOrderReason(e.Unread))
}

// NoOrderReason is the code and the reason with which Dispatch says that it can read no order.
func NoOrderReason(unread issues.RankUnread) string { return unread.Code + ": " + unread.Reason }

// RankOrder reads the order in which the issues of the project start.
func (c *HTTPClient) RankOrder(ctx context.Context, project string) (RankOrder, error) {
	work, err := c.projectWork(ctx, project)
	if err != nil {
		return RankOrder{}, err
	}
	if work.Unread != nil {
		return RankOrder{}, &RankOrderUnread{Project: project, Unread: *work.Unread}
	}
	return RankOrder{Project: work.Project, Revision: work.Revision, Keys: work.Keys}, nil
}

// DeliveryRank orders the line that the daemon names where Dispatch can read no order of the project.
// Where it can, the answer is that order.
func (c *HTTPClient) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (DeliveryRankAnswer, error) {
	work, err := c.projectWork(ctx, project)
	switch {
	case NoRoute(err):
		return DeliveryRankAnswer{}, fmt.Errorf("%w: %w", ErrNoDeliveryRankRoute, err)
	case err != nil:
		return DeliveryRankAnswer{}, err
	case work.Unread == nil:
		return DeliveryRankAnswer{Order: &RankOrder{Project: work.Project, Revision: work.Revision, Keys: work.Keys}}, nil
	case work.Ranks == nil:
		return DeliveryRankAnswer{Unread: work.Unread}, nil
	}
	decision, unread := lineOf(work.Ranks, project, returned, starting, holding, waiting)
	if decision != nil {
		unread = work.Unread
	}
	return DeliveryRankAnswer{Decision: decision, Unread: unread}, nil
}

const (
	rankInputMissing = "RANK_INPUT_MISSING"
	boardRankAlone   = "board_rank_alone"
)

func lineOf(ranks *issues.OpenRanks, project string, returned, starting, holding, waiting []string) (*issues.DeliveryRankDecision, *issues.RankUnread) {
	rank, place := make(map[string]int, len(ranks.Order)), make(map[string]int, len(ranks.Order))
	for at, placed := range ranks.Order {
		rank[placed.Issue], place[placed.Issue] = placed.Rank, at
	}
	for _, unread := range ranks.Unread {
		if slices.Contains(returned, unread.Issue) || slices.Contains(starting, unread.Issue) || slices.Contains(holding, unread.Issue) {
			return nil, &unread.RankUnread
		}
	}
	line := slices.Concat(returned, starting)
	for _, key := range line {
		if _, ranked := rank[key]; !ranked {
			return nil, &issues.RankUnread{Code: rankInputMissing, Reason: "Dispatch gave no rank of " + key + "."}
		}
	}
	decision := &issues.DeliveryRankDecision{
		Project: project, Setting: boardRankAlone, Bands: []issues.RankBand{}, Holders: make([]issues.RankHolder, 0, len(holding)),
		ReadSet: ranks.ReadSet, Revisions: &ranks.Revisions,
	}
	if len(line) != 0 {
		line = line[len(returned):]
		slices.SortFunc(line, func(a, b string) int { return place[a] - place[b] })
		decision.Bands = append(decision.Bands, issues.RankBand{Band: "all", Returned: slices.Concat([]string{}, returned), Starting: line})
	}
	for _, key := range slices.Concat(returned, line) {
		if slices.Contains(waiting, key) {
			decision.First = &key
			break
		}
	}
	for _, key := range holding {
		held, open := rank[key]
		decision.Holders = append(decision.Holders, issues.RankHolder{
			Issue: key, BelowFirst: open && decision.First != nil && rank[*decision.First] < held,
		})
	}
	return decision, nil
}

// AdmissionBlock is the newest admission block of a project's daemon, as far as a check of its rank reads it.
type AdmissionBlock struct {
	Project   string `json:"project"`
	Admission *struct {
		Rank *struct{} `json:"rank"`
	} `json:"admission"`
	ObservedAt *time.Time `json:"observed_at"`
}

// AdmissionBlocks reads the admission block of each project that has a Legion setting.
func (c *HTTPClient) AdmissionBlocks(ctx context.Context) ([]AdmissionBlock, error) {
	projects, err := wholeList(ctx, c, "/api/v2/projects", func(listed projectResponse) string { return listed.Key })
	if err != nil {
		return nil, err
	}
	var blocks []AdmissionBlock
	for _, listed := range projects {
		var work struct {
			Block *AdmissionBlock `json:"admission_block"`
		}
		if err := c.request(ctx, http.MethodGet, internalProjectPath(listed.Key)+"/work?include=admission_block", nil, &work); err != nil {
			return nil, err
		}
		if work.Block != nil {
			blocks = append(blocks, *work.Block)
		}
	}
	return blocks, nil
}
