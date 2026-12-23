package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// The entries of the W-to-B list for the write routes main's tip 298a7f84 (B'') adds and W's router
// does not mount: WB-76, the command-bar runs, and WB-77, the member and project-access writes. Each
// cite "at 298a7f84" is a line of that commit, each "at 6cece6d2" one of W's. Their reads run in the
// reads family, which compares no read of a route W does not mount (actRowRunReads,
// "w-route-absent"), so the entries hold the writes alone.

// wtobAbsentW holds W's answer of a route W does not mount to exactly its router's 404 for the
// request's method and path (identifierWToBRouterNotFound; routes/router.go:1321-1331 at 6cece6d2):
// Content-Type application/json, no Vary, the version's index Link, and no row, call or counter of
// W's window, as WB-50 holds it.
func wtobAbsentW(entry string, c *identifierWToBCase) error {
	link := wtobLinkV2ServiceDesc
	if wtobV1(c) {
		link = wtobLinkV1Index
	}
	w := c.W.RequestEffects
	switch {
	case !identifierWToBRouterNotFound(c.W):
		return fmt.Errorf("%s: W's answer is %d %s, not the router's 404", entry, c.W.Status, c.W.Body)
	case !slices.Equal(c.W.Header.Values("Content-Type"), wtobJSONLine):
		return fmt.Errorf("%s: W's router 404 has Content-Type %q", entry, c.W.Header.Values("Content-Type"))
	case len(c.W.Header.Values("Vary")) > 0:
		return fmt.Errorf("%s: W's router 404 carries Vary %q", entry, c.W.Header.Values("Vary"))
	case !slices.Equal(c.W.Header.Values("Link"), []string{link}):
		return fmt.Errorf("%s: W's router 404 carries Link %q, not the index's", entry, c.W.Header.Values("Link"))
	case !identifierRequestEffectsObserved(w) || !identifierRequestEffectsObserved(c.B.RequestEffects):
		return fmt.Errorf("%s: a side's request effects were not observed", entry)
	}
	for _, table := range slices.Sorted(maps.Keys(w.Tables)) {
		if rows := w.Tables[table]; len(rows) > 0 {
			return fmt.Errorf("%s: W's router 404 changed %s row %s", entry, table, rows[0].Key)
		}
	}
	for _, log := range slices.Sorted(maps.Keys(w.Calls)) {
		if n := len(w.Calls[log]); n > 0 {
			return fmt.Errorf("%s: W's router 404 made %d %s calls", entry, n, log)
		}
	}
	for _, probe := range slices.Sorted(maps.Keys(w.Probes)) {
		if n := w.Probes[probe]; n != 0 {
			return fmt.Errorf("%s: W's router 404 moved counter %s by %d", entry, probe, n)
		}
	}
	return nil
}

// wtobAbsentRule permits B's answer where W's router answered 404, B's body held by judge alone,
// with B's Vary - WB-4b's one merged line on a keyed answer, the two lines on an unkeyed one - and
// on /api/v1 the route's successor Link (wtobV1Successor).
func wtobAbsentRule(entry string, c *identifierWToBCase, judge func(any) error) identifierCompatibilityRule {
	rule := wtobRule(entry)
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: c.B.Status}
	rule.UnwrapBody = func(_, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if err := judge(right); err != nil {
			return nil, nil, false, fmt.Errorf("%s: %w", entry, err)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: entry})
		return nil, nil, true, nil
	}
	vary := wtobVaryLines
	if c.Request.IdempotencyKey != "" {
		vary = wtobVaryMerged
	}
	rule.HeaderChecks["Vary"] = wtobHeader(entry, "Vary", nil, vary)
	if wtobV1(c) {
		rule.HeaderChecks["Link"] = wtobHeader(entry, "Link", []string{wtobLinkV1Index}, []string{wtobV1Successor(c)})
	}
	return rule
}

// wtobAbsentSession is the request's session parameter as B was sent it, trimmed as B trims it
// (actingPersonWithCredential, api/server.go:3149-3152 at d00d0711): the act harness sends each
// side a value of its own.
func wtobAbsentSession(c *identifierWToBCase) string {
	req := c.Request
	if c.B.Sent != nil {
		req.RawQuery = c.B.Sent.RawQuery
	}
	sent, _ := wtobFxQuery(req, "session")
	return strings.TrimSpace(sent)
}

// wtobAbsentMismatch reports whether B refuses the request's session parameter as another
// session's: a broker token whose trimmed parameter is not empty and is not the session it proved
// (internal/dispatch/api/server.go:3153-3157 at d00d0711). A personal token's parameter is its word and is never
// refused.
func wtobAbsentMismatch(c *identifierWToBCase) bool {
	named := wtobAbsentSession(c)
	return c.Request.Credential == credBrokerPerson && named != "" && named != c.Request.ProvedSession
}

// wtobAbsentRefusal holds B's body to exactly the refusal of code and text.
func wtobAbsentRefusal(code, text string) func(any) error {
	want := map[string]any{"code": code, "error": text}
	return func(right any) error {
		if !jsonEqualExact(right, want) {
			return fmt.Errorf("B's answer is %s, where the entry states %s", wtobFxShownJSON(right), wtobFxShownJSON(want))
		}
		return nil
	}
}

