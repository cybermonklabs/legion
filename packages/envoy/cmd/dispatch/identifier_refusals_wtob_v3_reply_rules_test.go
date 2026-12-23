package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// The reply-controls values the focused run at 2ab3577f recorded (run
// 20261221T183400Z-2ab3577f3661-f816, W 6cece6d2, B 58d974a3), which the reply entries' rule tests
// are built from.
const (
	wtobReplyAda      = "ada@example.test"
	wtobReplyRole     = "legion-ar1rpkeep-ar1rpk-3-planner"
	wtobReplyReplier  = "ar1-rp3-kept-new"
	wtobReplyItem     = "2c405aa6-34e8-4355-b133-0b786e3406c2"
	wtobReplyReply    = "55223d3a-2441-4f9b-9e8d-a76baf125dc5"
	wtobReplyEnvelope = "42b654bdc09e83dac13ed855ca13b98c"
	wtobReplyMadeAt   = "2026-12-17T08:00:06.583289+00:00"
)

// wtobReplyRoleRead is a read of role's holder as the listener stand-in captures it, answered
// status.
func wtobReplyRoleRead(role string, status int) map[string]any {
	path := "/v1/roles/" + url.PathEscape(role)
	return identifierProbeCall(http.MethodGet, path, status, &identifierCapturedRequest{
		Host: "127.0.0.1:2002", EscapedPath: path, RawQuery: "include=unresponsive", RequestURI: path + "?include=unresponsive",
		Query: map[string]any{"include": []any{"unresponsive"}}, Header: map[string]any{},
	})
}

// wtobReplyKept is the fixture of a kept reply step on a comment or message route.
func wtobReplyKept(step string, comment bool) *identifierWToBKeptReply {
	return &identifierWToBKeptReply{Role: wtobReplyRole, Replier: wtobReplyReplier, Step: step, Comment: comment, Items: [2]string{wtobReplyItem, wtobReplyItem}}
}

// wtobReplyStep is a W-to-B case of a reply step under a key of its own: both sides answer status
// with the same body, each side's window holding its calls, tables and listener_requests count.
func wtobReplyStep(comment bool, status int, fixture identifierWToBFixture, wCalls, bCalls []map[string]any, wTables, bTables map[string][]r4TableRow) identifierWToBCase {
	pattern := "/api/v1/messages/{id}/reply"
	if comment {
		pattern = "/api/v1/comments/{id}/reply"
	}
	r := wtobTestKeyed(http.MethodPost, pattern, strings.Replace(pattern, "{id}", wtobReplyItem, 1), "ar1-rp-1-first")
	side := func(i int, calls []map[string]any, tables map[string][]r4TableRow) identifierObservedAnswer {
		a := wtobTestAnswer(i, status, `{"id":"`+wtobReplyReply+`"}`+"\n", nil)
		a.RequestEffects = wtobFxDelta(wtobTestWindows[i], tables, map[string][]map[string]any{"listener": calls}, map[string]int64{"listener_requests": int64(len(calls))})
		return a
	}
	return wtobTestCase(r, side(0, wCalls, wTables), side(1, bCalls, bTables), fixture)
}

// wtobReplyReads is n reads of role's holder, each answered 200.
func wtobReplyReads(n int, role string) []map[string]any {
	return slices.Repeat([]map[string]any{wtobReplyRoleRead(role, http.StatusOK)}, n)
}

