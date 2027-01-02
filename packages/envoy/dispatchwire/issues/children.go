package issues

import (
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire"
)

// IssueChildrenV2Query selects one page of the children of the issue Parent from GET /api/v2/issues.
type IssueChildrenV2Query struct {
	dispatchwire.PageQuery `dispatch:"private"`
	Parent                 string `query:"parent"`
}

// Values encodes the parent and the page.
func (q IssueChildrenV2Query) Values() url.Values {
	values := url.Values{"parent": {q.Parent}, "limit": {strconv.Itoa(q.Limit)}}
	if q.Offset > 0 {
		values.Set("offset", strconv.Itoa(q.Offset))
	}
	return values
}
