package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The rule tests of WB-54 to WB-65, B' ccd91893's entries. No census has recorded them yet: each
// case is built from the values B' writes, as the entry states them.

func wtobV3JSONHeader() http.Header {
	return http.Header{"Content-Type": {"application/json"}}
}

// wtobV3TestWB54 holds B's Dispatch-Token-Expires on the answer to a personal token's request to
// the expires_at of B's row of that token, where W's answer has none.
func wtobV3TestWB54(t *testing.T) {
	const expires = "2027-03-17T12:00:00.123456Z"
	token := identifierWindowToken{ID: "t-1", Owner: wtobFxPersonLogin, Name: "idref-person", Scopes: []string{"person"}, ExpiresAt: "2027-03-17T12:00:00.123456+00:00"}
	build := func(cred identifierCredentialKind, w, b []string, tokens []identifierWindowToken) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}", Path: "/api/v1/issues/K-1", Credential: cred}
		header := func(values []string) http.Header {
			h := wtobV3JSONHeader()
			if values != nil {
				h[wtobWB54Header] = values
			}
			return h
		}
		bDelta := wtobFxDelta(wtobFxRWin, nil, nil, nil)
		bDelta.Tokens = tokens
		const body = `{"key":"K-1"}` + "\n"
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodGet, Pattern: sent.Pattern, Path: sent.Path, Credential: cred},
			W:       wtobFxAnswer(http.MethodGet, http.StatusOK, body, header(w), wtobFxDelta(wtobFxLWin, nil, nil, nil), sent),
			B:       wtobFxAnswer(http.MethodGet, http.StatusOK, body, header(b), bDelta, sent)}
	}
	own := []identifierWindowToken{token}
	recorded := build(credPersonalPerson, nil, []string{expires}, own)
	wtobFxExpect(t, "the token's expiry on B", true, wtobFxAnswers(compareWToB, recorded, wtobWB54Answer))
	read := token
	read.Name, read.ReadOnly = "idref-read", true
	wtobFxExpect(t, "a read token's expiry on B", true, wtobFxAnswers(compareWToB, build(credPersonalRead, nil, []string{expires}, []identifierWindowToken{read}), wtobWB54Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB54Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"the header on W":               {build(credPersonalPerson, []string{expires}, []string{expires}, own), "is on W"},
		"two lines":                     {build(credPersonalPerson, nil, []string{expires, expires}, own), "must be one line on B"},
		"another time":                  {build(credPersonalPerson, nil, []string{"2027-03-18T12:00:00.123456Z"}, own), "the expires_at of B's row"},
		"an answer to another caller":   {build(credSharedAgent, nil, []string{expires}, own), wtobWB54Header},
		"no row of the request's token": {build(credPersonalPerson, nil, []string{expires}, nil), "holds no row of the personal token"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB54Answer))
	}
}

// wtobV3TestWB55 holds B's expires_at in its agent-token answers and rows to 90 days after the
// token's created_at, or to the expiry the mint named, where W's lack it.
func wtobV3TestWB55(t *testing.T) {
	const created, expires = "2026-12-17T12:01:00.5Z", "2027-03-17T12:01:00.5Z"
	tokenJSON := func(id, expiry string) string {
		out := `{"id":"` + id + `","name":"idref-person","prefix":"dsp_ab12","scopes":["person"],"created_at":"` + created + `","last_used_at":null,"revoked_at":null`
		if expiry != "" {
			out += `,"expires_at":"` + expiry + `"`
		}
		return out + "}"
	}
	answer := func(method, pattern, body, wBody, bBody string) identifierWToBCase {
		sent := &identifierSentRequest{Method: method, Pattern: pattern, Path: pattern, Body: []byte(body), Credential: credPersonCookie}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: method, Pattern: pattern, Path: pattern, Body: []byte(body), Credential: credPersonCookie},
			W:       wtobFxAnswer(method, http.StatusOK, wBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxLWin, nil, nil, nil), sent),
			B:       wtobFxAnswer(method, http.StatusOK, bBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxRWin, nil, nil, nil), sent)}
	}
	const mints = "/api/v1/me/agent-tokens"
	mint := func(body, wBody, bBody string) identifierWToBCase {
		return answer(http.MethodPost, mints, body, wBody, bBody)
	}
	const plain, named = `{"name":"idref-person","scopes":["person"]}`, `{"name":"idref-person","scopes":["person"],"expires_at":"2027-01-01T00:00:00Z"}`
	recorded := mint(plain, tokenJSON("t-1", ""), tokenJSON("t-1", expires))
	wtobFxExpect(t, "a mint's expiry 90 days after its creation", true, wtobFxAnswers(compareWToB, recorded, wtobWB55Answer))
	wtobFxExpect(t, "a mint's named expiry", true, wtobFxAnswers(compareWToB, mint(named, tokenJSON("t-1", ""), tokenJSON("t-1", "2027-01-01T00:00:00Z")), wtobWB55Answer))
	wtobFxExpect(t, "a list's expiries", true, wtobFxAnswers(compareWToB, answer(http.MethodGet, mints, "",
		"["+tokenJSON("t-1", "")+","+tokenJSON("t-2", "")+"]", "["+tokenJSON("t-1", expires)+","+tokenJSON("t-2", expires)+"]"), wtobWB55Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB55Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"another expiry":                       {mint(plain, tokenJSON("t-1", ""), tokenJSON("t-1", "2027-03-16T12:01:00.5Z")), "90 days after created_at"},
		"a mint that does not echo its expiry": {mint(named, tokenJSON("t-1", ""), tokenJSON("t-1", expires)), "the expiry the mint's body named"},
		"the member on W":                      {mint(plain, tokenJSON("t-1", expires), tokenJSON("t-1", expires)), "W's token carries expires_at"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB55Answer))
	}

	t.Run("rows", func(t *testing.T) {
		// A rename changes the token's row and leaves its last use, which the comparator holds to
		// each side's own exchange, as it was.
		image := func(name, expiry string) map[string]any {
			row := map[string]any{"id": "t-1", "owner": wtobFxPersonLogin, "name": name, "created_at": "2026-12-17T12:01:00.5+00:00", "last_used_at": nil}
			if expiry != "" {
				row["expires_at"] = expiry
			}
			return row
		}
		stamped := func(wExpiry, bExpiry string) identifierWToBCase {
			row := func(expiry string) r4TableRow {
				return wtobFxRow("id=t-1", "changed", image("idref-person", expiry), image("renamed", expiry))
			}
			return identifierWToBCase{Mode: compareWToB,
				W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"agent_tokens": {row(wExpiry)}}, nil, nil), nil),
				B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"agent_tokens": {row(bExpiry)}}, nil, nil), nil)}
		}
		const rowExpiry = "2027-03-17T12:01:00.5+00:00"
		wtobFxExpect(t, "a stamped token's row", true, wtobFxEffects(compareWToB, stamped("", rowExpiry), wtobWB55Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, stamped("", rowExpiry), wtobWB55Answer))
		wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, stamped("", rowExpiry)))
		wtobV3ExpectNamed(t, "another expiry", "B's agent_tokens row", wtobFxEffects(compareWToB, stamped("", "2027-03-18T12:01:00.5+00:00"), wtobWB55Answer))
		wtobV3ExpectNamed(t, "the column on W", "W's agent_tokens row holds expires_at", wtobFxEffects(compareWToB, stamped(rowExpiry, rowExpiry), wtobWB55Answer))
	})
}

// wtobV3TestWB56 holds B's authentication histogram on a metrics scrape to its one label, its
// credentials, its ten buckets and WB-40's histogram shape, where W's scrape has none of it.
func wtobV3TestWB56(t *testing.T) {
	const name = "envoy_dispatch_auth_duration_seconds"
	bounds := []string{"0.0025", "0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1", "+Inf"}
	auth := func(credential string, bounds []string) map[string]any {
		counts := make([]int, len(bounds))
		for i := range counts {
			counts[i] = 3
		}
		return wtobV3Histogram(name, `credential="`+credential+`"`, bounds, counts, "0.0042", 3)
	}
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	timed := wtobV3Series(wtobV3ScrapeCommon, auth("broker_token", bounds), auth("personal_token", bounds))
	recorded := wtobV3Scrape(wtobV3ScrapeCommon, timed)
	wtobFxExpect(t, "B's time on authentication", true, wtobFxR4(compareWToB, recorded, wtobWB56Observation))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB56Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	fractional := maps.Clone(timed)
	fractional[name+`_count{credential="broker_token"}`] = "1.5"
	for label, tc := range map[string]struct {
		c    identifierWToBObservationCase
		want string
	}{
		"another credential": {wtobV3Scrape(wtobV3ScrapeCommon, wtobV3Series(wtobV3ScrapeCommon, auth("pod_token", bounds))), "a value outside the ones the entry permits"},
		"another bucket":     {wtobV3Scrape(wtobV3ScrapeCommon, wtobV3Series(wtobV3ScrapeCommon, auth("broker_token", bounds[1:]))), "has the buckets"},
		"a fractional count": {wtobV3Scrape(wtobV3ScrapeCommon, fractional), "permits only a non-negative integer"},
		"the family on W":    {wtobV3Scrape(timed, timed), "a series the entry permits on B alone"},
	} {
		wtobV3ExpectNamed(t, label, tc.want, wtobFxR4(compareWToB, tc.c, wtobWB56Observation))
	}
}

