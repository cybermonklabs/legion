//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Main 7e7470c1 (#10082) opened POST /api/v2/projects/{key}/legion-outages after W. Its handler
// reaches bearerSessionActor and loneCRLabelsRefusal only with the actor and the create input the
// server builds (legion_outage.go:56 and :121-124, through issue_create.go:106, the same lines at B
// e8e1d26b and at H), and its body declares neither an actor nor labels, so the decoder ignores
// both members (decode_v2.go:1015-1017 and :1057). So the inventory lists the two fields among the
// reaches no caller input takes, with no row, and this family is the run evidence of that: on a
// stack of its own, each of W, B and H takes a project daemon's first join of its outage, sent in
// the ordinary form and with each lone-CR form in the body's actor.id and in a body label, every
// form also carrying a label. W, which mounts no such route, must refuse every form 404 with no
// row, event or effect. B and H must accept every form, the ordinary one included, as the join the
// server builds: the same answer and rows, one issue with the server's title, no label and the
// daemon's session as its only actor, no value of the request's own actor.id or label in any
// stored row, no CR stored and no lone-CR warning. The side tokens of each lone-CR value must reach
// no answer or log line of the request on H (scanIdentifierLeaks), and no line of H's stderr (the
// stop scan, which searches for every token protectSent recorded); and no lone CR, raw or escaped,
// may reach H's answer or the request's log lines (afterWOutageLoneCRPlaces), which is the only
// check that sees an only form, whose bare CR carries no token. B is the unprotected baseline, so
// no scan holds its output to the protected identifiers (identifierEnforcingRole).

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "after-w-outages",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierAfterWOutages,
	})
}

// afterWOutageForm is one request of the family: the ordinary join, or the join whose body field
// holds a lone-CR form of its ordinary value.
type afterWOutageForm struct {
	field, form string
}

func (f afterWOutageForm) name() string {
	if f.field == "" {
		return f.form
	}
	return strings.ReplaceAll(f.field, ".", "-") + "-" + f.form
}

func afterWOutageForms() []afterWOutageForm {
	forms := []afterWOutageForm{{form: "ordinary"}}
	for _, field := range []string{"actor.id", "labels"} {
		for _, form := range identifierLoneCRForms {
			forms = append(forms, afterWOutageForm{field: field, form: form})
		}
	}
	return forms
}

// afterWOutageValue is what form sends in a field whose clean value is left+right, with the side
// tokens around its lone CR, as actorRowValueAndTokens builds an actor id's: a clean value and the
// only form carry none. Each request draws tokens of its own, so a token found names its request;
// an actor.id form is built of tokens, not of the daemon's id, because every access line names that
// id as the caller, where a scan for it would find it.
func afterWOutageValue(form, field, left, right string) (string, []identifierSideTokenPair) {
	switch form {
	case "leading":
		return "\r" + right, []identifierSideTokenPair{{FieldID: field, Right: right}}
	case "interior":
		return left + "\r" + right, []identifierSideTokenPair{{FieldID: field, Left: left, Right: right}}
	case "trailing":
		return left + "\r", []identifierSideTokenPair{{FieldID: field, Left: left}}
	case "only":
		return "\r", nil
	}
	return left + right, nil
}

// afterWOutageLoneCRPlaces is each place of an answer and its request's log lines that holds a lone
// CR, a CR no LF follows, at any layer afterWOutageLoneCRLayer decodes. A CRLF or an LF is no
// finding at any layer, and a place names no value.
func afterWOutageLoneCRPlaces(body []byte, header http.Header, lines []string) []string {
	var places []string
	check := func(place, text string) {
		if layer := afterWOutageLoneCRLayer(text); layer != "" {
			places = append(places, place+" layer="+layer)
		}
	}
	check("body", string(body))
	for _, name := range slices.Sorted(maps.Keys(header)) {
		for i, value := range header[name] {
			check(fmt.Sprintf("header %s[%d]", name, i), value)
		}
	}
	for i, line := range lines {
		check(fmt.Sprintf("line[%d]", i), line)
	}
	return places
}