// wtobAbsentCaller takes out what B's authentication of the request spends: a broker token's
// one DPoP proof and introspection (wtobFxBrokerProof), and the request's key row
// (wtobFxTakeRequestKey).
func wtobAbsentCaller(entry string, c *identifierWToBCase, b *identifierRequestEffectDelta, out *identifierWToBRules) error {
	if c.Request.Credential == credBrokerPerson {
		if err := wtobFxBrokerProof(entry, c, b, out); err != nil {
			return err
		}
	}
	return wtobFxTakeRequestKey(entry, c, b, out)
}

// wtobAbsentToken is B's window's row of personal token id of the harness person: a token the
// request presented, whose use moves its row.
func wtobAbsentToken(b *identifierRequestEffectDelta, id string) (identifierWindowToken, bool) {
	i := slices.IndexFunc(b.Tokens, func(t identifierWindowToken) bool {
		return id != "" && t.ID == id && t.Owner == wtobFxPersonLogin && !t.ReadOnly
	})
	if i < 0 {
		return identifierWindowToken{}, false
	}
	return b.Tokens[i], true
}

// wtobSameInstant reports whether a and b are RFC 3339 texts of one instant: a row image's
// timestamptz and an answer's time differ in zone and spelling, not in the instant.
func wtobSameInstant(a, b any) bool {
	at, aErr := time.Parse(time.RFC3339Nano, wtobFxText(a))
	bt, bErr := time.Parse(time.RFC3339Nano, wtobFxText(b))
	return aErr == nil && bErr == nil && at.Equal(bt)
}

// ---- WB-76: the command-bar run writes W does not mount ----

// wtobWB76Routes are the run writes 5866575079 (#11563) adds at /api/v2 alone
// (api/route_api_v2_going-runs+post.go:12-30, api/route_api_v2_going-runs_{id}_state+put.go:9-22
// at d00d0711).
var wtobWB76Routes = []identifierWToBRouteKey{
	{Method: http.MethodPost, Pattern: "/api/v2/going-runs"},
	{Method: http.MethodPut, Pattern: "/api/v2/going-runs/{id}/state"},
}

// wtobWB76Tables are the run tables W's schema lacks (store/migrations/20261222141900_going_run_tables.up.sql,
// 20261222194500_going_plans.up.sql at d00d0711).
var wtobWB76Tables = []string{"going_runs", "going_run_grants", "going_run_events", "going_run_steps", "going_plans", "going_plan_rows"}

const (
	// wtobWB76CredentialText refuses a run to a credential that is no person's own sign-in or
	// personal token (errRunNeedsPersonCredential, api/going_grant.go:92-95 at d00d0711).
	wtobWB76CredentialText = "start a run with your own sign-in or personal agent token"
	// wtobWB76StopReason is the reason a person's stop records (goingStoppedByPerson,
	// api/going_run_stream.go:28 at d00d0711).
	wtobWB76StopReason = "STOPPED: its person stopped it"
)

// wtobWB76Used is a run's budget as a run that called nothing answers it: goingrun.Used leaves out
// its zero timings (goingrun/run.go:47-55 at d00d0711).
var wtobWB76Used = map[string]any{"calls": wtobFxNum(0), "working_ms": wtobFxNum(0), "tokens": wtobFxNum(0)}

// wtobWB76Answer holds the run writes to W's router 404 (wtobAbsentW) and B to its answer for the
// request's credential and session parameter (createGoingRun, api/going_run_stream.go:160-261;
// stopMyGoingRun, :297-313 at d00d0711): a create by a broker token 403 RUN_NEEDS_PERSON_CREDENTIAL,
// before the parameter is read; a stop whose broker token names another session 403
// ACTOR_SESSION_MISMATCH; a personal token's create 201 with the queued run (wtobWB76Created);
// any other stop 200 with the stopped run (wtobWB76Stopped). A refusal changes no run row. Each
// answer's key row, and a broker token's proof and introspection, are taken out
// (wtobAbsentCaller). A create B answers 429 GOING_RUN_QUEUE_FULL is a gap: the case records no
// count of the person's queued runs to hold it to.
func wtobWB76Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobOnRoutes(c, wtobWB76Routes) {
		return nil
	}
	if err := wtobAbsentW("WB-76", c); err != nil {
		return err
	}
	b := c.B.RequestEffects
	create := strings.EqualFold(c.Request.Method, http.MethodPost)
	var judge func(any) error
	status := http.StatusOK
	switch {
	case create && c.Request.Credential == credBrokerPerson:
		status, judge = http.StatusForbidden, wtobAbsentRefusal("RUN_NEEDS_PERSON_CREDENTIAL", wtobWB76CredentialText)
	case !create && wtobAbsentMismatch(c):
		status, judge = http.StatusForbidden, wtobAbsentRefusal("ACTOR_SESSION_MISMATCH", wtobSessionParamText)
	case c.Request.Credential != credPersonalPerson && c.Request.Credential != credBrokerPerson:
		return fmt.Errorf("WB-76: a %s credential's run write is one the entry states no answer for", c.Request.Credential)
	case create && c.B.Status == http.StatusTooManyRequests:
		return nil
	case create:
		status = http.StatusCreated
	}
	if c.B.Status != status {
		return fmt.Errorf("WB-76: B answers %d, where the entry states %d for this request", c.B.Status, status)
	}
	var err error
	switch {
	case judge != nil:
		for _, table := range wtobWB76Tables {
			if rows := b.Tables[table]; len(rows) > 0 {
				return fmt.Errorf("WB-76: B's refusal changed %s row %s", table, rows[0].Key)
			}
		}
	case create:
		judge, err = wtobWB76Created(c, b, out)
	default:
		judge, err = wtobWB76Stopped(c, b, out)
	}
	if err != nil {
		return fmt.Errorf("WB-76: %w", err)
	}
	if err := wtobAbsentCaller("WB-76", c, b, out); err != nil {
		return fmt.Errorf("WB-76: %w", err)
	}
	out.Answer = append(out.Answer, wtobAbsentRule("WB-76", c, judge))
	return nil
}