// wtobV3TestWB57 holds B's tie of a broker token's session to its person to the one session_owners
// row of the session the token proved and the token's person.
func wtobV3TestWB57(t *testing.T) {
	person := model.CanonicalLogin(wtobFxPersonLogin)
	inWindow := wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano)
	tie := func(key, session, login, at string) r4TableRow {
		return wtobFxRow(key, "added", nil, map[string]any{"session_id": session, "login": login, "first_at": at})
	}
	build := func(cred identifierCredentialKind, w []r4TableRow, b ...r4TableRow) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB,
			Request: identifierWToBRequest{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}", Path: "/api/v1/issues/K-1", Credential: cred, ProvedSession: wtobFxBrokerSession},
			W:       wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"session_owners": w}, nil, nil), nil),
			B:       wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"session_owners": b}, nil, nil), nil)}
	}
	own := tie("ctid=(0,1)", wtobFxBrokerSession, person, inWindow)
	recorded := build(credBrokerPerson, nil, own)
	wtobFxExpect(t, "the tie of the token's session", true, wtobFxEffects(compareWToB, recorded, wtobWB57Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB57Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a second row of the pair": {build(credBrokerPerson, nil, own, tie("ctid=(0,2)", wtobFxBrokerSession, person, inWindow)), "a second session_owners row"},
		"another session":          {build(credBrokerPerson, nil, tie("ctid=(0,1)", "ses-other", person, inWindow)), "which no broker token"},
		"another person":           {build(credBrokerPerson, nil, tie("ctid=(0,1)", wtobFxBrokerSession, "bob@example.test", inWindow)), "not the broker token's person"},
		"no broker token":          {build(credPersonalPerson, nil, own), "which no broker token"},
		"a personless token":       {build(credSharedAgent, nil, own), "which no broker token"},
		"another pair beside it":   {build(credBrokerPerson, nil, own, tie("ctid=(0,2)", "ses-other", person, inWindow)), "which no broker token"},
		"a row on W":               {build(credBrokerPerson, []r4TableRow{own}, own), "W's window changed session_owners row"},
		"a tie outside the window": {build(credBrokerPerson, nil, tie("ctid=(0,1)", wtobFxBrokerSession, person, wtobFxStart.Format(time.RFC3339Nano))), "outside B's window"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB57Answer))
	}
	observation := identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/refusal/broker-session",
		W:        r4Observation{Tables: map[string][]r4TableRow{"session_owners": nil}, Window: wtobFxLWin},
		B:        r4Observation{Tables: map[string][]r4TableRow{"session_owners": {own}}, Window: wtobFxRWin},
		Requests: map[string]identifierWToBRequest{"read": {Credential: credBrokerPerson, ProvedSession: wtobFxBrokerSession}}}
	wtobFxExpect(t, "an R4 window's tie", true, wtobFxR4(compareWToB, observation, wtobWB57Observation))
	unproved := observation
	unproved.Requests = map[string]identifierWToBRequest{"read": {Credential: credSharedAgent}}
	wtobV3ExpectNamed(t, "an R4 window's tie of no broker token's session", "which no broker token", wtobFxR4(compareWToB, unproved, wtobWB57Observation))
}

// wtobV3TestWB58 holds B's scheduled architecture pass's lines to their attributes, their pass_at
// and their one finished line per pass, wherever they stand in the stream.
func wtobV3TestWB58(t *testing.T) {
	const stream = "architecture-log"
	at := func(seconds int) string {
		return wtobFxStart.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano)
	}
	line := func(seconds int, msg string, attrs ...any) r4LogEntry {
		out := r4LogEntry{Attrs: map[string]any{"time": at(seconds), "level": "INFO", "msg": msg}}
		for i := 0; i+1 < len(attrs); i += 2 {
			out.Attrs[attrs[i].(string)] = attrs[i+1]
		}
		return out
	}
	failed := line(0, "dispatch architecture: sync failed", "project", "P", "repo", "o/r", "error", "boom")
	failed.Attrs["level"] = "WARN"
	pass := at(10)
	source := func(passAt string, due, requests any) r4LogEntry {
		return line(11, wtobWB58Source, "pass_at", passAt, "project", "P", "repo", "o/r", "due", due, "github_requests", requests)
	}
	finished := func(passAt string, sources any) r4LogEntry {
		return line(12, wtobWB58Finished, "pass_at", passAt, "sources", sources)
	}
	obs := func(w []r4LogEntry, b ...r4LogEntry) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/arch-failure/leased-loop",
			W: r4Observation{Logs: map[string][]r4LogEntry{stream: w}}, B: r4Observation{Logs: map[string][]r4LogEntry{stream: b}}}
	}
	wLines := []r4LogEntry{failed}
	recorded := obs(wLines, failed, source(pass, true, wtobFxNum(1)), finished(pass, wtobFxNum(1)))
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	wtobFxExpect(t, "a pass of one source", true, wtobFxR4(compareWToB, recorded, wtobWB58Observation))
	wtobFxExpect(t, "a pass of no source", true, wtobFxR4(compareWToB, obs(wLines, finished(pass, wtobFxNum(0)), failed), wtobWB58Observation))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB58Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	extra := source(pass, true, wtobFxNum(1))
	extra.Attrs["error"] = "boom"
	for name, tc := range map[string]struct {
		c    identifierWToBObservationCase
		want string
	}{
		"a count that does not match":               {obs(wLines, failed, source(pass, true, wtobFxNum(1)), finished(pass, wtobFxNum(2))), "finished naming 2 sources"},
		"two finished lines":                        {obs(wLines, failed, source(pass, true, wtobFxNum(1)), finished(pass, wtobFxNum(1)), finished(pass, wtobFxNum(1))), "holds 2 finished lines"},
		"no finished line":                          {obs(wLines, failed, source(pass, true, wtobFxNum(1))), "holds 0 finished lines"},
		"a pass_at before the process's first line": {obs(wLines, failed, source(at(-5), true, wtobFxNum(0)), finished(at(-5), wtobFxNum(1))), "before the process's first line"},
		"a pass_at after its line":                  {obs(wLines, failed, source(at(20), true, wtobFxNum(0)), finished(at(20), wtobFxNum(1))), "after the line's own time"},
		"a due that is no boolean":                  {obs(wLines, failed, source(pass, "yes", wtobFxNum(0)), finished(pass, wtobFxNum(1))), "due is"},
		"a negative request count":                  {obs(wLines, failed, source(pass, false, wtobFxNum(-1)), finished(pass, wtobFxNum(1))), "github_requests is"},
		"another attribute":                         {obs(wLines, failed, extra, finished(pass, wtobFxNum(1))), "holds the attributes"},
		"the lines on W":                            {obs([]r4LogEntry{failed, source(pass, true, wtobFxNum(1))}, failed, source(pass, true, wtobFxNum(1)), finished(pass, wtobFxNum(1))), "W's stream holds"},
		"no line of the process but the pass's":     {obs(nil, source(pass, true, wtobFxNum(1)), finished(pass, wtobFxNum(1))), "but the pass's own bounds its pass_at"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxR4(compareWToB, tc.c, wtobWB58Observation))
	}
	t.Run("loop-log-beside-WB-21", func(t *testing.T) {
		// A window's loop log holds the pass's lines beside the sweep's, as run
		// 20261223T020444Z-617d8fa00156-dbc4 recorded in r4/cause/*/cut (W 1 line, B 3), so WB-21
		// counts its sweep line with WB-58's lines out.
		read := line(1, "webhook redelivery sweep read a page", "status", "200")
		sweep := line(2, wtobFxSweepText, "status", "200", "path", "/app/hook/deliveries")
		loop := func(b ...r4LogEntry) identifierWToBObservationCase {
			return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/cause/webhook_redelivery/cut",
				W: r4Observation{Logs: map[string][]r4LogEntry{"cut-clean|loop-log": {read}}}, B: r4Observation{Logs: map[string][]r4LogEntry{"cut-clean|loop-log": b}}}
		}
		both := func(c *identifierWToBObservationCase, out *identifierWToBRules) error {
			if err := wtobWB21Observation(c, out); err != nil {
				return err
			}
			return wtobWB58Observation(c, out)
		}
		passed := loop(read, source(pass, true, wtobFxNum(1)), finished(pass, wtobFxNum(1)))
		wtobFxExpect(t, "WB-21 and WB-58 on a loop log with a pass", true, wtobFxR4(compareWToB, passed, both))
		wtobFxExpect(t, "WB-21 alone on a loop log with a pass", false, wtobFxR4(compareWToB, passed, wtobWB21Observation))
		wtobFxExpect(t, "WB-21 and WB-58 on a sweep line between the pass's lines", true,
			wtobFxR4(compareWToB, loop(read, source(pass, true, wtobFxNum(1)), sweep, finished(pass, wtobFxNum(1))), both))
		wtobV3ExpectNamed(t, "two sweep lines beside a pass", "holds 2 sweep lines",
			wtobFxR4(compareWToB, loop(read, sweep, source(pass, true, wtobFxNum(1)), sweep, finished(pass, wtobFxNum(1))), both))
	})
}

