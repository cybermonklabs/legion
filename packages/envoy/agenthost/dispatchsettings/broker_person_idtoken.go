package dispatchsettings

import (
	"encoding/base64"
	"math"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const idTokenClockTolerance = 30

func unsupportedOperation(message string) error {
	return &oauthClientError{message: "unsupported operation", code: oauthUnsupported, cause: &codedError{message: message, code: oauthUnsupported, name: "UnsupportedOperationError"}}
}

func validateIDToken(token string, metadata *issuerMetadata, clientID string, at time.Time) error {
	invalid := func(message string) error { return openIDError(message, oauthInvalid) }
	compared := func(message string) error { return openIDError(message, oauthClaimComparison) }
	timestamp := func(message string) error { return openIDError(message, oauthTimestampCheck) }
	parts := strings.Split(token, ".")
	if len(parts) == 5 {
		return unsupportedOperation("JWE decryption is not configured")
	}
	if len(parts) != 3 {
		return invalid("Invalid JWT")
	}
	header, ok := jwtSegment(parts[0])
	if !ok {
		return openIDError("failed to parse JWT Header body as base64url encoded JSON", oauthParseError)
	}
	headerObject, ok := header.(hookkit.Object)
	if !ok {
		return invalid("JWT Header must be a top level object")
	}
	if !idTokenAlgAllowed(headerObject, metadata.object) {
		return invalid(`unexpected JWT "alg" header parameter`)
	}
	if _, present := headerObject.Get("crit"); present {
		return unsupportedOperation(`no JWT "crit" header parameter extensions are supported`)
	}
	payload, ok := jwtSegment(parts[1])
	if !ok {
		return openIDError("failed to parse JWT Payload body as base64url encoded JSON", oauthParseError)
	}
	claims, ok := payload.(hookkit.Object)
	if !ok {
		return invalid("JWT Payload must be a top level object")
	}
	now := math.Floor(float64(at.UnixMilli()) / 1000)
	if exp, present := claims.Get("exp"); present {
		seconds, isNumber := jsNumberValue(exp)
		if !isNumber {
			return invalid(`unexpected JWT "exp" (expiration time) claim type`)
		}
		if seconds <= now-idTokenClockTolerance {
			return timestamp(`unexpected JWT "exp" (expiration time) claim value, expiration is past current timestamp`)
		}
	}
	if iat, present := claims.Get("iat"); present {
		if _, isNumber := jsNumberValue(iat); !isNumber {
			return invalid(`unexpected JWT "iat" (issued at) claim type`)
		}
	}
	if iss, present := claims.Get("iss"); present {
		if _, isText := iss.(string); !isText {
			return invalid(`unexpected JWT "iss" (issuer) claim type`)
		}
	}
	if nbf, present := claims.Get("nbf"); present {
		seconds, isNumber := jsNumberValue(nbf)
		if !isNumber {
			return invalid(`unexpected JWT "nbf" (not before) claim type`)
		}
		if seconds > now+idTokenClockTolerance {
			return timestamp(`unexpected JWT "nbf" (not before) claim value`)
		}
	}
	aud, _ := claims.Get("aud")
	audiences, isList := aud.([]any)
	if _, present := claims.Get("aud"); present {
		if _, isText := aud.(string); !isText && !isList {
			return invalid(`unexpected JWT "aud" (audience) claim type`)
		}
	}
	for _, claim := range []string{"aud", "exp", "iat", "iss", "sub"} {
		if _, present := claims.Get(claim); !present {
			return invalid(`JWT "` + claim + `" claim missing`)
		}
	}
	iss, _ := claims.Get("iss")
	if iss != expectedIssuer(metadata, claims) {
		return compared(`unexpected JWT "iss" (issuer) claim value`)
	}
	if isList {
		found := false
		for _, one := range audiences {
			if one == any(clientID) {
				found = true
			}
		}
		if !found {
			return compared(`unexpected JWT "aud" (audience) claim value`)
		}
	} else if aud != any(clientID) {
		return compared(`unexpected JWT "aud" (audience) claim value`)
	}
	if sub, _ := claims.Get("sub"); !isString(sub) {
		return invalid(`unexpected JWT "sub" (subject) claim type`)
	}
	if isList && len(audiences) != 1 {
		azp, present := claims.Get("azp")
		if !present {
			return compared(`ID Token "aud" (audience) claim includes additional untrusted audiences`)
		}
		if azp != any(clientID) {
			return compared(`unexpected ID Token "azp" (authorized party) claim value`)
		}
	}
	if authTime, present := claims.Get("auth_time"); present {
		seconds, isNumber := jsNumberValue(authTime)
		if !isNumber || math.IsInf(seconds, 0) || seconds < 0 {
			return invalid(`ID Token "auth_time" (authentication time) must be a non-negative number`)
		}
	}
	return nil
}

func isString(value any) bool {
	_, ok := value.(string)
	return ok
}

func jwtSegment(segment string) (any, bool) {
	raw, ok := base64URLBytes(segment)
	if !ok {
		return nil, false
	}
	return jsonValueOf(strings.TrimPrefix(decodeUTF8(raw), "\ufeff"))
}

func base64URLBytes(text string) ([]byte, bool) {
	text = strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\f', '\r', ' ':
			return -1
		}
		return r
	}, text)
	padding := len(text) - len(strings.TrimRight(text, "="))
	body := text[:len(text)-padding]
	switch {
	case padding > 2, strings.Contains(body, "="), len(body)%4 == 1:
		return nil, false
	case padding > 0 && (len(body)+padding)%4 != 0:
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	return raw, err == nil
}