func wtobWB76Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB76Created binds a personal token's 201 to the rows its create's transaction added
// (goingrun.Create, goingrun/run.go:98-169 at d00d0711): one going_runs row, queued, of the token's
// person and the body's words trimmed, its own conversation; one going_run_grants row of kind token
// naming a personal token of that person whose row B's window holds, the one the request
// presented (its use moves its row); and the graph rows of the run's interaction - its node, kind
// interaction and visibility author, beside the person's node where the graph lacked it, and
// tuples from those nodes alone (goingrun/interaction.go:16-24, graphstore/interaction.go:114-150).
// It answers the judge of the run the answer names: the row's id, words and created_at, the
// standard level, the ask mode, no line, no issue, an empty budget and no later time.
func wtobWB76Created(c *identifierWToBCase, b *identifierRequestEffectDelta, out *identifierWToBRules) (func(any) error, error) {
	const person = wtobFxPersonLogin
	var body struct{ Words string }
	if err := json.Unmarshal(c.Request.Body, &body); err != nil {
		return nil, fmt.Errorf("the request's body names no words: %w", err)
	}
	words := strings.TrimSpace(body.Words)
	runs := b.Tables["going_runs"]
	if len(runs) != 1 || wtobFxOperation(runs[0]) != "added" {
		return nil, fmt.Errorf("B's window changed %d going_runs rows, where the create adds one", len(runs))
	}
	run := wtobFxImage(runs[0], "after")
	id := wtobFxText(run["id"])
	switch {
	case wtobFxText(run["author_login"]) != person:
		return nil, fmt.Errorf("B's run is %s's, not the token's person %s", wtobFxText(run["author_login"]), person)
	case wtobFxText(run["state"]) != "queued":
		return nil, fmt.Errorf("B's new run is %s, not queued", wtobFxShownJSON(run["state"]))
	case wtobFxText(run["words"]) != words:
		return nil, fmt.Errorf("B's run holds the words %s, not the body's", wtobFxShownJSON(run["words"]))
	case wtobFxText(run["conversation_id"]) != id || run["continues"] != nil:
		return nil, fmt.Errorf("B's run is no conversation of its own: conversation_id %s, continues %s", wtobFxShownJSON(run["conversation_id"]), wtobFxShownJSON(run["continues"]))
	}
	grants := b.Tables["going_run_grants"]
	if len(grants) != 1 || wtobFxOperation(grants[0]) != "added" {
		return nil, fmt.Errorf("B's window changed %d going_run_grants rows, where the create adds one", len(grants))
	}
	grant := wtobFxImage(grants[0], "after")
	if _, held := wtobAbsentToken(b, wtobFxText(grant["token_id"])); wtobFxText(grant["run_id"]) != id || wtobFxText(grant["kind"]) != "token" || wtobFxText(grant["login"]) != person || !held {
		return nil, fmt.Errorf("B's grant is %s, not the run's token grant of a personal token of the person", wtobFxShownJSON(grant))
	}
	for _, table := range []string{"going_run_events", "going_run_steps", "going_plans", "going_plan_rows"} {
		if rows := b.Tables[table]; len(rows) > 0 {
			return nil, fmt.Errorf("B's create changed %s row %s", table, rows[0].Key)
		}
	}
	nodes := map[[2]string]bool{{"interaction", id}: true, {"person", person}: true}
	var nodeKeys, tupleKeys []string
	interaction := false
	for _, row := range b.Tables["graph_nodes"] {
		image := wtobFxImage(row, "after")
		node := [2]string{wtobFxText(image["kind"]), wtobFxText(image["id"])}
		if wtobFxOperation(row) != "added" || !nodes[node] {
			return nil, fmt.Errorf("B's create changed graph_nodes row %s, no node of the run's interaction", row.Key)
		}
		if node[0] == "interaction" {
			if wtobFxText(image["visibility"]) != "author" {
				return nil, fmt.Errorf("B's interaction node has visibility %s, not author", wtobFxShownJSON(image["visibility"]))
			}
			interaction = true
		}
		nodeKeys = append(nodeKeys, row.Key)
	}
	if !interaction {
		return nil, errors.New("B's create added no interaction node of the run")
	}
	for _, row := range b.Tables["graph_tuples"] {
		image := wtobFxImage(row, "after")
		if wtobFxOperation(row) != "added" || !nodes[[2]string{wtobFxText(image["from_kind"]), wtobFxText(image["from_id"])}] {
			return nil, fmt.Errorf("B's create changed graph_tuples row %s, no tuple of the run's interaction", row.Key)
		}
		tupleKeys = append(tupleKeys, row.Key)
	}
	out.TakeOuts = append(out.TakeOuts,
		identifierWToBTakeOut{Entry: "WB-76", Source: "the run the create queued", Side: 1, Table: "going_runs", Rows: []string{runs[0].Key}},
		identifierWToBTakeOut{Entry: "WB-76", Source: "the run's token grant", Side: 1, Table: "going_run_grants", Rows: []string{grants[0].Key}},
		identifierWToBTakeOut{Entry: "WB-76", Source: "the run's interaction", Side: 1, Table: "graph_nodes", Rows: nodeKeys})
	if len(tupleKeys) > 0 {
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-76", Source: "the run's interaction", Side: 1, Table: "graph_tuples", Rows: tupleKeys})
	}
	want := map[string]any{"id": id, "conversation": id, "continues": nil, "words": words, "level": "standard", "mode": "ask", "line": nil,
		"state": "queued", "stop_reason": nil, "issues": []any{}, "used": wtobWB76Used, "first_step_at": nil, "first_text_at": nil, "finished_at": nil}
	return wtobWB76Run(want, run["created_at"], nil), nil
}

