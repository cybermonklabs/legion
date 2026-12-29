package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

func replayedBody(form apirefusal.Form, status int, stored []byte) []byte {
	if form != apirefusal.V2Problem || status/100 == 2 {
		return stored
	}
	return keptProblem(status, stored)
}

func replayedBrokerBody(form apirefusal.Form, codes []apicode.Code, status int, stored []byte) []byte {
	if status/100 == 2 {
		return stored
	}
	var kept struct {
		apirefusal.ErrorBody
		AnswerID string `json:"answer_id"`
	}
	named := json.Unmarshal(stored, &kept) == nil && kept.Code != ""
	if kept.AnswerID != "" || !named || !unmarkedOwnMessage(form, kept.ErrorBody) {
		if body, fromBroker := replayedBrokerRefusal(form, codes, status, stored); fromBroker {
			return body
		}
		if named {
			if body, rewritten := replayedUpstreamRefusal(form, kept.ErrorBody); rewritten {
				return body
			}
		}
	}
	return replayedBody(form, status, stored)
}

func keptProblem(status int, stored []byte) []byte {
	var parsed apirefusal.ErrorBody
	if json.Unmarshal(stored, &parsed) != nil || parsed.Code == "" {
		return stored
	}
	code, _ := apicode.ByName(parsed.Code)
	problem, err := apirefusal.ProblemOf(parsed.Code, apirefusal.Title(code, status), status, stored)
	if err != nil {
		return stored
	}
	return problem
}

var upstreamRefusalMessages = map[apicode.Code]string{
	apicode.AgentSecretsRefusalUndeclared: "",
	apicode.AgentSecretsUnavailable:       brokerUnreachableMessage,
}

var unmarkedOwnWords = ownWordsPatterns(map[apicode.Code][]string{
	apicode.AgentSecretsUnavailable: {"the secrets broker is unreachable"},
	apicode.BrowserSignInRequired: {
		"this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route",
	},
	apicode.InternalError:   {"internal server error"},
	apicode.InvalidDecision: {"request body must be a JSON object"},
	apicode.NotFound:        {"not found"},
	apicode.RequestTooLarge: {"request body exceeds the size limit", "request body exceeds %d bytes"},
})

func ownWordsPatterns(messages map[apicode.Code][]string) map[apicode.Code]*regexp.Regexp {
	patterns := make(map[apicode.Code]*regexp.Regexp, len(messages))
	for code, formats := range messages {
		alternatives := make([]string, len(formats))
		for i, format := range formats {
			alternatives[i] = ownWordsPattern(code, format)
		}
		patterns[code] = regexp.MustCompile(`^(?:` + strings.Join(alternatives, "|") + `)$`)
	}
	return patterns
}

func ownWordsPattern(code apicode.Code, format string) string {
	var pattern strings.Builder
	rest := format
	for {
		literal, after, verb := strings.Cut(rest, "%")
		pattern.WriteString(regexp.QuoteMeta(literal))
		if !verb {
			return pattern.String()
		}
		switch {
		case strings.HasPrefix(after, "s"):
			pattern.WriteString(".+")
		case strings.HasPrefix(after, "d"):
			pattern.WriteString("[0-9]+")
		default:
			panic(fmt.Sprintf("unmarkedOwnWords: the message %q of %v holds a verb that is neither %%s nor %%d", format, code))
		}
		rest = after[1:]
	}
}

func unmarkedOwnMessage(form apirefusal.Form, kept apirefusal.ErrorBody) bool {
	for code, words := range unmarkedOwnWords {
		if name, _, answers := apirefusal.VersionPair(form, code); answers && name == kept.Code && words.MatchString(kept.Error) {
			return true
		}
	}
	return false
}

func replayedUpstreamRefusal(form apirefusal.Form, kept apirefusal.ErrorBody) ([]byte, bool) {
	code, named := upstreamRefusalCode(form, kept.Code)
	if !named {
		return nil, false
	}
	message := upstreamRefusalMessages[code]
	if code == apicode.AgentSecretsRefusalUndeclared {
		message = replayedUndeclaredMessage(kept.Error)
	}
	answer := &errorAnswer{header: http.Header{}}
	apirefusal.Write(answer, nil, form, code, message)
	return answer.body.Bytes(), true
}

func upstreamRefusalCode(form apirefusal.Form, name string) (apicode.Code, bool) {
	for code := range upstreamRefusalMessages {
		if codeName, _, answers := apirefusal.VersionPair(form, code); answers && codeName == name {
			return code, true
		}
	}
	var none apicode.Code
	return none, false
}

var brokerUndeclaredAnswer = regexp.MustCompile(`^the secrets broker answered ([0-9]{3}) ([A-Z][A-Z0-9_]*)`)

var brokerUndeclaredAnswerNoCode = regexp.MustCompile(`^the secrets broker answered ([0-9]{3}) naming no code`)

