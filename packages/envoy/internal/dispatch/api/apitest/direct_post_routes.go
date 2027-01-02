//go:build testhooks

package apitest

import (
	"net/http/httptest"
)

type DirectPostRule string

const (
	RuleSessionRead   DirectPostRule = "the session rule of a read"
	RuleRefusedWrite  DirectPostRule = "a refused write"
	RuleReply         DirectPostRule = "the reply rule"
	RuleRetry         DirectPostRule = "a Retry"
	RuleTake          DirectPostRule = "the take"
	RuleNotOnTheIssue DirectPostRule = "a read within an issue"
)

type DirectPostRoute struct {
	Rule   DirectPostRule
	Body   func(text string) map[string]any
	Header map[string]string
	Text   bool
}

func answering(text string) map[string]any {
	return map[string]any{"attempt": 1, "body": "An answer: " + text}
}

var DirectPostRoutes = map[string]DirectPostRoute{
	"GET /api/v1/comments/{id}":                           {Rule: RuleSessionRead, Text: true},
	"GET /api/v2/comments/{id}":                           {Rule: RuleSessionRead, Text: true},
	"GET /api/v1/comments/{id}/blocks":                    {Rule: RuleSessionRead},
	"GET /api/v1/comments/{id}/history":                   {Rule: RuleSessionRead},
	"GET /api/v2/comments/{id}/body":                      {Rule: RuleSessionRead, Text: true},
	"GET /api/v2/comments/{id}/corrections":               {Rule: RuleSessionRead},
	"GET /api/v2/comments/{id}/followers":                 {Rule: RuleSessionRead},
	"GET /api/v1/comments/{id}/followers":                 {Rule: RuleSessionRead},
	"PATCH /api/v1/comments/{id}":                         {Rule: RuleRefusedWrite, Body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"PATCH /api/v2/comments/{id}":                         {Rule: RuleRefusedWrite, Body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"PUT /api/v2/comments/{id}/body":                      {Rule: RuleRefusedWrite, Body: func(string) map[string]any { return map[string]any{"body": "An edit."} }, Header: map[string]string{"If-Match": `"a-read"`}},
	"DELETE /api/v1/comments/{id}":                        {Rule: RuleRefusedWrite},
	"DELETE /api/v2/comments/{id}":                        {Rule: RuleRefusedWrite},
	"PUT /api/v2/comments/{id}/state":                     {Rule: RuleRefusedWrite, Body: func(string) map[string]any { return map[string]any{"state": "resolved"} }},
	"POST /api/v1/comments/{id}/accept":                   {Rule: RuleRefusedWrite},
	"POST /api/v1/comments/{id}/reject":                   {Rule: RuleRefusedWrite},
	"POST /api/v1/comments/{id}/resolve":                  {Rule: RuleRefusedWrite},
	"POST /api/v1/comments/{id}/reopen":                   {Rule: RuleRefusedWrite},
	"PUT /api/v1/comments/{id}/followers/{session_id}":    {Rule: RuleRefusedWrite},
	"DELETE /api/v1/comments/{id}/followers/{session_id}": {Rule: RuleRefusedWrite},
	"PUT /api/v2/comments/{id}/followers/{session_id}":    {Rule: RuleRefusedWrite},
	"DELETE /api/v2/comments/{id}/followers/{session_id}": {Rule: RuleRefusedWrite},
	"POST /api/v1/comments/{id}/reply":                    {Rule: RuleReply, Body: answering},
	"POST /api/v2/comments/{id}/replies":                  {Rule: RuleReply, Body: answering},
	"POST /api/v1/comments/{id}/direct-replies":           {Rule: RuleReply, Body: answering},
	"POST /api/v2/comments/{id}/direct-replies":           {Rule: RuleReply, Body: answering},
	"POST /api/v1/comments/{id}/deliveries": {Rule: RuleRetry, Body: func(string) map[string]any {
		return map[string]any{"delivery": "aside"}
	}},
	"POST /api/v2/comments/{id}/deliveries": {Rule: RuleRetry, Body: func(string) map[string]any {
		return map[string]any{"delivery": "aside"}
	}},
	"PUT /api/v2/comments/{id}/deliveries/{attempt}/state":   {Rule: RuleTake, Body: func(string) map[string]any { return map[string]any{"state": "accepted"} }},
	"GET /api/v1/issues/{key}/messages/{id}":                 {Rule: RuleNotOnTheIssue},
	"GET /api/v1/messages/{id}":                              {Rule: RuleSessionRead, Text: true},
	"GET /api/v2/messages/{id}":                              {Rule: RuleSessionRead, Text: true},
	"GET /api/v1/messages/{id}/blocks":                       {Rule: RuleSessionRead},
	"GET /api/v1/messages/{id}/history":                      {Rule: RuleSessionRead},
	"GET /api/v2/messages/{id}/corrections":                  {Rule: RuleSessionRead},
	"PATCH /api/v1/messages/{id}":                            {Rule: RuleRefusedWrite, Body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"PATCH /api/v2/messages/{id}":                            {Rule: RuleRefusedWrite, Body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"DELETE /api/v1/messages/{id}":                           {Rule: RuleRefusedWrite},
	"DELETE /api/v2/messages/{id}":                           {Rule: RuleRefusedWrite},
	"POST /api/v1/messages/{id}/reply":                       {Rule: RuleReply, Body: answering},
	"POST /api/v2/messages/{id}/replies":                     {Rule: RuleReply, Body: answering},
	"POST /api/v1/messages/{id}/deliveries":                  {Rule: RuleRetry, Body: func(string) map[string]any { return map[string]any{"delivery": "aside"} }},
	"POST /api/v2/messages/{id}/deliveries":                  {Rule: RuleRetry, Body: func(string) map[string]any { return map[string]any{"delivery": "aside"} }},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {Rule: RuleTake, Body: func(string) map[string]any { return map[string]any{} }},
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state":   {Rule: RuleTake, Body: func(string) map[string]any { return map[string]any{"state": "accepted"} }},
}

type DirectCaller struct {
	Name    string
	Session string
	Person  bool
}

type DirectAnswer struct {
	Status int
	Code   string
}

const (
	AnyStatus2xx = 2
	AnyStatus4xx = 4
)

func (want DirectAnswer) Holds(response *httptest.ResponseRecorder) bool {
	switch want.Status {
	case AnyStatus2xx:
		if response.Code < 200 || response.Code > 299 {
			return false
		}
	case AnyStatus4xx:
		if response.Code < 400 || response.Code > 499 {
			return false
		}
	default:
		if response.Code != want.Status {
			return false
		}
	}
	return want.Code == "" || RefusalCode(response.Body.Bytes()) == want.Code
}