// wtobWB76Stopped binds a stop's 200 to the rows its transaction changed (goingrun.Stop and endRun,
// goingrun/terminal.go:48-62,98-140 at d00d0711): the path's run, queued before the window, now
// stopped with the person's reason, no lease, a finished_at inside B's window and its budget's
// zero timings, every other column as it was; and one going_run_events row, the run's first frame,
// end, holding the state, the reason and no offer (goingrun/frames.go:75-100). It answers the judge
// of the run as the row now stands, with no plan, since the run proposed none
// (goingRunWithPlan, api/going_plan_adapter.go:91-94).
func wtobWB76Stopped(c *identifierWToBCase, b *identifierRequestEffectDelta, out *identifierWToBRules) (func(any) error, error) {
	id, _ := wtobFxParam(c.Request, "id")
	runs := b.Tables["going_runs"]
	if len(runs) != 1 || wtobFxOperation(runs[0]) != "changed" {
		return nil, fmt.Errorf("B's window changed %d going_runs rows, where the stop changes the path's run", len(runs))
	}
	before, after := wtobFxImage(runs[0], "before"), wtobFxImage(runs[0], "after")
	ended := map[string]any{"state": "stopped", "stop_reason": wtobWB76StopReason, "lease_token": nil, "lease_owner": nil, "lease_ends_at": nil,
		"budget_used": map[string]any{"calls": wtobFxNum(0), "working_ms": wtobFxNum(0), "tokens": wtobFxNum(0), "model_ms": wtobFxNum(0), "pace_ms": wtobFxNum(0), "tool_ms": wtobFxNum(0)}}
	switch {
	case wtobFxText(after["id"]) != id:
		return nil, fmt.Errorf("B stopped run %s, not the path's %s", wtobFxText(after["id"]), id)
	case wtobFxText(before["state"]) != "queued":
		return nil, fmt.Errorf("B's run was %s before the stop, where the case queued it", wtobFxShownJSON(before["state"]))
	}
	for _, column := range slices.Sorted(maps.Keys(ended)) {
		if !jsonEqualExact(after[column], ended[column]) {
			return nil, fmt.Errorf("B's stopped run holds %s %s, not %s", column, wtobFxShownJSON(after[column]), wtobFxShownJSON(ended[column]))
		}
	}
	finished, err := time.Parse(time.RFC3339Nano, wtobFxText(after["finished_at"]))
	if err != nil || !c.B.Window.contains(finished) {
		return nil, fmt.Errorf("B's stopped run's finished_at %s is outside B's window", wtobFxShownJSON(after["finished_at"]))
	}
	for _, column := range slices.Sorted(maps.Keys(after)) {
		if _, moved := ended[column]; !moved && column != "finished_at" && !jsonEqualExact(before[column], after[column]) {
			return nil, fmt.Errorf("B's stop changed the run's %s, which a stop leaves", column)
		}
	}
	frames := b.Tables["going_run_events"]
	if len(frames) != 1 || wtobFxOperation(frames[0]) != "added" {
		return nil, fmt.Errorf("B's window changed %d going_run_events rows, where the stop appends its end frame", len(frames))
	}
	frame := wtobFxImage(frames[0], "after")
	data := map[string]any{"state": "stopped", "reason": wtobWB76StopReason, "offers": []any{}}
	if wtobFxText(frame["run_id"]) != id || wtobFxText(frame["sequence"]) != "1" || wtobFxText(frame["name"]) != "end" || !jsonEqualExact(frame["data"], data) {
		return nil, fmt.Errorf("B's frame is %s, not the run's first frame, end, of the person's stop", wtobFxShownJSON(frame))
	}
	for _, table := range []string{"going_run_grants", "going_run_steps", "going_plans", "going_plan_rows"} {
		if rows := b.Tables[table]; len(rows) > 0 {
			return nil, fmt.Errorf("B's stop changed %s row %s", table, rows[0].Key)
		}
	}
	out.TakeOuts = append(out.TakeOuts,
		identifierWToBTakeOut{Entry: "WB-76", Source: "the run the person stopped", Side: 1, Table: "going_runs", Rows: []string{runs[0].Key}},
		identifierWToBTakeOut{Entry: "WB-76", Source: "the stop's end frame", Side: 1, Table: "going_run_events", Rows: []string{frames[0].Key}})
	level, mode := after["level"], after["mode"]
	if level == nil {
		level = "standard"
	}
	if mode == nil {
		mode = "ask"
	}
	want := map[string]any{"id": id, "conversation": after["conversation_id"], "continues": after["continues"], "words": after["words"], "level": level, "mode": mode,
		"line": after["line"], "state": "stopped", "stop_reason": wtobWB76StopReason, "issues": after["issues"], "used": wtobWB76Used, "first_step_at": after["first_step_at"], "first_text_at": after["first_text_at"]}
	if want["conversation"] == nil {
		want["conversation"] = id
	}
	return wtobWB76Run(want, after["created_at"], after["finished_at"]), nil
}

