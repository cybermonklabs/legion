package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const wtobWB51Source = "f1a4fdbcbe (#6218)"

var wtobWB51Unpinned = []string{"lf", "crlf", "first"}

var wtobWB51Envelope = regexp.MustCompile(`^[0-9a-f]{32}$`)

func wtobWB51RoleRead(call map[string]any) (role, status string, ok bool) {
	escaped, _ := call["escaped_path"].(string)
	name, found := strings.CutPrefix(escaped, "/v1/roles/")
	if call["method"] != http.MethodGet || !found || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	role, err := url.PathUnescape(name)
	query, _ := call["query"].(map[string]any)
	include, listed := wtobFxStrings(query["include"])
	if err != nil || !listed || len(query) != 1 || !slices.Equal(include, []string{"unresponsive"}) {
		return "", "", false
	}
	return role, wtobFxText(call["status"]), true
}

func wtobWB51RoleReads(side string, d *identifierRequestEffectDelta, role string) ([]int, error) {
	var out []int
	for i, call := range d.Calls["listener"] {
		read, status, ok := wtobWB51RoleRead(call)
		switch {
		case !ok:
			continue
		case read != role:
			return nil, fmt.Errorf("WB-51: %s read role %s, where the case sent its item to %s", side, read, role)
		case status != "200":
			return nil, fmt.Errorf("WB-51: %s's read of role %s answered %s, where the entry holds 200", side, role, status)
		}
		out = append(out, i)
	}
	return out, nil
}

func wtobWB51Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	k := c.Fixture.KeptReply
	w, b, ok := wtobFxObserved(c)
	if k == nil || !ok {
		return nil
	}
	wReads, err := wtobWB51RoleReads("W", w, k.Role)
	if err != nil {
		return err
	}
	bReads, err := wtobWB51RoleReads("B", b, k.Role)
	if err != nil {
		return err
	}
	switch {
	case slices.Contains(wtobWB51Unpinned, k.Step):
		if len(wReads) != 1 || len(bReads) != 2 {
			return fmt.Errorf("WB-51: on %s, before the first reply pins the kept attempt, W read role %s %d times and B %d, where the entry holds W once and B twice",
				k.Step, k.Role, len(wReads), len(bReads))
		}
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-51", "B's second read of the role of the attempt it kept ("+wtobWB51Source+")", 1, "listener", bReads[1:], b, "listener_requests"))
	case k.Step == "repeat":
		if len(wReads) != 1 || len(bReads) != 0 {
			return fmt.Errorf("WB-51: on repeat, after the first reply pinned B's kept attempt, W read role %s %d times and B %d, where the entry holds W once and B never",
				k.Role, len(wReads), len(bReads))
		}
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-51", "W's read of the role its failed attempt still names ("+wtobWB51Source+")", 0, "listener", wReads, w, "listener_requests"))
	}
	if k.Step != "first" {
		return nil
	}
	table := wtobWB51AttemptTable(*k)
	if !slices.ContainsFunc(b.Tables[table], func(row r4TableRow) bool { return wtobWB51SeedRow(*k, wtobFxImage(row, "before"), 1) }) {
		return fmt.Errorf("WB-51: B's window of the first reply holds no change of the seed's attempt row in %s", table)
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-51", "table:"+table+"[*]", wtobWB51AttemptRow(*k)))
	if k.Comment {
		return nil
	}
	return wtobWB51SessionRows(*k, w, b, out)
}

func wtobWB51Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

func wtobWB51AttemptTable(k identifierWToBKeptReply) string {
	if k.Comment {
		return "comment_deliveries"
	}
	return "message_deliveries"
}

func wtobWB51SeedRow(k identifierWToBKeptReply, image map[string]any, side int) bool {
	if image == nil || wtobFxText(image["attempt"]) != "1" {
		return false
	}
	if k.Comment {
		return image["comment_id"] == k.Items[side] && image["target"] == "role:"+k.Role
	}
	return image["message_id"] == k.Items[side]
}