// wtobV3TestWB59 holds the record event a step or plan write B accepts appends, and its publish,
// to the write: the route's type, no owner, seq 0, quiet, B's answer record, the write's
// transaction and maker, and one publish on the record subject carrying the event's issue.
func wtobV3TestWB59(t *testing.T) {
	const run = "8c1e5f8a-1b2c-4d3e-8f40-5a6b7c8d9e0f"
	daemon := map[string]any{"kind": "session", "id": "legion-daemon:K7"}
	const record = `{"plan_document":null,"id":"` + run + `","issue":"K7-1","task":"default","step":1,"kind":"step","result":null}`
	decoded, err := decodeStrictJSON([]byte(record))
	recordObj, _ := decoded.(map[string]any)
	if err != nil || recordObj == nil {
		t.Fatalf("record %s: %v", record, err)
	}
	type fixture struct {
		typ, pattern, path string
		events, wEvents    []r4TableRow
		calls              []map[string]any
		head               int64
		xmin               string
		maker              map[string]any
		extra              map[string]map[string]map[string]string
	}
	eventRow := func(typ string, edit func(map[string]any)) r4TableRow {
		payload := maps.Clone(recordObj)
		payload["changed"] = []any{"issue", "task", "step", "kind"}
		after := map[string]any{"id": wtobFxNum(41), "type": typ, "issue_key": nil, "artifact_id": nil, "project_key": nil, "seq": wtobFxNum(0),
			"notify": false, "actor": daemon, "payload": payload}
		if edit != nil {
			edit(after)
		}
		return wtobFxRow("id="+wtobFxText(after["id"]), "added", nil, after)
	}
	publish := func(typ, subject string, edit func(map[string]any)) map[string]any {
		carried := map[string]any{"id": 41, "type": typ, "issue_key": "K7-1", "project": "K7", "seq": 0, "notify": false, "quiet": true}
		if edit != nil {
			edit(carried)
		}
		text, err := json.Marshal(carried)
		if err != nil {
			t.Fatal(err)
		}
		return wtobFxOutboxNote(9, 41, subject, subject, string(text))
	}
	stepSubject := "notifications.dispatch.record.K7.K7-1.step.recorded"
	step := func(edit func(*fixture)) identifierWToBCase {
		f := fixture{typ: "step.recorded", pattern: "/api/v2/issues/{key}/steps/{id}", path: "/api/v2/issues/K7-1/steps/" + run,
			events: []r4TableRow{eventRow("step.recorded", nil)}, calls: []map[string]any{publish("step.recorded", stepSubject, nil)}, head: 9, xmin: "900", maker: daemon}
		if edit != nil {
			edit(&f)
		}
		node := func(maker map[string]any) r4TableRow {
			return wtobFxRow("kind=step,id="+run, "added", nil, map[string]any{"kind": "step", "id": run, "made_by": maker, "attributes": map[string]any{"issue": "K7-1"}})
		}
		w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"workflow_nodes": {node(daemon)}, "events": f.wEvents}, map[string][]map[string]any{"nats": {}}, map[string]int64{"nats_stream_head": 8})
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"workflow_nodes": {node(f.maker)}, "events": f.events}, map[string][]map[string]any{"nats": f.calls}, map[string]int64{"nats_stream_head": f.head})
		b.XMins = map[string]map[string]map[string]string{"workflow_nodes": {"kind=step,id=" + run: {"after": "900"}}, "events": {"id=41": {"after": f.xmin}}}
		maps.Copy(b.XMins, f.extra)
		sent := &identifierSentRequest{Method: http.MethodPut, Pattern: f.pattern, Path: f.path, Credential: credSharedAgent}
		return identifierWToBCase{Mode: compareWToB,
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: f.pattern, Path: f.path, Credential: credSharedAgent},
			W:       wtobFxAnswer(http.MethodPut, http.StatusOK, record+"\n", wtobV3JSONHeader(), w, sent),
			B:       wtobFxAnswer(http.MethodPut, http.StatusOK, record+"\n", wtobV3JSONHeader(), b, sent)}
	}
	recorded := step(nil)
	wtobFxExpect(t, "a step write's record event", true, wtobFxEffects(compareWToB, recorded, wtobWB59Answer))
	// The outbox records the publish in a statement of its own (recordBatch, outbox/publisher.go:
	// 1058-1069 at B ccd91893), which writes the row again: a published row's xmin is that
	// statement's.
	published := func(f *fixture) {
		f.events = []r4TableRow{eventRow("step.recorded", func(e map[string]any) { e["published_at"] = "2026-12-23T06:55:01.20688+00:00" })}
		f.xmin = "950"
	}
	wtobFxExpect(t, "a published record event, its xmin the outbox's", true, wtobFxEffects(compareWToB, step(published), wtobWB59Answer))
	plan := step(func(f *fixture) {
		f.typ, f.pattern, f.path = "plan.recorded", "/api/v2/issues/{key}/plans/{id}", "/api/v2/issues/K7-1/plans/"+run
		f.events = []r4TableRow{eventRow("plan.recorded", nil)}
		f.calls = []map[string]any{publish("plan.recorded", "notifications.dispatch.record.K7.K7-1.plan.recorded", nil)}
	})
	wtobFxExpect(t, "a plan write's record event", true, wtobFxEffects(compareWToB, plan, wtobWB59Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB59Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	wtobFxExpect(t, "another route", false, wtobFxEffects(compareWToB, step(func(f *fixture) {
		f.pattern, f.path = "/api/v2/issues/{key}/design-gates", "/api/v2/issues/K7-1/design-gates"
	}), wtobWB59Answer))
	event := func(edit func(map[string]any)) func(*fixture) {
		return func(f *fixture) { f.events = []r4TableRow{eventRow("step.recorded", edit)} }
	}
	envelope := func(edit func(map[string]any)) func(*fixture) {
		return func(f *fixture) { f.calls = []map[string]any{publish("step.recorded", stepSubject, edit)} }
	}
	for name, tc := range map[string]struct {
		edit func(*fixture)
		want string
	}{
		"a second record event": {func(f *fixture) {
			f.events = append(f.events, eventRow("step.recorded", func(e map[string]any) { e["id"] = wtobFxNum(42) }))
		}, "appended 2 step.recorded events"},
		"an owner column":           {event(func(e map[string]any) { e["issue_key"] = "K7-1" }), "names issue_key"},
		"a seq":                     {event(func(e map[string]any) { e["seq"] = wtobFxNum(1) }), "holds seq"},
		"notify":                    {event(func(e map[string]any) { e["notify"] = true }), "holds notify"},
		"another payload":           {event(func(e map[string]any) { e["payload"].(map[string]any)["result"] = "passed" }), "is not B's answer record"},
		"no changed field":          {event(func(e map[string]any) { e["payload"].(map[string]any)["changed"] = []any{} }), "its payload's changed"},
		"a changed field no member": {event(func(e map[string]any) { e["payload"].(map[string]any)["changed"] = []any{"project"} }), "no member of B's record"},
		"another maker":             {func(f *fixture) { f.maker = map[string]any{"kind": "session", "id": "ses-other"} }, "is not the maker"},
		"another transaction":       {func(f *fixture) { f.xmin = "901" }, "no transaction of the write's workflow rows"},
		"a published row whose xmin is a workflow row's": {func(f *fixture) { published(f); f.xmin = "900" }, "still a workflow row's"},
		"a published row's xmin another kind of row shares": {func(f *fixture) {
			published(f)
			f.extra = map[string]map[string]map[string]string{"issues": {"key=K7-1": {"after": "950"}}}
		}, "is also the transaction of issues row key=K7-1"},
		"a published row's xmin an unpublished events row shares": {func(f *fixture) {
			published(f)
			f.events = append(f.events, eventRow("issue.updated", func(e map[string]any) { e["id"] = wtobFxNum(42) }))
			f.extra = map[string]map[string]map[string]string{"events": {"id=41": {"after": "950"}, "id=42": {"after": "950"}}}
		}, "is also the transaction of events row id=42"},
		"another subject": {func(f *fixture) {
			f.calls = []map[string]any{publish("step.recorded", "notifications.dispatch.issue.K7.K7-1.step.recorded", nil)}
		}, "where its record subject is"},
		"a loud envelope":           {envelope(func(e map[string]any) { e["quiet"] = false }), "holds quiet"},
		"an envelope with no issue": {envelope(func(e map[string]any) { delete(e, "issue_key") }), "names issue"},
		"two copies": {func(f *fixture) {
			f.calls = append(f.calls, publish("step.recorded", stepSubject, nil))
			f.head = 10
		}, "published 2 copies"},
		"the stream two past W's": {func(f *fixture) { f.head = 10 }, "stream head moved 2"},
		"the event on W":          {func(f *fixture) { f.wEvents = []r4TableRow{eventRow("step.recorded", nil)} }, "W's window appended a step.recorded event"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, step(tc.edit), wtobWB59Answer))
	}
}