// wtobWB76Run holds an answer to the run want, its created_at the instant created names and its
// finished_at the instant finished names, or null where finished is nil.
func wtobWB76Run(want map[string]any, created, finished any) func(any) error {
	return func(right any) error {
		got, ok := right.(map[string]any)
		if !ok {
			return fmt.Errorf("B's answer is %s, no run", wtobFxShownJSON(right))
		}
		if !wtobSameInstant(got["created_at"], created) {
			return fmt.Errorf("B's run was created at %s, not its row's %s", wtobFxShownJSON(got["created_at"]), wtobFxShownJSON(created))
		}
		expect, err := wtobNormalJSON(want)
		if err != nil {
			return err
		}
		held := wtobWithout(got, "created_at")
		if finished != nil {
			if !wtobSameInstant(got["finished_at"], finished) {
				return fmt.Errorf("B's run finished at %s, not its row's %s", wtobFxShownJSON(got["finished_at"]), wtobFxShownJSON(finished))
			}
			held = wtobWithout(held, "finished_at")
		}
		if !jsonEqualExact(held, expect) {
			return fmt.Errorf("B's run is %s, where the entry states %s", wtobFxShownJSON(held), wtobFxShownJSON(expect))
		}
		return nil
	}
}

// ---- WB-77: the member and project-access writes W does not mount ----

// wtobWB77Members and wtobWB77Access are the writes b00a6a4670 (#9681) adds, each served at
// /api/v1 and /api/v2 (api/route_api_v2_members_{email}+put.go:10-33,
// api/route_api_v2_projects_{key}_access+put.go:9-30,
// api/route_api_v2_projects_{key}_access_persons_{email}+put.go:9-26 and +delete.go:9-27,
// api/routes_versions.go:334-347 at d00d0711).
var (
	wtobWB77Members = []identifierWToBRouteKey{
		{Method: http.MethodPut, Pattern: "/api/v1/members/{email}"}, {Method: http.MethodPut, Pattern: "/api/v2/members/{email}"},
	}
	wtobWB77Access = []identifierWToBRouteKey{
		{Method: http.MethodPut, Pattern: "/api/v1/projects/{key}/access"}, {Method: http.MethodPut, Pattern: "/api/v2/projects/{key}/access"},
		{Method: http.MethodPut, Pattern: "/api/v1/projects/{key}/access/persons/{email}"}, {Method: http.MethodPut, Pattern: "/api/v2/projects/{key}/access/persons/{email}"},
		{Method: http.MethodDelete, Pattern: "/api/v1/projects/{key}/access/persons/{email}"}, {Method: http.MethodDelete, Pattern: "/api/v2/projects/{key}/access/persons/{email}"},
	}
)

// wtobWB77Tables are the tables an access write changes; a refusal changes none of them.
var wtobWB77Tables = []string{"events", "projects", "project_access", "project_access_changes", "question_project_revisions"}

// wtobWB77AdminText refuses the members write to every caller but an administrator's own sign-in
// (requireAdmin, api/members.go:18-33 at d00d0711); the harness names no administrator
// (DISPATCH_ADMINS), so it refuses every case.
const wtobWB77AdminText = "only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members"

