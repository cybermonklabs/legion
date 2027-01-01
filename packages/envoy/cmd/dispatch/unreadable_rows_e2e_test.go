//go:build e2e && testhooks

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"os"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/jackc/pgx/v5"
)

const (
	unreadableLivePublic        = "PUB"
	unreadableLiveOwner         = "grace@example.test"
	unreadableLiveRestricted    = "heidi@example.test"
	unreadableLiveOther         = "ivan@example.test"
	unreadableLiveMissing       = "0195d1a0-5491-7000-8000-0000000dead0"
	unreadableLiveCommit        = "0123456789abcdef0123456789abcdef01234567"
	unreadableLiveActing        = "0195d1a0-5491-7000-8000-0000000ac7ed"
	unreadableLiveStranger      = "0195d1a0-5491-7000-8000-0000005e55e0"
	unreadableLiveFileComment   = "0195d1a0-5491-7000-8000-00000000c0de"
	unreadableLiveFileAsk       = "0195d1a0-5491-7000-8000-000000000a5c"
	unreadableLiveSweep         = "0195d1a0-5491-7000-8000-000000005eef"
	unreadableLiveSweepComment  = "0195d1a0-5491-7000-8000-00000005c0de"
	unreadableLiveSweepAsk      = "0195d1a0-5491-7000-8000-00000005a5c0"
	unreadableLivePeopleSeed    = "0195d1a0-5491-7000-8000-0000000be0e1"
	unreadableLivePartylessSeed = "0195d1a0-5491-7000-8000-00000000a0a0"
	unreadableLiveSpec          = "# Spec\n\n:::requirement{#kept}\nThe row is kept.\n:::\n"
	unreadableLiveVerification  = ":::check{#c1 negative_control=\"A row that is not kept.\"}\nThe row is kept.\n:::\n"
	unreadableLiveETag          = `"unreadable-rows"`
)

type unreadableLiveKind string

const (
	unreadableLiveComment  unreadableLiveKind = "comment"
	unreadableLiveMessage  unreadableLiveKind = "message"
	unreadableLiveResult   unreadableLiveKind = "result"
	unreadableLiveAsk      unreadableLiveKind = "ask"
	unreadableLiveApproval unreadableLiveKind = "approval request"
)

var unreadableLiveConversationKinds = []unreadableLiveKind{unreadableLiveMessage, unreadableLiveComment, unreadableLiveAsk}

const (
	unreadableLivePeopleThread = iota
	unreadableLivePartylessMessage
)

type unreadableLiveRoute struct {
	label, method, path     string
	kind                    unreadableLiveKind
	body, refused           string
	ifMatch, person, acting bool
	answer, handsOn         bool
}

func (r unreadableLiveRoute) version() string {
	if strings.HasPrefix(r.path, "/api/v1/") {
		return "/api/v1"
	}
	return "/api/v2"
}

func (r unreadableLiveRoute) bodyArm(t *testing.T) string {
	t.Helper()
	var body struct {
		State, Kind string
		AskedOf     *string `json:"asked_of"`
	}
	if r.body != "" {
		if err := json.Unmarshal([]byte(r.body), &body); err != nil {
			t.Fatalf("%s %s has an invalid fixture body: %v", r.method, r.path, err)
		}
	}
	switch {
	case r.path == "/api/v1/asks/{id}/resolve":
		return body.Kind
	case r.method == http.MethodPatch && r.path == "/api/v2/asks/{id}":
		if body.AskedOf != nil {
			return "asked_of"
		}
		return "question"
	default:
		return body.State
	}
}

func unreadableLiveInventory(t *testing.T, routes []unreadableLiveRoute) map[string][]unreadableRouteVariant {
	t.Helper()
	required, err := unreadableRequiredRouteInventory([]string{string(unreadableLiveAsk), string(unreadableLiveApproval)})
	if err != nil {
		t.Fatal(err)
	}
	actual := map[string][]unreadableRouteVariant{}
	for _, route := range routes {
		name := route.method + " " + route.path
		actual[name] = append(actual[name], unreadableRouteVariant{arm: route.bodyArm(t), rowKind: string(route.kind)})
	}
	if err := unreadableCheckRouteInventory(actual, required); err != nil {
		t.Fatal(err)
	}
	return required
}

func (r unreadableLiveRoute) bodyFor(caller unreadableLiveCaller) string {
	if r.handsOn && caller.restricted && !caller.gated() {
		return `{"asked_of":"` + unreadableLiveRestricted + `"}`
	}
	if !r.acting || !caller.acting {
		return r.body
	}
	actor := `"actor":{"kind":"session","id":"` + unreadableLiveActing + `"}`
	if r.body == "" {
		return "{" + actor + "}"
	}
	return "{" + actor + "," + strings.TrimPrefix(r.body, "{")
}

func unreadableLiveRoutes() []unreadableLiveRoute {
	const (
		body      = `{"body":"Edited by the unreadable rows check."}`
		reason    = `"reason":"Closed by the unreadable rows check."`
		badBody   = `{"body":7}`
		badActor  = `{"actor":7}`
		badReason = `{"reason":7}`
		badState  = `{"state":"unreadable-rows-no-such-state"}`
	)
	routes := []unreadableLiveRoute{
		{method: http.MethodPatch, path: "/api/v1/comments/{id}", kind: unreadableLiveComment, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v1/comments/{id}", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/resolve", kind: unreadableLiveComment, refused: badActor, acting: true},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/accept", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/reject", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/comments/{id}/reopen", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPatch, path: "/api/v1/messages/{id}", kind: unreadableLiveMessage, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v1/messages/{id}", kind: unreadableLiveMessage, refused: badActor},
		{method: http.MethodPost, path: "/api/v1/results/{id}/retract", kind: unreadableLiveResult, body: "{" + reason + "}", refused: badReason, acting: true},
		{method: http.MethodPatch, path: "/api/v2/comments/{id}", kind: unreadableLiveComment, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v2/comments/{id}", kind: unreadableLiveComment, refused: badActor},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/body", kind: unreadableLiveComment, body: body, refused: badBody, ifMatch: true},
		{method: http.MethodPatch, path: "/api/v2/messages/{id}", kind: unreadableLiveMessage, body: body, refused: badBody},
		{method: http.MethodDelete, path: "/api/v2/messages/{id}", kind: unreadableLiveMessage, refused: badActor},
		{label: "retracted", method: http.MethodPut, path: "/api/v2/results/{id}/state", kind: unreadableLiveResult,
			body: `{"state":"retracted",` + reason + "}", refused: badState, acting: true},
	}
	for _, state := range []string{"resolved", "accepted", "rejected", "open"} {
		routes = append(routes, unreadableLiveRoute{label: state, method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			kind: unreadableLiveComment, body: `{"state":"` + state + `"}`, refused: badState, acting: state == "resolved"})
	}
	for _, kind := range []unreadableLiveKind{unreadableLiveAsk, unreadableLiveApproval} {
		answer := `"text":"An answer of the unreadable rows check.","expected_edited_at":null`
		if kind == unreadableLiveApproval {
			answer = `"selected":["Approve"],"expected_edited_at":null`
		}
		question := `{"question":"Is the row kept, reworded?"}`
		askedOf := `{"asked_of":"` + e2ePerson + `"}`
		routes = append(routes,
			unreadableLiveRoute{method: http.MethodPatch, path: "/api/v1/asks/{id}", kind: kind, body: question, refused: `{"question":7}`, acting: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/resolve", kind: kind,
				body: `{"kind":"resolved",` + reason + "}", refused: `{"kind":7,"reason":7}`, acting: true},
			unreadableLiveRoute{label: "retracted", method: http.MethodPost, path: "/api/v1/asks/{id}/resolve", kind: kind,
				body: `{"kind":"retracted",` + reason + "}", refused: `{"kind":7,"reason":7}`, acting: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/answer", kind: kind, body: "{" + answer + "}",
				refused: `{"selected":7,"expected_edited_at":null}`, person: true, answer: true},
			unreadableLiveRoute{method: http.MethodPost, path: "/api/v1/asks/{id}/decline", kind: kind,
				body: `{"note":"Declined by the unreadable rows check."}`, refused: `{"note":7}`, person: true},
			unreadableLiveRoute{method: http.MethodPut, path: "/api/v1/asks/{id}/asked-of", kind: kind, body: askedOf, refused: `{"asked_of":7}`, person: true,
				handsOn: true},
			unreadableLiveRoute{label: "question", method: http.MethodPatch, path: "/api/v2/asks/{id}", kind: kind, body: question,
				refused: `{"question":7}`, acting: true},
			unreadableLiveRoute{label: "asked_of", method: http.MethodPatch, path: "/api/v2/asks/{id}", kind: kind, body: askedOf, refused: `{"asked_of":7}`},
			unreadableLiveRoute{label: "answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"answered",` + answer + "}", refused: badState, answer: true},
			unreadableLiveRoute{label: "resolved", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"resolved",` + reason + "}", refused: badState, acting: true},
			unreadableLiveRoute{label: "retracted", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"retracted",` + reason + "}", refused: badState, acting: true},
			unreadableLiveRoute{label: "declined", method: http.MethodPut, path: "/api/v2/asks/{id}/state", kind: kind,
				body: `{"state":"declined","reason":"Declined by the unreadable rows check."}`, refused: badState},
		)
	}
	for i, route := range routes {
		label := route.method + " " + route.path
		if route.label != "" {
			label += " " + route.label
		}
		routes[i].label = label + " (" + string(route.kind) + ")"
	}
	return routes
}

