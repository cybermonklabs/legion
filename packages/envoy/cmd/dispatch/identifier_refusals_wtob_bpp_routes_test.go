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

// wtobAbsentMismatch reports whether B refuses the request's session parameter as another
// session's: a broker token whose trimmed parameter is not empty and is not the session it proved
// (actingPersonWithCredential, api/server.go:3095-3104 at 298a7f84). A personal token's parameter
// is its word and is never refused.
func wtobAbsentMismatch(c *identifierWToBCase) bool {
	if c.Request.Credential != credBrokerPerson {
		return false
	}
	sent, _ := wtobFxQuery(c.Request, "session")
	named := strings.TrimSpace(sent)
	return named != "" && named != c.Request.ProvedSession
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
// at 298a7f84).
var wtobWB76Routes = []identifierWToBRouteKey{
	{Method: http.MethodPost, Pattern: "/api/v2/going-runs"},
	{Method: http.MethodPut, Pattern: "/api/v2/going-runs/{id}/state"},
}

// wtobWB76Tables are the run tables W's schema lacks (store/migrations/20261222141900_going_run_tables.up.sql,
// 20261222194500_going_plans.up.sql at 298a7f84).
var wtobWB76Tables = []string{"going_runs", "going_run_grants", "going_run_events", "going_run_steps", "going_plans", "going_plan_rows"}

const (
	// wtobWB76CredentialText refuses a run to a credential that is no person's own sign-in or
	// personal token (errRunNeedsPersonCredential, api/going_grant.go:112-115 at 298a7f84).
	wtobWB76CredentialText = "start a run with your own sign-in or personal agent token"
	// wtobWB76StopReason is the reason a person's stop records (goingStoppedByPerson,
	// api/going_run_stream.go:28 at 298a7f84).
	wtobWB76StopReason = "STOPPED: its person stopped it"
)

// wtobWB76Used is a run's budget as a run that called nothing answers it: goingrun.Used leaves out
// its zero timings (goingrun/run.go:47-55 at 298a7f84).
var wtobWB76Used = map[string]any{"calls": wtobFxNum(0), "working_ms": wtobFxNum(0), "tokens": wtobFxNum(0)}

// wtobWB76Answer holds the run writes to W's router 404 (wtobAbsentW) and B to its answer for the
// request's credential and session parameter (createGoingRun, api/going_run_stream.go:161-262;
// stopMyGoingRun, :298-314 at 298a7f84): a create by a broker token 403 RUN_NEEDS_PERSON_CREDENTIAL,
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
// (goingrun.Create, goingrun/run.go:98-169 at 298a7f84): one going_runs row, queued, of the token's
// person and the body's words trimmed, its own conversation; one going_run_grants row of kind token
// naming the presented token; and the graph rows of the run's interaction - its node, kind
// interaction and visibility author, beside the person's node where the graph lacked it, and
// tuples from those nodes alone (goingrun/interaction.go:16-24, graphstore/interaction.go:114-150).
// It answers the judge of the run the answer names: the row's id, words and created_at, the
// standard level, the ask mode, no line, no issue, an empty budget and no later time.
func wtobWB76Created(c *identifierWToBCase, b *identifierRequestEffectDelta, out *identifierWToBRules) (func(any) error, error) {
	token, ok := wtobFxPresentedToken(c)
	if !ok {
		return nil, errors.New("B's window holds no row of the personal token the request presented")
	}
	person := strings.ToLower(token.Owner)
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
	if wtobFxText(grant["run_id"]) != id || wtobFxText(grant["kind"]) != "token" || wtobFxText(grant["login"]) != person || wtobFxText(grant["token_id"]) != token.ID {
		return nil, fmt.Errorf("B's grant is %s, not the run's token grant of the presented token", wtobFxShownJSON(grant))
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
// goingrun/terminal.go:48-62,98-140 at 298a7f84): the path's run, queued before the window, now
// stopped with the person's reason, no lease, a finished_at inside B's window and its budget's
// zero timings, every other column as it was; and one going_run_events row, the run's first frame,
// end, holding the state, the reason and no offer (goingrun/frames.go:75-100). It answers the judge
// of the run as the row now stands, with no plan, since the run proposed none
// (goingRunWithPlan, api/going_plan_adapter.go:93-96).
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