func wtobWB51AttemptRow(k identifierWToBKeptReply) func(left, right any) (any, any, bool, error) {
	noSession := any(nil)
	before := []string{"state", "error", "resolve_error", "envelope_id"}
	after := []string{"resolve_error", "envelope_id", "session_id"}
	if !k.Comment {
		noSession = ""
		before, after = []string{"state", "error", "envelope_id"}, []string{"envelope_id", "session_id"}
	}
	text := "no holder for role " + k.Role
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		lb, la := l["before"], l["after"]
		rb, ra := r["before"], r["after"]
		lBefore, _ := lb.(map[string]any)
		lAfter, _ := la.(map[string]any)
		rBefore, _ := rb.(map[string]any)
		rAfter, _ := ra.(map[string]any)
		if !wtobWB51SeedRow(k, lBefore, 0) && !wtobWB51SeedRow(k, rBefore, 1) {
			return left, right, false, nil
		}
		if lBefore == nil || lAfter == nil || rBefore == nil || rAfter == nil {
			return nil, nil, false, errors.New("the seed's attempt row must change in the first reply's window on both sides")
		}
		want := func(side, image string, got map[string]any, column string, value any) error {
			if v, has := got[column]; !has || !jsonEqualExact(v, value) {
				return fmt.Errorf("%s's attempt %s %s is %s, where WB-51 predicts %s", side, image, column, wtobFxShownJSON(v), wtobFxShownJSON(value))
			}
			return nil
		}
		checks := []error{
			want("W", "before", lBefore, "state", "failed"),
			want("W", "before", lBefore, "error", text),
			want("W", "before", lBefore, "envelope_id", nil),
			want("W", "before", lBefore, "session_id", noSession),
			want("W", "after", lAfter, "state", "sent"),
			want("W", "after", lAfter, "error", nil),
			want("W", "after", lAfter, "envelope_id", nil),
			want("W", "after", lAfter, "session_id", noSession),
			want("B", "before", rBefore, "state", "queued"),
			want("B", "before", rBefore, "error", nil),
			want("B", "before", rBefore, "session_id", noSession),
			want("B", "after", rAfter, "state", "sent"),
			want("B", "after", rAfter, "session_id", k.Replier),
			want("B", "after", rAfter, "envelope_id", rBefore["envelope_id"]),
		}
		if k.Comment {
			checks = append(checks,
				want("W", "before", lBefore, "resolve_error", text),
				want("W", "after", lAfter, "resolve_error", text),
				want("B", "before", rBefore, "resolve_error", nil),
				want("B", "after", rAfter, "resolve_error", nil))
		}
		if err := errors.Join(checks...); err != nil {
			return nil, nil, false, err
		}
		if envelope, _ := rBefore["envelope_id"].(string); !wtobWB51Envelope.MatchString(envelope) {
			return nil, nil, false, fmt.Errorf("B's kept attempt holds envelope %s, not an id its publish minted", wtobFxShownJSON(rBefore["envelope_id"]))
		}
		cut := func(row map[string]any, beforeImage, afterImage map[string]any) map[string]any {
			o := maps.Clone(row)
			o["before"] = wtobWithout(beforeImage, before...)
			o["after"] = wtobWithout(afterImage, after...)
			return o
		}
		return cut(l, lBefore, lAfter), cut(r, rBefore, rAfter), false, nil
	}
}