type unreadableLiveCaller struct {
	name                                                      string
	credential                                                openAPILiveCredential
	scoped, delegated, acting, approveOnly, restricted, reads bool
}

func (c unreadableLiveCaller) gated() bool { return c.scoped || c.delegated }

func (c unreadableLiveCaller) sends(route unreadableLiveRoute) bool {
	return !c.approveOnly ||
		(route.method == http.MethodPost && route.path == "/api/v1/asks/{id}/answer") ||
		(route.method == http.MethodPut && route.path == "/api/v2/asks/{id}/state")
}

type unreadableLiveRow struct{ name, relationship, id, author, askKind string }

func (r unreadableLiveRow) leaks(answer unreadableLiveAnswer) string {
	var told []string
	if r.author != "" && strings.Contains(answer.body, r.author) {
		told = append(told, "the row's author, "+r.author)
	}
	if r.askKind != "" && strings.Contains(answer.body, "this ask is a "+r.askKind) {
		told = append(told, "the ask's kind, "+r.askKind)
	}
	if len(told) == 0 {
		return ""
	}
	return "; it names " + strings.Join(told, " and ")
}

type unreadableLiveServer struct {
	name                             string
	server                           *e2eServer
	hooks                            *dispatchProcess
	client                           *http.Client
	callers                          []unreadableLiveCaller
	hidden, restricted, conversation map[unreadableLiveKind][]unreadableLiveRow
	noParty                          [2]unreadableLiveRow
	partylessRefused                 map[string]bool
	readable                         string
}

func (l *unreadableLiveServer) admits(caller unreadableLiveCaller, which int) bool {
	if which == unreadableLivePartylessMessage {
		return !l.partylessRefused[caller.name]
	}
	return !caller.restricted
}

func (l *unreadableLiveServer) requireRowAdmission(t *testing.T, caller unreadableLiveCaller, kind unreadableLiveKind, row unreadableLiveRow, want bool) {
	t.Helper()
	if !strings.HasPrefix(row.relationship, "conversation-") &&
		row.relationship != "two-person-nonparty" && row.relationship != "parties-absent" {
		return
	}
	admitted := l.readCheck(t, caller, kind, row.id)
	t.Logf("%s, %s: the head's read check admits it: %t", caller.name, row.name, admitted)
	if admitted != want {
		t.Fatalf("the head's read check admits the %s to %s: %t, want %t", caller.name, row.name, admitted, want)
	}
}

func (l *unreadableLiveServer) hiddenFor(caller unreadableLiveCaller, kind unreadableLiveKind) []unreadableLiveRow {
	rows := append([]unreadableLiveRow{}, l.hidden[kind]...)
	if caller.restricted {
		rows = append(rows, l.restricted[kind]...)
	}
	if kind == unreadableLiveMessage {
		for which, row := range l.noParty {
			if !l.admits(caller, which) || caller.gated() {
				rows = append(rows, row)
			}
		}
	}
	return rows
}

type unreadableLiveAnswer struct {
	status     int
	code, body string
}

func (a unreadableLiveAnswer) String() string {
	return fmt.Sprintf("%d %q %.600s", a.status, a.code, strings.TrimSpace(a.body))
}

const (
	liveBaseBinEnv   = "DISPATCH_TEST_BASE_BIN"
	liveHookedBinEnv = "DISPATCH_TEST_HOOKED_BIN"
)

func liveProgramSum(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	content, err := os.ReadFile(process.Cmd.Path)
	if err != nil {
		t.Fatalf("read the binary %s: %v", process.Cmd.Path, err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func liveBuild(t *testing.T, process *dispatchProcess) (tags, rest string) {
	t.Helper()
	info, err := buildinfo.ReadFile(process.Cmd.Path)
	if err != nil {
		t.Fatalf("read the build information of %s: %v", process.Cmd.Path, err)
	}
	info.Settings = slices.DeleteFunc(info.Settings, func(setting debug.BuildSetting) bool {
		if setting.Key != "-tags" {
			return false
		}
		tags = setting.Value
		return true
	})
	return tags, info.String()
}

func requireLiveBuildsDiffer(t *testing.T, head, base *dispatchProcess) {
	t.Helper()
	headSum, baseSum := liveProgramSum(t, head), liveProgramSum(t, base)
	t.Logf("the head: binary %s, sha256 %s", head.Cmd.Path, headSum)
	t.Logf("the base: binary %s, sha256 %s", base.Cmd.Path, baseSum)
	if headSum == baseSum {
		t.Fatalf("the head and the base run one program, of sha256 %s, so their answers compare nothing", headSum)
	}
}

func TestUnreadableRowsLive(t *testing.T) {
	routes := unreadableLiveRoutes()
	inventory := unreadableLiveInventory(t, routes)
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, liveHeadBinEnv)
	hooked := openAPILiveBinary(t, liveHookedBinEnv)
	mergeBase := openAPILiveBinary(t, liveBaseBinEnv)
	dispatchSlots.reserve(t, 3)
	rig := newE2ERig(t)
	settings := rig.settings(rig.atCanonical)
	settings["DISPATCH_SIGNING_KEY"] = e2eRandom(t)
	client := openAPILiveClient(t, "127.0.0.1")
	servers := [2]*unreadableLiveServer{
		unreadableLiveFixtures(t, rig, client, "head", unreadableStart(t, rig, dispatchOptions{Binary: head}, storetest.Open(t).Pool.Config().ConnString(), settings, false)),
		unreadableLiveFixtures(t, rig, client, "merge base", unreadableStart(t, rig, dispatchOptions{Binary: mergeBase, EarlierBuild: true}, storetest.Empty(t), settings, false)),
	}
	requireLiveBuildsDiffer(t, servers[0].server.process, servers[1].server.process)
	for _, live := range servers {
		live.requireNoHooks(t)
	}
	servers[0].hooks = unreadableStart(t, rig, dispatchOptions{Binary: hooked}, servers[0].server.process.databaseURL, settings, false).process
	unreadableLiveSameCredentials(t, servers[0].server.process, servers[0].hooks)

	for _, caller := range servers[0].callers {
		row := servers[0].noParty[unreadableLivePartylessMessage]
		servers[0].partylessRefused[caller.name] = !servers[0].readCheck(t, caller, unreadableLiveMessage, row.id)
	}
	groups := []struct {
		name  string
		plans []unreadableLiveRoutePlan
	}{
		{name: "hidden-rows"},
		{name: "admitted-rows"},
		{name: "readable-rows"},
	}
	for _, route := range routes {
		groups[0].plans = append(groups[0].plans, unreadableLiveRoutePlan{route, unreadableLiveHiddenComparisons(t, servers[0], servers[1], route)})
		if route.kind == unreadableLiveMessage {
			groups[1].plans = append(groups[1].plans, unreadableLiveRoutePlan{route, unreadableLiveAdmittedComparisons(t, servers, route)})
		}
		groups[2].plans = append(groups[2].plans, unreadableLiveRoutePlan{route, unreadableLiveReadableComparisons(t, servers, route)})
	}
	for _, group := range groups {
		var comparisons []unreadableLiveComparison
		for _, plan := range group.plans {
			comparisons = append(comparisons, plan.comparisons...)
		}
		required := unreadableLiveRequired(t, group.name, inventory, servers[0].partylessRefused)
		unreadableLiveCheckComparisons(t, required, comparisons)
	}
	delegatedRequired, delegatedComparisons := unreadableLiveDelegatedComparisons(t, servers)
	unreadableLiveCheckComparisons(t, delegatedRequired, delegatedComparisons)
	restrictedRequired, restrictedComparisons := unreadableLiveRestrictedComparisons(t, servers)
	unreadableLiveCheckComparisons(t, restrictedRequired, restrictedComparisons)
	selectedGroups := 0
	t.Cleanup(func() {
		if selectedGroups == 0 {
			t.Error("no selected unreadable-row group executed")
		}
	})
	if !t.Run("conversation-rule", func(t *testing.T) {
		selectedGroups++
		proveConversationRule(t, servers[0])
	}) {
		t.FailNow()
	}
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) {
			selectedGroups++
			selected := 0
			for _, plan := range group.plans {
				route := plan.route
				t.Run(route.label, func(t *testing.T) {
					selected++
					required := unreadableLiveRouteRequired(t, group.name, route, servers[0].partylessRefused)
					runUnreadableLiveComparisons(t, required, plan.comparisons)
					if group.name == "readable-rows" {
						for _, caller := range servers[0].callers {
							if caller.sends(route) && !caller.reads {
								t.Run(caller.name+"/read-refused", func(t *testing.T) {
									if servers[0].readCheck(t, caller, route.kind, servers[0].fresh(t, route.kind)) {
										t.Errorf("%s on %s: the head's read check admits the %s to a %s the fixture withholds",
											route.label, route.version(), caller.name, route.kind)
									}
								})
							}
						}
					}
				})
			}
			if selected == 0 {
				t.Errorf("%s: no selected route executed", group.name)
			}
		})
	}
	t.Run("v1-index", func(t *testing.T) {
		selectedGroups++
		var bodies [2][]byte
		for i, live := range servers {
			server := live.server
			answer := readOpenAPILive(t, client, http.MethodGet, server.process.url("/api/v1"), e2eCanonicalHost, nil, "")
			answer.require(t, http.StatusOK, "")
			bodies[i] = answer.body
		}
		t.Logf("GET /api/v1: head %d bytes, merge base %d bytes", len(bodies[0]), len(bodies[1]))
		openAPILiveBodies(t, "head and merge base GET /api/v1", bodies[0], bodies[1])
		if !bytes.Equal(bodies[0], bodies[1]) {
			unreadableLiveIndexChanges(t, bodies[0], bodies[1])
		}
	})
	t.Run("delegated-resolutions", func(t *testing.T) {
		selectedGroups++
		runUnreadableLiveComparisons(t, delegatedRequired, delegatedComparisons)
	})
	t.Run("restricted-retractions", func(t *testing.T) {
		selectedGroups++
		runUnreadableLiveComparisons(t, restrictedRequired, restrictedComparisons)
	})
	t.Run("conversation-retractions", func(t *testing.T) {
		selectedGroups++
		unreadableConversationRetractions(t, rig, [2]*e2eServer{servers[0].server, servers[1].server}, servers[0].hooks, client)
	})
}