// afterWOutageLoneCRLayer is the first layer of text that holds a lone CR, or "" where none does.
// It decodes text as scanLayeredString does, raw, percent-decoded, path-unescaped, and JSON- or
// Go-unquoted, whole or embedded, to as many layers, so an escaped spelling, such as slog's \r in a
// quoted attribute, shows as the CR it spells; scanLayeredString itself matches side tokens alone.
func afterWOutageLoneCRLayer(text string) string {
	type layer struct{ name, text string }
	seen := map[string]bool{text: true}
	queue := []layer{{"raw", text}}
	for step := 0; step < len(queue) && step < 12; step++ {
		cur := queue[step]
		if r4StringHoldsLoneCR(cur.text) {
			return cur.name
		}
		enqueue := func(name, decoded string) {
			if decoded != "" && !seen[decoded] {
				seen[decoded] = true
				queue = append(queue, layer{cur.name + "->" + name, decoded})
			}
		}
		if decoded, ok := percentDecodeAll(cur.text); ok {
			enqueue("percent", decoded)
		}
		if decoded, err := url.PathUnescape(cur.text); err == nil {
			enqueue("path-unescape", decoded)
		}
		if decoded, ok := unquoteJSONStringOrEmbedded(cur.text); ok {
			enqueue("json-unquote", decoded)
		}
		if decoded, ok := unquoteGoQuotedOrEmbedded(cur.text); ok {
			enqueue("go-unquote", decoded)
		}
	}
	return ""
}

// afterWOutageTitle is the title outageJoin gives the issue of item 1 (legion_outage.go:121).
const afterWOutageTitle = "Legion outage 1"

// afterWOutageCounted are the tables whose added rows a join's forms must agree on. The workers an
// issue's create starts write others after the answer, at times no two requests share.
var afterWOutageCounted = []string{"issues", "events", "comments", "request_keys", "core_outage_items", "core_outage_effects"}

// afterWOutageStored is what one project's outage left stored: its issue, item and effect rows,
// its issue's events and comments, how many actors of those are not the project's daemon session,
// and how many rows hold a CR in any column.
type afterWOutageStored struct {
	issues, items, effects, events, comments, otherActors, withCR int
}

// afterWOutageIssue is one issue row of the project, as the server-built join is held to it.
type afterWOutageIssue struct {
	title           string
	labels          []string
	creatorKind     string
	creatorIsDaemon bool
}

func (i afterWOutageIssue) String() string {
	return fmt.Sprintf("[title=%q labels=%d creator_kind=%q creator_is_daemon=%t]", i.title, len(i.labels), i.creatorKind, i.creatorIsDaemon)
}

// row_to_json writes a CR in a text or JSON value as the two characters \r, which the standard
// string '\r' is. $3 is the request's own values, lower-cased: the last column is each of them a
// stored row holds in any spelling of its case.
const afterWOutageStoredQuery = `
WITH outage_issues AS (SELECT * FROM issues WHERE project_key = $1),
outage_events AS (SELECT e.* FROM events e JOIN outage_issues i ON i.key = e.issue_key),
outage_comments AS (SELECT c.* FROM comments c JOIN outage_issues i ON i.key = c.issue_key),
outage_items AS (SELECT * FROM core_outage_items WHERE project = $1),
outage_effects AS (SELECT * FROM core_outage_effects WHERE project = $1),
stored AS (
	SELECT row_to_json(i)::text AS v FROM outage_issues i
	UNION ALL SELECT row_to_json(e)::text FROM outage_events e
	UNION ALL SELECT row_to_json(c)::text FROM outage_comments c
	UNION ALL SELECT row_to_json(o)::text FROM outage_items o
	UNION ALL SELECT row_to_json(f)::text FROM outage_effects f)
SELECT
	(SELECT count(*) FROM outage_issues),
	(SELECT count(*) FROM outage_items),
	(SELECT count(*) FROM outage_effects),
	(SELECT count(*) FROM outage_events),
	(SELECT count(*) FROM outage_comments),
	(SELECT count(*) FROM (
		SELECT created_by AS a FROM outage_issues
		UNION ALL SELECT actor FROM outage_events
		UNION ALL SELECT author FROM outage_comments) a
		WHERE a.a->>'kind' IS DISTINCT FROM 'session' OR a.a->>'id' IS DISTINCT FROM $2),
	(SELECT count(*) FROM stored WHERE strpos(v, '\r') > 0),
	ARRAY(SELECT t FROM unnest($3::text[]) t WHERE EXISTS (SELECT 1 FROM stored WHERE strpos(lower(v), t) > 0) ORDER BY t)`

