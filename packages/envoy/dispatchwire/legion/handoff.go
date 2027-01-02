package legion

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

// HandoffSummary identifies one stored handoff and its author.
type HandoffSummary[Actor any] struct {
	ID                string    `json:"id"`
	IssueKey          string    `json:"issue_key"`
	Phase             string    `json:"phase"`
	Version           int       `json:"version"`
	Author            Actor     `json:"author"`
	CreatedAt         time.Time `json:"created_at"`
	CheckStatesSerial *int64    `json:"check_states_serial,omitempty"`
	StepSession       *string   `json:"step_session,omitempty"`
}

// HandoffV2 adds the contents of a handoff when requested.
type HandoffV2[Actor, Tree any] struct {
	HandoffSummary[Actor]
	Body       *string         `json:"body,omitempty"`
	FieldTrees map[string]Tree `json:"field_trees,omitempty"`
}

// IssueHandoffsV2Query selects a page of an issue’s handoffs.
type IssueHandoffsV2Query[Sort any] struct {
	dispatchwire.PageQuery `dispatch:"private"`
	Phase                  string   `query:"phase"`
	Include                []string `query:"include,comma" enum:"body" renders:"body"`
	Sort                   Sort     `query:"sort" enum:"created_at,version" default:"-created_at"`
}

// HandoffQueryValues encodes a handoff selection with the HTTP sort spelling.
func HandoffQueryValues(q IssueHandoffsV2Query[string]) url.Values {
	values := url.Values{"limit": {strconv.Itoa(q.Limit)}}
	if q.Offset != 0 {
		values.Set("offset", strconv.Itoa(q.Offset))
	}
	if q.Phase != "" {
		values.Set("phase", q.Phase)
	}
	if len(q.Include) > 0 {
		values.Set("include", strings.Join(q.Include, ","))
	}
	if q.Sort != "" {
		values.Set("sort", q.Sort)
	}
	return values
}
