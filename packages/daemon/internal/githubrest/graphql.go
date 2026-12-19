package githubrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/oauth2call"
)

// GraphQLEndpoint is GitHub's GraphQL endpoint under endpoint, GitHub's API root; empty is
// https://api.github.com/graphql. A Client whose API is this sends queries (Client.GraphQL).
func GraphQLEndpoint(endpoint string) string {
	if endpoint == "" {
		endpoint = "https://api.github.com"
	}
	return strings.TrimRight(endpoint, "/") + "/graphql"
}

// graphQLAccept is the media type a query asks for: the merge-info preview, under which GitHub
// documents a pull request's `mergeStateStatus`, the field the merge-state reads ask for. GitHub
// reads the GraphQL API's previews from the Accept header, as gh's own client sends this one.
const graphQLAccept = "application/vnd.github.merge-info-preview+json"

// GraphQLError is one entry of the `errors` list a GraphQL answer carries: GitHub's message, its
// type where it names one (RATE_LIMITED, NOT_FOUND, FORBIDDEN and others), and the path of the
// field it is about, each step a field name or alias, or an index: ["repository", "p87"] for the
// pull request a query asked for under the alias p87.
type GraphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// GraphQLErrors is a GraphQL answer GitHub sent with a 2xx status and an `errors` list: the query
// was answered with no data the caller can take, or only part of it.
type GraphQLErrors []GraphQLError

func (e GraphQLErrors) Error() string {
	messages := make([]string, 0, len(e))
	for _, entry := range e {
		if entry.Type != "" {
			messages = append(messages, entry.Type+": "+entry.Message)
			continue
		}
		messages = append(messages, entry.Message)
	}
	return "GitHub answered the GraphQL query with errors: " + strings.Join(messages, "; ")
}

// rateLimited says whether e, the errors of a 200 GitHub sent with headers, is GitHub's rate
// limit: an error of GraphQL's own type for it (RATE_LIMITED), or, whatever the errors' types, the
// signals a REST answer's limit carries (signals: a retry-after, x-ratelimit-remaining: 0, or a
// message naming the secondary limit), which GitHub documents it may answer a query 200 with.
func (e GraphQLErrors) rateLimited(headers http.Header) bool {
	for _, entry := range e {
		if entry.Type == "RATE_LIMITED" {
			return true
		}
	}
	return len(e) > 0 && signals(headers, NamesSecondaryLimit(e.Error()))
}

// graphQLRead is a GraphQL answer as GraphQL reads it first (oauth2call.Answer.Decode): whether it
// carries data, a JSON object, and its errors. The data is read into the caller's value apart.
type graphQLRead struct {
	Data   *struct{}          `json:"data"`
	Errors []graphQLErrorRead `json:"errors"`
}

// graphQLErrorRead is an entry of a GraphQL answer's `errors` as GraphQL reads it: Decode refuses
// an interface value it would fill with the answer's text, so each step of its path is read as a
// field name or alias, or an index (graphQLStep), and handed to GraphQLError.Path as the value
// encoding/json fills an interface value with.
type graphQLErrorRead struct {
	Type    string        `json:"type"`
	Message string        `json:"message"`
	Path    []graphQLStep `json:"path"`
}

// graphQLStep is one step of a GraphQL error's path: a field name or alias, a JSON string read as a
// string, or an index, a JSON number read as a float64, as encoding/json fills an interface value.
type graphQLStep struct{ step any }

func (s *graphQLStep) UnmarshalJSON(data []byte) error {
	var name string
	if json.Unmarshal(data, &name) == nil {
		s.step = name
		return nil
	}
	var index float64
	if err := json.Unmarshal(data, &index); err != nil {
		return err
	}
	s.step = index
	return nil
}

// graphQLErrors is the read's errors as GraphQLErrors, nil for none.
func (r graphQLRead) graphQLErrors() GraphQLErrors {
	var all GraphQLErrors
	for _, entry := range r.Errors {
		var path []any
		for _, step := range entry.Path {
			path = append(path, step.step)
		}
		all = append(all, GraphQLError{Type: entry.Type, Message: entry.Message, Path: path})
	}
	return all
}

// BudgetGraphQL is the GraphQL API's own primary budget, the points of the token's queries, which
// GitHub keeps apart from the REST API's.
const BudgetGraphQL Budget = "graphql"

// GraphQL sends query with variables to the client's API, GitHub's GraphQL endpoint
// (GraphQLEndpoint), and reads the answer's `data` into into, whatever part of it GitHub gave.
// GitHub budgets queries apart from the REST API, by the points each costs, and a query of twenty
// pull requests costs one point. An answer other than 2xx is an *Answer, as a REST call's is, a
// rate limit among them, and so is a 200 whose errors are GitHub's rate limit (rateLimited:
// GraphQL's RATE_LIMITED, a retry-after, an exhausted budget, or the secondary limit's message),
// with the wait its headers ask, or a minute (LimitHeaders.WaitAt). A 2xx whose `errors` list is
// not empty is GraphQLErrors after the data it carries is read, so a caller that asked for several
// things takes those GitHub answered and reads each error's Path for the rest; one with no `data`
// and no errors is an error too. The answer is read through oauth2call.ReadAnswer, and the data
// into into through its Decode, as every answer a Client reads is (call). It is not named Query:
// the daemon's transaction guard (internal/textcheck) reads every method of that name that takes a
// context first as a database statement.
func (c Client) GraphQL(ctx context.Context, query string, variables map[string]any, into any) error {
	encoded, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return fmt.Errorf("encode the GraphQL query: %w", err)
	}
	var read oauth2call.Answer
	_, _, _, response, err := c.exchange(ctx, false, http.MethodPost, c.API, "", encoded, &read, graphQLAccept)
	if err != nil {
		return err
	}
	var answer graphQLRead
	if err := read.Decode(&answer); err != nil {
		return err
	}
	answered := answer.graphQLErrors()
	if answered.rateLimited(response.Header) {
		path := "/graphql"
		if target, err := url.Parse(c.API); err == nil {
			path = c.answerPath(target)
		}
		// A primary limit of a query is GraphQL's own budget, which GitHub names in
		// x-ratelimit-resource; spent reads a budget named nowhere as the REST API's core one.
		budget := spent(response.Header, NamesSecondaryLimit(answered.Error()))
		if budget == BudgetCore {
			budget = BudgetGraphQL
		}
		limit := limitHeaders(response)
		wait, _ := limit.WaitAt(time.Now())
		return &Answer{Method: http.MethodPost, Path: path, Status: http.StatusOK, Body: strings.TrimSpace(read.Words().String()), RateLimited: true,
			RetryAfter: wait, Budget: budget, Limit: limit, read: read}
	}
	if answer.Data != nil {
		if err := read.Decode(&struct {
			Data any `json:"data"`
		}{Data: into}); err != nil {
			return err
		}
	}
	if len(answered) > 0 {
		return answered
	}
	if answer.Data == nil {
		return errors.New("GitHub answered the GraphQL query with no data")
	}
	return nil
}