const afterWOutageIssueQuery = `
SELECT title, labels, coalesce(created_by->>'kind', ''), coalesce(created_by->>'id', '')
FROM issues WHERE project_key = $1 ORDER BY number`

// afterWOutageObserved is what one stack did with one form. effects is read on W alone, and
// warnings, stored, issues and ownStored on B and H.
type afterWOutageObserved struct {
	status   int
	code     string
	added    map[string]int
	effects  []string
	warnings int
	stored   afterWOutageStored
	issues   []afterWOutageIssue
	// ownStored names each value of the request's own that a stored row holds, by field and side,
	// so no failure prints the value.
	ownStored []string
}

func runIdentifierAfterWOutages(t *testing.T, h *identifierRefusalsHarness) {
	for _, role := range []struct {
		name    string
		input   identifierRoleInput
		mounted bool
	}{
		{"W-outage", h.Inputs.Warning, false},
		{"B-outage", h.Inputs.Base, true},
		{"H-outage", h.Inputs.Head, true},
	} {
		t.Run(role.name, func(t *testing.T) {
			stack := startIdentifierRoleStackWith(t, role.name, role.input, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
			t.Cleanup(func() { stack.stop(t) })
			observed := map[afterWOutageForm]afterWOutageObserved{}
			for _, f := range afterWOutageForms() {
				t.Run(f.name(), func(t *testing.T) {
					observed[f] = afterWOutageSend(t, h, stack, f, role.mounted)
				})
			}
			t.Run("evidence", func(t *testing.T) {
				afterWOutageVerdict(t, stack, role.mounted, observed)
			})
		})
	}
}

func afterWOutageSend(t *testing.T, h *identifierRefusalsHarness, stack *identifierRoleStack, f afterWOutageForm, mounted bool) afterWOutageObserved {
	identifierMemCase(t)
	identifierInventoryNoWToB(t, "after-w-outages sends each build alone: whether a build reads the body's actor.id or labels is decided by its own ordinary and lone-CR answers, which no comparison of builds decides")
	seq := h.caseCounter.Add(1)
	project := fieldRowIsolatedProject(t, stack, "after-w-outages", f.name(), seq)
	path := "/api/v2/projects/" + project + "/legion-outages"
	daemon := "legion-daemon:" + project
	tag := fmt.Sprintf("%06d", seq)
	labelLeft, labelRight := "OUTLBLL"+tag, "OUTLBLR"+tag
	actorID, label := daemon, labelLeft+labelRight
	// own is each value of the request's own, by field and side: the halves of a clean label, and
	// the side tokens of the field's lone-CR value.
	own := map[string]string{"labels[] left": labelLeft, "labels[] right": labelRight}
	var tokens []identifierSideTokenPair
	switch f.field {
	case "actor.id":
		actorID, tokens = afterWOutageValue(f.form, "actor.id", "OUTACTL"+tag, "OUTACTR"+tag)
	case "labels":
		label, tokens = afterWOutageValue(f.form, "labels[]", labelLeft, labelRight)
		own = map[string]string{}
	}
	for _, tok := range tokens {
		if tok.Left != "" {
			own[tok.FieldID+" left"] = tok.Left
		}
		if tok.Right != "" {
			own[tok.FieldID+" right"] = tok.Right
		}
	}
	body, err := json.Marshal(map[string]any{
		"action": "join", "item": 1, "effect": 1, "kind": "start", "subject": project + "-1/task", "episode": 1, "last_error": "launch refused",
		"actor":  map[string]string{"kind": "session", "id": actorID},
		"labels": []string{label},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:         http.MethodPost,
		Path:           path,
		Body:           string(body),
		Headers:        fieldRowDaemonHeaders(t, stack, project, http.MethodPost, path),
		Credential:     credUnauthenticated,
		IdempotencyKey: fmt.Sprintf("after-w-outage-%s-%d", f.name(), seq),
		UserAgent:      h.nextUserAgent("after-w-outage-" + stack.Role + "-" + f.name()),
		SideTokens:     tokens,
	}
	extra := []string{"comments"}
	if mounted {
		extra = append(extra, "core_outage_items", "core_outage_effects")
	}
	stack.openWindow(t, stack.Role+" before after-w-outages "+f.name())
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)
	ans, _, lines := stack.sendBuilt(t, req)
	stack.quiesce(t, stack.Role+" after after-w-outages "+f.name())
	after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)

	obs := afterWOutageObserved{status: ans.status, code: ans.code(), added: map[string]int{}}
	for _, table := range afterWOutageCounted {
		if n := after.Counts[table] - before.Counts[table]; n != 0 {
			obs.added[table] = n
		}
	}
	if !mounted {
		// A keyed refusal may leave the key layer's record of that refusal under the request's own
		// key, and nothing else.
		if n, status, code := actorRowKeyRow(t, stack, req.IdempotencyKey); n > 1 || n == 1 && (status != ans.status || code != ans.code()) {
			t.Errorf("%s %s: the key holds %d row(s), the last %d %q, want at most W's own %d %q refusal", stack.Role, f.name(), n, status, code, ans.status, ans.code())
		}
		obs.effects = identifierSnapshotTableDiffs(before, after, map[string]bool{"request_keys": true, "request_key_steps": true})
		obs.effects = append(obs.effects, identifierSnapshotProbeDiffs(before, after, nil)...)
		obs.effects = append(obs.effects, identifierEventHorizonRefusal(before, after)...)
	} else {
		if identifierEnforcingRole(stack.Input.Role) {
			findings := scanIdentifierLeaks(ans.body, ans.header, lines, identifierLeakScanConfig{CaseID: "after-w-outages/" + stack.Role + "/" + f.name(), Tokens: req.SideTokens})
			t.Logf("after-w outage %s: %s leak scan of the answer and %d log line(s): protected_token_pairs=%d findings=%d", f.name(), stack.Role, len(lines), len(req.SideTokens), len(findings))
			if len(findings) != 0 {
				t.Errorf("%s %s: layered R4 scanner detected leak: %s", stack.Role, f.name(), formatLeakFindingsSummary(findings))
			}
			if identifierRequestHoldsLoneCR(req) {
				places := afterWOutageLoneCRPlaces(ans.body, ans.header, lines)
				t.Logf("after-w outage %s: %s lone-CR scan of the answer and %d log line(s): places=%d", f.name(), stack.Role, len(lines), len(places))
				if len(places) != 0 {
					t.Errorf("%s %s: a lone CR reaches H's answer or the request's log lines at %s", stack.Role, f.name(), strings.Join(places, ", "))
				}
			}
		}
		logs, err := parseDispatchLogOutput([]byte(strings.Join(lines, "\n")))
		if err != nil {
			t.Errorf("%s %s: parse logs: %v", stack.Role, f.name(), err)
		}
		obs.warnings = len(logs.Warnings)
		if ans.status == http.StatusOK {
			var rec struct {
				Project string `json:"project"`
				Item    int64  `json:"item"`
				Issue   string `json:"issue"`
				Ended   bool   `json:"ended"`
			}
			if err := json.Unmarshal(ans.body, &rec); err != nil || rec.Project != project || rec.Item != 1 || rec.Issue == "" || rec.Ended {
				t.Errorf("%s %s: answer %s (err %v), want project %s's open item 1 and its issue", stack.Role, f.name(), string(ans.body), err, project)
			}
		}
		names := map[string]string{}
		var values []string
		for name, value := range own {
			names[strings.ToLower(value)] = name
			values = append(values, strings.ToLower(value))
		}
		var found []string
		s := &obs.stored
		if err := stack.Pool.QueryRow(context.Background(), afterWOutageStoredQuery, project, daemon, values).Scan(
			&s.issues, &s.items, &s.effects, &s.events, &s.comments, &s.otherActors, &s.withCR, &found); err != nil {
			t.Fatalf("%s %s: read project %s's outage: %v", stack.Role, f.name(), project, err)
		}
		for _, value := range found {
			obs.ownStored = append(obs.ownStored, names[value])
		}
		slices.Sort(obs.ownStored)
		rows, err := stack.Pool.Query(context.Background(), afterWOutageIssueQuery, project)
		if err != nil {
			t.Fatalf("%s %s: read project %s's issues: %v", stack.Role, f.name(), project, err)
		}
		for rows.Next() {
			var issue afterWOutageIssue
			var creatorID string
			if err := rows.Scan(&issue.title, &issue.labels, &issue.creatorKind, &creatorID); err != nil {
				rows.Close()
				t.Fatalf("%s %s: read project %s's issue: %v", stack.Role, f.name(), project, err)
			}
			issue.creatorIsDaemon = creatorID == daemon
			obs.issues = append(obs.issues, issue)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s %s: read project %s's issues: %v", stack.Role, f.name(), project, err)
		}
	}
	t.Logf("after-w outage %s: %s (commit %s, built %s), field %q, form %s: status=%d code=%q added=%v effects=%d warnings=%d stored=%+v issues=%v own_stored=%v",
		f.name(), stack.Role, stack.Health.Commit, stack.Input.DispatchCommit, f.field, f.form, obs.status, obs.code, obs.added, len(obs.effects), obs.warnings, obs.stored, obs.issues, obs.ownStored)
	return obs
}