func idTokenAlgAllowed(header, metadata hookkit.Object) bool {
	alg, present := header.Get("alg")
	if supported, _ := metadata.Get("id_token_signing_alg_values_supported"); supported != nil {
		if list, isList := supported.([]any); isList {
			for _, one := range list {
				if present && sameJSValue(one, alg) {
					return true
				}
			}
			return false
		}
	}
	return alg == any("RS256")
}

func sameJSValue(a, b any) bool {
	left, leftNumber := jsNumberValue(a)
	right, rightNumber := jsNumberValue(b)
	if leftNumber || rightNumber {
		return leftNumber && rightNumber && left == right
	}
	switch a.(type) {
	case string, bool, nil:
		return a == b
	}
	return false
}

func expectedIssuer(metadata *issuerMetadata, claims hookkit.Object) any {
	if !metadata.entra {
		return metadata.issuer
	}
	tid, present := claims.Get("tid")
	replacement := "undefined"
	if present {
		replacement = jsStringOf(tid)
	}
	at := strings.Index(metadata.issuer, "{tenantid}")
	if at < 0 {
		return metadata.issuer
	}
	before, after := metadata.issuer[:at], metadata.issuer[at+len("{tenantid}"):]
	return before + jsSubstitution(replacement, "{tenantid}", before, after) + after
}

func jsStringOf(value any) string {
	if number, ok := jsNumberValue(value); ok {
		return hookkit.FormatJSNumber(number)
	}
	switch typed := value.(type) {
	case string:
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case nil:
		return "null"
	case []any:
		parts := make([]string, len(typed))
		for i, one := range typed {
			if one != nil {
				parts[i] = jsStringOf(one)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

func jsSubstitution(replacement, matched, before, after string) string {
	var out strings.Builder
	for i := 0; i < len(replacement); i++ {
		if replacement[i] != '$' || i+1 == len(replacement) {
			out.WriteByte(replacement[i])
			continue
		}
		switch replacement[i+1] {
		case '$':
			out.WriteByte('$')
		case '&':
			out.WriteString(matched)
		case '`':
			out.WriteString(before)
		case '\'':
			out.WriteString(after)
		default:
			out.WriteByte('$')
			continue
		}
		i++
	}
	return out.String()
}