// wtobWB77Answer holds the member and access writes to W's router 404 (wtobAbsentW) and B to its
// answer for the request's credential and session parameter: a broker token naming another session
// 403 ACTOR_SESSION_MISMATCH, read before anything else (projectAccessWriter,
// api/project_access.go:125-137; requireAdmin, api/members.go:18-21 at d00d0711); every other
// members write 403 ADMIN_REQUIRED; every other access write, on the case's project, which the
// harness person owns (actRowOwnProject), 200 with the project's access as the write left it,
// bound to its rows, its listener call and its NATS copy (wtobWB77Changed). A refusal changes none
// of the access tables. Each answer's key row on /api/v2, and a broker token's proof and
// introspection, are taken out (wtobAbsentCaller).
func wtobWB77Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	members := wtobOnRoutes(c, wtobWB77Members)
	if !members && !wtobOnRoutes(c, wtobWB77Access) {
		return nil
	}
	if err := wtobAbsentW("WB-77", c); err != nil {
		return err
	}
	if c.Request.Credential != credPersonalPerson && c.Request.Credential != credBrokerPerson {
		return fmt.Errorf("WB-77: a %s credential's write is one the entry states no answer for", c.Request.Credential)
	}
	b := c.B.RequestEffects
	var judge func(any) error
	status := http.StatusOK
	switch {
	case wtobAbsentMismatch(c):
		status, judge = http.StatusForbidden, wtobAbsentRefusal("ACTOR_SESSION_MISMATCH", wtobSessionParamText)
	case members:
		status, judge = http.StatusForbidden, wtobAbsentRefusal("ADMIN_REQUIRED", wtobWB77AdminText)
	}
	if c.B.Status != status {
		return fmt.Errorf("WB-77: B answers %d, where the entry states %d for this request", c.B.Status, status)
	}
	if judge != nil {
		for _, table := range wtobWB77Tables {
			if rows := b.Tables[table]; len(rows) > 0 {
				return fmt.Errorf("WB-77: B's refusal changed %s row %s", table, rows[0].Key)
			}
		}
	} else {
		var err error
		if judge, err = wtobWB77Changed(c, b, out); err != nil {
			return fmt.Errorf("WB-77: %w", err)
		}
	}
	if err := wtobAbsentCaller("WB-77", c, b, out); err != nil {
		return fmt.Errorf("WB-77: %w", err)
	}
	out.Answer = append(out.Answer, wtobAbsentRule("WB-77", c, judge))
	return nil
}