// wtobV3TestWB51 holds WB-51's four parts to the kept branch of reply-controls as the focused run
// at 2ab3577f recorded it: W reads the role once and B twice before the first reply pins the
// attempt, W once and B never on repeat; on first the seed's attempt row W failed and B kept, and
// on a message route B's session node and two tuples of the replier. Every value is the case's
// own input; each near miss the entry does not name fails, by the entry's name where it is in the
// entry's state, and so do the same rules in B-to-H and no rule.
func wtobV3TestWB51(t *testing.T) {
	t.Run("part-1-role-reads-before-the-pin", func(t *testing.T) {
		build := func(step string, wCalls, bCalls []map[string]any) identifierWToBCase {
			return wtobReplyStep(true, http.StatusForbidden, identifierWToBFixture{KeptReply: wtobReplyKept(step, true)}, wCalls, bCalls, nil, nil)
		}
		for _, step := range []string{"lf", "crlf"} {
			wtobFxExpect(t, "the recorded "+step, true, wtobFxAnswers(compareWToB, build(step, wtobReplyReads(1, wtobReplyRole), wtobReplyReads(2, wtobReplyRole)), wtobWB51Answer))
		}
		recorded := build("lf", wtobReplyReads(1, wtobReplyRole), wtobReplyReads(2, wtobReplyRole))
		wtobV3ExpectNamed(t, "a third call on B", "WB-51: on lf, before the first reply pins the kept attempt, W read role "+wtobReplyRole+" 1 times and B 3",
			wtobFxAnswers(compareWToB, build("lf", wtobReplyReads(1, wtobReplyRole), wtobReplyReads(3, wtobReplyRole)), wtobWB51Answer))
		wtobV3ExpectNamed(t, "a second call on W", "W read role "+wtobReplyRole+" 2 times and B 2",
			wtobFxAnswers(compareWToB, build("lf", wtobReplyReads(2, wtobReplyRole), wtobReplyReads(2, wtobReplyRole)), wtobWB51Answer))
		wtobV3ExpectNamed(t, "a call for another role", "WB-51: B read role legion-ar1rpkeep-ar1rpk-4-planner",
			wtobFxAnswers(compareWToB, build("lf", wtobReplyReads(1, wtobReplyRole), append(wtobReplyReads(1, wtobReplyRole), wtobReplyRoleRead("legion-ar1rpkeep-ar1rpk-4-planner", http.StatusOK))), wtobWB51Answer))
		wtobV3ExpectNamed(t, "a call that is not a 200", "WB-51: B's read of role "+wtobReplyRole+" answered 404",
			wtobFxAnswers(compareWToB, build("lf", wtobReplyReads(1, wtobReplyRole), append(wtobReplyReads(1, wtobReplyRole), wtobReplyRoleRead(wtobReplyRole, http.StatusNotFound))), wtobWB51Answer))
		wtobV3ExpectNamed(t, "the same permission on a step after first", "WB-51: on repeat, after the first reply pinned B's kept attempt",
			wtobFxAnswers(compareWToB, build("repeat", wtobReplyReads(1, wtobReplyRole), wtobReplyReads(2, wtobReplyRole)), wtobWB51Answer))
		unkept := recorded
		unkept.Fixture = identifierWToBFixture{}
		wtobV3ExpectNamed(t, "a branch whose seed claimed the role before the send or sent to a session", "pairs with no call of the left side",
			wtobFxAnswers(compareWToB, unkept, wtobWB51Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB51Answer))
		wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	})

	t.Run("part-2-role-read-on-repeat", func(t *testing.T) {
		build := func(step string, wCalls, bCalls []map[string]any) identifierWToBCase {
			return wtobReplyStep(true, http.StatusOK, identifierWToBFixture{KeptReply: wtobReplyKept(step, true)}, wCalls, bCalls, nil, nil)
		}
		recorded := build("repeat", wtobReplyReads(1, wtobReplyRole), nil)
		wtobFxExpect(t, "the recorded repeat", true, wtobFxAnswers(compareWToB, recorded, wtobWB51Answer))
		wtobV3ExpectNamed(t, "a role read on B", "W read role "+wtobReplyRole+" 1 times and B 1, where the entry holds W once and B never",
			wtobFxAnswers(compareWToB, build("repeat", wtobReplyReads(1, wtobReplyRole), wtobReplyReads(1, wtobReplyRole)), wtobWB51Answer))
		wtobV3ExpectNamed(t, "two reads on W", "W read role "+wtobReplyRole+" 2 times and B 0",
			wtobFxAnswers(compareWToB, build("repeat", wtobReplyReads(2, wtobReplyRole), nil), wtobWB51Answer))
		wtobV3ExpectNamed(t, "a read of another role", "WB-51: W read role legion-ar1rpkeep-ar1rpk-4-planner",
			wtobFxAnswers(compareWToB, build("repeat", wtobReplyReads(1, "legion-ar1rpkeep-ar1rpk-4-planner"), nil), wtobWB51Answer))
		wtobV3ExpectNamed(t, "the permission on a step before first's accepted reply", "WB-51: on crlf, before the first reply pins the kept attempt",
			wtobFxAnswers(compareWToB, build("crlf", wtobReplyReads(1, wtobReplyRole), nil), wtobWB51Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB51Answer))
		wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	})

	t.Run("part-3-the-kept-attempt-row", func(t *testing.T) {
		const text = "no holder for role " + wtobReplyRole
		for _, comment := range []bool{true, false} {
			table, key, noSession := "message_deliveries", "message_id="+wtobReplyItem+",attempt=1", any("")
			if comment {
				table, key, noSession = "comment_deliveries", "comment_id="+wtobReplyItem+",target=role:"+wtobReplyRole+",attempt=1", nil
			}
			image := func(values map[string]any) map[string]any {
				out := map[string]any{"attempt": json.Number("1"), "delivery": "btw", "reply_id": nil, "error": nil, "envelope_id": nil, "session_id": noSession}
				if comment {
					out["comment_id"], out["target"], out["resolve_error"] = wtobReplyItem, "role:"+wtobReplyRole, nil
				} else {
					out["message_id"] = wtobReplyItem
				}
				maps.Copy(out, values)
				return out
			}
			wBefore := map[string]any{"state": "failed", "error": text}
			wAfter := map[string]any{"state": "sent", "reply_id": wtobReplyReply}
			bBefore := map[string]any{"state": "queued", "envelope_id": wtobReplyEnvelope}
			bAfter := map[string]any{"state": "sent", "reply_id": wtobReplyReply, "envelope_id": wtobReplyEnvelope, "session_id": wtobReplyReplier}
			if comment {
				wBefore["resolve_error"], wAfter["resolve_error"] = text, text
			}
			// build is the first reply's case, each side's row edited by its edit, on a branch whose fixture
			// is kept.
			build := func(kept *identifierWToBKeptReply, wEdit, bEdit func(before, after map[string]any)) identifierWToBCase {
				wb, wa, bb, ba := image(wBefore), image(wAfter), image(bBefore), image(bAfter)
				if wEdit != nil {
					wEdit(wb, wa)
				}
				if bEdit != nil {
					bEdit(bb, ba)
				}
				return wtobReplyStep(comment, http.StatusCreated, identifierWToBFixture{KeptReply: kept},
					wtobReplyReads(1, wtobReplyRole), wtobReplyReads(2, wtobReplyRole),
					map[string][]r4TableRow{table: {wtobFxRow(key, "changed", wb, wa)}},
					map[string][]r4TableRow{table: {wtobFxRow(key, "changed", bb, ba)}})
			}
			kept := wtobReplyKept("first", comment)
			recorded := build(kept, nil, nil)
			t.Run(table, func(t *testing.T) {
				if !comment {
					// A message route's first reply also records the replier's session rows, which
					// part 4 holds; here they are the session rows the recorded run's B holds.
					recorded = wtobReplyWithSessionRows(recorded, nil)
				}
				wtobFxExpect(t, "the recorded first reply", true, wtobFxAnswers(compareWToB, recorded, wtobWB51Answer))
				named := func(name, want string, wEdit, bEdit func(before, after map[string]any)) {
					t.Helper()
					c := build(kept, wEdit, bEdit)
					if !comment {
						c = wtobReplyWithSessionRows(c, nil)
					}
					wtobV3ExpectNamed(t, name, want, wtobFxAnswers(compareWToB, c, wtobWB51Answer))
				}
				named("W queued", `W's attempt before state is "queued", where WB-51 predicts "failed"`, func(b, _ map[string]any) { b["state"] = "queued" }, nil)
				named("B failed", `B's attempt before state is "failed", where WB-51 predicts "queued"`, nil, func(b, _ map[string]any) { b["state"] = "failed" })
				named("W's text naming another role", `W's attempt before error is "no holder for role legion-ar1rpkeep-ar1rpk-4-planner"`, func(b, _ map[string]any) {
					b["error"] = "no holder for role legion-ar1rpkeep-ar1rpk-4-planner"
				}, nil)
				named("an envelope id on W", `W's attempt before envelope_id is "`+wtobReplyEnvelope+`", where WB-51 predicts null`, func(b, _ map[string]any) { b["envelope_id"] = wtobReplyEnvelope }, nil)
				named("B's envelope id changing across the window", `B's attempt after envelope_id is "9c440f5134ed902f2ffb697f4c4741da", where WB-51 predicts "`+wtobReplyEnvelope+`"`,
					nil, func(_, a map[string]any) { a["envelope_id"] = "9c440f5134ed902f2ffb697f4c4741da" })
				named("B's envelope id not one its publish minted", "not an id its publish minted", nil, func(b, a map[string]any) { b["envelope_id"], a["envelope_id"] = "envelope-1", "envelope-1" })
				named("B's session naming a session other than the seeded replier", `B's attempt after session_id is "ar1-rp3-kept-other", where WB-51 predicts "`+wtobReplyReplier+`"`,
					nil, func(_, a map[string]any) { a["session_id"] = "ar1-rp3-kept-other" })
				if comment {
					named("B's resolve_error set", `B's attempt before resolve_error is "`+text+`", where WB-51 predicts null`, nil, func(b, _ map[string]any) { b["resolve_error"] = text })
				}
				another := build(kept, nil, func(_, a map[string]any) { a["delivery"] = "steer" })
				if !comment {
					another = wtobReplyWithSessionRows(another, nil)
				}
				wtobV3ExpectNamed(t, "another column that differs", "after.delivery value mismatch", wtobFxAnswers(compareWToB, another, wtobWB51Answer))
				wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB51Answer))
				wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
			})
		}
	})

	t.Run("part-4-the-replier's-session-rows", func(t *testing.T) {
		const table, key = "message_deliveries", "message_id=" + wtobReplyItem + ",attempt=1"
		// build is a message route's first reply whose rows are the recorded ones but for edit, which
		// changes B's session rows, and with W holding wRows besides its own.
		build := func(comment bool, edit func(rows map[string][]r4TableRow), wRows map[string][]r4TableRow) identifierWToBCase {
			wImage := func(state, reply string) map[string]any {
				return map[string]any{"attempt": json.Number("1"), "message_id": wtobReplyItem, "state": state, "error": nil, "envelope_id": nil, "session_id": "", "reply_id": reply}
			}
			wb, wa := wImage("failed", ""), wImage("sent", wtobReplyReply)
			wb["error"], wb["reply_id"] = "no holder for role "+wtobReplyRole, nil
			bb, ba := wImage("queued", ""), wImage("sent", wtobReplyReply)
			bb["envelope_id"], bb["reply_id"], ba["envelope_id"], ba["session_id"] = wtobReplyEnvelope, nil, wtobReplyEnvelope, wtobReplyReplier
			c := wtobReplyStep(false, http.StatusCreated, identifierWToBFixture{KeptReply: wtobReplyKept("first", comment)},
				wtobReplyReads(1, wtobReplyRole), wtobReplyReads(2, wtobReplyRole),
				map[string][]r4TableRow{table: {wtobFxRow(key, "changed", wb, wa)}},
				map[string][]r4TableRow{table: {wtobFxRow(key, "changed", bb, ba)}})
			c = wtobReplyWithSessionRows(c, edit)
			for name, rows := range wRows {
				c.W.RequestEffects.Tables[name] = append(c.W.RequestEffects.Tables[name], rows...)
			}
			return c
		}
		recorded := build(false, nil, nil)
		wtobFxExpect(t, "the recorded first reply", true, wtobFxAnswers(compareWToB, recorded, wtobWB51Answer))
		wtobV3ExpectNamed(t, "a third tuple", "WB-51: B recorded 3 tuples of the replier "+wtobReplyReplier,
			wtobFxAnswers(compareWToB, build(false, func(rows map[string][]r4TableRow) {
				rows["graph_tuples"] = append(rows["graph_tuples"], wtobReplyTuple(1200, "project", "AR5AA35EFC"))
			}, nil), wtobWB51Answer))
		wtobV3ExpectNamed(t, "a node for another session", "WB-51: B's first reply window adds no session node for the replier "+wtobReplyReplier,
			wtobFxAnswers(compareWToB, build(false, func(rows map[string][]r4TableRow) {
				rows["graph_nodes"][0].Key = "kind=session,id=ar1-rp3-kept-other"
			}, nil), wtobWB51Answer))
		wtobV3ExpectNamed(t, "the rows on W", "WB-51: W recorded the replier's session node "+wtobReplyReplier,
			wtobFxAnswers(compareWToB, build(false, nil, map[string][]r4TableRow{"graph_nodes": {wtobReplyNode(nil)}}), wtobWB51Answer))
		wtobV3ExpectNamed(t, "a source_event other than the reply's", "is not made at the reply's event 59",
			wtobFxAnswers(compareWToB, build(false, func(rows map[string][]r4TableRow) {
				rows["graph_nodes"][0] = wtobReplyNode(map[string]any{"source_event": json.Number("58")})
			}, nil), wtobWB51Answer))
		wtobV3ExpectNamed(t, "a tuple whose source_event is not the reply's", "WB-51: B's tuple seq=1198 of the replier "+wtobReplyReplier+" is not asserted by the replier at the reply's event 59",
			wtobFxAnswers(compareWToB, build(false, func(rows map[string][]r4TableRow) {
				wtobFxImage(rows["graph_tuples"][0], "after")["source_event"] = json.Number("58")
			}, nil), wtobWB51Answer))
		onComment := build(true, nil, nil)
		wtobV3ExpectNamed(t, "the rows on a comment route", "unexpected extra row on right", wtobFxAnswers(compareWToB, onComment, wtobWB51Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB51Answer))
		wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	})
}

