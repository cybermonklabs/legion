package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// ---- WB-9d: the agreements read answers where W had no route ----

var wtobWB9dPatterns = []string{"/api/v1/me/agreements"}

// wtobWB9dEmptyPage is the one page census 21 recorded B answer the agreements read with: no agree
// mark of the caller, and a request that names neither limit nor offset (listMyAgreements,
// api/answer_agreements.go:308 at B e8e1d26b). A page with rows is a gap.
const wtobWB9dEmptyPage = `{"rows":[],"total":0,"limit":50,"offset":0}`

// wtobWB9dAnswer permits B's answers of GET and HEAD /api/v1/me/agreements where W's router
// answered 404: the empty page, or the session parameter's 403 (api/server.go:2607-2608 at B),
// with B's Vary lines, and for a broker token the request's own DPoP proof and introspection, as
// WB-9c takes them out of WB-9a's reads.
func wtobWB9dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobReadAnswersOf(c, wtobWB9dPatterns...)
	if !ok {
		return nil
	}
	var want any
	var err error
	switch b.Status {
	case http.StatusOK:
		query, parseErr := url.ParseQuery(c.Request.RawQuery)
		if parseErr != nil {
			return fmt.Errorf("WB-9d: %w", parseErr)
		}
		if query.Has("limit") || query.Has("offset") {
			return nil
		}
		want, err = decodeStrictJSON([]byte(wtobWB9dEmptyPage))
	case http.StatusForbidden:
		want, err = wtobNormalJSON(map[string]any{"code": "ACTOR_SESSION_MISMATCH", "error": wtobSessionParamText})
	default:
		return nil
	}
	if err != nil {
		return fmt.Errorf("WB-9d: %w", err)
	}
	rule := wtobRule("WB-9d")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: w.Status, RightStatus: b.Status}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if left == nil && right == nil {
			return nil, nil, true, nil
		}
		if !jsonEqualExact(right, want) {
			return nil, nil, false, fmt.Errorf("WB-9d requires B's answer to be %s", wtobFxShownJSON(want))
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-9d"})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-9d", "Vary", nil, wtobVaryLines)
	out.Answer = append(out.Answer, rule)
	if _, delta, observed := wtobFxObserved(c); observed && c.Request.Credential == credBrokerPerson {
		return wtobFxBrokerProof("WB-9d", c, delta, out)
	}
	return nil
}

func wtobWB9dObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobFxShownJSON is v as JSON text, for a rule's failure.
func wtobFxShownJSON(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(text)
}

// ---- WB-24: B's GitHub App requests carry go-github's headers and name-ordered page queries ----

// WB-24's header values on each side: the approved entry's values, never read from B's module
// graph, so another go-github release needs its own entry.
const (
	wtobWB24AgentW     = "Go-http-client/1.1"
	wtobWB24AgentB     = "go-github/v93.0.0"
	wtobWB24APIVersion = "2022-11-28"
)

// wtobWB24Answer permits, on each GitHub call of a window whose B calls carry go-github's
// User-Agent where W's carry net/http's (githubapp/rest.go:178-180 at B, githubapp/client.go:1686
// at W), the two headers B's client adds, and B's page queries written as W's members in name
// order (url.Values.Encode, githubapp/pages.go:29-50 at B; client.go:828,964 and
// delivery/github_runs.go:265,400 at W).
func wtobWB24Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	agent := func(want string) func(map[string]any) bool {
		return func(call map[string]any) bool {
			values, _ := wtobFxHeader(call, "User-Agent")
			return slices.Equal(values, []string{want})
		}
	}
	if !slices.ContainsFunc(b.Calls["github"], agent(wtobWB24AgentB)) || !slices.ContainsFunc(w.Calls["github"], agent(wtobWB24AgentW)) {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-24", "effect:github-calls[*].headers", wtobFxGitHubHeaders))
	if slices.ContainsFunc(b.Calls["github"], func(call map[string]any) bool {
		query, _ := identifierEffectBytes(call["raw_query"])
		return len(query) > 0
	}) {
		out.Paths = append(out.Paths,
			wtobFxPath("WB-24", "effect:github-calls[*].raw_query", wtobFxQueryInNameOrder(false)),
			wtobFxPath("WB-24", "effect:github-calls[*].request_uri", wtobFxQueryInNameOrder(true)))
	}
	return nil
}

