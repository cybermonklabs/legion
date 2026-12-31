//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const sightNobodysID = "00000000-0000-4000-8000-0000000000fe"

func (f *SightFixture) roundTwoCalls(route core.ApiRouteForTest, of apitest.ProjectFixture, asked []apitest.SightCall) []apitest.SightCall {
	name := route.Method + " " + route.Pattern
	if _, bearer := f.WalkReadAs[name]; bearer || route.Method != http.MethodGet || len(f.Planted) == 0 {
		return nil
	}
	targets := map[string]bool{}
	for _, call := range asked {
		targets[call.Target] = true
	}
	var calls []apitest.SightCall
	add := func(call apitest.SightCall) {
		if !targets[call.Target] {
			targets[call.Target] = true
			calls = append(calls, call)
		}
	}
	plain := f.pathCall(route, of)
	if route.Query == nil {
		for _, key := range SightQueryKeys(route) {
			if value, takes := f.sightQueryValue(key, of); takes {
				call := plain
				call.Target += "?" + url.Values{key: {value}}.Encode()
				call.Sent = append(slices.Clone(plain.Sent), value)
				add(call)
			}
		}
	}
	base := plain
	if drive, driven := f.driveCall(route, of); driven {
		add(drive)
		base = drive
	}
	for _, query := range f.addedQueries(route) {
		key, value, _ := strings.Cut(query, "=")
		_, held, _ := strings.Cut(base.Target, "?")
		if values, err := url.ParseQuery(held); err != nil || values.Has(key) {
			continue
		}
		mark := "?"
		if strings.Contains(base.Target, "?") {
			mark = "&"
		}
		call := base
		call.Target += mark + url.Values{key: {value}}.Encode()
		call.Sent = append(slices.Clone(base.Sent), value)
		add(call)
	}
	if of != f.Hidden {
		return calls
	}
	for _, session := range f.PlantedIDs["session"] {
		renamed := strings.NewReplacer(f.HiddenSession, session)
		for _, call := range append([]apitest.SightCall{plain, base}, calls...) {
			if !strings.Contains(call.Target, f.HiddenSession) {
				continue
			}
			call.Target, call.Held, call.Sent = renamed.Replace(call.Target), renamed.Replace(call.Held), slices.Clone(call.Sent)
			for at, sent := range call.Sent {
				call.Sent[at] = renamed.Replace(sent)
			}
			add(call)
		}
	}
	for _, kind := range []string{"issue", "ask", "comment", "message", "artifact"} {
		for _, id := range f.PlantedIDs[kind] {
			other := of
			switch kind {
			case "issue":
				other.Issue = id
			case "ask":
				other.Ask = id
			case "comment":
				other.Comment = id
			case "message":
				other.Message = id
			case "artifact":
				other.Document = id
			}
			add(f.pathCall(route, other))
			if drive, driven := f.driveCall(route, other); driven {
				add(drive)
			}
		}
	}
	for _, call := range f.WalkCalls[name] {
		add(call)
	}
	return calls
}

func (f *SightFixture) pathCall(route core.ApiRouteForTest, of apitest.ProjectFixture) apitest.SightCall {
	call := apitest.SightCall{Target: f.Path(route, of, false)}
	for _, name := range core.PatternWildcards(route.Pattern) {
		call.Sent = append(call.Sent, f.Value(route, name, of))
	}
	call.Held = f.Value(route, core.SightRowValueOfForTest(core.SightRowsForTest[route.ProjectOf]), of)
	return call
}

func (f *SightFixture) driveCall(route core.ApiRouteForTest, of apitest.ProjectFixture) (apitest.SightCall, bool) {
	drive, held := ReadRowDrives[route.Method+" "+route.Pattern]
	if !held || strings.Contains(strings.ToLower(drive.Target), "drive") {
		return apitest.SightCall{}, false
	}
	call := apitest.SightCall{}
	unknown := false
	call.Target = os.Expand(drive.Target, func(name string) string {
		value, known := f.driveValue(name, of)
		unknown = unknown || !known
		call.Sent = append(call.Sent, value)
		return strings.ReplaceAll(url.QueryEscape(value), "%40", "@")
	})
	if unknown {
		return apitest.SightCall{}, false
	}
	path, _, _ := strings.Cut(call.Target, "?")
	pattern, segments := strings.Split(route.Pattern, "/"), strings.Split(path, "/")
	wildcard := core.SightRowValueOfForTest(core.SightRowsForTest[route.ProjectOf])
	if at := slices.Index(pattern, "{"+wildcard+"}"); at >= 0 && at < len(segments) {
		call.Held = segments[at]
	}
	return call, true
}