// wtobReplyNode is the replier's session node B records at the reply's event, with values set.
func wtobReplyNode(values map[string]any) r4TableRow {
	after := map[string]any{"kind": "session", "id": wtobReplyReplier, "supertag": "session", "state": "live", "visibility": "project",
		"project_key": nil, "made_by": map[string]any{"kind": "session", "id": wtobReplyReplier}, "attributes": map[string]any{}, "parties": nil,
		"source_event": json.Number("59"), "made_at": wtobReplyMadeAt}
	maps.Copy(after, values)
	return wtobFxRow("kind=session,id="+wtobReplyReplier, "added", nil, after)
}

// wtobReplyTuple is a tuple of the replier asserted by it at the reply's event.
func wtobReplyTuple(seq int64, kind, value string) r4TableRow {
	return wtobFxRow("seq="+wtobFxText(wtobFxNum(seq)), "added", nil, map[string]any{
		"seq": wtobFxNum(seq), "from_kind": "session", "from_id": wtobReplyReplier, "kind": kind, "to_kind": "value", "to_id": value,
		"asserted": true, "who": map[string]any{"kind": "session", "id": wtobReplyReplier}, "at": wtobReplyMadeAt,
		"source_event": json.Number("59"), "legacy_source_seq": nil,
	})
}

