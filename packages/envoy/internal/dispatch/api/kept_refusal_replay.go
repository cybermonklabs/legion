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

// replayedBody is the body a repeat is answered with, in form, for an answer of status an earlier
// build kept, stored its bytes: a row with no mark (storedOwnRefusal). A kept 2xx is its own bytes.
// A kept refusal is its own bytes too, but where its message can hold the words of a system
// Dispatch calls: an earlier build wrote the words of GitHub, of the Envoy listener or of the
// secrets broker into some of them, and a key lives a day, so such a refusal is written again here
// as this build writes one. A refusal in words that build wrote itself under its code
// (unmarkedOwnWords) keeps them. Otherwise, on a route that relays the secrets broker the broker's
// rule decides a refusal the broker wrote, whatever code the body carries (replayedBrokerRefusal),
// since the body is the broker's answer relayed; a refusal of that route that Dispatch wrote
// itself, and every refusal of any other route, is written again only where its code is one of
// upstreamRefusalMessages (replayedUpstreamRefusal). A refusal Dispatch wrote under any other code
// keeps its words: the message of such a code never held what another system answered, only
// Dispatch's own words and values. On a route the rules of /api/v2 bind, a refusal that keeps its
// words and was kept as {code, error} is answered as this build answers it, an RFC 9457 problem
// (keptProblem).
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

// keptProblem is stored, a refusal kept at status on a route the rules of /api/v2 bind, as this
// build answers it: the problem of its code's name and status (apirefusal.ProblemOf), titled as
// the code /api/v2 answers under that name is (apicode.ByName), with every member stored holds.
// A problem this build kept already holds the members of its header, which ProblemOf refuses, so
// it is stored itself, as is a body that names no code or is no refusal object.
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

// upstreamRefusalMessages is the message a kept refusal of each code whose live message names what
// a system Dispatch calls answered is replayed with: Dispatch's own words for what failed, naming
// nothing of the request, since the stored body holds only the code and the first answer's message
// (the live message of SOURCE_ACCESS names the repository and branch the request asked for, which
// the replay does not read). The broker's two codes are here for a refusal of any route that the
// broker's token check wrote, and a route that relays the broker answers them under this rule when
// the broker did not write them.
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

// ownWordsPatterns is each code's messages as one pattern that matches a whole message: each
// literal as it stands, %s any text of one line and %d a number. Any other verb, or a lone %, would
// stand in the pattern as its own characters and match no message its entry was written for, so
// such an entry panics, naming itself and its code.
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

// ownWordsPattern is format, a message of code, as the pattern ownWordsPatterns makes of it.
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

// unmarkedOwnMessage reports whether kept, a refusal with no mark of a route whose refusals take
// form, is in the words its build wrote itself: a message of unmarkedOwnWords under a code that
// form answers under kept's name.
func unmarkedOwnMessage(form apirefusal.Form, kept apirefusal.ErrorBody) bool {
	for code, words := range unmarkedOwnWords {
		if name, _, answers := apirefusal.VersionPair(form, code); answers && name == kept.Code && words.MatchString(kept.Error) {
			return true
		}
	}
	return false
}

// replayedUpstreamRefusal is kept, a refusal with no mark of any route but a refusal the secrets
// broker wrote on a route that relays it (replayedBrokerRefusal), written again in form under its
// own code with that code's fixed message (upstreamRefusalMessages), and false where its code is
// not one of them. The refusal is written by the writer of a live answer into a held answer, so
// its bytes are the bytes that code is answered with now.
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

// upstreamRefusalCode is the code of upstreamRefusalMessages that form answers under name, and
// false where none does: a code the form does not answer is no code it kept under that name.
func upstreamRefusalCode(form apirefusal.Form, name string) (apicode.Code, bool) {
	for code := range upstreamRefusalMessages {
		if codeName, _, answers := apirefusal.VersionPair(form, code); answers && codeName == name {
			return code, true
		}
	}
	return apicode.Code{}, false
}