func wtobWB24Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobFxGitHubHeaders permits a call's headers that differ only as WB-24 states: User-Agent W
// Go-http-client/1.1 and B go-github/v93.0.0, and X-Github-Api-Version absent on W and
// 2022-11-28 on B. B's two headers take W's values, so every other header stays compared. Headers
// that already agree pass on.
func wtobFxGitHubHeaders(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	lAgent, _ := wtobFxStrings(l["User-Agent"])
	rAgent, _ := wtobFxStrings(r["User-Agent"])
	_, lVersion := l["X-Github-Api-Version"]
	rVersion, rHas := wtobFxStrings(r["X-Github-Api-Version"])
	if _, present := r["X-Github-Api-Version"]; !present && !lVersion && slices.Equal(lAgent, rAgent) {
		return left, right, false, nil
	}
	if !slices.Equal(lAgent, []string{wtobWB24AgentW}) || !slices.Equal(rAgent, []string{wtobWB24AgentB}) || lVersion || !rHas || !slices.Equal(rVersion, []string{wtobWB24APIVersion}) {
		return nil, nil, false, fmt.Errorf("the call's User-Agent is %q on W and %q on B and its X-Github-Api-Version %q on B, where the entry permits %q, %q and %q",
			lAgent, rAgent, rVersion, wtobWB24AgentW, wtobWB24AgentB, wtobWB24APIVersion)
	}
	o := maps.Clone(r)
	o["User-Agent"] = l["User-Agent"]
	delete(o, "X-Github-Api-Version")
	return left, o, false, nil
}

// wtobFxQueryInNameOrder permits a call's query bytes (a request URI's part after its "?" where
// uri holds) whose members are W's members, each once, written in ascending order of name, where
// W's order is another: B's members are put in W's order with B's own values, so the bindings that
// follow (a runs listing's created range, a reconcile pass's window) and the raw comparison judge
// every value as before. Bytes that already agree pass on.
func wtobFxQueryInNameOrder(uri bool) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		lb, lok := identifierEffectBytes(left)
		rb, rok := identifierEffectBytes(right)
		if !lok || !rok || bytes.Equal(lb, rb) {
			return left, right, false, nil
		}
		lPath, lQuery := "", string(lb)
		rPath, rQuery := "", string(rb)
		if uri {
			var lHas, rHas bool
			lPath, lQuery, lHas = strings.Cut(string(lb), "?")
			rPath, rQuery, rHas = strings.Cut(string(rb), "?")
			if !lHas || !rHas {
				return left, right, false, nil
			}
		}
		name := func(member string) string {
			n, _, _ := strings.Cut(member, "=")
			return n
		}
		lMembers, rMembers := strings.Split(lQuery, "&"), strings.Split(rQuery, "&")
		lNames, rNames := make([]string, len(lMembers)), make([]string, len(rMembers))
		for i, m := range lMembers {
			lNames[i] = name(m)
		}
		byName := map[string]string{}
		for i, m := range rMembers {
			rNames[i] = name(m)
			byName[rNames[i]] = m
		}
		sortedNames := slices.Sorted(slices.Values(lNames))
		switch {
		case slices.Equal(lNames, rNames):
			return left, right, false, nil
		case len(byName) != len(rMembers) || len(slices.Compact(slices.Clone(sortedNames))) != len(lNames):
			return nil, nil, false, fmt.Errorf("a query names one member twice, which the entry does not permit")
		case !slices.Equal(rNames, sortedNames):
			return nil, nil, false, fmt.Errorf("B's query members %q are not W's members %q in ascending order of name", rNames, lNames)
		}
		ordered := make([]string, len(lNames))
		for i, n := range lNames {
			ordered[i] = byName[n]
		}
		text := strings.Join(ordered, "&")
		if uri {
			if lPath != rPath {
				return left, right, false, nil
			}
			text = rPath + "?" + text
		}
		if _, raw := right.(identifierRawJSONBytes); raw {
			return left, identifierRawJSONBytes(text), false, nil
		}
		return left, []byte(text), false, nil
	}
}

// ---- WB-25: B's access line counts the request's GitHub calls ----

// wtobWB25Observation takes out the github_calls attribute B's access line appends after
// roster_wait_ms (accesslog/accesslog.go:1056,1211 at B; the line ends at roster_wait_ms at W,
// :800) from each access line of every log stream whose W line, at the same place, lacks it. B's
// value must be 0, the only value census 21 recorded on a compared line.
func wtobWB25Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if len(w) != len(b) {
			continue
		}
		var lines []int
		for i := range b {
			value, bHas := b[i].Attrs["github_calls"]
			_, wHas := w[i].Attrs["github_calls"]
			if !bHas || wHas || !wtobFxLine(b[i], "INFO", identifierAccessLogMessage) || !wtobFxLine(w[i], "INFO", identifierAccessLogMessage) {
				continue
			}
			if value != "0" {
				return fmt.Errorf("log:%s line %d: B's access line counts github_calls=%v, where the entry permits only 0", stream, i, value)
			}
			lines = append(lines, i)
		}
		if len(lines) > 0 {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-25", Source: "the access line's count of the request's GitHub calls", Side: 1,
				Stream: stream, Lines: lines, Attrs: []string{"github_calls"}})
		}
	}
	return nil
}