var unreadableLiveProcessOwn = []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "DISPATCH_PORT", "DISPATCH_LISTEN_FD", "DISPATCH_WEB_DIST"}

func unreadableLiveSameCredentials(t *testing.T, served, hooked *dispatchProcess) {
	t.Helper()
	environment := func(process *dispatchProcess) map[string]string {
		held := map[string]string{}
		for _, entry := range process.Cmd.Env {
			name, value, _ := strings.Cut(entry, "=")
			held[name] = value
		}
		return held
	}
	servedSum, hookedSum := liveProgramSum(t, served), liveProgramSum(t, hooked)
	t.Logf("the pair-serving head: pid %d, binary %s, sha256 %s, port %d, database %s",
		served.Cmd.Process.Pid, served.Cmd.Path, servedSum, served.port, served.database)
	t.Logf("the read-check process: pid %d, binary %s, sha256 %s, port %d, database %s",
		hooked.Cmd.Process.Pid, hooked.Cmd.Path, hookedSum, hooked.port, hooked.database)
	servedTags, servedBuild := liveBuild(t, served)
	hookedTags, hookedBuild := liveBuild(t, hooked)
	if servedTags != "" || hookedTags != "testhooks" || servedBuild != hookedBuild {
		t.Errorf("the pair-serving head is built with tags %q and\n%s\nand the read-check process with tags %q and\n%s\nwant one source and the tag testhooks at the read-check process alone",
			servedTags, servedBuild, hookedTags, hookedBuild)
	}
	servedEnv, hookedEnv := environment(served), environment(hooked)
	names := map[string]bool{}
	for name := range servedEnv {
		names[name] = true
	}
	for name := range hookedEnv {
		names[name] = true
	}
	shown := func(held map[string]string, name string) string {
		if value, set := held[name]; set {
			return strconv.Quote(value)
		}
		return "unset"
	}
	var same []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		servedValue, servedSet := servedEnv[name]
		hookedValue, hookedSet := hookedEnv[name]
		switch {
		case servedSet == hookedSet && servedValue == hookedValue:
			same = append(same, name)
		case slices.Contains(unreadableLiveProcessOwn, name):
			t.Logf("the environments differ in %s: the pair-serving head %s, the read-check process %s", name, shown(servedEnv, name), shown(hookedEnv, name))
		default:
			t.Errorf("the environments differ in %s, which only each process's own %v may: the pair-serving head %s, the read-check process %s",
				name, unreadableLiveProcessOwn, shown(servedEnv, name), shown(hookedEnv, name))
		}
	}
	t.Logf("the environments hold the same value of %s", strings.Join(same, ", "))
}

func unreadableLiveIndexChanges(t *testing.T, head, mergeBase []byte) {
	t.Helper()
	entries := func(body []byte) map[string]string {
		var index struct {
			Routes []json.RawMessage `json:"routes"`
		}
		if err := json.Unmarshal(body, &index); err != nil {
			t.Fatalf("GET /api/v1 answered no route index: %v", err)
		}
		byRoute := map[string]string{}
		for _, raw := range index.Routes {
			var entry struct{ Method, Path string }
			if err := json.Unmarshal(raw, &entry); err != nil {
				t.Fatalf("GET /api/v1 answered a route entry with no method and path: %v", err)
			}
			byRoute[entry.Method+" "+entry.Path] = string(raw)
		}
		return byRoute
	}
	headEntries, mergeBaseEntries := entries(head), entries(mergeBase)
	for route, entry := range headEntries {
		mergeBaseEntry, found := mergeBaseEntries[route]
		if !found {
			t.Errorf("GET /api/v1: the head lists %s and the merge base does not", route)
			continue
		}
		if mergeBaseEntry == entry {
			continue
		}
		at := 0
		for at < len(entry) && at < len(mergeBaseEntry) && entry[at] == mergeBaseEntry[at] {
			at++
		}
		from := max(at-80, 0)
		t.Errorf("GET /api/v1: the entry of %s differs from byte %d: head %q; merge base %q",
			route, at, entry[from:min(at+200, len(entry))], mergeBaseEntry[from:min(at+200, len(mergeBaseEntry))])
	}
	for route := range mergeBaseEntries {
		if _, found := headEntries[route]; !found {
			t.Errorf("GET /api/v1: the merge base lists %s and the head does not", route)
		}
	}
}

func proveConversationRule(t *testing.T, head *unreadableLiveServer) {
	readable := map[unreadableLiveKind]string{}
	for _, kind := range unreadableLiveConversationKinds {
		readable[kind] = head.fresh(t, kind)
	}
	for _, caller := range head.callers {
		for _, kind := range unreadableLiveConversationKinds {
			if admitted := head.readCheck(t, caller, kind, readable[kind]); admitted != caller.reads {
				t.Errorf("the head's read check admits the %s to a %s of %s: %t, want %t, as the test sends it a readable-row pair",
					caller.name, kind, head.readable, admitted, caller.reads)
			}
			for _, row := range head.conversation[kind] {
				admitted := head.readCheck(t, caller, kind, row.id)
				t.Logf("%s, %s: the head's read check admits it: %t", caller.name, row.name, admitted)
				if admitted {
					t.Errorf("the head's conversation rule admits the %s to %s, want it refused", caller.name, row.name)
				}
			}
		}
		for which, row := range head.noParty {
			admitted := head.readCheck(t, caller, unreadableLiveMessage, row.id)
			t.Logf("%s, %s: the head's read check admits it: %t", caller.name, row.name, admitted)
			if admitted != head.admits(caller, which) {
				t.Errorf("the head's read check admits the %s to %s: %t, want %t",
					caller.name, row.name, admitted, head.admits(caller, which))
			}
		}
	}
}

var unreadableLiveReadCheckKinds = map[unreadableLiveKind]string{
	unreadableLiveMessage: "message", unreadableLiveComment: "comment", unreadableLiveAsk: "ask",
	unreadableLiveApproval: "ask", unreadableLiveResult: "result",
}

func (l *unreadableLiveServer) askReadCheck(t *testing.T, process *dispatchProcess, caller unreadableLiveCaller, kind unreadableLiveKind, id string) serviceDescReply {
	t.Helper()
	path := "/api/v2/_test/read-check/" + unreadableLiveReadCheckKinds[kind] + "/" + id
	return capabilityLiveSend(t, l.client, process, caller.credential, http.MethodGet, path, "", "")
}

func (l *unreadableLiveServer) requireNoHooks(t *testing.T) {
	t.Helper()
	answer := l.askReadCheck(t, l.server.process, l.callers[0], unreadableLiveMessage, unreadableLiveMissing)
	if code := errorCodeOf(string(answer.body)); answer.status != http.StatusNotFound || code != "NO_ROUTE" {
		t.Fatalf("the %s's pair-serving process serves a test hook: %s answered %d %q, want 404 \"NO_ROUTE\": %.512s", l.name, answer.request, answer.status, code, answer.body)
	}
}

func (l *unreadableLiveServer) readCheck(t *testing.T, caller unreadableLiveCaller, kind unreadableLiveKind, id string) bool {
	t.Helper()
	answer := l.askReadCheck(t, l.hooks, caller, kind, id)
	answer.require(t, http.StatusOK, "")
	read := openAPILiveJSON[struct {
		Admitted *bool `json:"admitted"`
	}](t, answer)
	if read.Admitted == nil {
		t.Fatalf("%s as the %s answered no admitted: %.512s", answer.request, caller.name, answer.body)
	}
	return *read.Admitted
}

