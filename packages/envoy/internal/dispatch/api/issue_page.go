package api

import (
	"math"
	"net/url"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// issuePage is the page a GET /api/v1/issues caller asked for with limit and offset, or with limit
// and after, a cursor a page of one priority's issues answered (priorityPageCursor).
type issuePage struct {
	limit  int
	offset int
	after  *priorityPageCursor
}

// parseIssuePage reads the listing's paging parameters. With neither limit, offset nor after the
// caller asked for no page (nil), and the listing answers every matching issue. offset or after
// alone pages at contracts.DefaultIssuePageLimit. after is where a page of one priority's issues
// resumes (priorityPageCursor), which names the start of the page itself, so it is refused beside
// an offset other than 0, and refused when it is no cursor that listing answered; listIssues
// refuses it on any other listing. cursor is refused rather than ignored: the listing pages with
// limit and offset, and answering a cursor request with the first page would hand the caller rows
// it cannot tell from the ones it asked for.
func parseIssuePage(query url.Values) (*issuePage, error) {
	if query.Has("cursor") {
		return nil, errorf(apicode.InvalidQuery,
			"cursor is not a query parameter of GET /api/v1/issues, which pages with limit and offset")
	}
	if !query.Has("limit") && !query.Has("offset") && !query.Has("after") {
		return nil, nil
	}
	page := &issuePage{limit: contracts.DefaultIssuePageLimit}
	if limit, present, valid := parseQueryInt(query, "limit", 1, contracts.MaxIssuePageLimit); present {
		if !valid {
			return nil, errorf(apicode.InvalidQuery,
				"limit must be one integer from 1 to %d", contracts.MaxIssuePageLimit)
		}
		page.limit = limit
	}
	if offset, present, valid := parseQueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			return nil, errorf(apicode.InvalidQuery, "offset must be one non-negative integer")
		}
		page.offset = offset
	}
	if query.Has("after") {
		if page.offset != 0 {
			return nil, errorf(apicode.InvalidQuery,
				"after and an offset of %d name two starts of one page: send after alone, or offset alone", page.offset)
		}
		after, err := parsePriorityPageCursor(query["after"])
		if err != nil {
			return nil, err
		}
		page.after = after
	}
	return page, nil
}

// of cuts the page out of the whole filtered listing, which is in the listing's total order, so
// consecutive offsets cover every matching issue once while the listing does not change between
// reads: an issue that enters or leaves what the filters match, or whose status or rank changes,
// shifts rows across a page boundary, and one issue is served twice and another never. Only the
// unpaged listing is an exact set in one read. It is the cut a route_status request takes, whose
// filter runs here rather than in SQL; every other paged request is cut by its own statement and
// answers through holding.
func (p issuePage) of(issues []displaymodel.IssueSummary) displaymodel.IssueSummaryPage {
	start := min(p.offset, len(issues))
	end := min(start+p.limit, len(issues))
	return p.holding(issues[start:end], len(issues))
}

// holding is the page a statement cut itself, with total the count that statement made of the
// same snapshot, so the rows and the count cannot come from two readings of a moving table.
func (p issuePage) holding(issues []displaymodel.IssueSummary, total int) displaymodel.IssueSummaryPage {
	return displaymodel.IssueSummaryPage{Issues: issues, Total: total, Limit: p.limit, Offset: p.offset}
}