// wtobV3TestWB60 holds each side's own build's announcement row, as run
// 20261223T020444Z-617d8fa00156-dbc4 at B' ccd91893 recorded it in r4/cause/*/cut: B's row its two
// lists, where W's lacks both columns, and each row its own build's tuple_kinds, W's 18 kinds and
// B's 19, attests the one B adds. Each side's answer carries its stack's build, which the
// comparator holds the row's commit to.
func wtobV3TestWB60(t *testing.T) {
	const wOwn, own, third = "6cece6d2631cdcae657df24b08c873a9acc6e08d", "ccd91893fa34555c182f7d76a900ce083359971d", "3a5572c9c4d533bb2cdce69e6510d41e1de11e61"
	const announcements = "server_build_announcements"
	wKinds := []any{"anchored_to", "authored_by", "changed_by_run", "constrained_by", "decided_by", "followed_by", "from_ask", "has_kind",
		"in_document", "mentions", "needs", "owned_by", "parent", "part_of", "prevented_by", "serves", "shaped", "triggered_by"}
	bKinds := slices.Insert(slices.Clone(wKinds), 1, any("attests"))
	emits, fields := []any{"step.recorded", "plan.recorded"}, []any{}
	columns := func(commit string, kinds []any, lists ...any) map[string]any {
		row := map[string]any{"commit": commit, "tuple_kinds": kinds}
		if len(lists) == 2 {
			row["emits"], row["emits_fields"] = lists[0], lists[1]
		}
		return row
	}
	side := func(win identifierTimeWindow, build, table string, columns map[string]any) identifierObservedAnswer {
		image := func(published any) map[string]any {
			row := map[string]any{"seq": wtobFxNum(1), "announced_at": "2026-12-17T12:00:30+00:00", "published_at": published}
			maps.Copy(row, columns)
			return row
		}
		row := wtobFxRow("seq=1", "changed", image(nil), image("2026-12-17T12:01:01+00:00"))
		a := wtobFxNeutral(wtobFxDelta(win, map[string][]r4TableRow{table: {row}}, nil, nil), nil)
		a.BuildCommit, a.BuiltCommit = build, build
		return a
	}
	wSide := func(columns map[string]any) identifierObservedAnswer {
		return side(wtobFxLWin, wOwn, announcements, columns)
	}
	bSide := func(columns map[string]any) identifierObservedAnswer {
		return side(wtobFxRWin, own, announcements, columns)
	}
	compare := func(mode identifierComparisonMode, w, b identifierObservedAnswer, builders ...wtobFxBuilder) identifierComparisonResult {
		rules, errs := wtobFxRules(identifierWToBCase{Mode: mode, W: w, B: b}, builders...)
		return wtobFxCompare(mode, w, b, rules, errs)
	}
	type nearMiss struct {
		w, b identifierObservedAnswer
		want string
	}
	w, b := wSide(columns(wOwn, wKinds)), bSide(columns(own, bKinds, emits, fields))
	wtobFxExpect(t, "each side's own announcement", true, compare(compareWToB, w, b, wtobWB60Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, compare(compareBToH, w, b, wtobWB60Answer))
	wtobFxExpect(t, "no rule", false, compare(compareWToB, w, b))
	t.Run("lists", func(t *testing.T) {
		for name, tc := range map[string]nearMiss{
			"other emits":                        {w, bSide(columns(own, bKinds, []any{"step.recorded"}, fields)), "B's own build's announcement lists emits"},
			"null emits_fields":                  {w, bSide(columns(own, bKinds, emits, nil)), "B's own build's announcement lists emits"},
			"B's own row without the lists":      {w, bSide(columns(own, bKinds)), "lacks emits and emits_fields"},
			"another build's row with the lists": {wSide(columns(third, wKinds)), bSide(columns(third, wKinds, emits, fields)), "lists what it emits"},
			"the columns on W":                   {wSide(columns(wOwn, wKinds, emits, fields)), b, "W's server_build_announcements row holds"},
		} {
			wtobV3ExpectNamed(t, name, tc.want, compare(compareWToB, tc.w, tc.b, wtobWB60Answer))
		}
	})
	t.Run("tuple-kinds", func(t *testing.T) {
		wtobFxExpect(t, "another table", false, compare(compareWToB, side(wtobFxLWin, wOwn, "server_processes", columns(wOwn, wKinds)),
			side(wtobFxRWin, own, "server_processes", columns(own, bKinds)), wtobWB60Answer))
		wtobFxExpect(t, "another build's rows", false, compare(compareWToB, wSide(columns(third, wKinds)), bSide(columns(third, bKinds)), wtobWB60Answer))
		for name, tc := range map[string]nearMiss{
			"the lists swapped":         {wSide(columns(wOwn, bKinds)), bSide(columns(own, wKinds, emits, fields)), "W's own build's announcement lists tuple_kinds"},
			"a kind fewer on B":         {w, bSide(columns(own, slices.Delete(slices.Clone(bKinds), 18, 19), emits, fields)), "B's own build's announcement lists tuple_kinds"},
			"no list on B":              {w, bSide(columns(own, nil, emits, fields)), "B's own build's announcement lists tuple_kinds"},
			"B's list in another order": {w, bSide(columns(own, append([]any{"attests"}, slices.Delete(slices.Clone(bKinds), 1, 2)...), emits, fields)), "B's own build's announcement lists tuple_kinds"},
		} {
			wtobV3ExpectNamed(t, name, tc.want, compare(compareWToB, tc.w, tc.b, wtobWB60Answer))
		}
	})
}

// wtobV3TestWB61 holds the subagent_direct member B's listener adds to a stored registration's
// answer to true, where W's answer lacks it.
func wtobV3TestWB61(t *testing.T) {
	const registered = `{"id":"i-1","session_id":"ses-a","subjects":["notifications.dispatch.issue.K-1.>"],"delivery":{"mode":"steer"}`
	build := func(pattern string, status int, wBody, bBody string) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodPost, Pattern: pattern, Path: pattern}
		return identifierWToBCase{Mode: compareWToB, Answer: "register:ses-a",
			Request: identifierWToBRequest{Method: http.MethodPost, Pattern: pattern, Path: pattern},
			W:       wtobFxAnswer(http.MethodPost, status, wBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxLWin, nil, nil, nil), sent),
			B:       wtobFxAnswer(http.MethodPost, status, bBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxRWin, nil, nil, nil), sent)}
	}
	recorded := build(wtobWB61Pattern, http.StatusOK, registered+"}", registered+`,"subagent_direct":true}`)
	wtobFxExpect(t, "a stored registration", true, wtobFxAnswers(compareWToB, recorded, wtobWB61Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB61Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	wtobFxExpect(t, "another route", false, wtobFxAnswers(compareWToB, build("/v1/interests/unsubscribe", http.StatusOK, registered+"}", registered+`,"subagent_direct":true}`), wtobWB61Answer))
	refusal := `{"error":"bad registration"`
	wtobFxExpect(t, "a refused registration", false, wtobFxAnswers(compareWToB, build(wtobWB61Pattern, http.StatusBadRequest, refusal+"}", refusal+`,"subagent_direct":true}`), wtobWB61Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"false":           {build(wtobWB61Pattern, http.StatusOK, registered+"}", registered+`,"subagent_direct":false}`), "where B' answers true"},
		"absent on B":     {build(wtobWB61Pattern, http.StatusOK, registered+"}", registered+"}"), "lacks subagent_direct"},
		"the member on W": {build(wtobWB61Pattern, http.StatusOK, registered+`,"subagent_direct":true}`, registered+`,"subagent_direct":true}`), "W's registration answer carries subagent_direct"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB61Answer))
	}
}

// wtobV3TestWB62 holds B's status_session and published_status_session to their partners, where
// the request names no status_session and W's record and row lack both.
func wtobV3TestWB62(t *testing.T) {
	const pattern, path = "/api/v2/projects/{key}/controller", "/api/v2/projects/P7/controller"
	const written = `"written_at":"2026-12-17T12:01:01Z","revision":1}`
	answer := func(body, wBody, bBody string) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodPut, Pattern: pattern, Path: path, Body: []byte(body), Credential: credSharedAgent}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: pattern, Path: path, Body: []byte(body), Credential: credSharedAgent},
			W:       wtobFxAnswer(http.MethodPut, http.StatusOK, wBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxLWin, nil, nil, nil), sent),
			B:       wtobFxAnswer(http.MethodPut, http.StatusOK, bBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxRWin, nil, nil, nil), sent)}
	}
	const body = `{"session":"ses-a","revision":1}`
	recorded := answer(body, `{"session":"ses-a",`+written, `{"session":"ses-a","status_session":"ses-a",`+written)
	wtobFxExpect(t, "B's record", true, wtobFxAnswers(compareWToB, recorded, wtobWB62Answer))
	wtobFxExpect(t, "B's record of no controller", true, wtobFxAnswers(compareWToB, answer(`{"session":null}`, `{"session":null,`+written, `{"session":null,"status_session":null,`+written), wtobWB62Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB62Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	wtobFxExpect(t, "a body naming status_session", false, wtobFxAnswers(compareWToB,
		answer(`{"session":"ses-a","status_session":"ses-a"}`, `{"session":"ses-a",`+written, `{"session":"ses-a","status_session":"ses-a",`+written), wtobWB62Answer))
	wtobV3ExpectNamed(t, "another status_session", "holds status_session", wtobFxAnswers(compareWToB,
		answer(body, `{"session":"ses-a",`+written, `{"session":"ses-a","status_session":"ses-b",`+written), wtobWB62Answer))
	wtobV3ExpectNamed(t, "the member on W", "W's controller answer holds status_session", wtobFxAnswers(compareWToB,
		answer(body, `{"session":"ses-a","status_session":"ses-a",`+written, `{"session":"ses-a","status_session":"ses-a",`+written), wtobWB62Answer))

	t.Run("rows", func(t *testing.T) {
		row := func(session, published, status, publishedStatus any, b bool) map[string]any {
			out := map[string]any{"project_key": "P7", "session": session, "written_at": nil, "publication_revision": nil, "published_session": published}
			if b {
				out["status_session"], out["published_status_session"] = status, publishedStatus
			}
			return out
		}
		build := func(bBefore, bAfter map[string]any) identifierWToBCase {
			return identifierWToBCase{Mode: compareWToB, Request: identifierWToBRequest{Method: http.MethodPut, Pattern: pattern, Path: path, Body: []byte(body)},
				W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"project_controllers": {wtobFxRow("project_key=P7", "changed",
					row(nil, nil, nil, nil, false), row("ses-a", "ses-a", nil, nil, false))}}, nil, nil), nil),
				B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"project_controllers": {wtobFxRow("project_key=P7", "changed", bBefore, bAfter)}}, nil, nil), nil)}
		}
		written := build(row(nil, nil, nil, nil, true), row("ses-a", "ses-a", "ses-a", "ses-a", true))
		wtobFxExpect(t, "B's written row", true, wtobFxEffects(compareWToB, written, wtobWB62Answer))
		wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, written, wtobWB62Answer))
		wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, written))
		wtobV3ExpectNamed(t, "a written row with no status_session", "after image holds status_session", wtobFxEffects(compareWToB,
			build(row(nil, nil, nil, nil, true), row("ses-a", "ses-a", nil, "ses-a", true)), wtobWB62Answer))
		wtobV3ExpectNamed(t, "another published_status_session", "holds published_status_session", wtobFxEffects(compareWToB,
			build(row(nil, nil, nil, nil, true), row("ses-a", "ses-a", "ses-a", "ses-b", true)), wtobWB62Answer))
	})
}