func (f *SightFixture) driveValue(name string, of apitest.ProjectFixture) (string, bool) {
	hidden := of.Key == apitest.SightHidden
	switch name {
	case "project", "relatedProject":
		return of.Key, true
	case "issue", "pullRequestIssue":
		return of.Issue, true
	case "issueRef":
		return "dispatch://" + of.Issue, true
	case "spec":
		return f.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, of.Issue), true
	case "specRef":
		return "dispatch://" + of.Issue + "/spec", true
	case "notes", "guide", "prose":
		return of.Document, true
	case "notesSlug":
		return f.Lookup(`select slug from artifacts where issue_key = $1 order by created_at limit 1`, of.Issue), true
	case "guideSlug":
		return f.Lookup(`select slug from artifacts where id::text = $1`, of.Document), true
	case "linksRef":
		return "dispatch://" + of.Key + "/artifact/" + f.Lookup(`select slug from artifacts where id::text = $1`, of.Document), true
	case "block":
		return f.Lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
			where a.issue_key = $1 order by a.created_at, d.block_id limit 1`, of.Issue), true
	case "comment", "correctedComment":
		return of.Comment, true
	case "message", "correctedMessage":
		return of.Message, true
	case "ask", "followedAsk":
		return of.Ask, true
	case "session", "historySession":
		if hidden {
			return f.HiddenSession, true
		}
		return "session-of-nobody-0001", true
	case "person":
		return "alice", true
	case "phase":
		return apitest.SightHandoffPhase, true
	case "githubOwner":
		return "acme", true
	case "githubRepo":
		if hidden {
			return "hidden", true
		}
		return "widgets", true
	case "windowOwner":
		owner, _, _ := strings.Cut(apitest.DriveWindowRepo, "/")
		return owner, true
	case "windowRepo":
		_, repo, _ := strings.Cut(apitest.DriveWindowRepo, "/")
		return repo, true
	case "answersSince":
		return f.walkedAt().Add(-time.Hour).Truncate(time.Second).Format(time.RFC3339), true
	case "handoff":
		if hidden {
			return f.HiddenHandoff, f.HiddenHandoff != ""
		}
		return sightNobodysID, true
	case "nearCopy", "broadcast", "priority", "definition", "fileSlug", "goingRun":
		if hidden {
			value, held := f.DriveValues[name]
			return value, held
		}
		return sightNobodysID, true
	}
	return "", false
}

func (f *SightFixture) walkedAt() time.Time {
	if f.walked.IsZero() {
		f.walked = time.Now().UTC()
	}
	return f.walked
}

func (f *SightFixture) addedQueries(route core.ApiRouteForTest) []string {
	var queries []string
	for _, key := range SightQueryKeys(route) {
		switch key {
		case "as_of":
			queries = append(queries, "as_of="+f.whilePublic.Format(time.RFC3339Nano), "as_of="+f.walkedAt().Format(time.RFC3339Nano))
		case "order":
			queries = append(queries, "order=rank")
		case "limit":
			queries = append(queries, "limit=5")
		case "include":
			known := sightIncludes(reflect.TypeOf(sightQueryOf(route)))
			if known == "" || slices.Contains(strings.Split(known, ","), "children") {
				queries = append(queries, "include=children")
			}
			if known != "" {
				queries = append(queries, "include="+known)
			}
		}
	}
	return queries
}

func sightQueryOf(route core.ApiRouteForTest) any {
	if route.Query != nil {
		return route.Query
	}
	return route.Shape.Params
}

func SightQueryKeys(route core.ApiRouteForTest) []string {
	route.Query = sightQueryOf(route)
	if route.Query == nil {
		return nil
	}
	return DeclaredQueryKeys(route)
}

func (f *SightFixture) NobodysCall(call apitest.SightCall) apitest.SightCall {
	other := call
	other.Target, other.Held = f.NobodysText(call.Target), f.NobodysText(call.Held)
	other.Sent = make([]string, len(call.Sent))
	for at, sent := range call.Sent {
		other.Sent[at] = f.NobodysText(sent)
	}
	return other
}

func (f *SightFixture) NobodysText(text string) string {
	if f.nobodys == nil {
		f.nobodys = f.nobodysNames()
	}
	return f.nobodys.Replace(text)
}

func (f *SightFixture) ServeAgent(t *testing.T, caller TourCaller, method, target string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := caller.Broker.Presenting(t, method, target, caller.Token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	return response
}

type SightWritten struct {
	Who, At string
	Status  int
}

var sightWho = map[string]string{apitest.SightOutsider: "outsider", apitest.SightRestricted: "restricted", apitest.SightControl: "member"}

func (f *SightFixture) NoteWrite(route core.ApiRouteForTest, who, at string, status int) {
	if route.Method == http.MethodGet {
		return
	}
	if f.Writes == nil {
		f.Writes = map[string][]SightWritten{}
	}
	name, written := route.Method+" "+route.Pattern, SightWritten{Who: who, At: at, Status: status}
	if !slices.Contains(f.Writes[name], written) {
		f.Writes[name] = append(f.Writes[name], written)
	}
}

func (f *SightFixture) nobodysNames() *strings.Replacer {
	var issues, ids []string
	for kind, planted := range f.PlantedIDs {
		switch kind {
		case "issue":
			issues = append(issues, planted...)
		default:
			ids = append(ids, planted...)
		}
	}
	issues = append(issues, f.Hidden.Issue, f.HiddenChild)
	slices.SortFunc(issues, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, issue := range issues {
		pairs = append(pairs, issue, "ZNOPE-9")
	}
	ids = append(ids, f.Hidden.Document, f.Hidden.Ask, f.Hidden.Comment, f.Hidden.Message, f.Hidden.Result, f.HiddenFile, f.HiddenHandoff,
		f.DriveValues["nearCopy"], f.DriveValues["broadcast"], f.DriveValues["definition"])
	for _, id := range ids {
		if id != "" {
			pairs = append(pairs, id, sightNobodysID)
		}
	}
	pairs = append(pairs, SightHiddenAgentSession, "session-of-nobody-0001", f.HiddenSession, "session-of-nobody-0001", apitest.SightHidden, "ZNOPE")
	return strings.NewReplacer(pairs...)
}

func sightIncludes(query reflect.Type) string {
	for index := range query.NumField() {
		field := query.Field(index)
		tag, tagged := field.Tag.Lookup("query")
		if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
			if known := sightIncludes(field.Type); known != "" {
				return known
			}
			continue
		}
		if key, _, _ := strings.Cut(tag, ","); key == "include" {
			return field.Tag.Get("enum")
		}
	}
	return ""
}