// wtobReplyWithSessionRows is c with the reply's message.answered event in both windows, and in
// B's the replier's session node and its two tuples as the recorded run's B holds them, edited by
// edit.
func wtobReplyWithSessionRows(c identifierWToBCase, edit func(rows map[string][]r4TableRow)) identifierWToBCase {
	event := wtobFxRow("id=59", "added", nil, map[string]any{"id": json.Number("59"), "type": "message.answered", "created_at": wtobReplyMadeAt, "payload": map[string]any{}})
	rows := map[string][]r4TableRow{
		"graph_nodes":  {wtobReplyNode(nil)},
		"graph_tuples": {wtobReplyTuple(1198, "state", "live"), wtobReplyTuple(1199, "visibility", "project")},
	}
	if edit != nil {
		edit(rows)
	}
	w, b := *c.W.RequestEffects, *c.B.RequestEffects
	w.Tables, b.Tables = maps.Clone(w.Tables), maps.Clone(b.Tables)
	w.Tables["events"], b.Tables["events"] = []r4TableRow{event}, []r4TableRow{event}
	w.Tables["graph_nodes"], w.Tables["graph_tuples"] = []r4TableRow{}, []r4TableRow{}
	b.Tables["graph_nodes"], b.Tables["graph_tuples"] = rows["graph_nodes"], rows["graph_tuples"]
	c.W.RequestEffects, c.B.RequestEffects = &w, &b
	return c
}

// wtobReplyDefinition is a definitions row the window changed, each image holding values beside
// the row's own columns.
func wtobReplyDefinition(before, after map[string]any) r4TableRow {
	image := func(values map[string]any) map[string]any {
		out := map[string]any{"id": "96dbcafd-df1b-49fa-9db3-052d3cddb6bc", "ask_id": "eb2bb39e-d39d-4285-8cb3-9cd9da15ec4a", "writer": "ar1-rp1-definition-writer",
			"failure": "the model gave no definition: provider_error"}
		maps.Copy(out, values)
		return out
	}
	return wtobFxRow("id=96dbcafd-df1b-49fa-9db3-052d3cddb6bc", "changed", image(before), image(after))
}

// wtobReplyDefineCall is a define call every try of which was refused, with values set; a nil value
// removes the member.
func wtobReplyDefineCall(values map[string]any) []any {
	call := map[string]any{"cache_read_tokens": json.Number("0"), "cache_write_tokens": json.Number("0"), "deployment": "idref-define-model",
		"fault": "provider_error", "input_tokens": json.Number("0"), "output_tokens": json.Number("0"), "purpose": "define", "served": ""}
	for k, v := range values {
		if v == nil {
			delete(call, k)
			continue
		}
		call[k] = v
	}
	return []any{call}
}

// wtobReplyDefinitionCase is the definition branch's first reply: both sides answer 202, and each
// side's window changes its definitions row from before to after.
func wtobReplyDefinitionCase(seed *identifierWToBDefinitionSeed, wRow, bRow r4TableRow) identifierWToBCase {
	r := wtobTestKeyed(http.MethodPost, "/api/v1/messages/{id}/reply", "/api/v1/messages/96dbcafd-df1b-49fa-9db3-052d3cddb6bc/reply", "ar1-rp-1-first")
	side := func(i int, row r4TableRow) identifierObservedAnswer {
		a := wtobTestAnswer(i, http.StatusAccepted, `{"status":"answered"}`+"\n", nil)
		a.RequestEffects = wtobFxDelta(wtobTestWindows[i], map[string][]r4TableRow{"definitions": {row}}, nil, nil)
		return a
	}
	return wtobTestCase(r, side(0, wRow), side(1, bRow), identifierWToBFixture{DefinitionSeed: seed})
}

