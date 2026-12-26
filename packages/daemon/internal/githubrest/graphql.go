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
)

func GraphQLEndpoint(endpoint string) string {
	if endpoint == "" {
		endpoint = "https://api.github.com"
	}
	return strings.TrimRight(endpoint, "/") + "/graphql"
}

const graphQLAccept = "application/vnd.github.merge-info-preview+json"

type GraphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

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

func (e GraphQLErrors) rateLimited(headers http.Header) bool {
	for _, entry := range e {
		if entry.Type == "RATE_LIMITED" {
			return true
		}
	}
	return len(e) > 0 && limitSignals(headers, e.Error())
}

const BudgetGraphQL Budget = "graphql"

func (c Client) GraphQL(ctx context.Context, query string, variables map[string]any, into any) error {
	encoded, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return fmt.Errorf("encode the GraphQL query: %w", err)
	}
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors GraphQLErrors   `json:"errors"`
	}
	_, _, _, headers, err := c.exchange(ctx, HTTPClient(), http.MethodPost, c.API, encoded, &answer, graphQLAccept)
	if err != nil {
		return err
	}
	path := "/graphql"
	if target, err := url.Parse(c.API); err == nil {
		path = c.answerPath(target)
	}
	if limited := GraphQLRateLimit(answer.Errors, headers, path); limited != nil {
		return limited
	}
	data := len(answer.Data) > 0 && string(answer.Data) != "null"
	if data {
		if err := json.Unmarshal(answer.Data, into); err != nil {
			return err
		}
	}
	if len(answer.Errors) > 0 {
		return answer.Errors
	}
	if !data {
		return errors.New("GitHub answered the GraphQL query with no data")
	}
	return nil
}

// GraphQLRateLimit is answered, the errors of a GraphQL answer GitHub sent 200 with headers, as the
// *Answer of GitHub's rate limit where they are one (rateLimited), with the wait the headers ask,
// or a minute (LimitHeaders.WaitAt), and the budget it spent; nil where they are no rate limit.
// path is the path the answer names. Client.GraphQL reads every query's answer by it, and appauth
// reads its token's viewer query by it.
func GraphQLRateLimit(answered GraphQLErrors, headers http.Header, path string) *Answer {
	if !answered.rateLimited(headers) {
		return nil
	}
	body, budget := answered.Error(), spent(headers, []byte(answered.Error()))
	if budget == BudgetCore {
		budget = BudgetGraphQL
	}
	limit := limitHeaders(headers)
	wait, _ := limit.WaitAt(time.Now())
	return &Answer{Method: http.MethodPost, Path: path, Status: http.StatusOK, Body: body, RateLimited: true,
		RetryAfter: wait, Budget: budget, Limit: limit}
}
