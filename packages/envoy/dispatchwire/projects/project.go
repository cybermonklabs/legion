package projects

import (
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// Project is a project as GET /api/v2/projects lists it and as its create and its change answer
// it. CreatedAt keeps the time as Dispatch writes it. A list that does not ask for
// default_assignee leaves DefaultAssignee out.
type Project struct {
	Key               string   `json:"key"`
	Name              string   `json:"name"`
	OpenAsks          int      `json:"open_asks"`
	GatedSteps        []string `json:"gated_steps"`
	DefaultRepository *string  `json:"default_repository,omitempty"`
	ProvenSessions    bool     `json:"proven_sessions"`
	CreatedAt         string   `json:"created_at"`
	DefaultAssignee   *string  `json:"default_assignee,omitempty"`
}

// CreateInput is the body of POST /api/v2/projects: the new project's key and name, the person
// its unowned work lands on where the request names one, and the acting session.
type CreateInput struct {
	Key             string        `json:"key"`
	Name            string        `json:"name"`
	DefaultAssignee string        `json:"default_assignee,omitempty"`
	Actor           *issues.Actor `json:"actor"`
}

// UpdateInput is the body of PATCH /api/v2/projects/{key}: a setting that it names changes, and a
// setting that it leaves out stays. A DefaultRepository of null clears the default repository.
type UpdateInput struct {
	Patch
	Actor             *issues.Actor   `json:"actor"`
	DefaultAssignee   *string         `json:"default_assignee,omitempty"`
	DefaultRepository json.RawMessage `json:"default_repository,omitempty"`
	ProvenSessions    *bool           `json:"proven_sessions,omitempty"`
}

// UpdateQuery is the query of PATCH /api/v2/projects/{key}: the session that a change of the
// default assignee, or proven sessions turned off, is written for.
type UpdateQuery struct {
	Session string `query:"session"`
}

// Values encodes the session, and nothing for a change that names none.
func (q UpdateQuery) Values() url.Values {
	if q.Session == "" {
		return nil
	}
	return url.Values{"session": {q.Session}}
}

// ListQuery selects one page of GET /api/v2/projects.
type ListQuery struct {
	dispatchwire.PageQuery `dispatch:"private"`
}

// Values encodes the limit, and the offset where the page does not start at the first project.
func (q ListQuery) Values() url.Values { return pageValues(q.PageQuery) }

// WholeListQuery selects one page of a reading of a whole list, of projects or of a project's
// architecture sources. Each page of that reading names where it starts, the first page too.
type WholeListQuery struct {
	dispatchwire.PageQuery `dispatch:"private"`
}

// Values encodes the limit and the offset, an offset of 0 included.
func (q WholeListQuery) Values() url.Values {
	return url.Values{"limit": {strconv.Itoa(q.Limit)}, "offset": {strconv.Itoa(q.Offset)}}
}

// WholeListPage is one page of a reading of a whole list, of projects or of a project's
// architecture sources, as dispatchwire.Page holds it. Total is nil for an answer that names no
// total, which is no list.
type WholeListPage[T any] struct {
	Items  []T  `json:"items"`
	Total  *int `json:"total"`
	Limit  int  `json:"limit"`
	Offset int  `json:"offset"`
}

func pageValues(page dispatchwire.PageQuery) url.Values {
	values := url.Values{"limit": {strconv.Itoa(page.Limit)}}
	if page.Offset > 0 {
		values.Set("offset", strconv.Itoa(page.Offset))
	}
	return values
}
