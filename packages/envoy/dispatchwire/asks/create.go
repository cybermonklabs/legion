package asks

import (
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/dispatchwire/search"
)

// CreateQuery says whether a create only compares its ask with the questions that a person
// already answered, and opens nothing.
type CreateQuery struct {
	DryRun bool
}

// Values is the query of the create.
func (q CreateQuery) Values() url.Values {
	values := make(url.Values)
	if q.DryRun {
		values.Set("dry_run", "true")
	}
	return values
}

// Verdict is what came of a comparison: passed, refused or not_made. Reason stands only with
// not_made, and WouldGoTo and Matches only with refused.
type Verdict struct {
	ID        string  `json:"id"`
	Outcome   string  `json:"outcome"`
	Reason    string  `json:"reason,omitempty"`
	WouldGoTo string  `json:"would_go_to,omitempty"`
	Matches   []Match `json:"matches,omitempty"`
}

// Match is an earlier question that may settle the new one, with its answer. OtherPerson is true
// where the new question would go to another person than the one who answered.
type Match struct {
	Ask         string   `json:"ask"`
	IssueKey    *string  `json:"issue_key"`
	Href        string   `json:"href"`
	Question    string   `json:"question"`
	Chosen      []string `json:"chosen"`
	Written     *string  `json:"written"`
	AnsweredAt  string   `json:"answered_at"`
	AnsweredBy  Answerer `json:"answered_by"`
	OtherPerson bool     `json:"other_person"`
}

// Answerer is the person whose answer it is, and the agent that gave it for them, if one did.
type Answerer struct {
	User string `json:"user"`
	Act  *Act   `json:"act,omitempty"`
}

// Tied is how a create left the comparison of its question: passed, not_made or forced.
type Tied struct {
	ID             string `json:"id"`
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason,omitempty"`
	RefusalUnknown bool   `json:"refusal_unknown,omitempty"`
}

// Created is the answer to the create of an ask: the ask, how the create left its comparison, and
// the advice of the write.
type Created struct {
	Ask
	Comparison *Tied                                                        `json:"comparison,omitempty"`
	Advice     *advice.WriteAdvice[search.WriteSuggestion[json.RawMessage]] `json:"advice,omitempty"`
}

// Replied is the answer to a comment that replies to an ask: the comment and the advice of the
// write.
type Replied struct {
	posts.Comment
	Advice *advice.WriteAdvice[search.WriteSuggestion[json.RawMessage]] `json:"advice,omitempty"`
}

// ListQuery filters a list of asks: GET /api/v2/asks, or the asks of one project document.
type ListQuery struct {
	State, AuthorSession, Project string
	Limit, Offset                 int
}

// Values is the query of the list.
func (q ListQuery) Values() url.Values {
	values := make(url.Values)
	if q.State != "" {
		values.Set("state", q.State)
	}
	if q.AuthorSession != "" {
		values.Set("author_session", q.AuthorSession)
	}
	if q.Project != "" {
		values.Set("project", q.Project)
	}
	if q.Limit != 0 {
		values.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset != 0 {
		values.Set("offset", strconv.Itoa(q.Offset))
	}
	return values
}

// OpenQuery filters GET /api/v1/asks/open, which reads the open asks at an earlier time.
type OpenQuery struct {
	AuthorSession, Project, AsOf string
}

// Values is the query of the read.
func (q OpenQuery) Values() url.Values {
	values := make(url.Values)
	if q.AuthorSession != "" {
		values.Set("author_session", q.AuthorSession)
	}
	if q.Project != "" {
		values.Set("project", q.Project)
	}
	if q.AsOf != "" {
		values.Set("as_of", q.AsOf)
	}
	return values
}

// Listed is one ask of a list on /api/v2, with the issue or project document that holds it.
type Listed struct {
	ID              string           `json:"id"`
	Ref             string           `json:"ref"`
	Question        string           `json:"question"`
	Kind            string           `json:"kind"`
	Urgency         string           `json:"urgency"`
	CreatedAt       string           `json:"created_at"`
	Priority        *int             `json:"priority"`
	Issue           *OpenAskIssue    `json:"issue"`
	Document        *OpenAskDocument `json:"document"`
	BlockID         *string          `json:"block_id"`
	WaitingOn       string           `json:"waiting_on,omitempty"`
	WaitingOnPerson string           `json:"waiting_on_person,omitempty"`
}

// IssueOpenAsks is the part of an issue read with include=open_asks that lists its open asks.
type IssueOpenAsks struct {
	OpenAsks []Listed `json:"open_asks"`
}
