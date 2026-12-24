//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "after-w-outages",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierAfterWOutages,
	})
}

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

const afterWOutageTitle = "Legion outage 1"

var afterWOutageCounted = []string{"issues", "events", "comments", "request_keys", "core_outage_items", "core_outage_effects"}

type afterWOutageStored struct {
	issues, items, effects, events, comments, otherActors, withCR int
}

type afterWOutageIssue struct {
	title           string
	labels          []string
	creatorKind     string
	creatorIsDaemon bool
}

func (i afterWOutageIssue) String() string {
	return fmt.Sprintf("[title=%q labels=%d creator_kind=%q creator_is_daemon=%t]", i.title, len(i.labels), i.creatorKind, i.creatorIsDaemon)
}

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

type afterWOutageObserved struct {
	status    int
	code      string
	added     map[string]int
	effects   []string
	warnings  int
	stored    afterWOutageStored
	issues    []afterWOutageIssue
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
		if n, status, code := actorRowKeyRow(t, stack, req.IdempotencyKey); n > 1 || n == 1 && (status != ans.status || code != ans.code()) {
			t.Errorf("%s %s: the key holds %d row(s), the last %d %q, want at most W's own %d %q refusal", stack.Role, f.name(), n, status, code, ans.status, ans.code())
		}
		obs.effects = identifierSnapshotTableDiffs(before, after, map[string]bool{"request_keys": true, "request_key_steps": true})
		obs.effects = append(obs.effects, identifierSnapshotProbeDiffs(before, after, nil)...)
		obs.effects = append(obs.effects, identifierEventHorizonRefusal(before, after)...)
	} else {
		if identifierEnforcingRole(stack.Input.Role) {
			identifierLeakScan(t, "after-w-outages/"+stack.Role+"/"+f.name(), req, ans, lines, req.SideTokens)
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