func wtobWB51SessionRows(k identifierWToBKeptReply, w, b *identifierRequestEffectDelta, out *identifierWToBRules) error {
	var replies []map[string]any
	for _, row := range wtobFxAdded(b, "events") {
		if image := wtobFxImage(row, "after"); image["type"] == "message.answered" {
			replies = append(replies, image)
		}
	}
	if len(replies) != 1 {
		return fmt.Errorf("WB-51: B's first reply window appended %d message.answered events, where the reply appends one", len(replies))
	}
	event, made := wtobFxText(replies[0]["id"]), replies[0]["created_at"]
	at, ok := wtobFxTime(made)
	if !ok {
		return fmt.Errorf("WB-51: the reply's event %s has no time", event)
	}
	actor := map[string]any{"kind": "session", "id": k.Replier}
	sameTime := func(v any) bool { t, ok := wtobFxTime(v); return ok && t.Equal(at) }
	nodeKey := "kind=session,id=" + k.Replier
	if slices.ContainsFunc(w.Tables["graph_nodes"], func(row r4TableRow) bool { return row.Key == nodeKey }) {
		return fmt.Errorf("WB-51: W recorded the replier's session node %s, which W's answered delivery names no session to record", k.Replier)
	}
	i := slices.IndexFunc(b.Tables["graph_nodes"], func(row r4TableRow) bool { return row.Key == nodeKey })
	if i < 0 || wtobFxOperation(b.Tables["graph_nodes"][i]) != "added" {
		return fmt.Errorf("WB-51: B's first reply window adds no session node for the replier %s", k.Replier)
	}
	node := wtobFxImage(b.Tables["graph_nodes"][i], "after")
	wantNode := map[string]any{"kind": "session", "id": k.Replier, "supertag": "session", "state": "live", "visibility": "project",
		"project_key": nil, "made_by": actor, "attributes": map[string]any{}, "parties": nil}
	for column, value := range wantNode {
		if !jsonEqualExact(node[column], value) {
			return fmt.Errorf("WB-51: B's session node %s holds %s %s, where the entry predicts %s", k.Replier, column, wtobFxShownJSON(node[column]), wtobFxShownJSON(value))
		}
	}
	if wtobFxText(node["source_event"]) != event || !sameTime(node["made_at"]) || len(node) != len(wantNode)+2 {
		return fmt.Errorf("WB-51: B's session node %s is not made at the reply's event %s: %s", k.Replier, event, wtobFxShownJSON(node))
	}
	fromReplier := func(row r4TableRow) bool {
		image := wtobFxRowImage(row)
		return image["from_kind"] == "session" && image["from_id"] == k.Replier
	}
	if slices.ContainsFunc(w.Tables["graph_tuples"], fromReplier) {
		return fmt.Errorf("WB-51: W recorded a tuple of the replier's session %s", k.Replier)
	}
	var keys []string
	values := map[string]string{}
	for _, row := range b.Tables["graph_tuples"] {
		if !fromReplier(row) {
			continue
		}
		tuple := wtobFxImage(row, "after")
		if wtobFxOperation(row) != "added" || tuple["to_kind"] != "value" || tuple["asserted"] != true || !jsonEqualExact(tuple["who"], actor) ||
			wtobFxText(tuple["source_event"]) != event || !sameTime(tuple["at"]) || tuple["legacy_source_seq"] != nil {
			return fmt.Errorf("WB-51: B's tuple %s of the replier %s is not asserted by the replier at the reply's event %s: %s", row.Key, k.Replier, event, wtobFxShownJSON(tuple))
		}
		kind, _ := tuple["kind"].(string)
		value, _ := tuple["to_id"].(string)
		values[kind] = value
		keys = append(keys, row.Key)
	}
	if len(keys) != 2 || !maps.Equal(values, map[string]string{"state": "live", "visibility": "project"}) {
		return fmt.Errorf("WB-51: B recorded %d tuples of the replier %s (%v), where the entry predicts state live and visibility project", len(keys), k.Replier, values)
	}
	source := "the replier's session node B records for the answered kept attempt (" + wtobWB51Source + ")"
	out.TakeOuts = append(out.TakeOuts,
		identifierWToBTakeOut{Entry: "WB-51", Source: source, Side: 1, Table: "graph_nodes", Rows: []string{nodeKey}},
		identifierWToBTakeOut{Entry: "WB-51", Source: source, Side: 1, Table: "graph_tuples", Rows: keys})
	return nil
}

var wtobWB52Schema = wtobSchemaEntry{id: "WB-52", family: []string{"definitions", "ask_rewrites"}, migrations: []wtobWB43Migration{
	{"41c4cb205b", "20261217084804_model_aid_times.up.sql", nil,
		[]string{"ask_rewrites.first_text_at", "ask_rewrites.refined_at", "definitions.started_at", "definitions.finished_at"}},
	{"caad4bbb6d", "20261222175200_ask_rewrite_draft.up.sql", nil, []string{"ask_rewrites.draft", "ask_rewrites.heartbeat_at"}},
}}

