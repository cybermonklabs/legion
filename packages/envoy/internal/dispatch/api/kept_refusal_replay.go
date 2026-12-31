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

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cipher"
)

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
	return core.ReplayedBody(form, status, stored)
}

var upstreamRefusalMessages = map[apicode.Code]string{
	apicode.AgentSecretsRefusalUndeclared: "",
	apicode.AgentSecretsUnavailable:       core.BrokerUnreachableMessage,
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
	answer := &core.ErrorAnswer{HeaderForAPI: http.Header{}}
	apirefusal.Write(answer, nil, form, code, message)
	return answer.Body.Bytes(), true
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
		return core.BrokerUndeclaredMessage(status, found[2])
	}
	if found := brokerUndeclaredAnswerNoCode.FindStringSubmatch(text); found != nil {
		status, _ := strconv.Atoi(found[1])
		return core.BrokerUndeclaredMessage(status, "")
	}
	return "the secrets broker answered a refusal that no call of Dispatch declares"
}

func replayedBrokerRefusal(form apirefusal.Form, codes []apicode.Code, status int, stored []byte) (body []byte, fromBroker bool) {
	var parsed struct {
		apirefusal.ErrorBody
		AnswerID string `json:"answer_id"`
	}
	_ = json.Unmarshal(stored, &parsed)
	answer := &core.ErrorAnswer{HeaderForAPI: http.Header{}}
	if form.Names() == apirefusal.V2 {
		code, message, declared := replayedDeclaredBrokerRefusal(status, parsed.Code, parsed.Error)
		if !declared {
			return nil, false
		}
		kept := core.KeptBrokerMembers(stored)
		apirefusal.WriteBody(answer, nil, form, code, 0, func(name string) any {
			return kept.Refusal(name, message)
		})
		return answer.Body.Bytes(), true
	}
	if _, brokers := apiaccess.BrokerMessageOnWire(status, parsed.Code); parsed.AnswerID == "" && !brokers && answersItself(form, codes, status, parsed.Code) {
		return nil, false
	}
	code, refusal := apiaccess.BrokerRefusalOnV1(&cipher.Error{Status: status, Code: parsed.Code, Body: stored})
	apirefusal.WriteBody(answer, nil, form, code, 0, func(string) any { return refusal })
	return answer.Body.Bytes(), true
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
	code, message, declared := apiaccess.BrokerFixedCode(status, name)
	if !declared {
		if undeclared := apicode.AgentSecretsRefusalUndeclared; name == undeclared.Name() && status == undeclared.Status() {
			return undeclared, replayedUndeclaredMessage(text), true
		}
	}
	return code, message, declared
}

func (s *server) keepsOwnRefusals(route core.ApiRoute) bool {
	return route.RefusalFormForAPI() == apirefusal.V2Problem || s.BrokerRoutes[route.Method+" "+route.Pattern]
}

func (s *server) mountBrokerReplays(routes []core.ApiRoute) map[string]bool {
	declared := map[string][]apicode.Code{}
	brokerRoutes := make(map[string]bool)
	for _, route := range routes {
		if route.Version == core.ApiV2 && slices.Contains(route.Refusals, core.BrokerUnconfiguredRefusal) {
			declared[route.Method+" "+strings.TrimPrefix(route.Pattern, core.VersionPrefix(core.ApiV2))] =
				routeOwnRefusalCodes(mountedPolicy(route), routeFactsOf(route))
			brokerRoutes[route.Method+" "+route.Pattern] = true
		}
	}
	for index := range routes {
		route := &routes[index]
		successorCodes, successorRelays := declared[route.Successor.Method+" "+route.Successor.Pattern]
		if !brokerRoutes[route.Method+" "+route.Pattern] && !(route.Version == core.ApiV1 && successorRelays) {
			continue
		}
		brokerRoutes[route.Method+" "+route.Pattern] = true
		codes := operationCodes(mountedPolicy(*route), routeFactsOf(*route))
		if route.Version == core.ApiV1 {
			codes = append(codes, successorCodes...)
		}
		route.Replay = s.brokerReplay(codes, route.Replay)
	}
	return brokerRoutes
}

func (s *server) brokerReplay(codes []apicode.Code, recover core.KeyedReplay) core.KeyedReplay {
	return func(w http.ResponseWriter, r *http.Request, held core.HeldRequestKey, stored []byte) {
		if held.Recovery != nil && recover != nil {
			recover(w, r, held, stored)
			return
		}
		if !held.OwnRefusal {
			form := core.RequestRefusalForm(r)
			if held.Problem != nil {
				form = form.Names()
			}
			body := replayedBrokerBody(form, codes, *held.Status, held.Response)
			if !bytes.Equal(body, held.Response) {
				held.Headers = held.Headers.Clone()
				held.Headers.Del("Content-Length")
				held.Headers.Set("Content-Type", form.ContentType())
				held.Response = body
			}
			held.OwnRefusal = true
		}
		s.ReplayStoredAnswer(w, r, core.KeyedRoute{}, held, false)
	}
}