// wtobV3TestWB63 holds B's artifact_version_forms rows to the version each is written or deleted
// with, where W's schema lacks the table.
func wtobV3TestWB63(t *testing.T) {
	version := func(op, id string) r4TableRow {
		image := map[string]any{"id": id, "artifact_id": "d-1", "number": wtobFxNum(1), "markdown": "# D\n"}
		if op == "deleted" {
			return wtobFxRow("id="+id, op, image, nil)
		}
		return wtobFxRow("id="+id, op, nil, image)
	}
	form := func(op, id string, edit func(map[string]any)) r4TableRow {
		image := map[string]any{"version_id": id, "text_form": nil, "delta_base": nil, "delta": nil, "text_sha256": nil, "text_length": nil, "schema_version": wtobFxNum(1)}
		if edit != nil {
			edit(image)
		}
		switch op {
		case "deleted":
			return wtobFxRow("version_id="+id, op, image, nil)
		case "changed":
			return wtobFxRow("version_id="+id, op, image, image)
		}
		return wtobFxRow("version_id="+id, op, nil, image)
	}
	build := func(versions []r4TableRow, wForms []r4TableRow, forms ...r4TableRow) identifierWToBCase {
		w := map[string][]r4TableRow{"artifact_versions": versions}
		if wForms != nil {
			w["artifact_version_forms"] = wForms
		}
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, w, nil, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"artifact_versions": versions, "artifact_version_forms": forms}, nil, nil), nil)}
	}
	added := []r4TableRow{version("added", "v-1")}
	recorded := build(added, nil, form("added", "v-1", nil))
	wtobFxExpect(t, "an added version's form", true, wtobFxEffects(compareWToB, recorded, wtobWB63Answer))
	wtobFxExpect(t, "a deleted version's form", true, wtobFxEffects(compareWToB, build([]r4TableRow{version("deleted", "v-1")}, nil, form("deleted", "v-1", nil)), wtobWB63Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB63Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	wtobFxExpect(t, "WB-18's rule alone", false, wtobFxEffects(compareWToB, recorded, wtobWB18Answer))
	wtobFxExpect(t, "the table on W", false, wtobFxEffects(compareWToB, build(added, []r4TableRow{}, form("added", "v-1", nil)), wtobWB63Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a form of no added version":         {build(added, nil, form("added", "v-2", nil)), "hold no version"},
		"a delta row":                        {build(added, nil, form("added", "v-1", func(i map[string]any) { i["text_form"] = wtobFxNum(2) })), "holds text_form"},
		"no schema_version":                  {build(added, nil, form("added", "v-1", func(i map[string]any) { i["schema_version"] = nil })), "holds schema_version"},
		"a deleted form whose version stays": {build(added, nil, form("deleted", "v-1", nil)), "a form row was deleted where"},
		"a changed form":                     {build(added, nil, form("changed", "v-1", nil)), "a form row was changed"},
		"another column":                     {build(added, nil, form("added", "v-1", func(i map[string]any) { i["renderer"] = "x" })), "not the table's"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB63Answer))
	}
}

// wtobV3TestWB64 holds B's two counters on a metrics scrape: taken out at the declaration's 0
// where W's scrape has no sample of them, compared where W counted too.
func wtobV3TestWB64(t *testing.T) {
	const replacements, repairs = "envoy_dispatch_document_replacements_unguarded_total", "envoy_dispatch_document_repairs_total"
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	declared := wtobV3Series(wtobV3ScrapeCommon, map[string]any{replacements: "0", repairs: "0"})
	recorded := wtobV3Scrape(wtobV3ScrapeCommon, declared)
	wtobFxExpect(t, "B's two declared counters", true, wtobFxR4(compareWToB, recorded, wtobWB64Observation))
	wtobFxExpect(t, "a count on both", true, wtobFxR4(compareWToB, wtobV3Scrape(wtobV3Series(wtobV3ScrapeCommon, map[string]any{replacements: "1"}),
		wtobV3Series(wtobV3ScrapeCommon, map[string]any{replacements: "1", repairs: "0"})), wtobWB64Observation))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB64Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	wtobFxExpect(t, "another count on W", false, wtobFxR4(compareWToB, wtobV3Scrape(wtobV3Series(wtobV3ScrapeCommon, map[string]any{replacements: "0"}),
		wtobV3Series(wtobV3ScrapeCommon, map[string]any{replacements: "1", repairs: "0"})), wtobWB64Observation))
	wtobFxExpect(t, "a label", false, wtobFxR4(compareWToB, wtobV3Scrape(wtobV3ScrapeCommon,
		wtobV3Series(declared, map[string]any{repairs + `{kind="proof"}`: "0"})), wtobWB64Observation))
	wtobV3ExpectNamed(t, "a count where W has none", "not the declaration's 0", wtobFxR4(compareWToB,
		wtobV3Scrape(wtobV3ScrapeCommon, wtobV3Series(wtobV3ScrapeCommon, map[string]any{replacements: "0", repairs: "2"})), wtobWB64Observation))
}

// wtobV3TestWB65 holds B's record of the person, with the closing session in act, at each place a
// person-scoped session's close of another session's ask writes its actor, where W records the
// session.
func wtobV3TestWB65(t *testing.T) {
	const ask = "a3c1e5f8-1b2c-4d3e-8f40-5a6b7c8d9e0f"
	person := model.CanonicalLogin(wtobFxPersonLogin)
	session := map[string]any{"kind": "session", "id": "ses-a"}
	closer := func(id, actSession string) map[string]any {
		return map[string]any{"kind": "user", "id": id, "proven": true, "act": map[string]any{"session": actSession, "token_id": "t-1", "token_name": "idref-person", "scopes": []any{"person"}}}
	}
	askJSON := func(author, actor map[string]any) string {
		raw, err := json.Marshal(map[string]any{"id": ask, "state": "resolved", "author": author,
			"resolution": map[string]any{"kind": "resolved", "reason": "done", "actor": actor, "at": "2026-12-17T12:01:01Z"}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	other := map[string]any{"kind": "session", "id": "ses-b"}
	const resolve = "/api/v1/asks/{id}/resolve"
	build := func(cred identifierCredentialKind, pattern, body string, author, wActor, bActor map[string]any) identifierWToBCase {
		path := "/api/v1/asks/" + ask + "/resolve"
		sent := &identifierSentRequest{Method: http.MethodPost, Pattern: pattern, Path: path, Body: []byte(body), Credential: cred}
		method := http.MethodPost
		if pattern != resolve {
			method, path = http.MethodPut, "/api/v2/asks/"+ask+"/state"
			sent.Method, sent.Path = method, path
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: method, Pattern: pattern, Path: path, Body: []byte(body), Credential: cred},
			W:       wtobFxAnswer(method, http.StatusOK, askJSON(author, wActor), wtobV3JSONHeader(), wtobFxDelta(wtobFxLWin, nil, nil, nil), sent),
			B:       wtobFxAnswer(method, http.StatusOK, askJSON(author, bActor), wtobV3JSONHeader(), wtobFxDelta(wtobFxRWin, nil, nil, nil), sent)}
	}
	const body = `{"kind":"resolved","reason":"done","actor":{"kind":"session","id":"ses-a"}}`
	recorded := build(credPersonalPerson, resolve, body, other, session, closer(person, "ses-a"))
	wtobFxExpect(t, "a resolve of another session's ask", true, wtobFxAnswers(compareWToB, recorded, wtobWB65Answer))
	wtobFxExpect(t, "a state write of another session's ask", true, wtobFxAnswers(compareWToB,
		build(credBrokerPerson, "/api/v2/asks/{id}/state", `{"state":"retracted","reason":"done"}`, other, session, closer(person, "ses-a")), wtobWB65Answer))
	wtobFxExpect(t, "control: the session's own ask, recorded as the session on both", true, wtobFxAnswers(compareWToB,
		build(credPersonalPerson, resolve, body, session, session, session), wtobWB65Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB65Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	wtobFxExpect(t, "a credential without the person scope", false, wtobFxAnswers(compareWToB,
		build(credSharedAgent, resolve, body, other, session, closer(person, "ses-a")), wtobWB65Answer))
	wtobFxExpect(t, "a state write WB-65 does not name", false, wtobFxAnswers(compareWToB,
		build(credPersonalPerson, "/api/v2/asks/{id}/state", `{"state":"declined","reason":"done"}`, other, session, closer(person, "ses-a")), wtobWB65Answer))
	loneCR := map[string]any{"kind": "session", "id": "ses-a\r"}
	wtobFxExpect(t, "a session W records with its lone CR, which B's act holds trimmed", true, wtobFxAnswers(compareWToB,
		build(credPersonalPerson, resolve, body, other, loneCR, closer(person, "ses-a")), wtobWB65Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"another person":                {build(credPersonalPerson, resolve, body, other, session, closer("bob@example.test", "ses-a")), "is not the person"},
		"another session in the act":    {build(credPersonalPerson, resolve, body, other, session, closer(person, "ses-b")), "act names session"},
		"an act that keeps the lone CR": {build(credPersonalPerson, resolve, body, other, loneCR, closer(person, "ses-a\r")), "act names session"},
		"the session's own ask":         {build(credPersonalPerson, resolve, body, session, session, closer(person, "ses-a")), "own ask"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB65Answer))
	}

	t.Run("rows", func(t *testing.T) {
		rows := func(bActor map[string]any) identifierWToBCase {
			askRow := func(actor map[string]any) r4TableRow {
				return wtobFxRow("id="+ask, "changed", map[string]any{"id": ask, "author": other, "resolution": nil},
					map[string]any{"id": ask, "author": other, "resolution": map[string]any{"kind": "resolved", "actor": actor}})
			}
			tuple := func(actor map[string]any) r4TableRow {
				return wtobFxRow("seq=7", "added", nil, map[string]any{"seq": wtobFxNum(7), "kind": "resolution", "who": actor})
			}
			c := build(credPersonalPerson, resolve, body, other, session, session)
			c.W.RequestEffects = wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"asks": {askRow(session)}, "graph_tuples": {tuple(session)}}, nil, nil)
			c.B.RequestEffects = wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"asks": {askRow(bActor)}, "graph_tuples": {tuple(bActor)}}, nil, nil)
			return c
		}
		wtobFxExpect(t, "the close's ask row and tuple", true, wtobFxEffects(compareWToB, rows(closer(person, "ses-a")), wtobWB65Answer))
		wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, rows(closer(person, "ses-a")), wtobWB65Answer))
		wtobV3ExpectNamed(t, "another person in the rows", "is not the person", wtobFxEffects(compareWToB, rows(closer("bob@example.test", "ses-a")), wtobWB65Answer))
	})

	t.Run("stored-answer", func(t *testing.T) {
		keyed := func(bActor map[string]any) identifierWToBCase {
			c := build(credPersonalPerson, resolve, body, other, session, bActor)
			c.Request.IdempotencyKey = "k-1"
			row := func(text string) r4TableRow {
				return wtobFxRow("login=ada@example.test,idempotency_key=k-1", "added", nil, map[string]any{"idempotency_key": "k-1", "response": identifierEffectPayload([]byte(text))})
			}
			c.W.RequestEffects = wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"request_keys": {row(askJSON(other, session))}}, nil, nil)
			c.B.RequestEffects = wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"request_keys": {row(askJSON(other, bActor))}}, nil, nil)
			return c
		}
		wtobFxExpect(t, "the close's answer stored under its fresh key", true, wtobFxEffects(compareWToB, keyed(closer(person, "ses-a")), wtobWB65Answer))
		wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, keyed(closer(person, "ses-a")), wtobWB65Answer))
		wtobV3ExpectNamed(t, "another person in the stored answer", "is not the person", wtobFxEffects(compareWToB, keyed(closer("bob@example.test", "ses-a")), wtobWB65Answer))
	})

	t.Run("refusal", func(t *testing.T) {
		// B's actingPerson refuses a broker token whose session parameter names another session;
		// W closes the ask as the session the token proved.
		mismatch := `{"code":"ACTOR_SESSION_MISMATCH","error":"` + wtobWB30BSessionMismatchText + `"}` + "\n"
		proven := map[string]any{"kind": "session", "id": wtobFxBrokerSession}
		varied := func(vary []string) http.Header {
			h := wtobV3JSONHeader()
			h["Vary"] = vary
			return h
		}
		key := func(status int64, text string) r4TableRow {
			return wtobFxRow("login=ada@example.test,idempotency_key=k-1", "added", nil,
				map[string]any{"idempotency_key": "k-1", "status": wtobFxNum(status), "response": identifierEffectPayload([]byte(text))})
		}
		refusal := func(query, bBody string, bKeys []r4TableRow, wActor map[string]any) identifierWToBCase {
			path := "/api/v1/asks/" + ask + "/resolve"
			sent := &identifierSentRequest{Method: http.MethodPost, Pattern: resolve, Path: path, RawQuery: query, Body: []byte(body), Credential: credBrokerPerson, IdempotencyKey: "k-1"}
			closed := wtobFxRow("id=41", "added", nil, map[string]any{"id": wtobFxNum(41), "type": "ask.resolved", "issue_key": "P7-1", "actor": wActor, "notify": false})
			wBody := askJSON(other, wActor)
			if bKeys == nil {
				bKeys = []r4TableRow{key(403, bBody)}
			}
			w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"events": {closed}, "request_keys": {key(200, wBody)}},
				map[string][]map[string]any{"nats": {{"subject": "notifications.dispatch.issue.P7-1.ask.resolved"}}}, map[string]int64{"nats_stream_head": 9})
			b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"events": {}, "request_keys": bKeys}, map[string][]map[string]any{"nats": {}}, map[string]int64{"nats_stream_head": 8})
			return identifierWToBCase{Mode: compareWToB, Answer: "answer",
				Request: identifierWToBRequest{Method: http.MethodPost, Pattern: resolve, Path: path, RawQuery: query, Body: []byte(body), Credential: credBrokerPerson,
					ProvedSession: wtobFxBrokerSession, IdempotencyKey: "k-1"},
				W: wtobFxAnswer(http.MethodPost, http.StatusOK, wBody, varied(wtobVaryLines), w, sent),
				B: wtobFxAnswer(http.MethodPost, http.StatusForbidden, bBody, varied(wtobVaryMerged), b, sent)}
		}
		const another = "session=ACTOKLEFTA%0D%0AACTOKRIGHTB"
		recorded := refusal(another, mismatch, nil, proven)
		wtobFxExpect(t, "B's refusal beside W's close", true, wtobFxAnswers(compareWToB, recorded, wtobWB65Answer))
		wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB65Answer))
		wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
		wtobFxExpect(t, "a parameter naming the token's own session", false, wtobFxAnswers(compareWToB, refusal("session="+wtobFxBrokerSession, mismatch, nil, proven), wtobWB65Answer))
		for name, tc := range map[string]struct {
			c    identifierWToBCase
			want string
		}{
			"another refusal text":         {refusal(another, `{"code":"ACTOR_SESSION_MISMATCH","error":"x"}`+"\n", nil, proven), "B's refusal is"},
			"W's close by another session": {refusal(another, mismatch, nil, other), "not the session the token proved"},
			"a second key row on B":        {refusal(another, mismatch, []r4TableRow{key(403, mismatch), key(403, mismatch)}, proven), "B's refusal changed request_keys row"},
			"a key row of another answer":  {refusal(another, mismatch, []r4TableRow{key(403, `{"code":"X"}`)}, proven), "does not hold the 403 B sent"},
		} {
			wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB65Answer))
		}
	})

	t.Run("event", func(t *testing.T) {
		const owner, asker = "notifications.dispatch.issue.P7.P7-1.ask.resolved", "notifications.agent.ses-b"
		created := wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano)
		type sides struct {
			bActor, copyActor map[string]any
			bNotify           bool
			bDests            []any
			wSource, bSource  any
			copies            int
			wIssue, bIssue    []r4TableRow
		}
		eventOf := func(actor map[string]any, notify bool, dests []any) map[string]any {
			return map[string]any{"id": wtobFxNum(41), "type": "ask.resolved", "issue_key": "P7-1", "actor": actor, "notify": notify, "created_at": created,
				"payload": map[string]any{"id": ask, "resolution": map[string]any{"kind": "resolved", "actor": actor}}, "published_destinations": dests}
		}
		note := func(seq int64, subject string, actor map[string]any, source any, notify bool) map[string]any {
			text, err := json.Marshal(map[string]any{"id": 41, "type": "ask.resolved", "issue_key": "P7-1", "project": "P7", "actor": actor, "notify": notify,
				"payload": map[string]any{"id": ask, "resolution": map[string]any{"kind": "resolved", "actor": actor}}, "quiet": false})
			if err != nil {
				t.Fatal(err)
			}
			envelope := wtobFxOutbox(41, subject, string(text))
			if source != nil {
				envelope["source_session"] = source
			}
			return wtobFxNote(seq, subject, envelope, wtobFxHeaders("Nats-Msg-Id", bus.ForwardMsgID("dispatch-41", subject), "Nats-Expected-Stream", wtobFxNotificationStream))
		}
		issued := func(at string) r4TableRow {
			return wtobFxRow("issue_key=P7-1,session_id=ses-a", "added", nil, map[string]any{"issue_key": "P7-1", "session_id": "ses-a", "first_at": at})
		}
		effects := func(edit func(*sides)) identifierWToBCase {
			s := sides{bActor: closer(person, "ses-a"), bNotify: true, bDests: []any{owner, asker}, wSource: "ses-a", copies: 1, wIssue: []r4TableRow{issued(created)}}
			if edit != nil {
				edit(&s)
			}
			if s.copyActor == nil {
				s.copyActor = s.bActor
			}
			bCalls := []map[string]any{note(9, owner, s.bActor, s.bSource, s.bNotify)}
			for i := range s.copies {
				bCalls = append(bCalls, note(10+int64(i), asker, s.copyActor, s.bSource, s.bNotify))
			}
			c := build(credPersonalPerson, resolve, body, other, session, session)
			c.W.RequestEffects = wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"events": {wtobFxRow("id=41", "added", nil, eventOf(session, false, []any{owner}))}, "issue_sessions": s.wIssue},
				map[string][]map[string]any{"nats": {note(9, owner, session, s.wSource, false)}}, map[string]int64{"nats_stream_head": 9})
			c.B.RequestEffects = wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"events": {wtobFxRow("id=41", "added", nil, eventOf(s.bActor, s.bNotify, s.bDests))}, "issue_sessions": s.bIssue},
				map[string][]map[string]any{"nats": bCalls}, map[string]int64{"nats_stream_head": 9 + int64(s.copies)})
			return c
		}
		wtobFxExpect(t, "the person's notifying event", true, wtobFxEffects(compareWToB, effects(nil), wtobWB65Answer))
		wtobFxExpect(t, "an issue whose session row stands already", true, wtobFxEffects(compareWToB, effects(func(s *sides) { s.wIssue = nil }), wtobWB65Answer))
		wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, effects(nil), wtobWB65Answer))
		wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, effects(nil)))
		for name, tc := range map[string]struct {
			edit func(*sides)
			want string
		}{
			"a quiet event on B":                    {func(s *sides) { s.bNotify = false }, "holds notify"},
			"a copy that is not the owner's":        {func(s *sides) { s.copyActor = closer(person, "ses-b") }, "is not its owner publish's"},
			"a subject with no copy":                {func(s *sides) { s.copies = 0 }, "holds no copy of it there"},
			"source_session on B":                   {func(s *sides) { s.bSource = "ses-a" }, "B's to carry none"},
			"another source_session on W":           {func(s *sides) { s.wSource = "ses-b" }, "B's to carry none"},
			"a second issue_sessions row":           {func(s *sides) { s.wIssue = append(s.wIssue, issued(created)) }, "at most the one issue_sessions row"},
			"an issue_sessions row at another time": {func(s *sides) { s.wIssue = []r4TableRow{issued(wtobFxStart.Format(time.RFC3339Nano))} }, "at most the one issue_sessions row"},
			"an issue_sessions row on B":            {func(s *sides) { s.bIssue = []r4TableRow{issued(created)} }, "B's window changed 1 issue_sessions rows"},
		} {
			wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, effects(tc.edit), wtobWB65Answer))
		}

		// Both sides' event reaches the asker's agent subject through the ask's follower route,
		// which reads no notify (addFollowerRoutes, outbox/publisher.go:1496-1524 at B ccd91893), and
		// B's reaches its issue's project-keyed subject too, the copy WB-10a takes out.
		const keyOnly = "notifications.dispatch.issue.P7-1.ask.resolved"
		bActor := closer(person, "ses-a")
		beside := build(credPersonalPerson, resolve, body, other, session, session)
		beside.W.RequestEffects = wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"events": {wtobFxRow("id=41", "added", nil, eventOf(session, false, []any{keyOnly, asker}))}, "issue_sessions": {issued(created)}},
			map[string][]map[string]any{"nats": {note(9, keyOnly, session, "ses-a", false), note(10, asker, session, "ses-a", false)}}, map[string]int64{"nats_stream_head": 10})
		beside.B.RequestEffects = wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"events": {wtobFxRow("id=41", "added", nil, eventOf(bActor, true, []any{keyOnly, owner, asker}))}, "issue_sessions": nil},
			map[string][]map[string]any{"nats": {note(9, keyOnly, bActor, nil, true), note(10, asker, bActor, nil, true), note(11, owner, bActor, nil, true)}}, map[string]int64{"nats_stream_head": 11})
		beside.B.RequestEffects.Projects = map[string]string{"P7-1": "P7"}
		wtobFxExpect(t, "the person's event beside WB-10a's project-keyed copy", true, wtobFxEffects(compareWToB, beside, wtobWB65Answer, wtobWB10aAnswer))
		wtobFxExpect(t, "the same event under WB-10a alone", false, wtobFxEffects(compareWToB, beside, wtobWB10aAnswer))
	})
}