func wtobWB52Judge(mode identifierComparisonMode, w, b wtobMigrationSet) ([]string, error) {
	return wtobSchemaJudge(wtobWB52Schema, mode, w, b)
}

var wtobWB52Columns = []string{"started_at", "finished_at"}

var wtobWB52RewriteColumns = []string{"first_text_at", "refined_at", "draft", "heartbeat_at"}

func wtobWB52Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	stamped := len(w.Tables["definitions"]) > 0 && slices.ContainsFunc(b.Tables["definitions"], wtobWB52Stamped(wtobWB52Columns))
	switch seed := c.Fixture.DefinitionSeed; {
	case seed != nil && stamped:
		out.Paths = append(out.Paths, wtobFxPath("WB-52", "table:definitions[*]", wtobWB52Row(seed.Span, "the definition seed's POST")))
	case seed == nil && stamped && wtobOnRoutes(c, wtobWB52DefineRoutes) && wtobFxSucceeded(c.W) && wtobFxSucceeded(c.B):
		out.Paths = append(out.Paths, wtobFxPath("WB-52", "table:definitions[*]", wtobWB52OwnRow(b.Window)))
	}
	if run := c.Fixture.RewriteRun; run != nil && len(w.Tables["ask_rewrites"]) > 0 && slices.ContainsFunc(b.Tables["ask_rewrites"], wtobWB52Stamped(wtobWB52RewriteColumns)) {
		out.Paths = append(out.Paths, wtobFxPath("WB-52", "table:ask_rewrites[*]", wtobWB52RewriteRow(run.Outcome, b.Window)))
	}
	return nil
}

func wtobWB52Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobWB52DefineRoutes = []identifierWToBRouteKey{{http.MethodPost, "/api/v1/definitions"}, {http.MethodPost, "/api/v2/definitions"}}

func wtobWB52OwnRow(window identifierTimeWindow) func(left, right any) (any, any, bool, error) {
	row := wtobWB52Row(window, "B's request window")
	return func(left, right any) (any, any, bool, error) {
		if r, _ := right.(map[string]any); r != nil && r["before"] != nil {
			return nil, nil, false, errors.New("B's definitions row existed before the window, which no definition the request creates does")
		}
		return row(left, right)
	}
}

func wtobWB52Stamped(columns []string) func(row r4TableRow) bool {
	return func(row r4TableRow) bool {
		for _, name := range []string{"before", "after"} {
			image := wtobFxImage(row, name)
			if slices.ContainsFunc(columns, func(column string) bool { _, has := image[column]; return has }) {
				return true
			}
		}
		return false
	}
}

func wtobWB52RewriteRow(outcome string, window identifierTimeWindow) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		if before, _ := r["before"].(map[string]any); slices.ContainsFunc(wtobWB52RewriteColumns, func(column string) bool { _, has := before[column]; return has }) {
			return nil, nil, false, errors.New("B's ask_rewrites row existed before the window, which no rewrite the case starts adds")
		}
		lImage, _ := l["after"].(map[string]any)
		rImage, _ := r["after"].(map[string]any)
		if lImage == nil || rImage == nil {
			return left, right, false, nil
		}
		for _, column := range wtobWB52RewriteColumns {
			if _, wHas := lImage[column]; wHas {
				return nil, nil, false, fmt.Errorf("W's ask_rewrites row holds %s, a column W's schema lacks", column)
			}
		}
		if err := wtobWB52RewriteTimes(rImage, outcome, window); err != nil {
			return nil, nil, false, err
		}
		o := maps.Clone(r)
		o["after"] = wtobWithout(rImage, wtobWB52RewriteColumns...)
		return left, o, false, nil
	}
}

const wtobWB52Beat = 5 * time.Second