// wtobV3TestWB52 holds WB-52 to the definition branch of reply-controls/reply-message-v1 as the
// focused run at 2ab3577f recorded it: B's definitions row holds started_at and finished_at, which
// W's schema lacks, in order, within the definition seed's POST on B and the same in both images.
// W's and B's migration sets leave no absence of WB-52's family unexplained; each near miss fails
// by the entry's name, and the same rules in B-to-H and no rule fail.
func wtobV3TestWB52(t *testing.T) {
	sent := wtobTestStart.Add(-time.Minute)
	seed := &identifierWToBDefinitionSeed{Span: identifierTimeWindow{Start: sent, End: sent.Add(4 * time.Second)}, ModelEndpoint: wtobWB53DeadEndpoint}
	at := func(d time.Duration) string { return sent.Add(d).Format("2006-01-02T15:04:05.999999-07:00") }
	stamps := func(started, finished string) map[string]any {
		return map[string]any{"started_at": started, "finished_at": finished}
	}
	started, finished := at(1*time.Second+182020*time.Microsecond), at(3*time.Second+201192*time.Microsecond)
	wRow := wtobReplyDefinition(map[string]any{"agent_answer": nil}, map[string]any{"agent_answer": "Authorized reply branch answer."})
	bRow := func(before, after map[string]any) r4TableRow {
		b, a := map[string]any{"agent_answer": nil}, map[string]any{"agent_answer": "Authorized reply branch answer."}
		maps.Copy(b, before)
		maps.Copy(a, after)
		return wtobReplyDefinition(b, a)
	}
	recorded := wtobReplyDefinitionCase(seed, wRow, bRow(stamps(started, finished), stamps(started, finished)))
	wtobFxExpect(t, "the recorded definition", true, wtobFxAnswers(compareWToB, recorded, wtobWB52Answer))
	edge := wtobReplyDefinitionCase(seed, wRow, bRow(stamps(at(0), at(4*time.Second)), stamps(at(0), at(4*time.Second))))
	wtobFxExpect(t, "times at the bounds of the seed's POST", true, wtobFxAnswers(compareWToB, edge, wtobWB52Answer))
	expect := func(name, want string, before, after map[string]any) {
		t.Helper()
		wtobV3ExpectNamed(t, name, want, wtobFxAnswers(compareWToB, wtobReplyDefinitionCase(seed, wRow, bRow(before, after)), wtobWB52Answer))
	}
	late := at(5 * time.Second)
	expect("a time outside the seed's span", "B's definitions finished_at "+sent.Add(5*time.Second).Format(time.RFC3339Nano)+" is outside the definition seed's POST",
		stamps(started, late), stamps(started, late))
	expect("finished_at before started_at", "is before its started_at", stamps(finished, started), stamps(finished, started))
	expect("a time that the window changed", "the window changed B's definitions finished_at", stamps(started, finished), stamps(started, at(3*time.Second+300*time.Millisecond)))
	onW := wtobReplyDefinitionCase(seed, wtobReplyDefinition(stamps(started, finished), stamps(started, finished)), bRow(stamps(started, finished), stamps(started, finished)))
	wtobV3ExpectNamed(t, "either member on W", "W's definitions row holds started_at, a column W's schema lacks", wtobFxAnswers(compareWToB, onW, wtobWB52Answer))
	extra := stamps(started, finished)
	extra["first_text_at"] = started
	expect("another new column", "first_text_at unexpected member on right", extra, extra)
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB52Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	unseeded := recorded
	unseeded.Fixture = identifierWToBFixture{}
	wtobFxExpect(t, "a definition no seed of the case created", false, wtobFxAnswers(compareWToB, unseeded, wtobWB52Answer))

	t.Run("own-definition", func(t *testing.T) {
		// refusal-build's POST of a definition, which both builds answer 201: the row is the
		// request's own, added in its window on each side, and no seed made it.
		in := func(d time.Duration) string {
			return wtobTestWindows[1].Start.Add(d).Format("2006-01-02T15:04:05.999999-07:00")
		}
		define := func(wStatus int, bRow r4TableRow) identifierWToBCase {
			side := func(i, status int, row r4TableRow) identifierObservedAnswer {
				a := wtobTestAnswer(i, status, `{"id":"d-1"}`+"\n", nil)
				a.RequestEffects = wtobFxDelta(wtobTestWindows[i], map[string][]r4TableRow{"definitions": {row}}, nil, nil)
				return a
			}
			wRow := wtobFxRow("id=d-1", "added", nil, map[string]any{"id": "d-1"})
			return wtobTestCase(wtobTestUnkeyed(http.MethodPost, "/api/v1/definitions", "/api/v1/definitions"), side(0, wStatus, wRow), side(1, http.StatusCreated, bRow), identifierWToBFixture{})
		}
		added := func(started, finished string) r4TableRow {
			return wtobFxRow("id=d-1", "added", nil, map[string]any{"id": "d-1", "started_at": started, "finished_at": finished})
		}
		own := define(http.StatusCreated, added(in(10*time.Millisecond), in(20*time.Millisecond)))
		wtobFxExpect(t, "the request's own definition", true, wtobFxAnswers(compareWToB, own, wtobWB52Answer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, own, wtobWB52Answer))
		wtobV3ExpectNamed(t, "a time outside B's request window", "is outside B's request window",
			wtobFxAnswers(compareWToB, define(http.StatusCreated, added(in(-time.Second), in(20*time.Millisecond))), wtobWB52Answer))
		wtobV3ExpectNamed(t, "finished_at before started_at", "is before its started_at",
			wtobFxAnswers(compareWToB, define(http.StatusCreated, added(in(20*time.Millisecond), in(10*time.Millisecond))), wtobWB52Answer))
		stamped := map[string]any{"id": "d-1", "started_at": in(10 * time.Millisecond), "finished_at": in(20 * time.Millisecond)}
		wtobV3ExpectNamed(t, "a row that existed before the window", "existed before the window",
			wtobFxAnswers(compareWToB, define(http.StatusCreated, wtobFxRow("id=d-1", "changed", stamped, stamped)), wtobWB52Answer))
		wtobFxExpect(t, "W refusing the definition", false, wtobFxAnswers(compareWToB, define(http.StatusForbidden, added(in(10*time.Millisecond), in(20*time.Millisecond))), wtobWB52Answer))
	})

	const file = "20261217084804_model_aid_times.up.sql"
	w, b := wtobV3MigrationSets(t)
	if unexplained, err := wtobWB52Judge(compareWToB, w, b); err != nil || len(unexplained) != 0 {
		t.Fatalf("W's and B's migration sets: unexplained %v, error %v; want WB-52 to explain every absence of its family", unexplained, err)
	}
	if absences := wtobSchemaAbsences(w, b); !slices.Contains(absences, "definitions.started_at") || !slices.Contains(absences, "definitions.finished_at") {
		t.Fatalf("with no rule, W's lack of the definitions times must be named, got %v", absences)
	}
	if _, err := wtobWB52Judge(compareBToH, w, b); err == nil || !strings.Contains(err.Error(), "WB-52 judges W's schema against B's, not a b-to-h comparison") {
		t.Fatalf("the same rule in B-to-H must fail by name, got %v", err)
	}
	missing := wtobMigrationSet{Commit: b.Commit, Migrations: maps.Clone(b.Migrations)}
	delete(missing.Migrations, file)
	if _, err := wtobWB52Judge(compareWToB, w, missing); err == nil || !strings.Contains(err.Error(), "WB-52: 41c4cb205b's migration "+file+" is not in B's set less W's") {
		t.Fatalf("B's set without 41c4cb205b's migration must fail naming WB-52, got %v", err)
	}
	if absences := wtobSchemaAbsences(w, b); !slices.Contains(absences, "ask_rewrites.draft") || !slices.Contains(absences, "ask_rewrites.heartbeat_at") {
		t.Fatalf("with no rule, W's lack of the rewrite's draft and heartbeat must be named, got %v", absences)
	}
	const draftFile = "20261222175200_ask_rewrite_draft.up.sql"
	noDraft := wtobMigrationSet{Commit: b.Commit, Migrations: maps.Clone(b.Migrations)}
	delete(noDraft.Migrations, draftFile)
	if _, err := wtobWB52Judge(compareWToB, w, noDraft); err == nil || !strings.Contains(err.Error(), "WB-52: caad4bbb6d's migration "+draftFile+" is not in B's set less W's") {
		t.Fatalf("B's set without caad4bbb6d's migration must fail naming WB-52, got %v", err)
	}
	another := b.with("20261222000000_definitions_extra.up.sql", wtobMigrationStatements{Adds: []string{"definitions.extra"}})
	if unexplained, err := wtobWB52Judge(compareWToB, w, another); err != nil || !slices.Equal(unexplained, []string{"definitions.extra"}) {
		t.Fatalf("another new definitions column must be named, got %v %v", unexplained, err)
	}
	if unexplained, err := wtobWB43Judge(compareWToB, w, another); err != nil || len(unexplained) != 0 {
		t.Fatalf("WB-43 must judge none of WB-52's family, got %v %v", unexplained, err)
	}
}