// wtobV3TestWB66 holds the access line of a request for an ask both builds refuse alike, as census
// 22's r01-other-3 shard recorded r4/outputs/successor-link/lone-cr/ask-id-refusal (PUT
// /api/v1/asks/not-an-ask/followers/{session_id}, 400 ASK_ID_INPUT on both): W's anonymous caller
// beside B's caller of the request's own person cookie.
func wtobV3TestWB66(t *testing.T) {
	const stream, follow = "access|foll", "/api/v1/asks/{id}/followers/{session_id}"
	line := func(kind, caller string) r4LogEntry {
		return r4LogEntry{Attrs: map[string]any{"level": "INFO", "msg": "access", "method": http.MethodPut, "path": "/api/v1/asks/not-an-ask/followers/ses-a",
			"status": "400", "caller_kind": kind, "caller": caller}}
	}
	obs := func(pattern string, cred identifierCredentialKind, wStatus, bStatus int, w, b r4LogEntry) identifierWToBObservationCase {
		sent := &identifierSentRequest{Method: http.MethodPut, Pattern: pattern, Path: "/api/v1/asks/not-an-ask/followers/ses-a", Credential: cred}
		side := func(status int, entry r4LogEntry) r4Observation {
			return r4Observation{Answers: map[string]identifierObservedAnswer{"foll": {Method: http.MethodPut, Status: status, Sent: sent}}, Logs: map[string][]r4LogEntry{stream: {entry}}}
		}
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/outputs/successor-link/lone-cr/ask-id-refusal", W: side(wStatus, w), B: side(bStatus, b),
			Requests: map[string]identifierWToBRequest{"foll": {Method: http.MethodPut, Pattern: pattern, Credential: cred}}}
	}
	anonymous, person := line("anonymous", ""), line("user", wtobFxPersonLogin)
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	recorded := obs(follow, credPersonCookie, http.StatusBadRequest, http.StatusBadRequest, anonymous, person)
	wtobFxExpect(t, "the recorded refusal's caller", true, wtobFxR4(compareWToB, recorded, wtobWB66Observation))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB66Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	wtobFxExpect(t, "a route whose id is no ask", false, wtobFxR4(compareWToB,
		obs("/api/v1/issues/{key}/followers/{session_id}", credPersonCookie, http.StatusBadRequest, http.StatusBadRequest, anonymous, person), wtobWB66Observation))
	for name, tc := range map[string]struct {
		c    identifierWToBObservationCase
		want string
	}{
		"W naming a caller":           {obs(follow, credPersonCookie, http.StatusBadRequest, http.StatusBadRequest, line("user", "bob@example.test"), person), "W's line names"},
		"B naming another caller":     {obs(follow, credPersonCookie, http.StatusBadRequest, http.StatusBadRequest, anonymous, line("user", "bob@example.test")), "not the request's own credential's"},
		"B naming another kind":       {obs(follow, credPersonCookie, http.StatusBadRequest, http.StatusBadRequest, anonymous, line("session", wtobFxPersonLogin)), "not the request's own credential's"},
		"a credential with no caller": {obs(follow, credBrokerPerson, http.StatusBadRequest, http.StatusBadRequest, anonymous, person), "states no caller for"},
		"a 2xx answer":                {obs(follow, credPersonCookie, http.StatusOK, http.StatusOK, anonymous, person), "answered 200 on W and 200 on B"},
		"two statuses":                {obs(follow, credPersonCookie, http.StatusBadRequest, http.StatusNotFound, anonymous, person), "answered 400 on W and 404 on B"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxR4(compareWToB, tc.c, wtobWB66Observation))
	}
}