func wtobWB52RewriteTimes(image map[string]any, outcome string, window identifierTimeWindow) error {
	if image["state"] != any(outcome) {
		return fmt.Errorf("B's ask_rewrites row is %s, where the case's stand-in scripts the run %s", wtobFxShownJSON(image["state"]), outcome)
	}
	if draft := image["draft"]; draft != nil {
		return fmt.Errorf("B's ask_rewrites draft is %s, where the run's end clears it", wtobFxShownJSON(draft))
	}
	started, ok := wtobFxTime(image["started_at"])
	if !ok {
		return fmt.Errorf("B's ask_rewrites row holds started_at %s, not a time", wtobFxShownJSON(image["started_at"]))
	}
	beat, ok := wtobFxTime(image["heartbeat_at"])
	if !ok {
		return fmt.Errorf("B's ask_rewrites row holds heartbeat_at %s, not a time", wtobFxShownJSON(image["heartbeat_at"]))
	}
	if beat.Before(started) || beat.After(window.End) {
		return fmt.Errorf("B's ask_rewrites heartbeat_at %s is outside the run's span, from its started_at %s to the request's window end %s",
			beat.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
	}
	finished, ended := wtobFxTime(image["finished_at"])
	if ended && finished.Sub(started) < wtobWB52Beat && !beat.Equal(started) {
		return fmt.Errorf("B's ask_rewrites heartbeat_at %s is not its started_at %s, where the run ended within %s of its start, before its first beat",
			beat.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano), wtobWB52Beat)
	}
	first, refined := image["first_text_at"], image["refined_at"]
	if outcome != "rewritten" {
		if first != nil || refined != nil {
			return fmt.Errorf("B's ask_rewrites row of a %s run holds first_text_at %s and refined_at %s, where that run writes neither",
				outcome, wtobFxShownJSON(first), wtobFxShownJSON(refined))
		}
		return nil
	}
	from := window.Start.Truncate(time.Microsecond)
	inside := func(column string, at time.Time) error {
		if at.Before(from) || at.After(window.End) {
			return fmt.Errorf("B's ask_rewrites %s %s is outside the request's window, %s to %s",
				column, at.Format(time.RFC3339Nano), window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
		}
		return nil
	}
	at, ok := wtobFxTime(first)
	if !ok {
		return fmt.Errorf("B's rewritten ask_rewrites row holds first_text_at %s, not a time", wtobFxShownJSON(first))
	}
	if !ended || at.Before(started) || at.After(finished) {
		return fmt.Errorf("B's ask_rewrites first_text_at %s is outside the run's span, from its started_at %s to its finished_at %s",
			at.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano), wtobFxShownJSON(image["finished_at"]))
	}
	if err := inside("first_text_at", at); err != nil {
		return err
	}
	if refined == nil {
		return nil
	}
	ref, ok := wtobFxTime(refined)
	if !ok {
		return fmt.Errorf("B's ask_rewrites row holds refined_at %s, not a time", wtobFxShownJSON(refined))
	}
	if ref.Before(at) {
		return fmt.Errorf("B's ask_rewrites refined_at %s is before its first_text_at %s", ref.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
	return inside("refined_at", ref)
}

func wtobWB52Row(span identifierTimeWindow, what string) func(left, right any) (any, any, bool, error) {
	from := span.Start.Truncate(time.Microsecond)
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		o := maps.Clone(r)
		seen := map[string]time.Time{}
		for _, name := range []string{"before", "after"} {
			lImage, _ := l[name].(map[string]any)
			rImage, _ := r[name].(map[string]any)
			if lImage == nil || rImage == nil {
				continue
			}
			times := map[string]time.Time{}
			for _, column := range wtobWB52Columns {
				if _, wHas := lImage[column]; wHas {
					return nil, nil, false, fmt.Errorf("W's definitions row holds %s, a column W's schema lacks", column)
				}
				at, ok := wtobFxTime(rImage[column])
				if !ok {
					return nil, nil, false, fmt.Errorf("B's definitions %s image holds %s %s, not a time", name, column, wtobFxShownJSON(rImage[column]))
				}
				if at.Before(from) || at.After(span.End) {
					return nil, nil, false, fmt.Errorf("B's definitions %s %s is outside %s, %s to %s",
						column, at.Format(time.RFC3339Nano), what, span.Start.Format(time.RFC3339Nano), span.End.Format(time.RFC3339Nano))
				}
				if earlier, ok := seen[column]; ok && !earlier.Equal(at) {
					return nil, nil, false, fmt.Errorf("the window changed B's definitions %s from %s to %s", column, earlier.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
				}
				seen[column], times[column] = at, at
			}
			if times["finished_at"].Before(times["started_at"]) {
				return nil, nil, false, fmt.Errorf("B's definitions finished_at %s is before its started_at %s", times["finished_at"].Format(time.RFC3339Nano), times["started_at"].Format(time.RFC3339Nano))
			}
			o[name] = wtobWithout(rImage, wtobWB52Columns...)
		}
		return left, o, false, nil
	}
}

const wtobWB53DeadEndpoint = "http://127.0.0.1:1"

const wtobWB53CallTries = 3

func wtobWB53Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	seed := c.Fixture.DefinitionSeed
	w, b, ok := wtobFxObserved(c)
	if seed == nil || !ok || len(w.Tables["definitions"]) == 0 || !slices.ContainsFunc(b.Tables["definitions"], wtobWB53Tried) {
		return nil
	}
	if seed.ModelEndpoint != wtobWB53DeadEndpoint {
		return fmt.Errorf("WB-53: the case's stacks run Define's model group at %q, where the entry predicts B's tries only for the refused endpoint %s", seed.ModelEndpoint, wtobWB53DeadEndpoint)
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-53", "table:definitions[*]", wtobWB53Row))
	return nil
}

func wtobWB53Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

func wtobWB53Tried(row r4TableRow) bool {
	for _, name := range []string{"before", "after"} {
		calls, _ := wtobFxImage(row, name)["calls"].([]any)
		if slices.ContainsFunc(calls, func(call any) bool { m, _ := call.(map[string]any); _, has := m["attempts"]; return has }) {
			return true
		}
	}
	return false
}

func wtobWB53Call(side string, call map[string]any) error {
	if call["fault"] != "provider_error" || call["served"] != "" {
		return fmt.Errorf("%s's define call has fault %s and served %s, where every try was refused", side, wtobFxShownJSON(call["fault"]), wtobFxShownJSON(call["served"]))
	}
	for _, tokens := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"} {
		if wtobFxText(call[tokens]) != "0" {
			return fmt.Errorf("%s's define call used %s %s, where no try reached the model", side, tokens, wtobFxShownJSON(call[tokens]))
		}
	}
	return nil
}

func wtobWB53Row(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	o := maps.Clone(r)
	for _, name := range []string{"before", "after"} {
		lImage, _ := l[name].(map[string]any)
		rImage, _ := r[name].(map[string]any)
		if lImage == nil || rImage == nil {
			continue
		}
		lCalls, _ := lImage["calls"].([]any)
		rCalls, _ := rImage["calls"].([]any)
		if len(lCalls) != 1 || len(rCalls) != 1 {
			return nil, nil, false, fmt.Errorf("the definitions %s images record %d calls on W and %d on B, where the entry holds one define call each", name, len(lCalls), len(rCalls))
		}
		lCall, _ := lCalls[0].(map[string]any)
		rCall, _ := rCalls[0].(map[string]any)
		if _, wHas := lCall["attempts"]; wHas {
			return nil, nil, false, fmt.Errorf("W's define call records attempts %s, where W tries a refused call once", wtobFxShownJSON(lCall["attempts"]))
		}
		if wtobFxText(rCall["attempts"]) != fmt.Sprint(wtobWB53CallTries) {
			return nil, nil, false, fmt.Errorf("B's define call records attempts %s, where B tries a refused call %d times", wtobFxShownJSON(rCall["attempts"]), wtobWB53CallTries)
		}
		if err := errors.Join(wtobWB53Call("W", lCall), wtobWB53Call("B", rCall)); err != nil {
			return nil, nil, false, err
		}
		image := maps.Clone(rImage)
		image["calls"] = []any{wtobWithout(rCall, "attempts")}
		o[name] = image
	}
	return left, o, false, nil
}