func wtobWB25Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// ---- WB-26: architecture sources record their last successful sync ----

// wtobFxSucceededAt permits B's architecture_sources.succeeded_at beside an image of W's that
// lacks it: null, or exactly the same image's last_sync_at, which a successful sync writes in the
// statement that writes succeeded_at (architecture/importer.go:448,782 at B).
func wtobFxSucceededAt(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	v, has := r["succeeded_at"]
	if _, wHas := l["succeeded_at"]; !has || wHas {
		return left, right, false, nil
	}
	if v != nil && !jsonEqualExact(v, r["last_sync_at"]) {
		return nil, nil, false, fmt.Errorf("B's succeeded_at %v is neither null nor the image's last_sync_at %v", v, r["last_sync_at"])
	}
	o := maps.Clone(r)
	delete(o, "succeeded_at")
	return left, o, false, nil
}

// wtobFxStampsSucceededAt reports whether some image of rows (before where image is "before")
// carries succeeded_at.
func wtobFxStampsSucceededAt(rows []r4TableRow, image string) bool {
	return slices.ContainsFunc(rows, func(row r4TableRow) bool {
		values := row.Columns
		if image != "" {
			values = wtobFxImage(row, image)
		}
		_, has := values["succeeded_at"]
		return has
	})
}

func wtobWB26Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok || len(w.Tables["architecture_sources"]) == 0 {
		return nil
	}
	for _, image := range []string{"before", "after"} {
		if wtobFxStampsSucceededAt(b.Tables["architecture_sources"], image) && !wtobFxStampsSucceededAt(w.Tables["architecture_sources"], image) {
			out.Paths = append(out.Paths, wtobFxPath("WB-26", "table:architecture_sources[*]."+image, wtobFxSucceededAt))
		}
	}
	return nil
}

func wtobWB26Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if len(c.W.Tables["architecture_sources"]) > 0 && wtobFxStampsSucceededAt(c.B.Tables["architecture_sources"], "") && !wtobFxStampsSucceededAt(c.W.Tables["architecture_sources"], "") {
		out.Paths = append(out.Paths, wtobFxPath("WB-26", "table:architecture_sources[*]", wtobFxSucceededAt))
	}
	return nil
}

// ---- WB-27: projects B creates after its delivery-rank cutover store one board order ----

// wtobWB27RankOrder is the rank order B's project_rank_orders column defaults to once its startup
// agreement has made the delivery-rank cutover (api/delivery_rank_cutover.go:144 at B), where W's
// column has no default and its create stores null (api/projects.go:220-222 at W, :223 at B).
const wtobWB27RankOrder = "one_board_order"

// wtobFxRankRevisions is, by project, the revision of each delivery_rank_project_revisions row d's
// window added.
func wtobFxRankRevisions(d *identifierRequestEffectDelta) map[string]int64 {
	out := map[string]int64{}
	for _, row := range wtobFxAdded(d, "delivery_rank_project_revisions") {
		after := wtobFxImage(row, "after")
		out[wtobFxText(after["project_key"])], _ = wtobFxInt(after["revision"])
	}
	return out
}