func replayedUndeclaredMessage(text string) string {
	if found := brokerUndeclaredAnswer.FindStringSubmatch(text); found != nil && apicode.IsValidCodeShape(found[2]) {
		status, _ := strconv.Atoi(found[1])
		return brokerUndeclaredMessage(status, found[2])
	}
	if found := brokerUndeclaredAnswerNoCode.FindStringSubmatch(text); found != nil {
		status, _ := strconv.Atoi(found[1])
		return brokerUndeclaredMessage(status, "")
	}
	return "the secrets broker answered a refusal that no call of Dispatch declares"
}

func replayedBrokerRefusal(form apirefusal.Form, codes []apicode.Code, status int, stored []byte) (body []byte, fromBroker bool) {
	var parsed struct {
		apirefusal.ErrorBody
		AnswerID string `json:"answer_id"`
	}
	_ = json.Unmarshal(stored, &parsed)
	answer := &errorAnswer{header: http.Header{}}
	if form.Names() == apirefusal.V2 {
		code, message, declared := replayedDeclaredBrokerRefusal(status, parsed.Code, parsed.Error)
		if !declared {
			return nil, false
		}
		kept := keptBrokerMembers(stored)
		apirefusal.WriteBody(answer, nil, form, code, 0, func(name string) any {
			return kept.refusal(name, message)
		})
		return answer.body.Bytes(), true
	}
	if _, brokers := brokerMessageOnWire(status, parsed.Code); parsed.AnswerID == "" && !brokers && answersItself(form, codes, status, parsed.Code) {
		return nil, false
	}
	code, refusal := brokerRefusalOnV1(&cipher.Error{Status: status, Code: parsed.Code, Body: stored})
	apirefusal.WriteBody(answer, nil, form, code, 0, func(string) any { return refusal })
	return answer.body.Bytes(), true
}

func answersItself(form apirefusal.Form, codes []apicode.Code, status int, name string) bool {
	for _, code := range codes {
		if codeName, codeStatus, answers := apirefusal.VersionPair(form, code); answers && codeName == name && codeStatus == status {
			return true
		}
	}
	return false
}

func replayedDeclaredBrokerRefusal(status int, name, text string) (apicode.Code, string, bool) {
	code, message, declared := brokerFixedCode(status, name)
	if !declared {
		if undeclared := apicode.AgentSecretsRefusalUndeclared; name == undeclared.Name() && status == undeclared.Status() {
			return undeclared, replayedUndeclaredMessage(text), true
		}
	}
	return code, message, declared
}

func (route apiRoute) relaysBroker() bool {
	if slices.Contains(route.Refusals, brokerUnconfiguredRefusal) {
		return true
	}
	return route.Version == apiV1 && slices.Contains(brokerRouteSuccessors, route.Successor.Method+" "+route.Successor.Pattern)
}

var brokerRouteSuccessors = []string{
	"GET /credential-grants", "DELETE /credential-grants/{id}",
	"GET /credential-requests", "PUT /credential-requests/{id}/state",
	"POST /machine-login-lookups", "GET /machine-logins", "DELETE /machine-logins/{id}",
	"GET /me/signins", "DELETE /me/signins/{id}",
}

func (route apiRoute) keepsOwnRefusals() bool {
	return route.refusalForm() == apirefusal.V2Problem || route.relaysBroker()
}

func (s *server) mountBrokerReplays(routes []apiRoute) {
	declared := map[string][]apicode.Code{}
	for _, route := range routes {
		if route.Version == apiV2 && route.relaysBroker() {
			declared[route.Method+" "+strings.TrimPrefix(route.Pattern, versionPrefix(apiV2))] =
				routeOwnRefusalCodes(mountedPolicy(route), routeFactsOf(route, false))
		}
	}
	for index := range routes {
		route := &routes[index]
		if !route.relaysBroker() {
			continue
		}
		codes := operationCodes(mountedPolicy(*route), routeFactsOf(*route, false))
		if route.Version == apiV1 {
			codes = append(codes, declared[route.Successor.Method+" "+route.Successor.Pattern]...)
		}
		route.Replay = s.brokerReplay(codes, route.Replay)
	}
}

func (s *server) brokerReplay(codes []apicode.Code, recover keyedReplay) keyedReplay {
	return func(w http.ResponseWriter, r *http.Request, held heldRequestKey, stored []byte) {
		if held.recovery != nil && recover != nil {
			recover(w, r, held, stored)
			return
		}
		if !held.ownRefusal {
			form := requestRefusalForm(r)
			if held.problem != nil {
				form = form.Names()
			}
			body := replayedBrokerBody(form, codes, *held.status, held.response)
			if !bytes.Equal(body, held.response) {
				held.headers = held.headers.Clone()
				held.headers.Del("Content-Length")
				held.headers.Set("Content-Type", form.ContentType())
				held.response = body
			}
			held.ownRefusal = true
		}
		s.replayStoredAnswer(w, r, keyedRoute{}, held, false)
	}
}
