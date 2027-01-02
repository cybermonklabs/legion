package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
)

func (c *HTTPClient) projectWork(ctx context.Context, project string) (issues.ProjectWork, error) {
	var work struct {
		issues.ProjectWork
		Revision *int64 `json:"revision"`
	}
	if err := c.request(ctx, http.MethodGet, internalProjectPath(project)+"/work", nil, &work); err != nil {
		return issues.ProjectWork{}, err
	}
	if work.Project != project || work.Revision == nil || *work.Revision < 0 || work.Unread == nil && work.Keys == nil {
		return issues.ProjectWork{}, fmt.Errorf("Dispatch returned an invalid committed order for %s", project)
	}
	work.ProjectWork.Revision = *work.Revision
	return work.ProjectWork, nil
}

// RankOrderUnread is the error of RankOrder where Dispatch answers that it can read no order of the project.
// Revision can be that of an order Dispatch gave before: what makes an order unreadable does not advance it.
type RankOrderUnread struct {
	Project  string
	Revision int64
	Unread   issues.RankUnread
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
		return RankOrder{}, &RankOrderUnread{Project: project, Revision: work.Revision, Unread: *work.Unread}
	}
	return RankOrder{Project: project, Revision: work.Revision, Keys: work.Keys}, nil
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
		return DeliveryRankAnswer{Order: &RankOrder{Project: project, Revision: work.Revision, Keys: work.Keys}}, nil
	case work.Ranks == nil:
		return DeliveryRankAnswer{Unread: work.Unread}, nil
	}
	decision, unread := lineOf(work.Ranks, project, returned, starting, holding, waiting)
	if decision != nil {
		unread = work.Unread
	}
	return DeliveryRankAnswer{Decision: decision, Unread: unread}, nil
}

func lineOf(ranks *issues.OpenRanks, project string, returned, starting, holding, waiting []string) (*issues.DeliveryRankDecision, *issues.RankUnread) {
	named := slices.Concat(returned, starting, holding)
	for _, unread := range ranks.Unread {
		if slices.Contains(named, unread.Issue) {
			return nil, &unread.RankUnread
		}
	}
	rank, place := make(map[string]int, len(ranks.Order)), make(map[string]int, len(ranks.Order))
	for at, placed := range ranks.Order {
		rank[placed.Issue], place[placed.Issue] = placed.Rank, at
	}
	placeOf := func(key string) int {
		if at, placed := place[key]; placed {
			return at
		}
		return len(ranks.Order)
	}
	decision := &issues.DeliveryRankDecision{
		Project: project, Setting: "board_rank_alone", Bands: []issues.RankBand{}, Holders: make([]issues.RankHolder, 0, len(holding)),
		ReadSet: ranks.ReadSet, Revisions: &ranks.Revisions,
	}
	line := append([]string{}, starting...)
	slices.SortFunc(line, func(a, b string) int { return cmp.Or(placeOf(a)-placeOf(b), cmp.Compare(a, b)) })
	if len(returned)+len(line) != 0 {
		decision.Bands = append(decision.Bands, issues.RankBand{Band: "all", Returned: append([]string{}, returned...), Starting: line})
	}
	firstRank := 0
	for _, key := range slices.Concat(returned, line) {
		if slices.Contains(waiting, key) {
			decision.First, firstRank = &key, rank[key]
			break
		}
	}
	for _, key := range holding {
		decision.Holders = append(decision.Holders, issues.RankHolder{Issue: key, BelowFirst: firstRank != 0 && firstRank < rank[key]})
	}
	return decision, nil
}

// ProjectKeys lists the projects that Dispatch shows the caller. A redirect is an error.
func (c *HTTPClient) ProjectKeys(ctx context.Context) ([]string, error) {
	unredirected := *c
	unredirected.httpClient = c.readBack
	projects, err := wholeList(ctx, &unredirected, "/api/v2/projects", func(listed projectResponse) string { return listed.Key })
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(projects))
	for _, listed := range projects {
		keys = append(keys, listed.Key)
	}
	return keys, nil
}

const admissionBlockNotFound = "ADMISSION_BLOCK_NOT_FOUND"

// AdmissionBlock reads the newest admission block that Dispatch stored of the project's daemon, nil where it stored none.
// A redirect is an error.
func (c *HTTPClient) AdmissionBlock(ctx context.Context, project string) (*legion.ProjectAdmissionBlock, error) {
	var block legion.ProjectAdmissionBlock
	_, err := c.exchange(ctx, c.readBack, http.MethodGet, internalProjectPath(project)+"/admission-block", "", nil, &block)
	var refusal *Error
	switch {
	case errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == admissionBlockNotFound:
		return nil, nil
	case err != nil:
		return nil, err
	case block.Project != project:
		return nil, fmt.Errorf("Dispatch returned an admission block of a project other than %s", project)
	}
	return &block, nil
}