// wtobWB27Answer permits, for each project whose project_rank_orders row the window added on both
// sides, W's null against B's one_board_order, and takes out B's delivery_rank_project_revisions
// rows, a table W's schema lacks, each the revision 1 the trigger of migration 20261212070554
// writes for such a project, with no other column. WB-17 binds the project.created's
// rank_revision 1 to that row.
func wtobWB27Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	created := map[string]bool{}
	for _, row := range wtobFxAdded(b, "project_rank_orders") {
		after := wtobFxImage(row, "after")
		if after["rank_order"] != wtobWB27RankOrder {
			continue
		}
		key := wtobFxText(after["project_key"])
		if !slices.ContainsFunc(wtobFxAdded(w, "project_rank_orders"), func(wRow r4TableRow) bool {
			wAfter := wtobFxImage(wRow, "after")
			v, has := wAfter["rank_order"]
			return wRow.Key == row.Key && wtobFxText(wAfter["project_key"]) == key && has && v == nil
		}) {
			continue
		}
		created[key] = true
		out.Paths = append(out.Paths, wtobFxPath("WB-27", "table:project_rank_orders["+row.Key+"].after.rank_order", func(left, right any) (any, any, bool, error) {
			if left != nil || right != wtobWB27RankOrder {
				return nil, nil, false, fmt.Errorf("rank_order is %v on W and %v on B, where the entry permits null and %s", left, right, wtobWB27RankOrder)
			}
			return nil, nil, true, nil
		}))
	}
	rows, present := b.Tables["delivery_rank_project_revisions"]
	if _, wHas := w.Tables["delivery_rank_project_revisions"]; !present || wHas {
		return nil
	}
	for _, row := range rows {
		after := wtobFxImage(row, "after")
		revision, _ := wtobFxInt(after["revision"])
		if wtobFxOperation(row) != "added" || len(after) != 2 || revision != 1 || !created[wtobFxText(after["project_key"])] {
			return fmt.Errorf("B's delivery_rank_project_revisions row %s is not the revision 1 of a project the window created with %s", row.Key, wtobWB27RankOrder)
		}
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-27", Source: "the revision row of a project B created with one board order", Side: 1,
		Table: "delivery_rank_project_revisions", WholeTable: true})
	return nil
}

func wtobWB27Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-29: B's listener wakes a session whose consumer did not take a held copy ----

// identifierHeldWakeLog is the call log a capture keeps the publishes its gap stored in: the
// stretch after its closing snapshot in which it waits for the wakes its window's held copies owe
// (finishInventoryEffectCapture), so no such wake lands in the compared window.
const identifierHeldWakeLog = "held-wake"

// wtobWB29Answer takes out each wake B's listener stored in a capture's gap where W's gap stored
// none: B holds a copy on a session's agent subject that the session's own consumer is left to
// take for consumerCopyHold, 9 s, and where the consumer did not take it stores the session's
// agent_message wake under legion.wake.agent.<session>.<the copy's dedupe key>
// (cmd/listener/consumer_hold.go:57,167-205 and wake.go:521-523 at B, commit 0c6ef61954, #9775);
// W acknowledges such a copy at once, with no wake. Each wake must name a copy B's window sent on
// that session's agent subject, once, with WB-15's keyed ids.
func wtobWB29Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok || len(b.Calls[identifierHeldWakeLog]) == 0 || len(w.Calls[identifierHeldWakeLog]) != 0 {
		return nil
	}
	copies := map[string]bool{}
	for _, call := range b.Calls["nats"] {
		subject, _ := call["subject"].(string)
		rest, agent := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
		if key := wtobFxText(identifierPublishEnvelope(call)["dedupe_key"]); agent && key != "" {
			copies["legion.wake.agent."+rest[strings.LastIndex(rest, ".")+1:]+"."+key] = true
		}
	}
	seen := map[string]bool{}
	calls := make([]int, 0, len(b.Calls[identifierHeldWakeLog]))
	for i, call := range b.Calls[identifierHeldWakeLog] {
		env := identifierPublishEnvelope(call)
		key := wtobFxText(env["dedupe_key"])
		report := wtobFxWakeReport(env)
		msgID, _ := wtobFxHeader(call, "Nats-Msg-Id")
		switch {
		case !wtobFxWake(call) || report["kind"] != identifierAgentWakeKind:
			return fmt.Errorf("B's gap stored a call that is no agent wake report")
		case !copies[key] || !strings.HasPrefix(key, "legion.wake.agent."+wtobFxText(report["session"])+"."):
			return fmt.Errorf("B's gap wake %s names no copy B's window sent on its session's agent subject", identifierRedactedKey(key))
		case seen[key]:
			return fmt.Errorf("B's gap stored the wake %s twice", identifierRedactedKey(key))
		case !slices.Equal(msgID, []string{key}) || env["event_id"] != identifierKeyedEventID(key) || env["source_event_id"] != env["event_id"]:
			return fmt.Errorf("B's gap wake %s does not carry its key's Nats-Msg-Id and keyed ids", identifierRedactedKey(key))
		}
		seen[key] = true
		calls = append(calls, i)
	}
	out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-29", "the wake of a copy B held for its session's consumer", 1, identifierHeldWakeLog, calls, b))
	return nil
}

func wtobWB29Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// identifierRedactedKey is key as a failure names it: a key holding a CR by its length alone.
func identifierRedactedKey(key string) string {
	if strings.ContainsRune(key, '\r') {
		return fmt.Sprintf("<a %d-byte key that holds a CR>", len(key))
	}
	return key
}