// brokerUndeclaredAnswer reads the status and the code a stored AGENT_SECRETS_REFUSAL_UNDECLARED
// message names (brokerUndeclaredMessage) before any text that follows them.
var brokerUndeclaredAnswer = regexp.MustCompile(`^the secrets broker answered ([0-9]{3}) ([A-Z][A-Z0-9_]*)`)

// brokerUndeclaredAnswerNoCode is the same message of an answer that named no code.
var brokerUndeclaredAnswerNoCode = regexp.MustCompile(`^the secrets broker answered ([0-9]{3}) naming no code`)

// replayedUndeclaredMessage is the message of a kept AGENT_SECRETS_REFUSAL_UNDECLARED whose stored
// message is text: the status and the code it names, said again as brokerUndeclaredMessage says
// them without the broker's words that an earlier build appended, and a message of no words of the
// broker's where text names none.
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

// replayedBrokerRefusal is stored, a refusal with no mark (storedOwnRefusal) kept at status on a
// route that relays the secrets broker (apiRoute.BrokerRelay) and answered again to a repeat of
// its key, as a route of form answers such a refusal now, where the broker wrote it: its stored
// status and, where it names a code of a code's shape, its stored code, with the fixed message of
// that code (brokerFixedMessages) or the status and code alone (brokerUndeclaredMessage),
// answer_id and approve_url where the stored body holds them, and no other member. A body that is
// no JSON object, or whose code is no string of a code's shape, is AGENT_SECRETS_UNAVAILABLE at
// the stored status, as relayBrokerResponse answers a page the broker did not write. /api/v2
// answers a code its routes declare under that code, and a refusal the first answer made of an
// undeclared code (AGENT_SECRETS_REFUSAL_UNDECLARED) with the status and code its message named,
// without the broker's words. The refusal is written by the writers of a live answer into a held
// answer, and none of its bytes is the stored body's.
//
// fromBroker is false for a refusal the broker did not write, which is no body to answer: a
// refusal the route wrote itself, such as 404 FEATURE_OFF for a Dispatch with no broker, would
// otherwise be answered as "the secrets broker answered 404 FEATURE_OFF". On /api/v2 that is any
// code that is neither a code a call declares nor AGENT_SECRETS_REFUSAL_UNDECLARED; on /api/v1,
// where the broker may answer any code, it is a code Dispatch answers itself at the stored status
// that the broker does not answer there too (brokerMessageOnWire). A refusal the route wrote
// itself under a code the broker answers too is told by its words (unmarkedOwnWords), before
// this rule is read.
func replayedBrokerRefusal(form apirefusal.Form, status int, stored []byte) (body []byte, fromBroker bool) {
	var parsed apirefusal.ErrorBody
	// A body that is no JSON object, or one whose code is no string, leaves the code empty.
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

// answersItself reports whether Dispatch itself answers status under name in form, a code of its
// own (apicode.All) at the status it gives it there.
func answersItself(form apirefusal.Form, status int, name string) bool {
	for _, code := range apicode.All() {
		if codeName, codeStatus, answers := apirefusal.VersionPair(form, code); answers && codeName == name && codeStatus == status {
			return true
		}
	}
	return false
}

// replayedDeclaredBrokerRefusal is the code and the message /api/v2 answers a kept refusal at
// status under name with, where it is one a call declares (brokerFixedMessages) or the 502 of an
// undeclared refusal, whose stored message is text.
func replayedDeclaredBrokerRefusal(status int, name, text string) (apicode.Code, string, bool) {
	code, message, declared := brokerFixedCode(status, name)
	if !declared {
		if undeclared := apicode.AgentSecretsRefusalUndeclared; name == undeclared.Name() && status == undeclared.Status() {
			return undeclared, replayedUndeclaredMessage(text), true
		}
	}
	return code, message, declared
}
