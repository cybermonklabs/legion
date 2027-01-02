package asks

import (
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire"
)

// ListV2Query selects one page of the asks of an issue or of a project document on /api/v2. State
// is all, open, answered or resolved; an empty State leaves Dispatch's default, all.
type ListV2Query struct {
	dispatchwire.PageQuery `dispatch:"private"`
	State                  string `query:"state"`
}

// Values encodes the page and the state. It always sends limit, and sends offset only past the
// first row.
func (q ListV2Query) Values() url.Values {
	values := url.Values{"limit": {strconv.Itoa(q.Limit)}}
	if q.Offset > 0 {
		values.Set("offset", strconv.Itoa(q.Offset))
	}
	if q.State != "" {
		values.Set("state", q.State)
	}
	return values
}
