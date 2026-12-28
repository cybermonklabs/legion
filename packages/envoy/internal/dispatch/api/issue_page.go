package api

import (
	"math"
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

type issuePage struct {
	limit  int
	offset int
	after  *priorityPageCursor
}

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

func (p issuePage) of(issues []displaymodel.IssueSummary) displaymodel.IssueSummaryPage {
	start := min(p.offset, len(issues))
	end := min(start+p.limit, len(issues))
	return p.holding(issues[start:end], len(issues))
}

func (p issuePage) holding(issues []displaymodel.IssueSummary, total int) displaymodel.IssueSummaryPage {
	return displaymodel.IssueSummaryPage{Issues: issues, Total: total, Limit: p.limit, Offset: p.offset}
}