func (l *unreadableLiveServer) send(t *testing.T, caller unreadableLiveCaller, route unreadableLiveRoute, id, body string) unreadableLiveAnswer {
	t.Helper()
	credential := caller.credential
	if route.ifMatch {
		credential.headers = func(t *testing.T, method, path string) http.Header {
			headers := caller.credential.headers(t, method, path)
			headers.Set("If-Match", unreadableLiveETag)
			return headers
		}
	}
	key := ""
	if route.version() == "/api/v2" || caller.approveOnly {
		key = "unreadable-rows-" + e2eRandom(t)
	}
	reply := capabilityLiveSend(t, l.client, l.server.process, credential, route.method, strings.Replace(route.path, "{id}", id, 1), key, body)
	answer := unreadableLiveAnswer{status: reply.status, body: strings.ReplaceAll(string(reply.body), id, "{id}")}
	if reply.status >= http.StatusBadRequest {
		answer.code = errorCodeOf(answer.body)
	}
	return answer
}

func unreadableLiveWant(route unreadableLiveRoute, caller unreadableLiveCaller) (status int, code string) {
	v1 := route.version() == "/api/v1"
	switch {
	case caller.delegated:
		return http.StatusForbidden, "DELEGATION_ONLY_TOKEN"
	case caller.scoped && route.person:
		return http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"
	case caller.scoped:
		return http.StatusForbidden, "PROJECT_SCOPE"
	case caller.approveOnly && !v1 && route.method == http.MethodPut && route.path == "/api/v2/asks/{id}/state" && !route.answer:
		return http.StatusForbidden, "APPROVE_ONLY_TOKEN"
	case v1 && route.kind == unreadableLiveResult:
		return http.StatusNotFound, "RESULT_NOT_FOUND"
	case v1:
		return http.StatusNotFound, "NOT_FOUND"
	}
	return http.StatusNotFound, map[unreadableLiveKind]string{
		unreadableLiveComment: "COMMENT_NOT_FOUND", unreadableLiveMessage: "MESSAGE_NOT_FOUND", unreadableLiveResult: "RESULT_NOT_FOUND",
		unreadableLiveAsk: "ASK_NOT_FOUND", unreadableLiveApproval: "ASK_NOT_FOUND",
	}[route.kind]
}

func requireUnreadableLiveStateGate(t *testing.T, route unreadableLiveRoute, caller unreadableLiveCaller, answer unreadableLiveAnswer) {
	t.Helper()
	if !caller.approveOnly || route.answer || route.method != http.MethodPut || route.path != "/api/v2/asks/{id}/state" {
		return
	}
	var refusal struct {
		Error string `json:"error"`
	}
	want := fmt.Sprintf("this request's credential is an approve-only token, which may send PUT /api/v2/asks/{id}/state the state answered alone, and this request sends state %q: nothing ran", route.bodyArm(t))
	if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil ||
		answer.status != http.StatusForbidden || answer.code != "APPROVE_ONLY_TOKEN" || refusal.Error != want {
		t.Errorf("%s as the %s: answered %s, want the approve-only state refusal %q", route.label, caller.name, answer, want)
	}
}

func requireUnreadableLiveRetraction(t *testing.T, route unreadableLiveRoute, caller unreadableLiveCaller, answer unreadableLiveAnswer) {
	t.Helper()
	if !caller.scoped || route.bodyArm(t) != "retracted" ||
		(route.kind != unreadableLiveAsk && route.kind != unreadableLiveApproval) {
		return
	}
	status, code := http.StatusOK, ""
	if route.kind == unreadableLiveApproval {
		status, code = http.StatusForbidden, "NOT_AUTHOR"
	}
	if answer.status != status || answer.code != code {
		t.Errorf("%s as the %s: the readable %s retraction answered %s, want %d %s",
			route.label, caller.name, route.kind, answer, status, code)
	}
}

func unreadableLiveCase(t *testing.T, route unreadableLiveRoute, caller, relationship, bodyForm, comparison string) unreadableCaseID {
	t.Helper()
	mode := unreadableKeyNever
	if route.version() == "/api/v2" || caller == "approve-only token" {
		mode = unreadableKeyAlways
	}
	return unreadableCaseID{
		method: route.method, pattern: route.path, arm: route.bodyArm(t), caller: caller,
		relationship: relationship, rowKind: string(route.kind), bodyForm: bodyForm,
		idForm: "full", comparison: comparison, keyMode: mode,
	}
}

func unreadableLiveRequired(t *testing.T, group string, inventory map[string][]unreadableRouteVariant, partylessRefused map[string]bool) []unreadableCaseID {
	t.Helper()
	var required []unreadableCaseID
	for _, name := range slices.Sorted(maps.Keys(inventory)) {
		method, path, _ := strings.Cut(name, " ")
		for _, variant := range inventory[name] {
			route := unreadableLiveRoute{method: method, path: path, kind: unreadableLiveKind(variant.rowKind)}
			if group == "admitted-rows" && route.kind != unreadableLiveMessage {
				continue
			}
			switch {
			case path == "/api/v1/asks/{id}/resolve":
				route.body = `{"kind":` + strconv.Quote(variant.arm) + `}`
			case method == http.MethodPatch && path == "/api/v2/asks/{id}" && variant.arm == "asked_of":
				route.body = `{"asked_of":""}`
			default:
				route.body = `{"state":` + strconv.Quote(variant.arm) + `}`
			}
			required = append(required, unreadableLiveRouteRequired(t, group, route, partylessRefused)...)
		}
	}
	return required
}

func unreadableLiveRouteRequired(t *testing.T, group string, route unreadableLiveRoute, partylessRefused map[string]bool) []unreadableCaseID {
	t.Helper()
	callers := []struct {
		name                                  string
		gated, restricted, approveOnly, reads bool
	}{
		{name: "browser", reads: true},
		{name: "personal token", reads: true},
		{name: "project-scoped token", gated: true, reads: true},
		{name: "restricted member's project-scoped token", gated: true, restricted: true},
		{name: "delegated token", gated: true, reads: true},
		{name: "approve-only token", approveOnly: true, reads: true},
		{name: "restricted member's token", restricted: true},
	}
	var required []unreadableCaseID
	for _, caller := range callers {
		if caller.approveOnly &&
			!(route.method == http.MethodPost && route.path == "/api/v1/asks/{id}/answer") &&
			!(route.method == http.MethodPut && route.path == "/api/v2/asks/{id}/state") {
			continue
		}
		if group == "readable-rows" {
			if caller.reads {
				required = append(required, unreadableLiveCase(t, route, caller.name, "supported-public-readable", "valid", "readable/head-base"))
			}
			continue
		}
		peopleHidden := caller.restricted
		var absentRefused bool
		if route.kind == unreadableLiveMessage {
			var absentChecked bool
			absentRefused, absentChecked = partylessRefused[caller.name]
			if !absentChecked {
				t.Fatalf("%s as the %s has no read-check outcome for the partyless message", route.label, caller.name)
			}
		}
		if group == "admitted-rows" {
			if !peopleHidden {
				required = append(required, unreadableLiveCase(t, route, caller.name, "two-person-nonparty", "valid", "admitted/head-base"))
			}
			if !absentRefused {
				required = append(required, unreadableLiveCase(t, route, caller.name, "parties-absent", "valid", "admitted/head-base"))
			}
			continue
		}
		relationships := []string{"project-hidden"}
		switch route.kind {
		case unreadableLiveResult:
			relationships = []string{"result-recorded-hidden/check-hidden", "result-recorded-public/check-hidden"}
		case unreadableLiveComment, unreadableLiveMessage, unreadableLiveAsk:
			relationships = append(relationships, "conversation-credentialless-session", "conversation-project-scoped-sweep")
		}
		if caller.restricted {
			relationships = append(relationships, "restricted-public")
		}
		if route.kind == unreadableLiveMessage {
			if peopleHidden {
				relationships = append(relationships, "two-person-nonparty")
			}
			if absentRefused {
				relationships = append(relationships, "parties-absent")
			}
		}
		bodyForms := []string{"valid"}
		if caller.gated && !(route.path == "/api/v1/asks/{id}/resolve" && route.bodyArm(t) == "retracted") {
			bodyForms = append(bodyForms, "decoder-refused")
		}
		for _, bodyForm := range bodyForms {
			if bodyForm == "valid" && route.version() == "/api/v1" {
				required = append(required, unreadableLiveCase(t, route, caller.name, "missing-row", bodyForm, "missing/head-base"))
			}
			for _, relationship := range relationships {
				required = append(required, unreadableLiveCase(t, route, caller.name, relationship, bodyForm, "hidden/missing"))
			}
			if route.kind == unreadableLiveMessage && caller.gated {
				if !peopleHidden {
					required = append(required, unreadableLiveCase(t, route, caller.name, "two-person-nonparty", bodyForm, "gate-refused/missing"))
				}
				if !absentRefused {
					required = append(required, unreadableLiveCase(t, route, caller.name, "parties-absent", bodyForm, "gate-refused/missing"))
				}
			}
		}
	}
	return required
}

