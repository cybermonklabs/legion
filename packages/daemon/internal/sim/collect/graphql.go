package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RefusedQuery is a GraphQL body the collector refused to send, before any request: a document
// that holds a mutation or a subscription, or one it cannot read as queries and fragments alone.
// A collection only reads, and GitHub's GraphQL endpoint takes writes in the same POST.
type RefusedQuery struct {
	Query  string
	Reason string
}

func (e *RefusedQuery) Error() string {
	return fmt.Sprintf("collect: refused to send the GraphQL body %q to GitHub: %s; the collection sends a query alone", e.Query, e.Reason)
}

// queryOnly refuses a GraphQL document that is anything but queries and fragments: each
// definition must open with the keyword query or fragment, or with a selection set, which is a
// query; the names mutation and subscription stand nowhere outside a string; and every string,
// comment and bracket must close. Where the reading is in doubt it refuses.
func queryOnly(document string) error {
	refuse := func(reason string) error { return &RefusedQuery{Query: document, Reason: reason} }
	depth, opening, definitions := 0, true, 0
	for i := 0; i < len(document); {
		c := document[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case c == '#':
			end := strings.IndexByte(document[i:], '\n')
			if end < 0 {
				end = len(document) - i
			}
			i += end
		case strings.HasPrefix(document[i:], `"""`):
			end := i + 3
			for ; end < len(document) && !strings.HasPrefix(document[end:], `"""`); end++ {
				if strings.HasPrefix(document[end:], `\"""`) {
					end += 3
				}
			}
			if end >= len(document) {
				return refuse("a block string does not close")
			}
			if depth == 0 {
				return refuse("a string stands outside any definition")
			}
			i = end + 3
		case c == '"':
			end := i + 1
			for ; end < len(document) && document[end] != '"'; end++ {
				if document[end] == '\\' {
					end++
				} else if document[end] == '\n' {
					return refuse("a string does not close on its line")
				}
			}
			if end >= len(document) {
				return refuse("a string does not close")
			}
			if depth == 0 {
				return refuse("a string stands outside any definition")
			}
			i = end + 1
		case c == '{' || c == '(' || c == '[':
			if depth == 0 && opening {
				if c != '{' {
					return refuse("a definition opens with " + string(c))
				}
				opening = false
				definitions++
			}
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			if depth == 0 {
				return refuse("a bracket closes that never opened")
			}
			depth--
			if depth == 0 && c == '}' {
				opening = true
			}
			i++
		case c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z':
			end := i + 1
			for end < len(document) && (document[end] == '_' || 'a' <= document[end] && document[end] <= 'z' ||
				'A' <= document[end] && document[end] <= 'Z' || '0' <= document[end] && document[end] <= '9') {
				end++
			}
			name := document[i:end]
			switch {
			case name == "mutation" || name == "subscription":
				return refuse("it holds the name " + name)
			case depth == 0 && opening && name != "query" && name != "fragment":
				return refuse("a definition opens with " + name)
			case depth == 0 && opening:
				opening = false
				definitions++
			}
			i = end
		case depth == 0 && opening:
			return refuse("a definition opens with " + string(c))
		default:
			i++
		}
	}
	switch {
	case depth != 0:
		return refuse("a bracket does not close")
	case definitions == 0:
		return refuse("it holds no definition")
	case !opening:
		return refuse("its last definition has no selection")
	}
	return nil
}

// graphqlAnswer is GitHub's answer to a query of one repository's pull requests or heads: the rate
// limit the query spent and each aliased pull request or head, or the errors GitHub names.
type graphqlAnswer struct {
	Data *struct {
		RateLimit  *graphqlRateLimit           `json:"rateLimit"`
		Repository map[string]*json.RawMessage `json:"repository"`
	} `json:"data"`
	Errors    []graphqlError `json:"errors"`
	HasErrors bool           `json:"-"`
}

func (a *graphqlAnswer) UnmarshalJSON(body []byte) error {
	type wireAnswer graphqlAnswer
	var wire wireAnswer
	if err := json.Unmarshal(body, &wire); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	_, wire.HasErrors = fields["errors"]
	*a = graphqlAnswer(wire)
	return nil
}

// graphqlRateLimit is the query's rateLimit selection: the points it cost, those left, the
// limit of an hour and when the window resets.
type graphqlRateLimit struct {
	Cost      int       `json:"cost"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"resetAt"`
	Limit     int       `json:"limit"`
}

// graphqlError is one error of GitHub's answer: its type, its message and the path of the field
// it nulled.
type graphqlError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// String is the error as a failure names it.
func (e graphqlError) String() string {
	if e.Type != "" {
		return e.Type + ": " + e.Message
	}
	return e.Message
}

// alias is the alias of repository the error's path names, and whether it names one.
func (e graphqlError) alias() (string, bool) {
	if len(e.Path) < 2 || e.Path[0] != "repository" {
		return "", false
	}
	alias, named := e.Path[1].(string)
	return alias, named
}

// errGraphQLRateLimited is GitHub's rate limit answered inside a query's errors: its own limit
// (type RATE_LIMITED) or its secondary limit, which the message names.
var errGraphQLRateLimited = errors.New("GitHub's GraphQL rate limit refused the query")

// rateLimitedError is the first error of the answer that is GitHub's rate limit refusing the
// query, and whether it holds one.
func rateLimitedError(answer graphqlAnswer) (graphqlError, bool) {
	for _, failed := range answer.Errors {
		message := strings.ToLower(failed.Message)
		if failed.Type == "RATE_LIMITED" || strings.Contains(message, "secondary rate limit") || strings.Contains(message, "abuse") {
			return failed, true
		}
	}
	return graphqlError{}, false
}