// wtobV3TestWB70 holds a handoff write whose body names no step_session to B's added handoffs row,
// which carries step_session null where W's row lacks the column, as refusal-build's
// r01-post-api-v1-issues-key-handoffs-phase-actor-id cases recorded it.
func wtobV3TestWB70(t *testing.T) {
	const pattern, path = "/api/v1/issues/{key}/handoffs/{phase}", "/api/v1/issues/K7-1/handoffs/plan"
	image := func(extra map[string]any) map[string]any {
		out := map[string]any{"id": "h-1", "issue_key": "K7-1", "phase": "plan", "version": wtobFxNum(1), "author": map[string]any{"kind": "session", "id": "ses-a"}}
		maps.Copy(out, extra)
		return out
	}
	build := func(pattern, body string, w, b map[string]any) identifierWToBCase {
		sent := &identifierSentRequest{Method: http.MethodPost, Pattern: pattern, Path: path, Body: []byte(body), Credential: credSharedAgent}
		delta := func(win identifierTimeWindow, after map[string]any) *identifierRequestEffectDelta {
			return wtobFxDelta(win, map[string][]r4TableRow{"handoffs": {wtobFxRow("id=h-1", "added", nil, after)}}, nil, nil)
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPost, Pattern: pattern, Path: path, Body: []byte(body), Credential: credSharedAgent},
			W:       wtobFxAnswer(http.MethodPost, http.StatusCreated, `{"id":"h-1"}`+"\n", wtobV3JSONHeader(), delta(wtobFxLWin, w), sent),
			B:       wtobFxAnswer(http.MethodPost, http.StatusCreated, `{"id":"h-1"}`+"\n", wtobV3JSONHeader(), delta(wtobFxRWin, b), sent)}
	}
	const body = `{"actor":{"kind":"session","id":"ses-a"},"body":"{\"ok\":true}"}`
	recorded := build(pattern, body, image(nil), image(map[string]any{"step_session": nil}))
	wtobFxExpect(t, "a handoff whose body names no step_session", true, wtobFxEffects(compareWToB, recorded, wtobWB70Answer))
	wtobFxExpect(t, "the v2 handoff", true, wtobFxEffects(compareWToB, build("/api/v2/issues/{key}/handoffs", body, image(nil), image(map[string]any{"step_session": nil})), wtobWB70Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB70Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	wtobFxExpect(t, "a body that names step_session", false, wtobFxEffects(compareWToB,
		build(pattern, `{"body":"x","step_session":"ses-s"}`, image(nil), image(map[string]any{"step_session": "ses-s"})), wtobWB70Answer))
	wtobFxExpect(t, "another route", false, wtobFxEffects(compareWToB, build("/api/v1/issues/{key}/results", body, image(nil), image(map[string]any{"step_session": nil})), wtobWB70Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a value on B":    {build(pattern, body, image(nil), image(map[string]any{"step_session": "ses-s"})), "holds step_session \"ses-s\""},
		"the member on W": {build(pattern, body, image(map[string]any{"step_session": nil}), image(map[string]any{"step_session": nil})), "W's handoffs row holds step_session"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB70Answer))
	}
}