func unreadableLiveTerminal(t *testing.T, observed map[unreadableCaseID]int, id unreadableCaseID, first, second unreadableLiveAnswer) {
	t.Helper()
	type response struct {
		Status int    `json:"status"`
		Code   string `json:"code"`
		Body   string `json:"body"`
	}
	record := struct {
		CaseID     string   `json:"case_id"`
		Comparison string   `json:"comparison"`
		First      response `json:"first"`
		Second     response `json:"second"`
	}{
		CaseID: id.String(), Comparison: id.comparison,
		First:  response{Status: first.status, Code: first.code, Body: first.body},
		Second: response{Status: second.status, Code: second.code, Body: second.body},
	}
	t.Logf("unreadable-native-terminal %s", unreadableJSON(t, record))
	observed[id]++
}

type unreadableLiveComparison struct {
	id      unreadableCaseID
	name    string
	compare func(*testing.T) (unreadableLiveAnswer, unreadableLiveAnswer)
}

type unreadableLiveRoutePlan struct {
	route       unreadableLiveRoute
	comparisons []unreadableLiveComparison
}

func unreadableLiveCheckComparisons(t *testing.T, required []unreadableCaseID, comparisons []unreadableLiveComparison) {
	t.Helper()
	offered := make(map[unreadableCaseID]int, len(comparisons))
	for _, comparison := range comparisons {
		offered[comparison.id]++
	}
	if err := unreadableCasesComplete(required, offered); err != nil {
		t.Fatal(err)
	}
}

func runUnreadableLiveComparisons(t *testing.T, required []unreadableCaseID, comparisons []unreadableLiveComparison) {
	t.Helper()
	unreadableLiveCheckComparisons(t, required, comparisons)
	var selected []unreadableCaseID
	observed := map[unreadableCaseID]int{}
	t.Cleanup(func() {
		if err := unreadableCasesComplete(selected, observed); err != nil {
			t.Error(err)
		}
		t.Logf("%d required cases, %d selected cases, %d terminal identities", len(required), len(selected), len(observed))
	})
	for _, comparison := range comparisons {
		id := comparison.id
		name := id.caller + "/" + id.bodyForm + "/" + id.relationship
		if comparison.name != "" {
			name = comparison.name + "/" + name
		}
		t.Run(name, func(t *testing.T) {
			selected = append(selected, id)
			first, second := comparison.compare(t)
			unreadableLiveTerminal(t, observed, id, first, second)
		})
	}
}

func unreadableLiveHiddenComparisons(t *testing.T, head, base *unreadableLiveServer, route unreadableLiveRoute) []unreadableLiveComparison {
	t.Helper()
	var comparisons []unreadableLiveComparison
	for i, caller := range head.callers {
		if !caller.sends(route) {
			continue
		}
		status, code := unreadableLiveWant(route, caller)
		bodies := []struct{ what, body, form string }{{"", route.bodyFor(caller), "valid"}}
		if caller.gated() && !(route.path == "/api/v1/asks/{id}/resolve" && route.bodyArm(t) == "retracted") {
			bodies = append(bodies, struct{ what, body, form string }{" with a body the decoder refuses", route.refused, "decoder-refused"})
		}
		for j, sent := range bodies {
			var missing unreadableLiveAnswer
			sentMissing := false
			readMissing := func(t *testing.T) unreadableLiveAnswer {
				t.Helper()
				if !sentMissing {
					missing = head.send(t, caller, route, unreadableLiveMissing, sent.body)
					sentMissing = true
					t.Logf("%s%s, an id no row holds: %s", caller.name, sent.what, missing)
					if missing.status != status || missing.code != code {
						t.Errorf("%s on %s as the %s%s: an id no row holds answered %s, want %d %s",
							route.label, route.version(), caller.name, sent.what, missing, status, code)
					}
					requireUnreadableLiveStateGate(t, route, caller, missing)
					if caller.approveOnly && !route.answer && route.version() == "/api/v2" &&
						head.readCheck(t, caller, route.kind, unreadableLiveMissing) {
						t.Errorf("%s as the %s: the head's read check admits the missing id", route.label, caller.name)
					}
				}
				return missing
			}
			if j == 0 && route.version() == "/api/v1" {
				comparisons = append(comparisons, unreadableLiveComparison{
					id: unreadableLiveCase(t, route, caller.name, "missing-row", sent.form, "missing/head-base"),
					compare: func(t *testing.T) (unreadableLiveAnswer, unreadableLiveAnswer) {
						missing := readMissing(t)
						before := base.send(t, base.callers[i], route, unreadableLiveMissing, sent.body)
						if before != missing {
							t.Errorf("%s on %s as the %s: an id no row holds answered %s at the head and %s at the base, want the base's",
								route.label, route.version(), caller.name, missing, before)
						}
						return missing, before
					},
				})
			}
			for _, row := range head.hiddenFor(caller, route.kind) {
				comparison := "hidden/missing"
				if caller.gated() &&
					((row.relationship == "two-person-nonparty" && !caller.restricted) ||
						(row.relationship == "parties-absent" && !head.partylessRefused[caller.name])) {
					comparison = "gate-refused/missing"
				}
				comparisons = append(comparisons, unreadableLiveComparison{
					id: unreadableLiveCase(t, route, caller.name, row.relationship, sent.form, comparison),
					compare: func(t *testing.T) (unreadableLiveAnswer, unreadableLiveAnswer) {
						head.requireRowAdmission(t, caller, route.kind, row, comparison == "gate-refused/missing")
						missing := readMissing(t)
						hidden := head.send(t, caller, route, row.id, sent.body)
						t.Logf("%s%s, %s: %s", caller.name, sent.what, row.name, hidden)
						requireUnreadableLiveStateGate(t, route, caller, hidden)
						if !strings.HasPrefix(row.relationship, "conversation-") && caller.approveOnly && !route.answer && route.version() == "/api/v2" &&
							head.readCheck(t, caller, route.kind, row.id) {
							t.Errorf("%s as the %s: the head's read check admits %s", route.label, caller.name, row.name)
						}
						if hidden != missing {
							t.Errorf("%s on %s as the %s%s: %s answered %s, and an id no row holds %s, want the same status, code and body%s",
								route.label, route.version(), caller.name, sent.what, row.name, hidden, missing, row.leaks(hidden))
						}
						return hidden, missing
					},
				})
			}
		}
	}
	return comparisons
}

func unreadableLiveAdmittedComparisons(t *testing.T, servers [2]*unreadableLiveServer, route unreadableLiveRoute) []unreadableLiveComparison {
	t.Helper()
	head, base := servers[0], servers[1]
	var comparisons []unreadableLiveComparison
	for i, caller := range head.callers {
		if !caller.sends(route) {
			continue
		}
		for which, row := range head.noParty {
			if !head.admits(caller, which) {
				continue
			}
			comparisons = append(comparisons, unreadableLiveComparison{
				id: unreadableLiveCase(t, route, caller.name, row.relationship, "valid", "admitted/head-base"),
				compare: func(t *testing.T) (unreadableLiveAnswer, unreadableLiveAnswer) {
					head.requireRowAdmission(t, caller, route.kind, row, true)
					body := route.bodyFor(caller)
					after := head.send(t, caller, route, row.id, body)
					before := base.send(t, base.callers[i], route, base.noParty[which].id, body)
					requireBaseAnswer(t, route, caller, row.name, after, before)
					if caller.gated() {
						status, code := unreadableLiveWant(route, caller)
						if after.status != status || after.code != code || before.status != status || before.code != code {
							t.Errorf("%s as the %s, %s: read admission does not admit the write; head %s and base %s, want the credential gate's %d %s",
								route.label, caller.name, row.name, after, before, status, code)
						}
					}
					return after, before
				},
			})
		}
	}
	return comparisons
}

func unreadableLiveReadableComparisons(t *testing.T, servers [2]*unreadableLiveServer, route unreadableLiveRoute) []unreadableLiveComparison {
	t.Helper()
	head, base := servers[0], servers[1]
	var comparisons []unreadableLiveComparison
	for i, caller := range head.callers {
		if !caller.sends(route) || !caller.reads {
			continue
		}
		comparisons = append(comparisons, unreadableLiveComparison{
			id: unreadableLiveCase(t, route, caller.name, "supported-public-readable", "valid", "readable/head-base"),
			compare: func(t *testing.T) (unreadableLiveAnswer, unreadableLiveAnswer) {
				id := head.fresh(t, route.kind)
				admitted := head.readCheck(t, caller, route.kind, id)
				t.Logf("%s, a row the head's read check is asked about: admitted %t", caller.name, admitted)
				if !admitted {
					t.Errorf("%s on %s: the head's read check refuses the %s a readable %s",
						route.label, route.version(), caller.name, route.kind)
				}
				body := route.bodyFor(caller)
				after := head.send(t, caller, route, id, body)
				before := base.send(t, base.callers[i], route, base.fresh(t, route.kind), body)
				requireBaseAnswer(t, route, caller, "a row the caller reads", after, before)
				requireUnreadableLiveStateGate(t, route, caller, after)
				requireUnreadableLiveStateGate(t, route, caller, before)
				requireUnreadableLiveRetraction(t, route, caller, after)
				requireUnreadableLiveRetraction(t, route, caller, before)
				return after, before
			},
		})
	}
	return comparisons
}