// rateLimitProbe is the query a token's first GraphQL read is preceded by: its rateLimit alone,
// which names the limit and the reset before a query of pull requests spends any of it.
const rateLimitProbe = `query{rateLimit{limit cost remaining resetAt}}`

// query sends one GraphQL query of owner's repositories, a POST to GitHub's GraphQL endpoint
// carrying owner's token, and answers GitHub's answer. A document that is no query is refused
// before any request (queryOnly). The first query a token sends is preceded by the probe of its
// rateLimit (rateLimitProbe), which the probe's own answer is counted by.
func (r *githubReader) query(ctx context.Context, owner, document string, variables map[string]any) (graphqlAnswer, error) {
	if err := queryOnly(document); err != nil {
		return graphqlAnswer{}, err
	}
	token, _ := r.tokenFor(owner)
	if r.probed == nil {
		r.probed = map[string]bool{}
	}
	if !r.probed[token] && document != rateLimitProbe {
		probe, err := r.queryOnce(ctx, owner, rateLimitProbe, map[string]any{})
		if err != nil {
			return graphqlAnswer{}, err
		}
		if probe.HasErrors || probe.Data == nil || probe.Data.RateLimit == nil ||
			probe.Data.RateLimit.Limit <= 0 || probe.Data.RateLimit.ResetAt.IsZero() {
			return graphqlAnswer{}, &unreadableAnswer{what: "GraphQL rate-limit probe did not supply limit and reset"}
		}
		r.probed[token] = true
	}
	return r.queryOnce(ctx, owner, document, variables)
}

// queryBound applies GitHub's connection-cost formula to the collector's generated queries: each
// connection costs one request for each node the connections around it may hold, and a query
// costs its requests over 100, rounded up, at least 1. Each alias of a pull request's facts
// (:pullRequest() has one first:100 timeline connection, and further connections are counted
// separately. Each alias of a head's results (:object(, headSelection) has one checkSuites
// connection and a checkRuns connection in each of its headSuites suites, 1 + headSuites
// requests: GitHub charged 1 point for 1 such alias, 2 for 10 and 3 for 15, and the bound is 1, 3
// and 4.
func queryBound(document string) int {
	if heads := strings.Count(document, ":object("); heads > 0 {
		return max(1, (1+heads*(1+headSuites)+99)/100)
	}
	aliases := strings.Count(document, ":pullRequest(")
	connections := strings.Count(document, "first:") + strings.Count(document, "last:")
	extra := max(0, connections-aliases)
	return max(1, (1+aliases+extra+99)/100)
}

// queryOnce sends one query, held before it is sent to the points GitHub's formula bounds it by
// (queryBound) or the most an earlier query of the token cost, whichever is more, and counts the
// points the answer reports, or that bound where it reports none. An answer that reports more
// than the bound stops the collection (BudgetStop), which names the bound, the cost and the
// query. An answer of GitHub's rate limit is waited out as a refused REST read is (waitOut), to
// the reset its rateLimit names where its points are spent, and sent again.
func (r *githubReader) queryOnce(ctx context.Context, owner, document string, variables map[string]any) (graphqlAnswer, error) {
	body, err := json.Marshal(map[string]any{"query": document, "variables": variables})
	if err != nil {
		return graphqlAnswer{}, fmt.Errorf("collect: encode a GraphQL query: %w", err)
	}
	g := grant{owner: owner}
	token, _ := r.tokenOf(g)
	call := githubCall{grant: g, method: http.MethodPost, page: r.graphql, body: body, kind: SpendGraphQL}
	for waited := 0; ; waited++ {
		predicted := max(queryBound(document), r.budget.predicted(token, SpendGraphQL))
		call.bound = predicted
		content, header, err := r.send(ctx, call)
		if err != nil {
			return graphqlAnswer{}, err
		}
		var answer graphqlAnswer
		decodeErr := json.Unmarshal(content, &answer)
		units, limit, reset := predicted, 0, time.Time{}
		if answer.Data != nil && answer.Data.RateLimit != nil {
			units, limit, reset = max(answer.Data.RateLimit.Cost, 1), answer.Data.RateLimit.Limit, answer.Data.RateLimit.ResetAt
		} else {
			_, limit, reset = rateHeaders(header)
		}
		if err := r.budget.spend(token, SpendGraphQL, units, "graphql", limit, reset, r.clock()); err != nil {
			return graphqlAnswer{}, err
		}
		if units > predicted {
			return graphqlAnswer{}, r.budget.surprise(token, predicted, units, document)
		}
		if decodeErr != nil {
			return graphqlAnswer{}, &unreadableAnswer{what: "GitHub's GraphQL answer is no JSON object: " + decodeErr.Error()}
		}
		failed, limited := rateLimitedError(answer)
		if !limited {
			return answer, nil
		}
		refused := &serverRefusal{what: "GitHub", target: r.graphql.Path, status: http.StatusOK, body: failed.String(),
			header: header.Clone()}
		if refused.header == nil {
			refused.header = http.Header{}
		}
		if spent := answer.Data; spent != nil && spent.RateLimit != nil && spent.RateLimit.Remaining == 0 &&
			!spent.RateLimit.ResetAt.IsZero() {
			refused.header.Set("X-RateLimit-Remaining", "0")
			refused.header.Set("X-RateLimit-Reset", strconv.FormatInt(spent.RateLimit.ResetAt.Unix(), 10))
		}
		if err := r.waitOut(ctx, call, refused, fmt.Errorf("collect: %w: %s", errGraphQLRateLimited, failed), waited); err != nil {
			return graphqlAnswer{}, err
		}
	}
}