// wtobV3TestWB52Rewrite holds WB-52's ask_rewrites rule to a rewrite run's row as the case's
// stand-in scripts it (identifierWToBFixture.RewriteRun): every run ends with its draft null and
// its heartbeat_at in its span, its started_at where it ended before its first beat; a failed run
// leaves first_text_at and refined_at null; a rewritten one stamps first_text_at in its span inside
// the request's window and refined_at no earlier, inside it. Each near miss fails by the entry's
// name, and the same rules in B-to-H and no rule fail.
func wtobV3TestWB52Rewrite(t *testing.T) {
	r := wtobTestUnkeyed(http.MethodPost, "/api/v1/asks/{id}/rewrites", "/api/v1/asks/a-1/rewrites")
	in := func(d time.Duration) string {
		return wtobTestWindows[1].Start.Add(d).Format("2006-01-02T15:04:05.999999-07:00")
	}
	started := in(100 * time.Millisecond)
	row := func(state, finished string, extra map[string]any) map[string]any {
		image := map[string]any{"ask_id": "a-1", "run": json.Number("1"), "state": state, "started_at": started, "finished_at": finished}
		maps.Copy(image, extra)
		return image
	}
	buildRows := func(outcome string, wRow, bRow r4TableRow) identifierWToBCase {
		side := func(i int, row r4TableRow) identifierObservedAnswer {
			a := wtobTestAnswer(i, http.StatusOK, `{"id":"a-1","started":true}`+"\n", nil)
			a.RequestEffects = wtobFxDelta(wtobTestWindows[i], map[string][]r4TableRow{"ask_rewrites": {row}}, nil, nil)
			return a
		}
		return wtobTestCase(r, side(0, wRow), side(1, bRow), identifierWToBFixture{RewriteRun: &identifierWToBRewriteRun{Outcome: outcome}})
	}
	build := func(outcome string, wImage, bImage map[string]any) identifierWToBCase {
		return buildRows(outcome, wtobFxRow("ask_id=a-1", "added", nil, wImage), wtobFxRow("ask_id=a-1", "added", nil, bImage))
	}
	stamps := func(first, refined any) map[string]any {
		return map[string]any{"first_text_at": first, "refined_at": refined, "draft": nil, "heartbeat_at": started}
	}
	with := func(image map[string]any, column string, value any) map[string]any {
		image = maps.Clone(image)
		image[column] = value
		return image
	}
	finished, refined := in(time.Second), in(1500*time.Millisecond)

	failed := build("failed", row("failed", finished, nil), row("failed", finished, stamps(nil, nil)))
	wtobFxExpect(t, "a failed run's empty times", true, wtobFxAnswers(compareWToB, failed, wtobWB52Answer))
	written := build("rewritten", row("rewritten", finished, nil), row("rewritten", finished, stamps(finished, refined)))
	wtobFxExpect(t, "a rewritten run's times", true, wtobFxAnswers(compareWToB, written, wtobWB52Answer))
	unrefined := build("rewritten", row("rewritten", finished, nil), row("rewritten", finished, stamps(finished, nil)))
	wtobFxExpect(t, "a rewritten run with no refine", true, wtobFxAnswers(compareWToB, unrefined, wtobWB52Answer))
	drafted := build("rewritten", row("rewritten", finished, nil), row("rewritten", finished, stamps(in(500*time.Millisecond), nil)))
	wtobFxExpect(t, "a rewritten run whose first draft came before its end", true, wtobFxAnswers(compareWToB, drafted, wtobWB52Answer))
	long := row("failed", finished, stamps(nil, nil))
	long["started_at"], long["heartbeat_at"] = in(-10*time.Second), in(-5*time.Second)
	wtobFxExpect(t, "a run that beat once", true,
		wtobFxAnswers(compareWToB, build("failed", with(row("failed", finished, nil), "started_at", in(-10*time.Second)), long), wtobWB52Answer))

	expect := func(name, want string, c identifierWToBCase) {
		t.Helper()
		wtobV3ExpectNamed(t, name, want, wtobFxAnswers(compareWToB, c, wtobWB52Answer))
	}
	expect("a state other than the scripted run's", `B's ask_rewrites row is "rewritten", where the case's stand-in scripts the run failed`,
		build("failed", row("rewritten", finished, nil), row("rewritten", finished, stamps(finished, nil))))
	expect("a failed run that holds a time", "B's ask_rewrites row of a failed run holds first_text_at",
		build("failed", row("failed", finished, nil), row("failed", finished, stamps(finished, nil))))
	late := in(3 * time.Second)
	expect("a time outside the request's window", "B's ask_rewrites first_text_at "+wtobTestWindows[1].Start.Add(3*time.Second).Format(time.RFC3339Nano)+" is outside the request's window",
		build("rewritten", row("rewritten", late, nil), row("rewritten", late, stamps(late, nil))))
	expect("refined_at before first_text_at", "is before its first_text_at",
		build("rewritten", row("rewritten", finished, nil), row("rewritten", finished, stamps(finished, in(500*time.Millisecond)))))
	expect("first_text_at after finished_at", "is outside the run's span, from its started_at",
		build("rewritten", row("rewritten", finished, nil), row("rewritten", finished, stamps(refined, nil))))
	expect("first_text_at before started_at", "is outside the run's span, from its started_at",
		build("rewritten", row("rewritten", finished, nil), row("rewritten", finished, stamps(in(50*time.Millisecond), nil))))
	expect("a draft left in the row", "B's ask_rewrites draft is \"Which option should proceed?\", where the run's end clears it",
		build("failed", row("failed", finished, nil), with(row("failed", finished, stamps(nil, nil)), "draft", "Which option should proceed?")))
	expect("no heartbeat", "B's ask_rewrites row holds heartbeat_at null, not a time",
		build("failed", row("failed", finished, nil), with(row("failed", finished, stamps(nil, nil)), "heartbeat_at", nil)))
	expect("a heartbeat before the run's start", "is outside the run's span, from its started_at",
		build("failed", row("failed", finished, nil), with(row("failed", finished, stamps(nil, nil)), "heartbeat_at", in(0))))
	expect("a heartbeat after the request's window", "is outside the run's span, from its started_at",
		build("failed", row("failed", finished, nil), with(row("failed", finished, stamps(nil, nil)), "heartbeat_at", in(time.Minute))))
	expect("a beat of a run that ended within 5 s", "is not its started_at",
		build("failed", row("failed", finished, nil), with(row("failed", finished, stamps(nil, nil)), "heartbeat_at", in(500*time.Millisecond))))
	expect("either column on W", "W's ask_rewrites row holds first_text_at, a column W's schema lacks",
		build("failed", row("failed", finished, stamps(nil, nil)), row("failed", finished, stamps(nil, nil))))
	expect("the draft on W", "W's ask_rewrites row holds draft, a column W's schema lacks",
		build("failed", row("failed", finished, map[string]any{"draft": nil}), row("failed", finished, stamps(nil, nil))))
	expect("the heartbeat on W", "W's ask_rewrites row holds heartbeat_at, a column W's schema lacks",
		build("failed", row("failed", finished, map[string]any{"heartbeat_at": started}), row("failed", finished, stamps(nil, nil))))
	extra := stamps(nil, nil)
	extra["extra_at"] = nil
	expect("another new column", "extra_at unexpected member on right", build("failed", row("failed", finished, nil), row("failed", finished, extra)))
	// A second rewrite of one ask changes the row its first run added, so B's before image holds
	// its columns, as that failed run left them.
	earlier, rerun := in(-time.Minute), stamps(nil, nil)
	rerun["run"] = json.Number("2")
	expect("a B row that existed before the window", "B's ask_rewrites row existed before the window, which no rewrite the case starts adds",
		buildRows("failed",
			wtobFxRow("ask_id=a-1", "changed", row("failed", earlier, nil), row("failed", finished, map[string]any{"run": json.Number("2")})),
			wtobFxRow("ask_id=a-1", "changed", row("failed", earlier, stamps(nil, nil)), row("failed", finished, rerun))))

	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, failed, wtobWB52Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, failed))
	unscripted := failed
	unscripted.Fixture = identifierWToBFixture{}
	wtobFxExpect(t, "a rewrite no case scripts", false, wtobFxAnswers(compareWToB, unscripted, wtobWB52Answer))
}