// afterWOutageServerBuilt is each way got's stored outage differs from the join the server
// builds: one issue, item and effect, the issue titled by the server with no label and the
// daemon's session as its creator, no other actor, and no value of the request's own stored.
func afterWOutageServerBuilt(got afterWOutageObserved) []string {
	var problems []string
	if s := got.stored; s.issues != 1 || s.items != 1 || s.effects != 1 {
		problems = append(problems, fmt.Sprintf("stored %d issue(s), %d item(s) and %d effect(s), want the join's one of each", s.issues, s.items, s.effects))
	}
	for _, issue := range got.issues {
		if issue.title != afterWOutageTitle {
			problems = append(problems, fmt.Sprintf("the issue's title is %q, want the server's %q", issue.title, afterWOutageTitle))
		}
		if len(issue.labels) != 0 {
			problems = append(problems, fmt.Sprintf("the issue holds %d label(s), want none: the server builds the issue with no label", len(issue.labels)))
		}
		if issue.creatorKind != "session" || !issue.creatorIsDaemon {
			problems = append(problems, fmt.Sprintf("the issue's creator is kind %q, the daemon's session %t, want the daemon's session", issue.creatorKind, issue.creatorIsDaemon))
		}
	}
	if got.stored.otherActors != 0 {
		problems = append(problems, fmt.Sprintf("%d stored actor(s) are not the daemon's session", got.stored.otherActors))
	}
	if len(got.ownStored) != 0 {
		problems = append(problems, "stored rows hold the request's own "+strings.Join(got.ownStored, ", "))
	}
	return problems
}

