package dispatchsettings

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const refusalTextWithheld = "(its text is withheld)"

const emailForm = `[A-Za-z0-9._+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63}){1,3}`

var personAddress = regexp.MustCompile(`^` + emailForm + `$`)

var knownBrokerRefusals = map[string]bool{
	"no entry lists the account this token names":         true,
	"too many token requests; try again later":            true,
	"the proof's iat is outside the broker's skew window": true,
}

var knownOAuthErrorCodes = map[string]bool{
	"invalid_request":         true,
	"invalid_client":          true,
	"invalid_grant":           true,
	"unauthorized_client":     true,
	"unsupported_grant_type":  true,
	"invalid_scope":           true,
	"access_denied":           true,
	"server_error":            true,
	"temporarily_unavailable": true,
	"invalid_target":          true,
	"invalid_dpop_proof":      true,
	"use_dpop_nonce":          true,
	"membership_held":         true,
}

var libraryDescriptions = []string{
	"The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client.",
	"The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.",
	"The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server.",
	"The authorization server encountered an unexpected condition that prevented it from fulfilling the request.",
	"The requested scope is invalid, unknown, or malformed.",
}

var refusalCodePrefix = regexp.MustCompile(`^[A-Z][A-Z_]{1,63}: `)

var refusalCodePrefixes = []string{podSessionPending + ": ", "session_name_not_this_registrars: "}

func brokerHint(text string) string {
	for _, fixed := range libraryDescriptions {
		if strings.HasPrefix(text, fixed+" ") {
			return text[len(fixed)+1:]
		}
	}
	for _, prefix := range refusalCodePrefixes {
		if strings.HasPrefix(text, prefix) {
			return text[len(prefix):]
		}
	}
	return refusalCodePrefix.ReplaceAllString(text, "")
}

type knownRefusal struct {
	pattern *regexp.Regexp
}

var knownBrokerRefusalPatterns []knownRefusal

func isKnownBrokerRefusal(text string, context refusalContext) bool {
	hint := brokerHint(text)
	if knownBrokerRefusals[hint] {
		return true
	}
	for _, known := range knownBrokerRefusalPatterns {
		matched := known.pattern.FindStringSubmatch(hint)
		if matched == nil {
			continue
		}
		person, session := "", ""
		hasPerson, hasSession := false, false
		var again []string
		for at, name := range known.pattern.SubexpNames() {
			switch {
			case name == "person":
				person, hasPerson = matched[at], true
			case name == "session":
				session, hasSession = matched[at], true
			case strings.HasPrefix(name, samePersonGroup):
				again = append(again, matched[at])
			}
		}
		if slices.ContainsFunc(again, func(named string) bool { return named != person }) {
			continue
		}
		if hasSession && (context.session == nil || session != *context.session) {
			return false
		}
		if hasPerson && context.person != nil {
			return strings.EqualFold(person, *context.person)
		}
		return true
	}
	return false
}

func shownOAuthCode(code string) string {
	if code == "" {
		return ""
	}
	if knownOAuthErrorCodes[code] {
		return code
	}
	return "unrecognised error code (" + strconv.Itoa(hookkit.UTF16Len(code)) + " chars)"
}

func itoa(n int) string { return strconv.Itoa(n) }

func personNamed(person string) string {
	if personAddress.MatchString(person) {
		return person
	}
	return "a person whose sign-in names no email address"
}

func signInNamed(person string) string {
	if personAddress.MatchString(person) {
		return person + "'s sign-in"
	}
	return "a sign-in that names no email address"
}

func scrubbed(held *hookkit.Held, text string) string {
	if held == nil {
		return text
	}
	return held.Scrub(text)
}

func holding(held *hookkit.Held, value string) string {
	if held != nil {
		held.Hold(value)
	}
	return value
}
