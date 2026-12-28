//go:build twobuild

package main

import (
	"bytes"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// comparedWrites are the beginnings of the write routes whose answers this file compares with the previous build's:
// repositories, deliveries, references, workflow records, priorities and a person's marks on agents.
var comparedWrites = []string{
	"/priorities", "/deploys", "/delivery-rank", "/settings/delivery", "/session-groups", "/results/", "/me/agents/", "/me/marks",
	"/issues/{key}/steps", "/issues/{key}/runs", "/issues/{key}/plans", "/issues/{key}/results", "/issues/{key}/pull-request",
	"/issues/{key}/nodes/", "/issues/{key}/lenses", "/issues/{key}/risks", "/issues/{key}/constraints",
	"/projects/{key}/architecture-source", "/projects/{key}/architecture-syncs", "/projects/{key}/delivery",
}

const byAProvenSession = "its caller is a session that the secrets broker proves, and this test runs no broker"

var unsentWrites = map[string]string{
	"PUT /settings/delivery":                                        outsideTheServer,
	"PUT /projects/{key}/architecture-sources/{owner}/{repo}":       outsideTheServer,
	"POST /projects/{key}/architecture-sources/{owner}/{repo}/sync": outsideTheServer,
	"POST /projects/{key}/architecture-sources/sync":                outsideTheServer,
	"POST /projects/{key}/architecture-source/sync":                 outsideTheServer,
	"POST /projects/{key}/architecture-syncs":                       outsideTheServer,
	"PUT /issues/{key}/runs/{run}/launches/{number}":                byAProvenSession,
	"DELETE /issues/{key}/runs/{run}/launches/{number}":             byAProvenSession,
	"PUT /issues/{key}/runs/{run}/report":                           byAProvenSession,
	"PUT /issues/{key}/runs/{run}/report-returns/{receipt}":         byAProvenSession,
	"PUT /issues/{key}/runs/{run}/report-applications/{receipt}":    byAProvenSession,
}

func unversioned(path string) string {
	return strings.TrimPrefix(strings.TrimPrefix(path, "/api/v1"), "/api/v2")
}

// comparedWritesOfBothBuilds are the routes of comparedWrites that both builds serve, such as "POST /api/v1/deploys".
func comparedWritesOfBothBuilds(t *testing.T, previous *dispatchProcess) []string {
	t.Helper()
	served := servedRoutes(t, previous)
	var both []string
	for version := 1; version <= 2; version++ {
		var index bytes.Buffer
		if err := api.WriteRouteIndex(&index, version); err != nil {
			t.Fatal(err)
		}
		for _, route := range indexedRoutes(t, index.Bytes()) {
			compared := slices.ContainsFunc(comparedWrites, func(prefix string) bool { return strings.HasPrefix(unversioned(route.Path), prefix) })
			switch {
			case route.Method == http.MethodGet || !compared:
			case served[route]:
				both = append(both, route.Method+" "+route.Path)
			default:
				t.Logf("the previous build does not serve %s %s, so the comparison leaves it out", route.Method, route.Path)
			}
		}
	}
	return both
}

// comparedWrite is a request to the route that the index names as pattern.
type comparedWrite struct {
	pattern string
	rolloutRequest
}

func (w comparedWrite) keeping(names map[string]string) comparedWrite {
	w.keep = names
	return w
}

func byTheDaemon(w comparedWrite) comparedWrite {
	w.asSession = true
	return w
}

// writesOfThisSurface send every route of comparedWrites that has no reason in unsentWrites. They stand on the issue, the
// child and the spec that an earlier request kept, whose spec holds the requirement r1.
func writesOfThisSurface(t *testing.T) []comparedWrite {
	t.Helper()
	const (
		daemon      = `"actor":{"kind":"session","id":"legion-daemon:` + rolloutProject + `"}`
		step, retro = "00000000-0000-4000-8000-0000000000e1", "00000000-0000-4000-8000-0000000000e2"
		requirement = "/nodes/dispatch:%2F%2F{issue}%2Fspec%23b-r1"
	)
	send := func(method, pattern, path, body string) comparedWrite {
		return comparedWrite{pattern: method + " " + pattern, rolloutRequest: rolloutRequest{method: method, path: path, body: body}}
	}
	onIssue := func(method, version, pattern, path, body string) comparedWrite {
		return send(method, version+"/issues/{key}"+pattern, version+"/issues/{issue}"+path, body)
	}
	commit := strings.Repeat("c", 40)
	result := `{"check":"k1","role":"implementer","verdict":"pass","commit":"` + commit + `","negative_control":"Broke what the check proves, and the run failed."}`
	retraction := `"reason":"It ran at the wrong commit."`

	const v1, v2 = "/api/v1", "/api/v2"
	writes := []comparedWrite{
		onIssue(http.MethodPost, v1, "/results", "/results", result).keeping(map[string]string{"result": "result.id"}),
		onIssue(http.MethodPost, v1, "/results", "/results", result).keeping(map[string]string{"second-result": "result.id"}),
		send(http.MethodPost, v1+"/results/{id}/retract", v1+"/results/{result}/retract", `{`+retraction+`}`),
		send(http.MethodPut, v2+"/results/{id}/state", v2+"/results/{second-result}/state", `{"state":"retracted",`+retraction+`}`),
		onIssue(http.MethodPost, v2, "/results", "/results", result),

		onIssue(http.MethodPost, v1, "/nodes/{id}/state", requirement+"/state", `{"state":"proposed"}`),
		onIssue(http.MethodPost, v1, "/nodes/{id}/settle", requirement+"/settle", `{}`),
		onIssue(http.MethodPost, v1, "/lenses", "/lenses", `{"on":"dispatch://{issue}/spec","kind":"trade-off","verdict":"Keep one region.","findings":["A second region doubles the cost."]}`).
			keeping(map[string]string{"lens": "id", "lens-address": "address"}),
		onIssue(http.MethodPost, v2, "/lenses", "/lenses", `{"on":"dispatch://{issue}/spec","kind":"pre-mortem","verdict":"The migration is the risk."}`).
			keeping(map[string]string{"pre-mortem": "id", "pre-mortem-address": "address"}),
		onIssue(http.MethodPost, v1, "/nodes/{id}/findings", "/nodes/lens%2F{lens}/findings", `{"text":"One region is enough for a year."}`),
		onIssue(http.MethodPost, v1, "/nodes/{id}/pointers", "/nodes/lens%2F{pre-mortem}/pointers", `{"kind":"triggered_by","action":"append","to":"{lens-address}"}`),
		onIssue(http.MethodPost, v1, "/risks", "/risks", `{"lens":"{pre-mortem-address}","heading":"The migration locks the table.","early_warning":"Writes queue.","prevention":"Build the index concurrently."}`),
		onIssue(http.MethodPost, v1, "/constraints", "/constraints", `{"standard":"RFC 9110","reference":"section 9.2.2"}`),

		byTheDaemon(onIssue(http.MethodPut, v2, "/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
			"/pull-request-attestations/1/default/default/3/acme/rollout/12",
			`{`+daemon+`,"step":"`+step+`","entry":1,"attempt":0,"source_head":"`+commit+`","read_head":"`+commit+`","verdict":"pass"}`)),
		send(http.MethodPost, v2+"/delivery-rank", v2+"/delivery-rank", `{"issues":["{issue}","{child}"]}`),
		send(http.MethodPost, v2+"/projects/{key}/delivery-rank", v2+"/projects/"+rolloutProject+"/delivery-rank", `{"returned":[],"starting":["{issue}","{child}"]}`),

		send(http.MethodPut, v1+"/me/agents/{session_id}/state", v1+"/me/agents/"+rolloutSession+"/state", `{"pinned":true}`),
		send(http.MethodPatch, v2+"/me/marks/{kind}/{id}", v2+"/me/marks/agent/"+rolloutSession, `{"pinned":false}`),
		send(http.MethodPatch, v2+"/me/marks", v2+"/me/marks", `{"items":[{"kind":"issue","id":"{issue}","pinned":true}]}`),
	}
	for _, version := range []string{v1, v2} {
		name := strings.TrimPrefix(version, "/api/")
		repo := "source-" + name
		deploy := `{"repo":"` + rolloutRepo + `","program":"program-` + name + `","commit":"` + commit + `","deployed_at":"2026-12-01T10:00:00Z"}`
		writes = append(writes,
			onIssue(http.MethodPost, version, "/results/dry-run", "/results/dry-run", result),
			byTheDaemon(onIssue(http.MethodPut, version, "/plans/{id}", "/plans/{spec}",
				`{`+daemon+`,"generation":1,"source":"default","tasks":[{"id":"default","steps":["planner","implementer","tester","reviewer"]}]}`)),
			byTheDaemon(onIssue(http.MethodPut, version, "/steps/{id}", "/steps/"+step,
				`{`+daemon+`,"task":"default","step":2,"kind":"step","role":"implementer","type":"implementation","generation":1,"started_at":"2026-12-01T10:00:00Z"}`)),
			byTheDaemon(onIssue(http.MethodPut, version, "/steps/{id}/experiment", "/steps/"+step+"/experiment", `{`+daemon+`,"experiment":"planning","variant":"b"}`)),
			byTheDaemon(onIssue(http.MethodPut, version, "/steps/{id}", "/steps/"+retro,
				`{`+daemon+`,"task":"default","step":0,"kind":"retro","role":"implementer","generation":1,"started_at":"2026-12-01T11:00:00Z"}`)),
			byTheDaemon(onIssue(http.MethodPut, version, "/steps/{id}/rating", "/steps/"+retro+"/rating", `{`+daemon+`,"rating":4,"rating_reason":"The plan put the tests first."}`)),
			send(http.MethodPost, version+"/priorities", version+"/priorities", `{"title":"A priority through `+name+`"}`).keeping(map[string]string{"priority-" + name: "id"}),
			send(http.MethodPatch, version+"/priorities/{id}", version+"/priorities/{priority-"+name+"}", `{"title":"Another title through `+name+`"}`),
			send(http.MethodDelete, version+"/priorities/{id}", version+"/priorities/{priority-"+name+"}", ""),
			send(http.MethodPost, version+"/deploys", version+"/deploys", deploy),
			send(http.MethodPost, version+"/deploys", version+"/deploys", deploy),
			send(http.MethodDelete, version+"/projects/{key}/architecture-sources/{owner}/{repo}", version+"/projects/"+rolloutProject+"/architecture-sources/acme/"+repo, ""),
		)
	}
	return append(writes, byTheDaemon(onIssue(http.MethodPut, v2, "/steps/{id}/commit-set", "/steps/"+step+"/commit-set",
		`{`+daemon+`,"start_commit":"`+commit+`","end_commit":"`+strings.Repeat("d", 40)+`","fix_check":"k1"}`)))
}

// comparable is the answer with each id, time and event number under one name, since every database gives its own.
func (s *rolloutSide) comparable(answer httpAnswer) versionAnswer {
	var ids []string
	for _, name := range slices.Sorted(maps.Keys(s.ids)) {
		if orderID.MatchString(s.ids[name]) {
			ids = append(ids, s.ids[name], "{"+name+"}")
		}
	}
	named := strings.NewReplacer(ids...)
	clean := func(text string) string {
		text = orderID.ReplaceAllString(named.Replace(text), "<id>")
		text = rolloutEventIDs.ReplaceAllStringFunc(text, func(member string) string { return rolloutNumber.ReplaceAllString(member, "0") })
		return orderTime.ReplaceAllString(text, "<time>")
	}
	header := answer.header.Clone()
	for _, name := range []string{"Last-Modified", "X-Request-Id"} {
		header.Del(name)
	}
	for name, values := range header {
		for index := range values {
			header[name][index] = clean(values[index])
		}
	}
	return versionAnswer{status: answer.status, header: header, body: []byte(clean(string(answer.body)))}
}

// TestEachWriteOfThisSurfaceAnswersAsThePreviousBuild: while every project is public and nobody is limited, a server of
// this release answers each write as the previous build does. Each build has a database of its own, with the rows that the
// previous build wrote before the release, and gets the same requests in the same order.
func TestEachWriteOfThisSurfaceAnswersAsThePreviousBuild(t *testing.T) {
	t.Parallel()
	pair := newRolledPair(t, 3)
	previous, rolled := pair.rolled.process, pair.rolled.builds
	routes := comparedWritesOfBothBuilds(t, pair.own.process)
	pair.rolled.process = rolled.startCurrent(t, rolloutEnv(currentRolloutApplication))
	stop(t, previous)

	compare := func(pattern string, request rolloutRequest) (own, ours versionAnswer) {
		t.Helper()
		answers := make([]versionAnswer, 0, 2)
		for _, side := range []*rolloutSide{pair.own, pair.rolled} {
			answer := side.request(t, request)
			if answer.status < http.StatusOK || answer.status >= http.StatusMultipleChoices {
				t.Errorf("the %s refuses %s: %s", side.builds.buildName(side.process), request.route(), answer)
			}
			for name, member := range request.keep {
				if side.ids[name] == "" {
					t.Fatalf("the %s answers %s with no %s: %s", side.builds.buildName(side.process), request.route(), member, answer)
				}
			}
			answers = append(answers, side.comparable(answer))
		}
		difference, additions := answerDifference(pattern, answers[0], answers[1], acrossBuilds)
		if difference != "" {
			t.Errorf("%s: this build's answer is not the previous build's, which the comparison calls the manifest: %s", request.route(), difference)
		}
		if len(additions) > 0 {
			t.Logf("%s: this build adds %v", request.route(), additions)
		}
		return answers[0], answers[1]
	}
	for _, request := range slices.Concat(changesOfEachKind("after"), writesOfEachKind(t, "after")) {
		compare(request.route(), request)
	}

	compare("POST /api/v1/issues", rolloutRequest{method: http.MethodPost, path: "/api/v1/issues", keep: map[string]string{"issue": "key", "spec": "primary_artifact_id"},
		body: `{"project":"` + rolloutProject + `","title":"An issue whose records are compared","spec":"# Spec\n\n:::requirement{#r1}\nThe lighthouse stands.\n:::\n","force":true}`})
	compare("POST /api/v1/issues/{key}/artifacts", rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/{issue}/artifacts",
		body: jsonBody(t, map[string]string{"name": "verification.md", "content": readBackChecks})})
	pair.each(func(side *rolloutSide) {
		migrateSQL(t, side.builds.database, `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			($1, 'acme/source-v1', 'main', 1, '{"kind":"user","id":"alice"}'), ($1, 'acme/source-v2', 'main', 1, '{"kind":"user","id":"alice"}')`, rolloutProject)
		awaitNothingOwed(t, side.builds.database)
	})

	sent := map[string]bool{}
	var deploy versionAnswer
	for _, write := range writesOfThisSurface(t) {
		sent[write.pattern] = true
		_, ours := compare(write.pattern, write.rolloutRequest)
		if write.pattern == "POST /api/v2/deploys" {
			deploy = ours
		}
	}
	for _, route := range routes {
		method, path, _ := strings.Cut(route, " ")
		if _, left := unsentWrites[method+" "+unversioned(path)]; left == sent[route] {
			t.Errorf("%s is sent=%t and left out with a reason=%t, want one of the two", route, sent[route], left)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(sent)) {
		if !slices.Contains(routes, route) {
			t.Errorf("the comparison sends %s, which is no compared route of both builds", route)
		}
	}
	if began := queryRows(t, rolled, "read the roles of this release's build", `select distinct began from twobuild_harness.roles
		where application = $1 and began <> '' order by 1`, currentRolloutApplication); !slices.Equal(began, []string{store.OpenRole}) {
		t.Errorf("this release's requests begin as %q, want %s alone: with another role this is no state in which nothing is private", began, store.OpenRole)
	}

	t.Run("control: another status, and a deploy without its program, each fail the comparison", func(t *testing.T) {
		status, member := deploy, deploy
		status.status = http.StatusConflict
		member.body = bytes.Replace(deploy.body, []byte(`"program"`), []byte(`"renamed"`), 1)
		for what, changed := range map[string]versionAnswer{"another status": status, "a deploy without its program": member} {
			if difference, _ := answerDifference("POST /api/v2/deploys", deploy, changed, acrossBuilds); difference == "" {
				t.Errorf("%s passes the comparison", what)
			}
		}
	})
}
