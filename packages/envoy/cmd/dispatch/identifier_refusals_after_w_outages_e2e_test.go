//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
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
// the ordinary form and with each lone-CR form in the body's actor.id and in a body label. W,
// which mounts no such route, must refuse every form 404 with no row, event or effect. B and H must
// accept every lone-CR form as they accept the ordinary one: the same answer, the same rows, the
// same actors, no CR stored and no lone-CR warning.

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

func afterWOutageLoneCR(form, clean string) string {
	switch form {
	case "leading":
		return "\r" + clean
	case "interior":
		return clean[:len(clean)/2] + "\r" + clean[len(clean)/2:]
	case "trailing":
		return clean + "\r"
	case "only":
		return "\r"
	}
	panic("afterWOutageLoneCR: unexpected form " + form)
}

// afterWOutageCounted are the tables whose added rows a join's forms must agree on. The workers an
// issue's create starts write others after the answer, at times no two requests share.
var afterWOutageCounted = []string{"issues", "events", "comments", "request_keys", "core_outage_items", "core_outage_effects"}

// afterWOutageStored is what one project's outage left stored: its issue, item and effect rows,
// its issue's events and comments, how many of those name an actor other than the project's daemon
// session, and how many hold a CR in any column.
type afterWOutageStored struct {
	issues, items, effects, events, comments, otherActors, withCR int
}

// row_to_json writes a CR in a text or JSON value as the two characters \r, which the standard
// string '\r' is.
const afterWOutageStoredQuery = `
WITH outage_issues AS (SELECT * FROM issues WHERE project_key = $1),
outage_events AS (SELECT e.* FROM events e JOIN outage_issues i ON i.key = e.issue_key),
outage_comments AS (SELECT c.* FROM comments c JOIN outage_issues i ON i.key = c.issue_key)
SELECT
	(SELECT count(*) FROM outage_issues),
	(SELECT count(*) FROM core_outage_items WHERE project = $1),
	(SELECT count(*) FROM core_outage_effects WHERE project = $1),
	(SELECT count(*) FROM outage_events),
	(SELECT count(*) FROM outage_comments),
	(SELECT count(*) FROM (
		SELECT created_by->>'id' AS id FROM outage_issues
		UNION ALL SELECT actor->>'id' FROM outage_events
		UNION ALL SELECT author->>'id' FROM outage_comments) a WHERE a.id IS DISTINCT FROM $2),
	(SELECT count(*) FROM (
		SELECT row_to_json(i)::text AS v FROM outage_issues i
		UNION ALL SELECT row_to_json(e)::text FROM outage_events e
		UNION ALL SELECT row_to_json(c)::text FROM outage_comments c) r WHERE strpos(r.v, '\r') > 0)`

// afterWOutageObserved is what one stack did with one form. effects is read on W alone, and
// warnings and stored on B and H.
type afterWOutageObserved struct {
	status   int
	code     string
	added    map[string]int
	effects  []string
	warnings int
	stored   afterWOutageStored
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
	actorID, label := daemon, "legion-outage"
	switch f.field {
	case "actor.id":
		actorID = afterWOutageLoneCR(f.form, actorID)
	case "labels":
		label = afterWOutageLoneCR(f.form, label)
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
		s := &obs.stored
		if err := stack.Pool.QueryRow(context.Background(), afterWOutageStoredQuery, project, daemon).Scan(
			&s.issues, &s.items, &s.effects, &s.events, &s.comments, &s.otherActors, &s.withCR); err != nil {
			t.Fatalf("%s %s: read project %s's outage: %v", stack.Role, f.name(), project, err)
		}
	}
	t.Logf("after-w outage %s: %s (commit %s, built %s), field %q, form %s: status=%d code=%q added=%v effects=%d warnings=%d stored=%+v",
		f.name(), stack.Role, stack.Health.Commit, stack.Input.DispatchCommit, f.field, f.form, obs.status, obs.code, obs.added, len(obs.effects), obs.warnings, obs.stored)
	return obs
}

func afterWOutageVerdict(t *testing.T, stack *identifierRoleStack, mounted bool, observed map[afterWOutageForm]afterWOutageObserved) {
	forms := afterWOutageForms()
	ordinary, sawOrdinary := observed[forms[0]]
	if mounted && sawOrdinary && (ordinary.stored.issues != 1 || ordinary.stored.items != 1 || ordinary.stored.effects != 1) {
		t.Errorf("%s ordinary: stored %+v, want the join's one issue, item and effect, or the ordinary twin reaches no write", stack.Role, ordinary.stored)
	}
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
			if f.field != "" && sawOrdinary && (!maps.Equal(got.added, ordinary.added) || got.stored != ordinary.stored) {
				t.Errorf("%s %s: added %v and stored %+v, want the ordinary join's %v and %+v", stack.Role, f.name(), got.added, got.stored, ordinary.added, ordinary.stored)
			}
		}
	}
}
