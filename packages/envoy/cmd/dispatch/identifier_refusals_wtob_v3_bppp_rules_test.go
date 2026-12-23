package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The rule tests of WB-81, WB-85 and WB-86, B''' d00d0711's entries. No census has recorded them
// yet: each case is built from the values d00d0711 writes, as the entry states them.

// wtobV3TestWB81 holds B's added_at and requested_by to what the window's write predicts: a
// comment's create, an edit that adds a mention, and a Retry that opens an attempt or takes a
// pending one; each near miss fails by name.
func wtobV3TestWB81(t *testing.T) {
	const comment, target = "0195d1a0-3242-7000-8000-0000000000c1", "session:sess-b"
	// A timestamptz as a row image holds it, a second and a bit into its side's window.
	at := func(start time.Time) string {
		return start.Add(1234567 * time.Microsecond).Format("2006-01-02T15:04:05.999999-07:00")
	}
	wEdited, bEdited := at(wtobFxLWin.Start), at(wtobFxRWin.Start)
	with := func(image map[string]any, members ...any) map[string]any {
		out := maps.Clone(image)
		for i := 0; i+1 < len(members); i += 2 {
			out[members[i].(string)] = members[i+1]
		}
		return out
	}
	mention := map[string]any{"comment_id": comment, "target": target, "delivery": "aside", "resolved_session_id": "sess-b"}
	attempt := func(n int64, state string) map[string]any {
		return map[string]any{"comment_id": comment, "target": target, "attempt": wtobFxNum(n), "delivery": "aside", "session_id": "sess-b", "state": state}
	}
	mentionKey := "comment_id=" + comment + ",target=" + target
	attemptKey := func(n int64) string { return mentionKey + ",attempt=" + strconv.FormatInt(n, 10) }
	type side struct{ comments, mentions, deliveries []r4TableRow }
	build := func(req identifierWToBRequest, w, b side) identifierWToBCase {
		tables := func(s side) map[string][]r4TableRow {
			out := map[string][]r4TableRow{}
			for table, rows := range map[string][]r4TableRow{"comments": s.comments, "comment_mentions": s.mentions, "comment_deliveries": s.deliveries} {
				if rows != nil {
					out[table] = rows
				}
			}
			return out
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			W: wtobFxAnswer(req.Method, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxLWin, tables(w), nil, nil), nil),
			B: wtobFxAnswer(req.Method, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxRWin, tables(b), nil, nil), nil)}
	}
	created := func(edited any) []r4TableRow {
		return []r4TableRow{wtobFxRow("id="+comment, "added", nil, map[string]any{"id": comment, "body": "@sess-b look", "edited_at": edited})}
	}
	editedRow := func(edited string) []r4TableRow {
		return []r4TableRow{wtobFxRow("id="+comment, "changed", map[string]any{"id": comment, "body": "look", "edited_at": nil},
			map[string]any{"id": comment, "body": "@sess-b look", "edited_at": edited})}
	}
	createReq := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Path: "/api/v1/issues/K-1/comments",
		Body: []byte(`{"body":"@sess-b look","actor":{"kind":"session","id":"sess-a"}}`), Credential: credSharedAgent}
	editReq := identifierWToBRequest{Method: http.MethodPatch, Pattern: "/api/v1/comments/{id}", Path: "/api/v1/comments/" + comment,
		Body: []byte(`{"body":"@sess-b look","actor":{"kind":"session","id":"sess-a"}}`), Credential: credSharedAgent}
	retryReq := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/deliveries", Path: "/api/v1/comments/" + comment + "/deliveries",
		Body: []byte(`{"actor":{"kind":"session","id":"sess-r"},"delivery":"aside"}`), Credential: credSharedAgent}
	retrier := map[string]any{"kind": "session", "id": "sess-r"}
	create := func(bMention, bAttempt map[string]any) identifierWToBCase {
		return build(createReq,
			side{created(nil), []r4TableRow{wtobFxRow(mentionKey, "added", nil, mention)}, []r4TableRow{wtobFxRow(attemptKey(1), "added", nil, attempt(1, "sent"))}},
			side{created(nil), []r4TableRow{wtobFxRow(mentionKey, "added", nil, bMention)}, []r4TableRow{wtobFxRow(attemptKey(1), "added", nil, bAttempt)}})
	}
	edit := func(wMention, bMention map[string]any) identifierWToBCase {
		return build(editReq,
			side{editedRow(wEdited), []r4TableRow{wtobFxRow(mentionKey, "added", nil, wMention)}, nil},
			side{editedRow(bEdited), []r4TableRow{wtobFxRow(mentionKey, "added", nil, bMention)}, nil})
	}
	retry := func(req identifierWToBRequest, wAttempt, bAttempt map[string]any) identifierWToBCase {
		return build(req, side{deliveries: []r4TableRow{wtobFxRow(attemptKey(2), "added", nil, wAttempt)}},
			side{deliveries: []r4TableRow{wtobFxRow(attemptKey(2), "added", nil, bAttempt)}})
	}
	created1 := create(with(mention, "added_at", nil), with(attempt(1, "sent"), "requested_by", nil))
	wtobFxExpect(t, "a create's mention and attempt, both null", true, wtobFxEffects(compareWToB, created1, wtobWB81Answer))
	editAdded := edit(mention, with(mention, "added_at", bEdited))
	wtobFxExpect(t, "a mention an edit added, at the edit's edited_at", true, wtobFxEffects(compareWToB, editAdded, wtobWB81Answer))
	retried := retry(retryReq, attempt(2, "sent"), with(attempt(2, "sent"), "requested_by", retrier))
	wtobFxExpect(t, "the attempt a Retry opened, its actor", true, wtobFxEffects(compareWToB, retried, wtobWB81Answer))
	taken := build(retryReq,
		side{deliveries: []r4TableRow{wtobFxRow(attemptKey(1), "changed", attempt(1, "pending"), attempt(1, "sent"))}},
		side{deliveries: []r4TableRow{wtobFxRow(attemptKey(1), "changed", with(attempt(1, "pending"), "requested_by", nil),
			with(attempt(1, "sent"), "requested_by", retrier))}})
	wtobFxExpect(t, "the pending attempt a Retry took, null before and its actor after", true, wtobFxEffects(compareWToB, taken, wtobWB81Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, editAdded, wtobWB81Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, editAdded))
	cookieRetry := retryReq
	cookieRetry.Credential = credPersonCookie
	for name, tc := range map[string]struct {
		c       identifierWToBCase
		want    string
		pathErr bool
	}{
		"a non-null added_at on a mention a create wrote": {create(with(mention, "added_at", bEdited), with(attempt(1, "sent"), "requested_by", nil)),
			"where WB-81 predicts null", true},
		"an added_at other than the edit's edited_at": {edit(mention, with(mention, "added_at", at(wtobFxRWin.Start.Add(time.Second)))),
			`where WB-81 predicts "` + bEdited + `"`, true},
		"a requested_by on an attempt a create opened": {create(with(mention, "added_at", nil), with(attempt(1, "sent"), "requested_by", retrier)),
			"comment_deliveries.requested_by is", true},
		"another actor": {retry(retryReq, attempt(2, "sent"), with(attempt(2, "sent"), "requested_by", map[string]any{"kind": "session", "id": "sess-x"})),
			`where WB-81 predicts {"id":"sess-r","kind":"session"}`, true},
		"added_at on W": {edit(with(mention, "added_at", wEdited), with(mention, "added_at", bEdited)),
			"W's comment_mentions row holds added_at", true},
		"requested_by on W": {retry(retryReq, with(attempt(2, "sent"), "requested_by", retrier), with(attempt(2, "sent"), "requested_by", retrier)),
			"W's comment_deliveries row holds requested_by", true},
		"B's mention lacking added_at":     {edit(mention, mention), "B's comment_mentions row lacks added_at", true},
		"B's attempt lacking requested_by": {retry(retryReq, attempt(2, "sent"), attempt(2, "sent")), "B's comment_deliveries row lacks requested_by", true},
		"a Retry another credential sent": {retry(cookieRetry, attempt(2, "sent"), with(attempt(2, "sent"), "requested_by", retrier)),
			`WB-81 reads the actor of a Retry the shared agent token sent, not of a "person-cookie" credential's`, false},
		"a mention added beside no row of its comment": {build(createReq, side{mentions: []r4TableRow{wtobFxRow(mentionKey, "added", nil, mention)}},
			side{mentions: []r4TableRow{wtobFxRow(mentionKey, "added", nil, with(mention, "added_at", nil))}}), "holds no row of that comment", false},
	} {
		res := wtobFxEffects(compareWToB, tc.c, wtobWB81Answer)
		if tc.pathErr {
			wtobV3ExpectNamed(t, name, "compat rule WB-81", res)
		}
		wtobV3ExpectNamed(t, name, tc.want, res)
	}

	// An R4 observation's own read-back of the comment's attempts (r4NativeCaptureAttemptSet), as
	// r4/delivery-title/resolve-error reads the attempt its comment's create opened, and as a case
	// whose answers hold a Retry reads the attempt that Retry opened.
	readBack := func(mode identifierComparisonMode, w, b []map[string]any, retried bool) identifierWToBObservationCase {
		rows := func(images []map[string]any) []r4TableRow {
			var out []r4TableRow
			for _, image := range images {
				out = append(out, r4TableRow{Key: "attempt=" + wtobFxText(image["attempt"]), Columns: image})
			}
			return out
		}
		c := identifierWToBObservationCase{Mode: mode, CaseID: "r4/delivery-title/resolve-error/ordinary",
			W: r4Observation{Tables: map[string][]r4TableRow{"comment_deliveries": rows(w)}},
			B: r4Observation{Tables: map[string][]r4TableRow{"comment_deliveries": rows(b)}}}
		if retried {
			r := retry(retryReq, attempt(2, "sent"), with(attempt(2, "sent"), "requested_by", retrier))
			c.W.Answers, c.B.Answers = map[string]identifierObservedAnswer{"retry": r.W}, map[string]identifierObservedAnswer{"retry": r.B}
			c.Requests = map[string]identifierWToBRequest{"retry": retryReq}
		}
		return c
	}
	wCreated, bCreated := attempt(1, "failed"), with(attempt(1, "failed"), "requested_by", nil)
	wRetried, bRetried := attempt(2, "sent"), with(attempt(2, "sent"), "requested_by", retrier)
	readCreated := readBack(compareWToB, []map[string]any{wCreated}, []map[string]any{bCreated}, false)
	wtobFxExpect(t, "a read-back attempt the create opened, null", true, wtobFxR4(compareWToB, readCreated, wtobWB81Observation))
	wtobFxExpect(t, "a read-back attempt a Retry of the observation opened, its actor", true,
		wtobFxR4(compareWToB, readBack(compareWToB, []map[string]any{wCreated, wRetried}, []map[string]any{bCreated, bRetried}, true), wtobWB81Observation))
	wtobFxExpect(t, "the read-back attempt in B-to-H", false, wtobFxR4(compareBToH, readBack(compareBToH, []map[string]any{wCreated}, []map[string]any{bCreated}, false), wtobWB81Observation))
	wtobFxExpect(t, "the read-back attempt with no rule", false, wtobFxR4(compareWToB, readCreated, func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }))
	for name, tc := range map[string]struct {
		c    identifierWToBObservationCase
		want string
	}{
		"a requested_by read back on an attempt a create opened": {readBack(compareWToB, []map[string]any{wCreated}, []map[string]any{with(bCreated, "requested_by", retrier)}, false),
			"comment_deliveries.requested_by is"},
		"the read-back attempt a Retry opened with no actor": {readBack(compareWToB, []map[string]any{wCreated, wRetried}, []map[string]any{bCreated, with(bRetried, "requested_by", nil)}, true),
			`where WB-81 predicts {"id":"sess-r","kind":"session"}`},
		"requested_by read back on W": {readBack(compareWToB, []map[string]any{with(wCreated, "requested_by", nil)}, []map[string]any{bCreated}, false),
			"W's comment_deliveries row holds requested_by"},
		"B's read-back attempt lacking requested_by": {readBack(compareWToB, []map[string]any{wCreated}, []map[string]any{wCreated}, false),
			"B's comment_deliveries row lacks requested_by"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxR4(compareWToB, tc.c, wtobWB81Observation))
	}
}

// wtobV3GitHubRate is one github_rate message as B's pass sends it: its stream place, its scope and
// account, its seq and read_at, and the process that sent it.
type wtobV3GitHubRate struct {
	place                int64
	kind, scope, account string
	seq                  int64
	readAt               time.Time
	leaving              bool
	host                 string
	pid                  int
	started              time.Time
	source               string
	deployment           string
	// subject, id and dedupe are the message's own where set, else what its scope and payload make.
	subject, id, dedupe string
}

// wtobV3GitHubRateStart is when the process of wtobV3GitHubRate's messages started.
var wtobV3GitHubRateStart = time.Date(2026, 12, 17, 11, 58, 30, 123456789, time.UTC)

// note is m as a window captures it, its envelope and payload written as
// githubrateevents.Envelope writes them (packages/envoy/githubrateevents/githubrateevents.go:579-611
// at d00d0711).
func (m wtobV3GitHubRate) note(t *testing.T) map[string]any {
	t.Helper()
	host, deployment := m.host, m.deployment
	if host == "" {
		host = identifierHarnessHost()
	}
	if deployment == "" {
		deployment = identifierPodDeployment(host)
	}
	started := m.started
	if started.IsZero() {
		started = wtobV3GitHubRateStart
	}
	process := host + "/" + strconv.Itoa(m.pid)
	payload := map[string]any{"scope_kind": m.kind, "scope_id": m.scope, "app_id": nil, "installation_id": nil, "account": m.account,
		"deployment": deployment, "project": "", "program": "dispatch", "process": process, "process_started_at": started.Format(time.RFC3339Nano),
		"seq": m.seq, "read_at": m.readAt.Format(time.RFC3339Nano), "previous_read_at": nil, "leaving": m.leaving,
		"windows": []any{}, "callers": []any{}, "holds_set": []any{}}
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	subject := m.subject
	if subject == "" {
		switch m.kind {
		case "none":
			subject = identifierGitHubRatePrefix + "_none." + m.scope
		case "app":
			subject = identifierGitHubRatePrefix + "_app." + m.scope
		default:
			subject = identifierGitHubRatePrefix + m.account + "._"
		}
	}
	id := "github-rate.dispatch." + deployment + "." + process + "." + strconv.FormatInt(started.UnixNano(), 10) + "." + m.kind + "." + m.scope + "." + strconv.FormatInt(m.seq, 10)
	sourceID, dedupe := id, id
	if m.id != "" {
		sourceID = m.id
	}
	if m.dedupe != "" {
		dedupe = m.dedupe
	}
	source := m.source
	if source == "" {
		source = "dispatch"
	}
	envelope := map[string]any{"event_id": "0123456789abcdef0123456789abcd" + strconv.FormatInt(10+m.place%90, 10), "source": source,
		"source_event_id": sourceID, "topic": subject, "dedupe_key": dedupe, "issued_at": m.readAt.UnixMilli(),
		"payload_summary": "github rate dispatch " + m.kind + " " + m.scope + " seq " + strconv.FormatInt(m.seq, 10) + ": 0 calls, 0 holds",
		"payload":         string(text), "trace_id": "fedcba9876543210fedcba98765432" + strconv.FormatInt(10+m.place%90, 10)}
	return wtobFxNote(m.place, subject, envelope, wtobFxHeaders("Nats-Msg-Id", sourceID, "Nats-Expected-Stream", "ENVOY_NOTIFICATIONS"))
}

// wtobV3GitHubRateDelta is a window of win whose stream head stood at 8 before it, holding the
// notes of messages after it and naming pids as its stack's Dispatch processes.
func wtobV3GitHubRateDelta(t *testing.T, win identifierTimeWindow, pids []int, messages ...wtobV3GitHubRate) *identifierRequestEffectDelta {
	t.Helper()
	notes := make([]map[string]any, len(messages))
	for i, m := range messages {
		m.place = 9 + int64(i)
		notes[i] = m.note(t)
	}
	d := wtobFxDelta(win, nil, map[string][]map[string]any{"nats": notes}, map[string]int64{"nats_stream_head": 8 + int64(len(notes))})
	d.DispatchPIDs = pids
	return d
}

// wtobV3TestWB85 holds B's github_rate messages in a W-to-B window to WB-85: a minute's message for
// each scope beside one its pass held from the minute before, a stop's leaving message, and a
// restart's two processes each with its own sequences pass, taken out of B's notifications and its
// stream head; each near miss fails by name.
func wtobV3TestWB85(t *testing.T) {
	const pid, relaunched = 4321, 4400
	minute := wtobFxRWin.Start.Truncate(time.Minute)
	none := func(seq int64, readAt time.Time) wtobV3GitHubRate {
		return wtobV3GitHubRate{kind: "none", scope: "dispatch", seq: seq, readAt: readAt, pid: pid}
	}
	app := wtobV3GitHubRate{kind: "app", scope: "424242", seq: 3, readAt: minute, pid: pid}
	installation := wtobV3GitHubRate{kind: "installation", scope: "1", account: "idref-org", seq: 7, readAt: minute, pid: pid}
	leaving := none(6, wtobFxRWin.Start.Add(1500*time.Millisecond))
	leaving.leaving = true
	build := func(w []wtobV3GitHubRate, pids []int, b ...wtobV3GitHubRate) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodGet, Pattern: "/api/v1/issues", Path: "/api/v1/issues"},
			W:       wtobFxNeutral(wtobV3GitHubRateDelta(t, wtobFxLWin, []int{1200}, w...), nil),
			B:       wtobFxNeutral(wtobV3GitHubRateDelta(t, wtobFxRWin, pids, b...), nil)}
	}
	held := none(4, minute.Add(-time.Minute))
	recorded := build(nil, []int{pid}, held, none(5, minute), app, installation)
	wtobFxExpect(t, "a minute's message of each scope beside a held one", true, wtobFxEffects(compareWToB, recorded, wtobWB85Answer))
	wtobFxExpect(t, "a stop's leaving message after the minute's", true, wtobFxEffects(compareWToB, build(nil, []int{pid}, none(5, minute), leaving), wtobWB85Answer))
	restarted := none(1, minute)
	restarted.pid, restarted.started = relaunched, wtobFxRWin.Start.Add(-30*time.Second)
	wtobFxExpect(t, "a restart: the stopped process's leaving message and its successor's first", true,
		wtobFxEffects(compareWToB, build(nil, []int{pid, relaunched}, leaving, restarted), wtobWB85Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB85Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	edit := func(m wtobV3GitHubRate, change func(*wtobV3GitHubRate)) wtobV3GitHubRate {
		change(&m)
		return m
	}
	minuteNone := none(5, minute)
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"such a message on W": {build([]wtobV3GitHubRate{minuteNone}, []int{pid}, minuteNone), "W's nats call 0 on notifications.envoy.github_rate._none.dispatch is a github_rate message"},
		"another source": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) { m.source = "legion-daemon" })),
			`its envelope's source is "legion-daemon", not dispatch`},
		"an id of another form": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) { m.id = "github-rate.dispatch.5" })),
			"are not the message id"},
		"a dedupe key of another form": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) { m.dedupe = "dispatch-41" })),
			"are not the message id"},
		"another pid on the same host": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) { m.pid = 9999 })),
			"is no Dispatch process its side's stack launched"},
		"an empty pid field": {build(nil, nil, minuteNone), "the window names no Dispatch process its stack launched"},
		"another host": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) { m.host = "elsewhere" })),
			"is no <host>/<pid> on the harness's host"},
		"another deployment": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) { m.deployment = "elsewhere" })),
			`its payload names program "dispatch" on deployment "elsewhere"`},
		"an id whose start is not process_started_at": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) {
			c := *m
			c.started = wtobV3GitHubRateStart.Add(time.Second)
			raw := c.note(t)
			m.id = identifierPublishEnvelope(raw)["source_event_id"].(string)
		})), "are not the message id"},
		"a seq gap inside the window":  {build(nil, []int{pid}, none(5, minute), none(7, minute)), "seq 7 of"},
		"a read_at after the window":   {build(nil, []int{pid}, none(5, minute.Add(time.Minute))), "is no whole minute at or before the window's end"},
		"a read_at of no whole minute": {build(nil, []int{pid}, none(5, minute.Add(time.Second))), "is no whole minute at or before the window's end"},
		"a leaving read_at before the window": {build(nil, []int{pid}, edit(leaving, func(m *wtobV3GitHubRate) { m.readAt = wtobFxRWin.Start.Add(-time.Second) })),
			"its leaving read_at"},
		"a subject that is not its scope's": {build(nil, []int{pid}, edit(app, func(m *wtobV3GitHubRate) { m.subject = identifierGitHubRatePrefix + "_app.7" })),
			"its subject is not its scope's " + identifierGitHubRatePrefix + "_app.424242"},
		"a message on another notifications.envoy. subject": {build(nil, []int{pid}, edit(minuteNone, func(m *wtobV3GitHubRate) {
			m.subject = "notifications.envoy.listener_ready.dispatch"
		})), "effect:nats-calls-right[0]"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB85Answer))
	}
}

// wtobV3TestWB85BToH holds the comparator's own B-to-H take-out of github_rate messages: each side's
// messages, held to WB-85 against its own processes, leave its own side and never pair across, so
// two sides whose minutes and stops fall apart compare equal; a message held to the other side's
// process, or a side that names no process, fails by name.
func wtobV3TestWB85BToH(t *testing.T) {
	const bPID, hPID = 4321, 4500
	at := func(win identifierTimeWindow) time.Time { return win.Start.Truncate(time.Minute) }
	message := func(pid int, seq int64, readAt time.Time) wtobV3GitHubRate {
		return wtobV3GitHubRate{kind: "none", scope: "dispatch", seq: seq, readAt: readAt, pid: pid}
	}
	build := func(bPIDs, hPIDs []int, b []wtobV3GitHubRate, h ...wtobV3GitHubRate) identifierWToBCase {
		return identifierWToBCase{Mode: compareBToH, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodGet, Pattern: "/api/v1/issues", Path: "/api/v1/issues"},
			W:       wtobFxNeutral(wtobV3GitHubRateDelta(t, wtobFxLWin, bPIDs, b...), nil),
			B:       wtobFxNeutral(wtobV3GitHubRateDelta(t, wtobFxRWin, hPIDs, h...), nil)}
	}
	apart := build([]int{bPID}, []int{hPID}, []wtobV3GitHubRate{message(bPID, 2, at(wtobFxLWin))}, message(hPID, 7, at(wtobFxRWin)), wtobV3GitHubRate{
		kind: "app", scope: "424242", seq: 7, readAt: at(wtobFxRWin), pid: hPID})
	res := wtobFxEffects(compareBToH, apart)
	wtobFxExpect(t, "each side's own messages, as many as its minutes made", true, res)
	for _, side := range []string{"left", "right"} {
		if !strings.Contains(strings.Join(wtobV3BindingSources(res, "effect:nats_stream_head("+side+")"), "\n"), "WB-85:the side's own github_rate messages") {
			t.Errorf("the %s side's stream head must drop its own messages under WB-85: %v", side, res.Bindings)
		}
	}
	wtobFxExpect(t, "messages on B alone", true, wtobFxEffects(compareBToH, build([]int{bPID}, []int{hPID}, []wtobV3GitHubRate{message(bPID, 2, at(wtobFxLWin))})))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a message paired across in B-to-H: B's names H's process": {build([]int{bPID}, []int{hPID}, []wtobV3GitHubRate{message(hPID, 7, at(wtobFxLWin))},
			message(hPID, 7, at(wtobFxRWin))), "WB-85 left github_rate message: nats call 0 on notifications.envoy.github_rate._none.dispatch: its payload's process"},
		"an empty pid field on H": {build([]int{bPID}, nil, []wtobV3GitHubRate{message(bPID, 2, at(wtobFxLWin))}, message(hPID, 7, at(wtobFxRWin))),
			"WB-85 right github_rate message: nats call 0 on notifications.envoy.github_rate._none.dispatch: the window names no Dispatch process its stack launched"},
		"a seq gap on H": {build([]int{bPID}, []int{hPID}, nil, message(hPID, 7, at(wtobFxRWin)), message(hPID, 9, at(wtobFxRWin))),
			"WB-85 right github_rate message: nats call 1: seq 9"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareBToH, tc.c))
	}
	wtobFxExpect(t, "the same messages compared as one stack's", false, wtobFxEffects(compareSameStack, apart))
}

// wtobV3BindingSources is the source of each of res's bindings at path.
func wtobV3BindingSources(res identifierComparisonResult, path string) []string {
	var out []string
	for _, b := range res.Bindings {
		if b.Path == path {
			out = append(out, b.Source)
		}
	}
	return out
}

// wtobV3TestWB86 holds B's three github_rate publication counts on a W-to-B metrics scrape: taken
// out where W's scrape has none of the family, each present with its one result label and a whole
// number of 0 or more; each near miss fails by name.
func wtobV3TestWB86(t *testing.T) {
	series := func(result string) string { return wtobWB86Family + `{result="` + result + `"}` }
	noRule := func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
	counts := map[string]any{series("stored"): "3", series("duplicate"): "0", series("failed"): "1"}
	recorded := wtobV3Scrape(wtobV3ScrapeCommon, wtobV3Series(wtobV3ScrapeCommon, counts))
	b := func(edit func(map[string]any)) identifierWToBObservationCase {
		out := wtobV3Series(wtobV3ScrapeCommon, counts)
		edit(out)
		return wtobV3Scrape(wtobV3ScrapeCommon, out)
	}
	wtobFxExpect(t, "B's three counts", true, wtobFxR4(compareWToB, recorded, wtobWB86Observation))
	wtobFxExpect(t, "the three declared at 0", true, wtobFxR4(compareWToB, b(func(s map[string]any) {
		s[series("stored")], s[series("failed")] = "0", "0"
	}), wtobWB86Observation))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB86Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, noRule))
	for name, tc := range map[string]struct {
		c    identifierWToBObservationCase
		want string
	}{
		"the family on W": {wtobV3Scrape(wtobV3Series(wtobV3ScrapeCommon, counts), wtobV3Series(wtobV3ScrapeCommon, counts)), "W's scrape holds"},
		"another result":  {b(func(s map[string]any) { s[series("dropped")] = "0" }), `names result "dropped"`},
		"another label": {b(func(s map[string]any) {
			delete(s, series("stored"))
			s[wtobWB86Family+`{result="stored",scope="app"}`] = "3"
		}), "has the labels"},
		"a value that is no whole number": {b(func(s map[string]any) { s[series("stored")] = "1.5" }), "where the entry permits only a non-negative integer"},
		"a value below 0":                 {b(func(s map[string]any) { s[series("failed")] = "-1" }), "where the entry permits only a non-negative integer"},
		"a missing result": {b(func(s map[string]any) { delete(s, series("duplicate")) }),
			`B's scrape lacks ` + wtobWB86Family + `{result="duplicate"}`},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxR4(compareWToB, tc.c, wtobWB86Observation))
	}
}