func wtobWB77Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB77Changed binds an access write's 200 to what its one transaction wrote and what B did once
// it committed (writeProjectAccess, api/project_access.go:157-181; appendProjectChange,
// access/store.go:753-798 at d00d0711):
//   - one events row, project.access_changed of the path's project, notify false, its payload the
//     project, the change - visibility, person_added or person_removed - the visibility public and a
//     whole rank_revision, its actor the request's (wtobWB77Actor), its seq one past the project's;
//   - the projects row of the path's key, whose last_seq alone moves, to that seq;
//   - one project_access_changes row of the event: the person the path names, or "" for the
//     visibility write, and the project's owner and visibility;
//   - for a person's PUT, at most one project_access row added, the path's person listed by the
//     event's actor (AddPrincipal, :531-580), and for a DELETE at most one of theirs deleted
//     (RemovePrincipal, :587-627); either change folds the project's question-map revisions
//     (wtobWB77Fold);
//   - one interests read of the event's subject, for write_recipients, and one copy of the event on
//     it, its owner topic alone, since the event does not notify (outbox/publisher.go:1484-1550,
//     2186-2187).
//
// It answers the judge of the project's access as the write left it, with WB-1's known audience
// of the one event.
func wtobWB77Changed(c *identifierWToBCase, b *identifierRequestEffectDelta, out *identifierWToBRules) (func(any) error, error) {
	key, _ := wtobFxParam(c.Request, "key")
	change, principal := "visibility", ""
	if email, named := wtobFxParam(c.Request, "email"); named {
		principal, change = strings.ToLower(email), "person_added"
		if strings.EqualFold(c.Request.Method, http.MethodDelete) {
			change = "person_removed"
		}
	}
	events := b.Tables["events"]
	if len(events) != 1 || wtobFxOperation(events[0]) != "added" {
		return nil, fmt.Errorf("B's window changed %d events rows, where the write appends one", len(events))
	}
	event := wtobFxImage(events[0], "after")
	id := wtobFxText(event["id"])
	payload, _ := event["payload"].(map[string]any)
	revision, whole := wtobFxInt(payload["rank_revision"])
	switch {
	case wtobFxText(event["type"]) != "project.access_changed" || wtobFxText(event["project_key"]) != key:
		return nil, fmt.Errorf("B's event is %s of %s, not project.access_changed of %s", wtobFxShownJSON(event["type"]), wtobFxShownJSON(event["project_key"]), key)
	case event["notify"] != false:
		return nil, fmt.Errorf("B's event has notify %s, where an access change does not notify", wtobFxShownJSON(event["notify"]))
	case !whole || revision < 0 || !jsonEqualExact(wtobWithout(payload, "rank_revision"), map[string]any{"project": key, "change": change, "visibility": "public"}):
		return nil, fmt.Errorf("B's event payload is %s, not the %s change of %s with a rank revision", wtobFxShownJSON(payload), change, key)
	}
	if err := wtobWB77Actor(c, b, event["actor"]); err != nil {
		return nil, err
	}
	projects := b.Tables["projects"]
	if len(projects) != 1 || wtobFxOperation(projects[0]) != "changed" {
		return nil, fmt.Errorf("B's window changed %d projects rows, where the event moves its project's last_seq", len(projects))
	}
	before, after := wtobFxImage(projects[0], "before"), wtobFxImage(projects[0], "after")
	last, _ := wtobFxInt(before["last_seq"])
	seq, _ := wtobFxInt(event["seq"])
	if wtobFxText(after["key"]) != key || !jsonEqualExact(wtobWithout(before, "last_seq"), wtobWithout(after, "last_seq")) {
		return nil, fmt.Errorf("B changed project %s beyond its last_seq", wtobFxText(after["key"]))
	}
	if next, _ := wtobFxInt(after["last_seq"]); next != seq || seq != last+1 {
		return nil, fmt.Errorf("B's event has seq %d and its project's last_seq moved from %d to %d, where the event is the project's next", seq, last, next)
	}
	changes := b.Tables["project_access_changes"]
	record := map[string]any{"event_id": event["id"], "principal": principal, "owner": wtobFxText(after["owner"]), "visibility": "public"}
	if len(changes) != 1 || wtobFxOperation(changes[0]) != "added" || !jsonEqualExact(wtobFxImage(changes[0], "after"), record) {
		return nil, fmt.Errorf("B's project_access_changes rows are not the one record %s of the event", wtobFxShownJSON(record))
	}
	out.TakeOuts = append(out.TakeOuts,
		identifierWToBTakeOut{Entry: "WB-77", Source: "the write's access change", Side: 1, Table: "events", Rows: []string{events[0].Key}},
		identifierWToBTakeOut{Entry: "WB-77", Source: "the event's project seq", Side: 1, Table: "projects", Rows: []string{projects[0].Key}},
		identifierWToBTakeOut{Entry: "WB-77", Source: "the server's record of the change", Side: 1, Table: "project_access_changes", Rows: []string{changes[0].Key}})
	listed := b.Tables["project_access"]
	switch {
	case principal == "" && len(listed) > 0:
		return nil, fmt.Errorf("B's visibility write changed project_access row %s", listed[0].Key)
	case len(listed) > 1:
		return nil, fmt.Errorf("B's window changed %d project_access rows, where the write lists or takes off one person", len(listed))
	case len(listed) == 1:
		row := listed[0]
		want := map[string]any{"project_key": key, "principal_kind": "person", "principal": principal}
		image := wtobFxImage(row, "before")
		if change == "person_added" {
			want["added_by"] = event["actor"]
			image = wtobFxImage(row, "after")
			if wtobFxOperation(row) != "added" {
				return nil, fmt.Errorf("B's PUT %s project_access row %s, where it lists the person", wtobFxOperation(row), row.Key)
			}
		} else if wtobFxOperation(row) != "deleted" {
			return nil, fmt.Errorf("B's DELETE %s project_access row %s, where it takes the person off", wtobFxOperation(row), row.Key)
		}
		for _, column := range slices.Sorted(maps.Keys(want)) {
			if !jsonEqualExact(image[column], want[column]) {
				return nil, fmt.Errorf("B's project_access row holds %s %s, not %s", column, wtobFxShownJSON(image[column]), wtobFxShownJSON(want[column]))
			}
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-77", Source: "the path's person on the list", Side: 1, Table: "project_access", Rows: []string{row.Key}})
		folded, err := wtobWB77Fold(b.Tables["question_project_revisions"], key)
		if err != nil {
			return nil, err
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-77", Source: "the project's question-map revision", Side: 1, Table: "question_project_revisions", Rows: folded})
	}
	if err := wtobWB77Published(b, id, key, out); err != nil {
		return nil, err
	}
	owner := wtobFxText(after["owner"])
	return func(right any) error {
		got, ok := right.(map[string]any)
		if !ok {
			return fmt.Errorf("B's answer is %s, no project access", wtobFxShownJSON(right))
		}
		people, peopleOK := wtobFxStrings(got["people"])
		absent, absentOK := wtobFxStrings(got["not_signed_in"])
		switch {
		case !peopleOK || !absentOK || !slices.IsSorted(people) || !slices.IsSorted(absent):
			return fmt.Errorf("B's people %s and not_signed_in %s are not sorted lists", wtobFxShownJSON(got["people"]), wtobFxShownJSON(got["not_signed_in"]))
		case change == "person_added" && !slices.Contains(people, principal), change == "person_removed" && slices.Contains(people, principal):
			return fmt.Errorf("B's people %s after a %s of %s", wtobFxShownJSON(people), change, principal)
		case slices.ContainsFunc(absent, func(p string) bool { return !slices.Contains(people, p) }):
			return fmt.Errorf("B's not_signed_in %s names a person people does not", wtobFxShownJSON(absent))
		}
		want, err := wtobNormalJSON(map[string]any{"project": key, "owner": owner, "visibility": "public", "groups": []any{}, "slack_channels": []any{},
			"slack_channels_changed_at": nil, "write_recipients": map[string]any{"known": true, "items": []any{}, "event_ids": []any{event["id"]}}})
		if err != nil {
			return err
		}
		if held := wtobWithout(got, "people", "not_signed_in"); !jsonEqualExact(held, want) {
			return fmt.Errorf("B's project access is %s, where the entry states %s", wtobFxShownJSON(held), wtobFxShownJSON(want))
		}
		return nil
	}, nil
}

// wtobWB77Actor holds an access event's actor to the request's credential as actingPerson records
// it (api/server.go:3132-3174 at d00d0711): the harness person, proven, acting through a personal
// token - the one B's window holds, by its id, name and scopes, and the session the request's
// parameter names, where it names one - or through a broker token, whose proved session it records
// as proven, with the token's scopes, among them person.
func wtobWB77Actor(c *identifierWToBCase, b *identifierRequestEffectDelta, value any) error {
	actor, _ := value.(map[string]any)
	act, _ := actor["act"].(map[string]any)
	if len(actor) != 4 || actor["kind"] != "user" || actor["id"] != wtobFxPersonLogin || actor["proven"] != true || act == nil {
		return fmt.Errorf("B's event actor is %s, not the harness person's proven act", wtobFxShownJSON(value))
	}
	if c.Request.Credential == credPersonalPerson {
		token, held := wtobAbsentToken(b, wtobFxText(act["token_id"]))
		if !held {
			return fmt.Errorf("B's event act names token %s, no personal token of the person B's window holds", wtobFxShownJSON(act["token_id"]))
		}
		want := map[string]any{"token_id": token.ID, "token_name": token.Name, "scopes": token.Scopes}
		if session := wtobAbsentSession(c); session != "" {
			want["session"] = session
		}
		if expect, err := wtobNormalJSON(want); err != nil || !jsonEqualExact(act, expect) {
			return fmt.Errorf("B's event act is %s, not the personal token's %s", wtobFxShownJSON(act), wtobFxShownJSON(want))
		}
		return nil
	}
	scopes, ok := wtobFxStrings(act["scopes"])
	if len(act) != 3 || act["session"] != c.Request.ProvedSession || act["session_proven"] != true || !ok || !slices.Contains(scopes, "person") {
		return fmt.Errorf("B's event act is %s, not the broker token's proved session %s with its scopes", wtobFxShownJSON(act), c.Request.ProvedSession)
	}
	return nil
}

// wtobWB77Fold is the keys of question_project_bump's fold of project key's question-map revisions
// (store/migrations/20261203165018_question_map_revisions.up.sql:269-294 at d00d0711), which the
// project_access trigger runs once in the write's transaction (:548-557): one row of the project
// inserted, whose weight is 1 plus the deleted rows', and at most 16 of the project's rows deleted,
// each older by xid than the inserted one.
func wtobWB77Fold(rows []r4TableRow, key string) ([]string, error) {
	var inserted map[string]any
	var keys []string
	weight, deleted := int64(1), 0
	var xids []uint64
	for _, row := range rows {
		switch wtobFxOperation(row) {
		case "added":
			if inserted != nil {
				return nil, errors.New("B's write inserted more than one question_project_revisions row")
			}
			inserted = wtobFxImage(row, "after")
		case "deleted":
			before := wtobFxImage(row, "before")
			w, ok := wtobFxInt(before["weight"])
			xid, xok := wtobFxXid(before["xid"])
			if wtobFxText(before["project_key"]) != key || !ok || !xok {
				return nil, fmt.Errorf("B's fold deleted question_project_revisions row %s, no row of project %s", row.Key, key)
			}
			weight += w
			deleted++
			xids = append(xids, xid)
		default:
			return nil, fmt.Errorf("B's write changed question_project_revisions row %s in place", row.Key)
		}
		keys = append(keys, row.Key)
	}
	if inserted == nil || wtobFxText(inserted["project_key"]) != key {
		return nil, fmt.Errorf("B's write inserted no question_project_revisions row of project %s", key)
	}
	if deleted > 16 {
		return nil, fmt.Errorf("B's fold deleted %d question_project_revisions rows, where B deletes at most 16", deleted)
	}
	if got, _ := wtobFxInt(inserted["weight"]); got != weight {
		return nil, fmt.Errorf("B's inserted question_project_revisions row weighs %d, where the fold's is %d", got, weight)
	}
	if xid, ok := wtobFxXid(inserted["xid"]); !ok || slices.ContainsFunc(xids, func(old uint64) bool { return old >= xid }) {
		return nil, errors.New("B's fold deleted a question_project_revisions row no older than the one it inserted")
	}
	return keys, nil
}

// wtobWB77Published takes out what B did with the event once the write committed: the interests
// read of its owner subject, for write_recipients (api/write_recipients.go:216-269 at d00d0711),
// and its one copy on that subject (outbox/publisher.go:2186-2187), with the stream's one message.
func wtobWB77Published(b *identifierRequestEffectDelta, id, key string, out *identifierWToBRules) error {
	subject := "notifications.dispatch.project." + key + ".project.access_changed"
	var reads []int
	for i, call := range b.Calls["listener"] {
		if s, ok := wtobFxInterestRead(call); ok && s == subject {
			reads = append(reads, i)
		}
	}
	if len(reads) != 1 {
		return fmt.Errorf("B read the interests of %s %d times, where write_recipients reads them once", subject, len(reads))
	}
	var copies []int
	for i, call := range b.Calls["nats"] {
		if wtobFxCallEvent(call) != id {
			continue
		}
		if call["subject"] != subject {
			return fmt.Errorf("B copied the access change to %s, where it goes on its owner topic %s alone", wtobFxShownJSON(call["subject"]), subject)
		}
		if msgID, _ := wtobFxHeader(call, "Nats-Msg-Id"); !slices.Equal(msgID, []string{bus.ForwardMsgID("dispatch-"+id, subject)}) {
			return fmt.Errorf("B's copy of event %s carries a Nats-Msg-Id that is not dispatch-<id>:<subject>", id)
		}
		copies = append(copies, i)
	}
	if len(copies) != 1 {
		return fmt.Errorf("B copied the access change %d times, where the outbox publishes it once", len(copies))
	}
	out.TakeOuts = append(out.TakeOuts,
		wtobFxTakeCalls("WB-77", "the access change's recipients read", 1, "listener", reads, b, "listener_requests"),
		wtobFxTakeCalls("WB-77", "the access change's copy", 1, "nats", copies, b, "nats_stream_head"))
	return nil
}