// wtobV3TestWB53 holds WB-53 to the definition branch of reply-controls/reply-message-v1 as the
// focused run at 2ab3577f recorded it: the case's stacks run Define's model group at a refused
// endpoint, so W tries its define call once and records no attempts, and B tries it three times
// and records attempts 3, in both images. Each near miss fails by the entry's name, and the same
// rules in B-to-H and no rule fail; with WB-52 beside it the recorded row passes whole.
func wtobV3TestWB53(t *testing.T) {
	seed := &identifierWToBDefinitionSeed{Span: identifierTimeWindow{Start: wtobTestStart.Add(-time.Minute), End: wtobTestStart}, ModelEndpoint: wtobWB53DeadEndpoint}
	calls := func(values map[string]any) map[string]any {
		return map[string]any{"calls": wtobReplyDefineCall(values)}
	}
	wRow := wtobReplyDefinition(calls(nil), calls(nil))
	build := func(seed *identifierWToBDefinitionSeed, wRow r4TableRow, b map[string]any) identifierWToBCase {
		return wtobReplyDefinitionCase(seed, wRow, wtobReplyDefinition(calls(b), calls(b)))
	}
	tried := map[string]any{"attempts": json.Number("3")}
	recorded := build(seed, wRow, tried)
	wtobFxExpect(t, "the recorded definition", true, wtobFxAnswers(compareWToB, recorded, wtobWB53Answer))
	wtobV3ExpectNamed(t, "attempts 2", "B's define call records attempts 2, where B tries a refused call 3 times",
		wtobFxAnswers(compareWToB, build(seed, wRow, map[string]any{"attempts": json.Number("2")}), wtobWB53Answer))
	wtobV3ExpectNamed(t, "attempts on W", "W's define call records attempts 3, where W tries a refused call once",
		wtobFxAnswers(compareWToB, build(seed, wtobReplyDefinition(calls(tried), calls(tried)), tried), wtobWB53Answer))
	wtobV3ExpectNamed(t, "a fault other than provider_error", `B's define call has fault "timeout"`,
		wtobFxAnswers(compareWToB, build(seed, wRow, map[string]any{"attempts": json.Number("3"), "fault": "timeout"}), wtobWB53Answer))
	wtobV3ExpectNamed(t, "a call that served a reply", `B's define call has fault "provider_error" and served "idref-define-model"`,
		wtobFxAnswers(compareWToB, build(seed, wRow, map[string]any{"attempts": json.Number("3"), "served": "idref-define-model"}), wtobWB53Answer))
	live := *seed
	live.ModelEndpoint = "http://127.0.0.1:8443"
	wtobV3ExpectNamed(t, "an endpoint the case did not configure as dead", `WB-53: the case's stacks run Define's model group at "http://127.0.0.1:8443"`,
		wtobFxAnswers(compareWToB, build(&live, wRow, tried), wtobWB53Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB53Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))

	sent := seed.Span.Start
	stamped := func(values map[string]any) map[string]any {
		out := calls(values)
		out["started_at"], out["finished_at"] = sent.Add(time.Second).Format(time.RFC3339Nano), sent.Add(3*time.Second).Format(time.RFC3339Nano)
		return out
	}
	both := wtobReplyDefinitionCase(seed, wRow, wtobReplyDefinition(stamped(tried), stamped(tried)))
	wtobFxExpect(t, "the recorded row under WB-52 and WB-53", true, wtobFxAnswers(compareWToB, both, wtobWB52Answer, wtobWB53Answer))
	wtobFxExpect(t, "the recorded row under WB-53 alone", false, wtobFxAnswers(compareWToB, both, wtobWB53Answer))
}