func requireBaseAnswer(t *testing.T, route unreadableLiveRoute, caller unreadableLiveCaller, what string, head, base unreadableLiveAnswer) {
	t.Helper()
	t.Logf("%s, %s: head %s; base %s", caller.name, what, head, base)
	refused := head.status >= http.StatusBadRequest
	if head.status != base.status || (refused && head.code != base.code) || (refused && route.version() == "/api/v1" && head.body != base.body) {
		t.Errorf("%s on %s as the %s, %s: the head answered %s and the base %s, want the base's",
			route.label, route.version(), caller.name, what, head, base)
	}
}

func unreadableLiveRestrictedComparisons(t *testing.T, servers [2]*unreadableLiveServer) ([]unreadableCaseID, []unreadableLiveComparison) {
	t.Helper()
	routes := []unreadableLiveRoute{
		{method: http.MethodPost, path: "/api/v1/asks/{id}/resolve", kind: unreadableLiveAsk,
			body: `{"kind":"retracted","reason":"The readable question is withdrawn."}`},
		{method: http.MethodPost, path: "/api/v1/asks/{id}/resolve", kind: unreadableLiveApproval,
			body: `{"kind":"retracted","reason":"The readable approval request is withdrawn."}`},
	}
	required := []unreadableCaseID{
		{method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted",
			rowKind: "ask", caller: "restricted member's project-scoped token", relationship: "supported-project-grant",
			bodyForm: "valid", idForm: "full", comparison: "readable/head-base", keyMode: unreadableKeyNever},
		{method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted",
			rowKind: "approval request", caller: "restricted member's project-scoped token", relationship: "supported-project-grant",
			bodyForm: "valid", idForm: "full", comparison: "readable/head-base", keyMode: unreadableKeyNever},
	}
	var comparisons []unreadableLiveComparison
	for _, route := range routes {
		comparisons = append(comparisons, unreadableLiveComparison{
			id:   unreadableLiveCase(t, route, "restricted member's project-scoped token", "supported-project-grant", "valid", "readable/head-base"),
			name: route.method + " " + route.path + " (" + string(route.kind) + ")",
			compare: func(t *testing.T) (unreadableLiveAnswer, unreadableLiveAnswer) {
				var callers [2]unreadableLiveCaller
				for index, live := range servers {
					for _, caller := range live.callers {
						if caller.name == "restricted member's project-scoped token" {
							callers[index] = caller
						}
					}
					if !callers[index].scoped || !callers[index].restricted || callers[index].delegated {
						t.Fatalf("%s: no restricted member's project-scoped credential", live.name)
					}
					unreadableLiveChange(t, live.server, "the restricted member's public-project grant",
						`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
						unreadableLivePublic, unreadableLiveRestricted, `{"kind":"user","id":"`+unreadableLiveOwner+`"}`)
					defer unreadableLiveChange(t, live.server, "removing the restricted member's public-project grant",
						`delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
						unreadableLivePublic, unreadableLiveRestricted)
				}
				ids := [2]string{servers[0].fresh(t, route.kind), servers[1].fresh(t, route.kind)}
				if !servers[0].readCheck(t, callers[0], route.kind, ids[0]) ||
					servers[0].readCheck(t, callers[0], route.kind, unreadableLiveMissing) {
					t.Fatalf("the restricted credential must read the granted %s and not a missing row", route.kind)
				}
				after := servers[0].send(t, callers[0], route, ids[0], route.body)
				before := servers[1].send(t, callers[1], route, ids[1], route.body)
				requireBaseAnswer(t, route, callers[0], "the public project with the restricted member's grant", after, before)
				for _, answer := range []unreadableLiveAnswer{after, before} {
					requireUnreadableLiveRetraction(t, route, callers[0], answer)
				}
				return after, before
			},
		})
	}
	return required, comparisons
}

func unreadableLiveDelegatedComparisons(t *testing.T, servers [2]*unreadableLiveServer) ([]unreadableCaseID, []unreadableLiveComparison) {
	t.Helper()
	routes := []unreadableLiveRoute{
		{method: http.MethodPost, path: "/api/v1/comments/{id}/resolve", kind: unreadableLiveComment, body: `{}`},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/state", kind: unreadableLiveComment, body: `{"state":"resolved"}`},
	}
	required := []unreadableCaseID{
		{method: http.MethodPost, pattern: "/api/v1/comments/{id}/resolve", rowKind: "comment", caller: "delegated token",
			relationship: "delegated-own-private-project", bodyForm: "valid", idForm: "full",
			comparison: "delegated-resolution/head-base", keyMode: unreadableKeyNever},
		{method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "resolved", rowKind: "comment", caller: "delegated token",
			relationship: "delegated-own-private-project", bodyForm: "valid", idForm: "full",
			comparison: "delegated-resolution/head-base", keyMode: unreadableKeyAlways},
	}
	var comparisons []unreadableLiveComparison
	for _, route := range routes {
		comparisons = append(comparisons, unreadableLiveComparison{
			id:   unreadableLiveCase(t, route, "delegated token", "delegated-own-private-project", "valid", "delegated-resolution/head-base"),
			name: route.method + " " + route.path,
			compare: func(t *testing.T) (unreadableLiveAnswer, unreadableLiveAnswer) {
				return unreadableLiveDelegatedResolution(t, servers, route)
			},
		})
	}
	return required, comparisons
}

func unreadableLiveDelegatedResolution(t *testing.T, servers [2]*unreadableLiveServer, route unreadableLiveRoute) (unreadableLiveAnswer, unreadableLiveAnswer) {
	t.Helper()
	var callers, browsers [2]unreadableLiveCaller
	for i, live := range servers {
		delegatedCount, browserCount := 0, 0
		for _, caller := range live.callers {
			switch caller.name {
			case "delegated token":
				callers[i] = caller
				delegatedCount++
			case "browser":
				browsers[i] = caller
				browserCount++
			}
		}
		caller := callers[i]
		if delegatedCount != 1 || caller.credential.name != "delegated" || !caller.delegated || caller.scoped ||
			caller.acting || caller.approveOnly || caller.restricted || !caller.reads ||
			browserCount != 1 || browsers[i].credential.name != "browser" {
			t.Fatalf("%s: delegated resolutions require the original delegated token and signed-in browser", live.name)
		}
		unreadableLiveChange(t, live.server, "the delegated person's private-project access grant",
			`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
			capabilityLiveProject, e2ePerson, `{"kind":"user","id":"`+unreadableLiveOwner+`"}`)
		defer unreadableLiveChange(t, live.server, "removing the delegated person's private-project access grant",
			`delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
			capabilityLiveProject, e2ePerson)
	}
	var issues, ids [2]string
	var original [2]model.Actor
	for i, live := range servers {
		created := capabilityLiveSend(t, live.client, live.server.process, browsers[i].credential, http.MethodPost, "/api/v1/issues", "",
			unreadableJSON(t, map[string]any{"project": capabilityLiveProject, "title": "A delegated resolution's fresh issue", "spec": unreadableLiveSpec, "force": true}))
		created.require(t, http.StatusCreated, "")
		issue := openAPILiveJSON[struct {
			Key string `json:"key"`
		}](t, created)
		if issue.Key == "" {
			t.Fatalf("%s: supported issue creation answered no key", live.name)
		}
		created = capabilityLiveSend(t, live.client, live.server.process, browsers[i].credential, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", "",
			`{"body":"A fresh unresolved comment for the original delegated resolver."}`)
		created.require(t, http.StatusCreated, "")
		comment := openAPILiveJSON[model.Comment](t, created)
		if comment.ID == "" || comment.IssueKey == nil || *comment.IssueKey != issue.Key || comment.ArtifactID != nil ||
			comment.Resolved || comment.ResolvedBy != nil || comment.ResolvedAt != nil {
			t.Fatalf("%s: supported comment creation must answer the fresh unresolved issue comment: %s", live.name, created.body)
		}
		before := live.delegatedResolutionState(t, comment.ID, issue.Key)
		if before.Resolved || before.ResolvedBy != nil || before.ResolvedAt != nil || !reflect.DeepEqual(before.Author, comment.Author) {
			t.Fatalf("%s: the stored fresh comment is not the unresolved comment returned by supported creation", live.name)
		}
		issues[i], ids[i], original[i] = issue.Key, comment.ID, before.Author
	}
	admitted := servers[0].readCheck(t, callers[0], unreadableLiveComment, ids[0])
	missingAdmitted := servers[0].readCheck(t, callers[0], unreadableLiveComment, unreadableLiveMissing)
	if !admitted || missingAdmitted {
		t.Fatalf("%s %s: the head's real read check admits the own-project comment: %t and the missing id: %t, want true and false",
			route.method, route.path, admitted, missingAdmitted)
	}
	var answers [2]unreadableLiveAnswer
	for i, live := range servers {
		key := ""
		if route.version() == "/api/v2" {
			key = "unreadable-rows-" + e2eRandom(t)
		}
		reply := capabilityLiveSend(t, live.client, live.server.process, callers[i].credential, route.method,
			strings.Replace(route.path, "{id}", ids[i], 1), key, route.body)
		reply.require(t, http.StatusOK, "")
		comment := openAPILiveJSON[model.Comment](t, reply)
		if comment.ID != ids[i] || comment.IssueKey == nil || *comment.IssueKey != issues[i] || comment.ArtifactID != nil ||
			!comment.Resolved || comment.ResolvedAt == nil {
			t.Fatalf("%s: resolution must answer the same resolved issue comment: %s", live.name, reply.body)
		}
		requireUnreadableDelegatedResolver(t, comment.ResolvedBy)
		after := live.delegatedResolutionState(t, ids[i], issues[i])
		if !after.Resolved || after.ResolvedAt == nil || !reflect.DeepEqual(after.ResolvedBy, comment.ResolvedBy) ||
			!reflect.DeepEqual(after.Author, original[i]) || !reflect.DeepEqual(comment.Author, original[i]) {
			t.Fatalf("%s: the same stored comment must be resolved with the returned resolver and unchanged author", live.name)
		}
		requireUnreadableDelegatedResolver(t, after.ResolvedBy)
		answers[i] = unreadableLiveAnswer{status: reply.status, body: strings.ReplaceAll(string(reply.body), ids[i], "{id}")}
	}
	requireBaseAnswer(t, route, callers[0], "the delegated token's own private-project comment", answers[0], answers[1])
	return answers[0], answers[1]
}