func afterWOutageVerdict(t *testing.T, stack *identifierRoleStack, mounted bool, observed map[afterWOutageForm]afterWOutageObserved) {
	forms := afterWOutageForms()
	ordinary, sawOrdinary := observed[forms[0]]
	for _, f := range forms {
		got, ok := observed[f]
		switch {
		case !ok:
			t.Errorf("%s %s: no answer, so the run holds no evidence of the form", stack.Role, f.name())
		case !mounted:
			if got.status != http.StatusNotFound {
				t.Errorf("%s %s: status %d %q, want 404: W mounts no legion-outages route", stack.Role, f.name(), got.status, got.code)
			}
			if len(got.effects) > 0 {
				t.Errorf("%s %s: W's %d %q refusal had effects:\n  %s", stack.Role, f.name(), got.status, got.code, strings.Join(got.effects, "\n  "))
			}
		default:
			if got.status != http.StatusOK {
				t.Errorf("%s %s: status %d %q, want the join's 200: no caller input reaches the route's actor or labels", stack.Role, f.name(), got.status, got.code)
			}
			if got.warnings != 0 {
				t.Errorf("%s %s: %d lone-CR warning(s), want none: the build read the body's %s", stack.Role, f.name(), got.warnings, f.field)
			}
			if got.stored.withCR != 0 {
				t.Errorf("%s %s: %d stored row(s) hold a CR, want none", stack.Role, f.name(), got.stored.withCR)
			}
			for _, problem := range afterWOutageServerBuilt(got) {
				t.Errorf("%s %s: %s: no caller input reaches the route's actor or labels", stack.Role, f.name(), problem)
			}
			if f.field != "" && sawOrdinary && (!maps.Equal(got.added, ordinary.added) || got.stored != ordinary.stored) {
				t.Errorf("%s %s: added %v and stored %+v, want the ordinary join's %v and %+v", stack.Role, f.name(), got.added, got.stored, ordinary.added, ordinary.stored)
			}
		}
	}
}