// wtobV3TestWB5IssueReplyReplay holds WB-5's amendment to the replay of a session's reply in an
// issue thread as the focused run at 2ab3577f recorded it on reply-controls/reply-comment-v1/owner:
// B's replay names ada, who posted the root on the issue, beside the first write's event id, and
// reads the interests of the stored event's two owner subjects. The audience is the fixture's, the
// first write's prediction, and the subjects come from the issue the case created; each near miss
// fails, and the same rules in B-to-H and no rule fail.
func wtobV3TestWB5IssueReplyReplay(t *testing.T) {
	root := identifierWToBIssueRoot{Author: wtobReplyAda, Issue: "AR1979223C-1", Project: "AR1979223C", Event: "comment.answered"}
	subjects := []string{"notifications.dispatch.issue.AR1979223C-1.comment.answered", "notifications.dispatch.issue.AR1979223C.AR1979223C-1.comment.answered"}
	if got := wtobIssueReplySubjects(root); !slices.Equal(got, subjects) {
		t.Fatalf("the stored event's owner subjects are %q, want the recorded %q", got, subjects)
	}
	replay := wtobTestKeyed(http.MethodPost, "/api/v1/comments/{id}/reply", "/api/v1/comments/c-1/reply", "k-1").with(func(r *wtobTestRequest) {
		r.replay = wtobReplayBCreated
	})
	value := func(ids string, logins ...string) string {
		items := make([]string, len(logins))
		for i, login := range logins {
			items[i] = `{"kind":"person","id":"` + login + `","state":"inbox"}`
		}
		return `{"known":true,"items":[` + strings.Join(items, ",") + `],"event_ids":` + ids + `}`
	}
	answer := func(side int, recipients string, reads ...string) identifierObservedAnswer {
		body := `{"id":"c-2"}` + "\n"
		if recipients != "" {
			body = `{"id":"c-2","write_recipients":` + recipients + `}` + "\n"
		}
		a := wtobTestAnswer(side, 201, body, wtobTestHeaders("Idempotency-Replayed", wtobReplayedLine))
		calls := make([]map[string]any, len(reads))
		for i, subject := range reads {
			calls[i] = wtobTestRead(subject)
		}
		a.RequestEffects = wtobFxDelta(wtobTestWindows[side], nil, map[string][]map[string]any{"listener": calls}, map[string]int64{"listener_requests": int64(len(calls))})
		return a
	}
	stored := func(login string) *expectedWriteRecipients {
		return &expectedWriteRecipients{Known: true, EventIDs: []int64{25}, Items: []expectedRecipientItem{{Kind: "person", ID: login, State: "inbox"}}}
	}
	build := func(wRecipients, bRecipients string, audience *expectedWriteRecipients, root *identifierWToBIssueRoot, reads ...string) identifierWToBCase {
		return wtobTestCase(replay, answer(0, wRecipients), answer(1, bRecipients, reads...), identifierWToBFixture{Recipients: audience, IssueRoot: root})
	}
	recorded := build("", value("[25]", wtobReplyAda), stored(wtobReplyAda), &root, subjects...)
	wtobFxExpect(t, "the recorded replay", true, wtobFxAnswers(compareWToB, recorded, wtobWB5Answer))
	fails := func(name string, c identifierWToBCase) {
		t.Helper()
		wtobFxExpect(t, name, false, wtobFxAnswers(compareWToB, c, wtobWB5Answer))
	}
	fails("another person", build("", value("[25]", "bob@example.test"), stored(wtobReplyAda), &root, subjects...))
	fails("a second item", build("", value("[25]", wtobReplyAda, "bob@example.test"), stored(wtobReplyAda), &root, subjects...))
	other := root
	other.Author = "bob@example.test"
	wtobV3ExpectNamed(t, "a person who did not post the root", "WB-5: recipients match no captured pattern of the positive value contract",
		wtobFxAnswers(compareWToB, build("", value("[25]", wtobReplyAda), stored(wtobReplyAda), &other, subjects...), wtobWB5Answer))
	wtobV3ExpectNamed(t, "the root on no issue", "WB-5: recipients match no captured pattern of the positive value contract",
		wtobFxAnswers(compareWToB, build("", value("[25]", wtobReplyAda), stored(wtobReplyAda), nil, subjects...), wtobWB5Answer))
	fails("an event id other than the first write's", build("", value("[26]", wtobReplyAda), stored(wtobReplyAda), &root, subjects...))
	wtobV3ExpectNamed(t, "a third interest read", "pairs with no call of the left side",
		wtobFxAnswers(compareWToB, build("", value("[25]", wtobReplyAda), stored(wtobReplyAda), &root, append(slices.Clone(subjects), subjects[0])...), wtobWB5Answer))
	wtobV3ExpectNamed(t, "an interest read of another subject", "WB-5: B's replay read the interests of 1 of the stored event's owner subjects",
		wtobFxAnswers(compareWToB, build("", value("[25]", wtobReplyAda), stored(wtobReplyAda), &root, subjects[0], "notifications.dispatch.issue.AR1979223C-1.comment.created"), wtobWB5Answer))
	fails("the item on W", build(value("[25]", wtobReplyAda), value("[25]", wtobReplyAda), stored(wtobReplyAda), &root, subjects...))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB5Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
}
