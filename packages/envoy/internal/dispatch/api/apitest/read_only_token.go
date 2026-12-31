//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const ReadOnlyProbeKey = "read-only-probe"

var ReadWalkScopeCode = apicode.OAuthScopeRequired.Name()

func GateRefusalOf(response *httptest.ResponseRecorder) RefusalAnswer {
	var refusal RefusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal
}

func NotTheGatesRefusal(response *httptest.ResponseRecorder, code, cut string) string {
	refusal := GateRefusalOf(response)
	switch {
	case response.Code != http.StatusForbidden || refusal.Code != code:
		return "answered " + http.StatusText(response.Code) + " " + strings.TrimSpace(response.Body.String())
	case response.Header().Get("WWW-Authenticate") != "":
		return "carries the challenge " + response.Header().Get("WWW-Authenticate")
	case code == contracts.DispatchAsOfTokenNotServed && !strings.Contains(refusal.Error, cut):
		return fmt.Sprintf("refused with the message %q, which does not name the cut %s", refusal.Error, cut)
	}
	return ""
}

// NotTheHostedCIResolversRefusal is "" where response is a refusal of the hosted CI resolver, which
// reads a GitHub-hosted job's Actions OIDC token alone, outside every other layer of a hosted CI
// route's chain (decideHostedCIToken): 401 UNAUTHORIZED of a request with no bearer token shaped as
// a JWT, 401 OIDC_TOKEN_INVALID of a JWT the hosted issuer refuses, or 403 HOSTED_CI_CALLER_REFUSED
// of a deployment with no hosted CI grant or of a verified token no grant admits. Else it says what
// response answered. A walk that presents any other credential to a hosted CI route meets this
// refusal and no gate behind it.
func NotTheHostedCIResolversRefusal(response *httptest.ResponseRecorder) string {
	refusal := GateRefusalOf(response)
	switch {
	case response.Code == http.StatusUnauthorized && (refusal.Code == apicode.Unauthorized.Name() || refusal.Code == apicode.OIDCTokenInvalid.Name()):
		return ""
	case response.Code == http.StatusForbidden && refusal.Code == apicode.HostedCICallerRefused.Name():
		return ""
	}
	return "answered " + http.StatusText(response.Code) + " " + strings.TrimSpace(response.Body.String())
}

var ReadOnlyPersonalTokenSets = []struct {
	Name           string
	Scopes, Whoami []string
}{
	{"the read-only personal token holding read", []string{model.ScopeRead}, []string{model.ScopeRead}},
	{"the read-only personal token holding read and person", []string{model.ScopeRead, model.ScopePerson}, []string{model.ScopePerson, model.ScopeRead}},
}

var AgentTokenLookup = regexp.MustCompile(`(?is)\bfrom\s+agent_(read_)?tokens\s+where\s+token_hash\b`)

var (
	tableWrite   = regexp.MustCompile(`(?i)\b(insert\s+into|update|delete\s+from|merge\s+into)\s+"?([a-z_][a-z0-9_."]*)`)
	writeWord    = regexp.MustCompile(`(?i)\b(insert|update|delete|merge)\b`)
	upsertUpdate = regexp.MustCompile(`(?i)\bdo\s+update\b`)
	mergeInto    = regexp.MustCompile(`(?i)\bmerge\s+into\b`)
	mergeAction  = regexp.MustCompile(`(?i)\bthen\s+(update|insert|delete)\b`)
	updateWord   = regexp.MustCompile(`(?i)\bupdate\b`)
)

var writesOfStatements sync.Map

type statementWrites struct {
	writes   []string
	readable bool
}

func WritesOf(statement string) ([]string, bool) {
	known, ok := writesOfStatements.Load(statement)
	if !ok {
		writes, readable := readWritesOf(statement)
		known, _ = writesOfStatements.LoadOrStore(statement, statementWrites{writes: writes, readable: readable})
	}
	answer := known.(statementWrites)
	return slices.Clone(answer.writes), answer.readable
}

func readWritesOf(statement string) ([]string, bool) {
	read := pgmigrate.WithoutCommentsAndStrings(statement)
	read = upsertUpdate.ReplaceAllString(read, "do upsert")
	if mergeInto.MatchString(read) {
		read = mergeAction.ReplaceAllString(read, "then merge_action")
	}
	var unverbed strings.Builder
	last := 0
	for _, at := range updateWord.FindAllStringIndex(read, -1) {
		unverbed.WriteString(read[last:at[0]])
		if updateNoWrite(read, at) {
			unverbed.WriteString("update_word")
		} else {
			unverbed.WriteString(read[at[0]:at[1]])
		}
		last = at[1]
	}
	unverbed.WriteString(read[last:])
	read = unverbed.String()
	matches := tableWrite.FindAllStringSubmatch(read, -1)
	writes := make([]string, 0, len(matches))
	for _, match := range matches {
		verb := strings.ToLower(strings.Fields(match[1])[0])
		table := strings.ToLower(strings.ReplaceAll(match[2], `"`, ""))
		if dot := strings.LastIndexByte(table, '.'); dot >= 0 {
			table = table[dot+1:]
		}
		writes = append(writes, verb+" "+table)
	}
	return writes, len(writeWord.FindAllString(read, -1)) == len(matches)
}

func updateNoWrite(read string, at []int) bool {
	before := strings.TrimRight(read[:at[0]], " \t\r\n")
	after := strings.TrimLeft(read[at[1]:], " \t\r\n")
	previous := strings.ToLower(before[strings.LastIndexFunc(before, func(r rune) bool { return !isSQLWordRune(r) })+1:])
	if previous == "for" || previous == "key" {
		return true
	}
	afterColumn := strings.HasSuffix(before, ".") || strings.HasSuffix(before, ",") || strings.HasSuffix(before, "(") || previous == "select"
	next := strings.ToLower(after)
	beforeColumnEnd := after == "" || strings.HasPrefix(after, ",") || strings.HasPrefix(after, ")") || strings.HasPrefix(after, "::") ||
		startsWithSQLWord(next, "from") || startsWithSQLWord(next, "as")
	return afterColumn && beforeColumnEnd
}

func isSQLWordRune(r rune) bool {
	return r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func startsWithSQLWord(s, word string) bool {
	return strings.HasPrefix(s, word) && (len(s) == len(word) || !isSQLWordRune(rune(s[len(word)])))
}