func (l *unreadableLiveServer) delegatedResolutionState(t *testing.T, id, issue string) model.Comment {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), l.server.process.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var raw []byte
	err = conn.QueryRow(t.Context(), `select jsonb_build_object(
		'id', c.id::text, 'issue_key', c.issue_key, 'artifact_id', c.artifact_id,
		'resolved', c.resolved, 'resolved_by', c.resolved_by, 'resolved_at', c.resolved_at, 'author', c.author,
		'project_key', i.project_key, 'visibility', p.visibility, 'owner', p.owner)
		from comments c join issues i on i.key = c.issue_key join projects p on p.key = i.project_key where c.id = $1`, id).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		model.Comment
		Project    string `json:"project_key"`
		Visibility string `json:"visibility"`
		Owner      string `json:"owner"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state.ID != id || state.IssueKey == nil || *state.IssueKey != issue || state.ArtifactID != nil ||
		state.Project != capabilityLiveProject || state.Visibility != "private" || state.Owner != unreadableLiveOwner ||
		state.Author.Kind != "user" || state.Author.ID != e2ePerson {
		t.Fatalf("%s: the stored row is not the browser's supported own-private-project issue comment: %s", l.name, raw)
	}
	return state.Comment
}

func requireUnreadableDelegatedResolver(t *testing.T, actor *model.Actor) {
	t.Helper()
	if actor == nil || actor.Kind != "session" || actor.ID != "capability-checks-delegated-session" || !actor.Proven ||
		actor.Owner == nil || *actor.Owner != e2ePerson || actor.Service != nil || actor.Project == nil || *actor.Project != capabilityLiveProject ||
		actor.Act == nil || actor.Act.Session != ciphertoken.LegionDaemonSessionPrefix+capabilityLiveProject || !actor.Act.SessionProven ||
		actor.Act.TokenID != "" || len(actor.Act.Scopes) != 0 {
		t.Fatalf("the resolver must be the original proven delegated session with its daemon act: %+v", actor)
	}
}

func unreadableLiveFixtures(t *testing.T, rig *e2eRig, client *http.Client, name string, server *e2eServer) *unreadableLiveServer {
	t.Helper()
	signIn := server.signIn(t, e2eCanonicalHost)
	if signIn.cookie == nil {
		t.Fatalf("%s: the issuer sign-in set no session cookie: %s; %s; %s", name, signIn.started, signIn.authorized, signIn.called)
	}
	live := &unreadableLiveServer{name: name, server: server, client: client,
		callers: unreadableLiveCallers(t, rig, openAPILiveCredentials(t, rig, server, client, signIn.cookie)),
		hidden:  map[unreadableLiveKind][]unreadableLiveRow{}, restricted: map[unreadableLiveKind][]unreadableLiveRow{},
		conversation: map[unreadableLiveKind][]unreadableLiveRow{}, partylessRefused: map[string]bool{}}
	server.seed(t)
	server.exec(t, "the restricted member's people row",
		`insert into people (email, member_kind) values ($1, 'restricted') on conflict (email) do update set member_kind = 'restricted'`,
		unreadableLiveRestricted)
	live.write(t, "project "+unreadableLivePublic, "/api/v1/projects",
		map[string]any{"key": unreadableLivePublic, "name": "Readable rows", "default_assignee": e2ePerson}, nil)
	private, spec := live.issue(t, capabilityLiveProject, "The rows a caller may not read", "", true)
	live.issueRows(t, live.hidden, private, spec, "project-hidden")
	child, _ := live.issue(t, unreadableLivePublic, "A child whose check is its private parent's", private, false)
	own, _ := live.result(t, private)
	second, checkIssue := live.result(t, child)
	if checkIssue != private {
		t.Fatalf("%s: the result recorded on %s names the check of %s, want %s's", name, child, checkIssue, private)
	}
	live.hidden[unreadableLiveResult] = []unreadableLiveRow{
		{name: "the result recorded on " + private, relationship: "result-recorded-hidden/check-hidden", id: own, author: e2eSession},
		{name: "the result recorded on " + child + " against " + private + "'s check", relationship: "result-recorded-public/check-hidden", id: second, author: e2eSession},
	}
	public, publicSpec := live.issue(t, unreadableLivePublic, "The rows a restricted member may not read", "", true)
	live.issueRows(t, live.restricted, public, publicSpec, "restricted-public")
	publicResult, _ := live.result(t, public)
	live.restricted[unreadableLiveResult] = []unreadableLiveRow{{name: "the result recorded on " + public, relationship: "restricted-public", id: publicResult, author: e2eSession}}
	for kind, rows := range live.conversationRows(t, rig) {
		live.conversation[kind] = rows
		live.hidden[kind] = append(live.hidden[kind], rows...)
	}
	live.noParty = live.noPartyRows(t, rig)
	server.exec(t, "project "+capabilityLiveProject+" made private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, capabilityLiveProject, unreadableLiveOwner)
	live.readable, _ = live.issue(t, unreadableLivePublic, "The rows every caller reads", "", true)
	return live
}

func unreadableLiveCallers(t *testing.T, rig *e2eRig, credentials []openAPILiveCredential) []unreadableLiveCaller {
	t.Helper()
	return []unreadableLiveCaller{
		{name: "browser", credential: capabilityLiveCredential(t, credentials, "browser"), reads: true},
		{name: "personal token", credential: capabilityLiveCredential(t, credentials, "writing-personal"), acting: true, reads: true},
		{name: "project-scoped token", credential: capabilityLiveProjectScoped(rig), scoped: true, reads: true},
		{name: "restricted member's project-scoped token", scoped: true, restricted: true, credential: unreadableLiveBroker(rig,
			"unreadable-rows-restricted-scoped", "unreadable-rows-restricted-scoped-session", unreadableLiveRestricted,
			ciphertoken.ProjectScopeNamed, unreadableLivePublic)},
		{name: "delegated token", credential: capabilityLiveDelegated(rig), delegated: true, reads: true},
		{name: "approve-only token", credential: capabilityLiveCredential(t, credentials, "approve-only"), approveOnly: true, reads: true},
		{name: "restricted member's token", restricted: true, credential: unreadableLiveBroker(rig,
			"unreadable-rows-restricted", "unreadable-rows-restricted-session", unreadableLiveRestricted, ciphertoken.ProjectScopePerson, "")},
	}
}

func unreadableLiveBroker(rig *e2eRig, token, session, person, projectScope, project string) openAPILiveCredential {
	answer := ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: projectScope, Scope: "dispatch.write",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	}
	if project != "" {
		answer.Projects = []string{project}
	}
	rig.broker.Says(token, answer)
	return openAPILiveCredential{name: token, headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

func unreadableLiveOwnerToken(rig *e2eRig) openAPILiveCredential {
	return unreadableLiveBroker(rig, "unreadable-rows-owner", "unreadable-rows-owner-session", unreadableLiveOwner, ciphertoken.ProjectScopePerson, "")
}

func (l *unreadableLiveServer) issueRows(t *testing.T, rows map[unreadableLiveKind][]unreadableLiveRow, issue, spec, relationship string) {
	t.Helper()
	for _, kind := range []unreadableLiveKind{unreadableLiveComment, unreadableLiveMessage, unreadableLiveAsk, unreadableLiveApproval} {
		row := unreadableLiveRow{name: "the " + string(kind) + " of " + issue, relationship: relationship, id: l.row(t, kind, issue, spec), author: e2eSession}
		if kind == unreadableLiveAsk {
			row.askKind = "question"
		}
		rows[kind] = []unreadableLiveRow{row}
	}
}

func (l *unreadableLiveServer) conversationRows(t *testing.T, rig *e2eRig) map[unreadableLiveKind][]unreadableLiveRow {
	t.Helper()
	agent := openAPILiveCredential{name: "shared agent", headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	}}
	sweep := unreadableLiveBroker(rig, "unreadable-rows-sweep", unreadableLiveSweep, unreadableLiveOwner, ciphertoken.ProjectScopeNamed, capabilityLiveProject)
	rows := map[unreadableLiveKind][]unreadableLiveRow{}
	for _, conversation := range []struct {
		session, comment, ask, what, relationship string
		uploader                                  openAPILiveCredential
		namesActor                                bool
	}{
		{unreadableLiveStranger, unreadableLiveFileComment, unreadableLiveFileAsk, "session " + unreadableLiveStranger, "conversation-credentialless-session", agent, true},
		{unreadableLiveSweep, unreadableLiveSweepComment, unreadableLiveSweepAsk,
			"session " + unreadableLiveSweep + ", whose credential names " + capabilityLiveProject + ",", "conversation-project-scoped-sweep", sweep, false},
	} {
		message := l.direct(t, rig, conversation.session)
		file := l.conversationFile(t, conversation.session, conversation.uploader, conversation.namesActor)
		author := `{"kind":"session","id":"` + conversation.session + `"}`
		l.server.exec(t, "a comment on "+file, `insert into comments (id, artifact_id, author, body) values ($1, $2, $3, $4)`,
			conversation.comment, file, author, "A comment on a conversation file of the unreadable rows check.")
		l.server.exec(t, "a question on "+file, `insert into asks (id, artifact_id, author, question) values ($1, $2, $3, $4)`,
			conversation.ask, file, author, "Is the conversation file kept?")
		files := conversation.what + "'s conversation file"
		rows[unreadableLiveMessage] = append(rows[unreadableLiveMessage], unreadableLiveRow{
			name: "the direct message from " + unreadableLiveOwner + " to " + conversation.what, relationship: conversation.relationship, id: message, author: unreadableLiveOwner})
		rows[unreadableLiveComment] = append(rows[unreadableLiveComment], unreadableLiveRow{
			name: "the comment on " + files, relationship: conversation.relationship, id: conversation.comment, author: conversation.session})
		rows[unreadableLiveAsk] = append(rows[unreadableLiveAsk], unreadableLiveRow{
			name: "the question on " + files, relationship: conversation.relationship, id: conversation.ask, author: conversation.session, askKind: "question"})
	}
	l.server.exec(t, "the project of session "+unreadableLiveStranger,
		`insert into session_projects (session_id, project_key) values ($1, $2)`, unreadableLiveStranger, capabilityLiveProject)
	return rows
}

func (l *unreadableLiveServer) noPartyRows(t *testing.T, rig *e2eRig) [2]unreadableLiveRow {
	t.Helper()
	people := l.direct(t, rig, unreadableLivePeopleSeed)
	unreadableLiveChange(t, l.server, "the target of the thread between two people", `update messages set target = $2 where id = $1`,
		people, "person:"+unreadableLiveOther)
	unreadableLiveChange(t, l.server, "the parties of the thread between two people",
		`update graph_nodes set parties = $2 where kind = 'message' and id = $1`,
		people, []string{"person:" + unreadableLiveOwner, "person:" + unreadableLiveOther})
	partyless := l.direct(t, rig, unreadableLivePartylessSeed)
	unreadableLiveChange(t, l.server, "the parties of the message whose parties are absent",
		`update graph_nodes set parties = null where kind = 'message' and id = $1`, partyless)
	var rows [2]unreadableLiveRow
	rows[unreadableLivePeopleThread] = unreadableLiveRow{
		name: "the thread between " + unreadableLiveOwner + " and " + unreadableLiveOther, relationship: "two-person-nonparty", id: people, author: unreadableLiveOwner}
	rows[unreadableLivePartylessMessage] = unreadableLiveRow{
		name: "the message from " + unreadableLiveOwner + " whose parties are absent", relationship: "parties-absent", id: partyless, author: unreadableLiveOwner}
	return rows
}

func (l *unreadableLiveServer) direct(t *testing.T, rig *e2eRig, session string) string {
	t.Helper()
	sent := capabilityLiveSend(t, l.client, l.server.process, unreadableLiveOwnerToken(rig), http.MethodPost, "/api/v1/agents/"+session+"/messages", "",
		`{"body":"A direct message of the unreadable rows check.","delivery":"steer"}`)
	sent.require(t, http.StatusCreated, "")
	message := openAPILiveJSON[struct{ ID string }](t, sent)
	if message.ID == "" {
		t.Fatalf("%s: the direct message to session %s was answered with no id", l.name, session)
	}
	return message.ID
}

func (l *unreadableLiveServer) conversationFile(t *testing.T, session string, uploader openAPILiveCredential, namesActor bool) string {
	t.Helper()
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "kept.txt")
	if err == nil {
		_, err = part.Write([]byte("A file of the unreadable rows check.\n"))
	}
	if err == nil {
		err = writer.WriteField("name", "kept.txt")
	}
	if err == nil && namesActor {
		err = writer.WriteField("actor", `{"kind":"session","id":"`+session+`"}`)
	}
	if err == nil {
		err = writer.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/agents/" + session + "/artifacts"
	header := uploader.headers(t, http.MethodPost, path)
	header.Set("Content-Type", writer.FormDataContentType())
	answer := l.server.send(t, l.server.caller, http.MethodPost, e2eCanonical+path, header, form.String())
	var uploaded struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &uploaded) != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("%s: upload a file to session %s's conversation as the %s: %s", l.name, session, uploader.name, answer)
	}
	return uploaded.Artifact.ID
}

func unreadableLiveChange(t *testing.T, server *e2eServer, what, statement string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), server.process.databaseURL)
	if err != nil {
		t.Fatalf("connect to the process's database to store %s: %v", what, err)
	}
	defer conn.Close(context.Background())
	changed, err := conn.Exec(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("store %s: %v", what, err)
	}
	if changed.RowsAffected() != 1 {
		t.Fatalf("store %s: %d rows changed, want 1", what, changed.RowsAffected())
	}
}

func (l *unreadableLiveServer) write(t *testing.T, what, path string, fields map[string]any, out any) {
	t.Helper()
	answer := l.server.api(t, http.MethodPost, path, e2eWrite(fields))
	if answer.status != http.StatusCreated {
		t.Fatalf("%s: make %s: %s", l.name, what, answer)
	}
	if out != nil {
		if err := json.Unmarshal(answer.body, out); err != nil {
			t.Fatalf("%s: make %s: %v: %s", l.name, what, err, answer.body)
		}
	}
}

func (l *unreadableLiveServer) issue(t *testing.T, project, title, parent string, checked bool) (string, string) {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": unreadableLiveSpec, "force": true}
	if parent != "" {
		fields["parent"] = parent
	}
	var issue struct {
		Key  string `json:"key"`
		Spec string `json:"primary_artifact_id"`
	}
	l.write(t, "an issue of "+project, "/api/v1/issues", fields, &issue)
	if issue.Key == "" || issue.Spec == "" {
		t.Fatalf("%s: the issue of %s was answered with no key or no spec", l.name, project)
	}
	if checked {
		l.write(t, "the Verification document of "+issue.Key, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": "verification.md", "content": unreadableLiveVerification}, nil)
	}
	return issue.Key, issue.Spec
}

func (l *unreadableLiveServer) row(t *testing.T, kind unreadableLiveKind, issue, spec string) string {
	t.Helper()
	what := "a " + string(kind) + " of " + issue
	var made struct {
		ID string `json:"id"`
	}
	switch kind {
	case unreadableLiveComment:
		l.write(t, what, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment of the unreadable rows check."}, &made)
	case unreadableLiveMessage:
		l.write(t, what, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A message of the unreadable rows check."}, &made)
	case unreadableLiveAsk:
		l.write(t, what, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Is the row kept?"}, &made)
	case unreadableLiveApproval:
		var request struct {
			Ask struct {
				ID string `json:"id"`
			} `json:"ask"`
		}
		l.write(t, what, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{}, &request)
		made.ID = request.Ask.ID
	case unreadableLiveResult:
		made.ID, _ = l.result(t, issue)
	}
	if made.ID == "" {
		t.Fatalf("%s: %s was answered with no id", l.name, what)
	}
	return made.ID
}

func (l *unreadableLiveServer) result(t *testing.T, issue string) (string, string) {
	t.Helper()
	var recorded struct {
		Result struct {
			ID            string `json:"id"`
			CheckIssueKey string `json:"check_issue_key"`
		} `json:"result"`
	}
	l.write(t, "a result of "+issue, "/api/v1/issues/"+issue+"/results", map[string]any{
		"check": "c1", "verdict": "fail", "commit": unreadableLiveCommit, "observed": "The row is not kept.",
	}, &recorded)
	if recorded.Result.ID == "" || recorded.Result.CheckIssueKey == "" {
		t.Fatalf("%s: the result of %s was answered with no id or no check issue", l.name, issue)
	}
	return recorded.Result.ID, recorded.Result.CheckIssueKey
}

func (l *unreadableLiveServer) fresh(t *testing.T, kind unreadableLiveKind) string {
	t.Helper()
	if kind == unreadableLiveApproval {
		key, spec := l.issue(t, unreadableLivePublic, "An approval request every caller reads", "", false)
		return l.row(t, kind, key, spec)
	}
	return l.row(t, kind, l.readable, "")
}
