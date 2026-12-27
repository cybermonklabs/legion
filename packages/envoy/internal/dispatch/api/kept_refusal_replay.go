package api

// kept_refusal_replay.go is the replay of an answer an earlier build kept under an idempotency key:
// a row with no mark that this build kept it (storedOwnRefusal), whose refusal may hold the words
// of a system Dispatch calls (replayedBody). No row this build keeps reaches it.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

func replayedBody(form apirefusal.Form, route keyedRoute, status int, stored []byte) []byte {
	if status/100 == 2 {
		return stored
	}
	var kept apirefusal.ErrorBody
	named := json.Unmarshal(stored, &kept) == nil && kept.Code != ""
	if !named || !unmarkedOwnMessage(form, kept) {
		if route.brokerRelay {
			if body, fromBroker := replayedBrokerRefusal(form, status, stored); fromBroker {
				return body
			}
		}
		if named {
			if body, rewritten := replayedUpstreamRefusal(form, kept); rewritten {
				return body
			}
		}
	}
	if form != apirefusal.V2Problem {
		return stored
	}
	return keptProblem(status, stored)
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
	apicode.GitHubUnreadable:              "GitHub could not be read for this request",
	apicode.SourceAccess:                  "Dispatch cannot read the repository and branch this request named",
	apicode.DeliverySettingsAccess:        "Dispatch cannot read the deploy repository this request named",
	apicode.CheckRunNotShown:              "GitHub refuses Dispatch the read of the check run this result needs",
	apicode.EnvoyUnavailable:              listenerUnansweredMessage,
	apicode.EnvoyUnsubscribeFailed:        listenerUnsubscribeFailedMessage,
	apicode.AgentSecretsRefusalUndeclared: "",
	apicode.AgentSecretsUnavailable:       brokerUnreachableMessage,
}

// unmarkedOwnWords is, by code, each message a build that keeps no mark (storedOwnRefusal) wrote
// itself under a code whose kept refusal can carry upstream text where that build wrote it: a code
// of upstreamRefusalMessages on any route, and on a route that relays the secrets broker a code
// the broker answers too (brokerMessageOnWire). Each is a literal, or a format whose verbs stood
// for Dispatch's own values (a session, a claim's holder, an attempt, the body limit), never an
// error's text. A row with no mark in one of them keeps its words (replayedBody). They are that
// build's words, so a change of this build's messages leaves them as they are.
var unmarkedOwnWords = ownWordsPatterns(map[apicode.Code][]string{
	apicode.AgentSecretsUnavailable: {"the secrets broker is unreachable"},
	apicode.BrowserSignInRequired: {
		"this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route",
	},
	apicode.EnvoyUnavailable: {
		"ENVOY_URL is not configured",
		"envoy listener: ENVOY_URL is not configured",
		"ENVOY_URL is not configured, so Dispatch cannot tell whether %s is still working",
		"the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues",
		"the Envoy listener cannot yet read which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery",
		"Dispatch is still recording delivery attempt %d",
		"the listener does not name this session as the current role holder",
		"the listener could not yet confirm the role delivery handover",
		"the listener has not confirmed the role delivery handover",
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

func replayedBrokerRefusal(form apirefusal.Form, status int, stored []byte) (body []byte, fromBroker bool) {
	var parsed apirefusal.ErrorBody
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
	if _, brokers := brokerMessageOnWire(status, parsed.Code); !brokers && answersItself(form, status, parsed.Code) {
		return nil, false
	}
	relayBrokerResponse(answer, nil, nil, &cipher.Error{Status: status, Code: parsed.Code, Body: stored})
	return answer.body.Bytes(), true
}

func answersItself(form apirefusal.Form, status int, name string) bool {
	for _, code := range apicode.All() {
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
