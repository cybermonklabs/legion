//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	apicore "github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/prioritystore"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestAdvancesRelation(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	apitest.CreateTestProject(t, handler, "CORE")
	apitest.CreateTestProject(t, handler, "OPS")
	priority := apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "cut-the-queue", "title": "Cut the queue", "owner": "alice",
	}, "alice").ID

	core := apitest.CreateIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Daemon work", "advances": []string{priority},
	}, "alice")
	ops := apitest.CreateIssue(t, handler, map[string]any{
		"project": "OPS", "title": "Runner work", "advances": []string{priority},
	}, "bob")
	for _, issue := range []model.Issue{core, ops} {
		if got := apitest.AdvanceEntries(issue.Advances); !slices.Equal(got, []string{priority + " own"}) {
			t.Fatalf("%s advances %v on the write's answer, want its own relation to %s", issue.Key, got, priority)
		}
		read := apitest.ReadIssue(t, handler, issue.Key, "alice")
		if got := apitest.AdvanceEntries(read.Advances); !slices.Equal(got, []string{priority + " own"}) {
			t.Fatalf("%s advances %v when read back, want its own relation to %s", issue.Key, got, priority)
		}
		if read.AdvancesRevision == 0 {
			t.Fatalf("%s answers no advances revision, want the log position of its newest relation", issue.Key)
		}
		if row := apitest.ListedIssue(t, handler, "project="+read.Project, read.Key); !slices.Equal(
			apitest.AdvanceEntries(row.Advances), []string{priority + " own"}) {
			t.Fatalf("%s's listing row advances %v, want its own relation to %s", issue.Key, apitest.AdvanceEntries(row.Advances), priority)
		}
	}
	if keys := apitest.ListedIssueKeys(t, handler, "advances="+priority); !slices.Equal(
		keys, []string{core.Key, ops.Key}) && !slices.Equal(keys, []string{ops.Key, core.Key}) {
		t.Fatalf("the issues advancing %s = %v, want both projects' work", priority, keys)
	}

	before := priorityTupleRows(t, database)
	apitest.ChangeIssue(t, handler, ops.Key, map[string]any{
		"advances": []string{}, "advances_revision": apitest.ReadIssue(t, handler, ops.Key, "alice").AdvancesRevision,
	}, "bob")
	after := priorityTupleRows(t, database)
	if len(after) != len(before)+1 {
		t.Fatalf("the log holds %d rows after the retraction, want %d: a retraction appends one row", len(after), len(before)+1)
	}
	for seq, row := range before {
		switch held, there := after[seq]; {
		case !there:
			t.Fatalf("the retraction deleted the tuple at seq %d: %s", seq, row)
		case held != row:
			t.Fatalf("the retraction updated the tuple at seq %d: %s, was %s", seq, held, row)
		}
	}
	if got := apitest.AdvanceEntries(apitest.ReadIssue(t, handler, ops.Key, "alice").Advances); len(got) != 0 {
		t.Fatalf("%s advances %v after the retraction, want nothing", ops.Key, got)
	}
	if keys := apitest.ListedIssueKeys(t, handler, "advances="+priority); !slices.Equal(keys, []string{core.Key}) {
		t.Fatalf("the issues advancing %s = %v, want %s alone", priority, keys, core.Key)
	}
	if keys := apitest.ListedIssueKeys(t, handler, "project=OPS&advances=none"); !slices.Contains(keys, ops.Key) {
		t.Fatalf("the work advancing no priority = %v, want %s among it", keys, ops.Key)
	}

	history, err := prioritystore.History(ctx, database.Pool, prioritystore.KindIssue, ops.Key, prioritystore.RelationAdvances)
	if err != nil {
		t.Fatalf("read %s's advances history: %v", ops.Key, err)
	}
	if len(history) != 2 {
		t.Fatalf("%s's advances history holds %d acts, want the statement and the retraction", ops.Key, len(history))
	}
	stated, ended := history[0], history[1]
	if !stated.Asserted || ended.Asserted {
		t.Fatalf("the history = asserted %v then %v, want the statement then the retraction", stated.Asserted, ended.Asserted)
	}
	for _, act := range history {
		if act.ToID != priority || act.ToKind != prioritystore.KindPriority || act.FromID != ops.Key {
			t.Fatalf("an act of the history names %s/%s → %s/%s, want %s advancing %s",
				act.FromKind, act.FromID, act.ToKind, act.ToID, ops.Key, priority)
		}
		if act.At.IsZero() {
			t.Fatalf("an act of the history carries no moment: %+v", act)
		}
	}
	if !ended.At.After(stated.At) && !ended.At.Equal(stated.At) {
		t.Fatalf("the retraction's moment %v is before the statement's %v", ended.At, stated.At)
	}
	if stated.Who != (model.Actor{Kind: "user", ID: "bob", Proven: true}) || ended.Who != (model.Actor{Kind: "user", ID: "bob", Proven: true}) {
		t.Fatalf("the acts were written by %+v and %+v, want the person who wrote them", stated.Who, ended.Who)
	}

	goneID := apitest.CreateTestPriority(t, handler, map[string]any{"id": "ship-it-later", "title": "Ship it later"}, "alice").ID
	if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/priorities/"+goneID, nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete the priority: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	twentyOne := make([]string, 0, contracts.MaxIssueAdvances+1)
	for index := range contracts.MaxIssueAdvances + 1 {
		id := fmt.Sprintf("goal-%02d", index)
		twentyOne = append(twentyOne, apitest.CreateTestPriority(t, handler, map[string]any{
			"id": id, "title": fmt.Sprintf("Goal %02d", index),
		}, "alice").ID)
	}
	for name, body := range map[string]map[string]any{
		"a priority whose state is gone": {"project": "CORE", "title": "Under a dead goal", "advances": []string{goneID}},
		"an id no priority carries":      {"project": "CORE", "title": "Under no goal", "advances": []string{"no-such-priority"}},
		"more priorities than one issue holds": {
			"project": "CORE", "title": "Under every goal", "advances": twentyOne,
		},
	} {
		body["force"] = true
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
		if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.AdvancesInput.Name() {
			t.Fatalf("a write naming %s: status=%d code=%s error=%q, want 400 %s",
				name, refused.Code, code, text, apicode.AdvancesInput.Name())
		}
	}
	capped := apitest.CreateIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Under twenty goals", "force": true,
		"advances": twentyOne[:contracts.MaxIssueAdvances],
	}, "alice")
	if len(capped.Advances) != contracts.MaxIssueAdvances {
		t.Fatalf("the issue holds %d relations, want %d", len(capped.Advances), contracts.MaxIssueAdvances)
	}
	refuseAdvancesOnAnIssueNobodyHas(t, database, priority)

	second := apitest.CreateTestPriority(t, handler, map[string]any{"id": "hold-the-line", "title": "Hold the line"}, "alice").ID
	revision := apitest.ReadIssue(t, handler, core.Key, "alice").AdvancesRevision
	whole := map[string]any{"advances": []string{priority, second}, "advances_revision": revision}
	apitest.ChangeIssue(t, handler, core.Key, whole, "alice")
	again := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+core.Key, whole, "alice")
	if code, text := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != apicode.AdvancesRevision.Name() {
		t.Fatalf("the same write at the same revision: status=%d code=%s error=%q, want 409 %s",
			again.Code, code, text, apicode.AdvancesRevision.Name())
	}
	if got := apitest.AdvanceEntries(apitest.ReadIssue(t, handler, core.Key, "alice").Advances); !slices.Equal(got,
		[]string{priority + " own", second + " own"}) && !slices.Equal(got, []string{second + " own", priority + " own"}) {
		t.Fatalf("%s advances %v after the refused second write, want the set the first wrote", core.Key, got)
	}

	parent := apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": "The parent", "force": true}, "alice")
	blocker := apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": "The blocker", "force": true}, "alice")
	child := apitest.CreateIssue(t, handler, map[string]any{
		"project": "CORE", "title": "The child", "force": true,
		"parent": parent.Key, "blocked_by": []string{blocker.Key}, "repo": "acme/widgets",
		"components": map[string]any{"mode": "none", "reason": "process"},
	}, "alice")
	if child.Parent == nil || *child.Parent != parent.Key || !slices.Equal(child.BlockedBy, []string{blocker.Key}) {
		t.Fatalf("the child stands under %v behind %v, want %s and %s", child.Parent, child.BlockedBy, parent.Key, blocker.Key)
	}
	if child.Repo == nil || *child.Repo != "acme/widgets" || child.Components.Mode != "none" {
		t.Fatalf("the child's repository is %v and its components %+v, want acme/widgets and mode none", child.Repo, child.Components)
	}
	written := apitest.ChangeIssue(t, handler, child.Key, map[string]any{
		"advances": []string{priority}, "advances_revision": child.AdvancesRevision,
	}, "alice")
	if got := apitest.AdvanceEntries(written.Advances); !slices.Equal(got, []string{priority + " own"}) {
		t.Fatalf("the child advances %v, want its own relation to %s", got, priority)
	}
	if !apicore.StringPointersEqualForTest(written.Parent, child.Parent) || !slices.Equal(written.BlockedBy, child.BlockedBy) {
		t.Fatalf("the write moved the parent to %v and the blockers to %v, want %v and %v",
			written.Parent, written.BlockedBy, child.Parent, child.BlockedBy)
	}
	if !apicore.StringPointersEqualForTest(written.Repo, child.Repo) || !apicore.StringPointersEqualForTest(written.ResolvedRepo, child.ResolvedRepo) {
		t.Fatalf("the write moved the repository to %v (resolved %v), want %v (%v)",
			written.Repo, written.ResolvedRepo, child.Repo, child.ResolvedRepo)
	}
	if !issuekit.IssueComponentsEqualForTest(written.Components, child.Components) {
		t.Fatalf("the write moved the components to %+v, want %+v", written.Components, child.Components)
	}
	kind, payload := newestIssueEvent(t, database, child.Key)
	if kind != "issue.updated" {
		t.Fatalf("the newest event of %s is %q, want the issue.updated the write emitted", child.Key, kind)
	}
	named, isList := payload["changed"].([]any)
	if !isList {
		t.Fatalf("the issue.updated names no changed list: %v", payload["changed"])
	}
	changed := make([]string, 0, len(named))
	for _, field := range named {
		changed = append(changed, fmt.Sprint(field))
	}
	if !slices.Contains(changed, "advances") {
		t.Fatalf("the issue.updated's changed list = %v, want it to name advances", changed)
	}
	for _, field := range []string{"parent", "blocked_by", "repo", "components"} {
		if slices.Contains(changed, field) {
			t.Fatalf("the issue.updated's changed list names %s: %v, want advances alone", field, changed)
		}
	}
}

func TestAdvancesRelationRevisionIsExactAndRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	first := apitest.CreateTestPriority(t, handler, map[string]any{"id": "ship-the-thing", "title": "Ship the thing"}, "alice").ID
	second := apitest.CreateTestPriority(t, handler, map[string]any{"id": "keep-it-up", "title": "Keep it up"}, "alice").ID

	subject := apitest.CreateIssue(t, handler, map[string]any{
		"project": "CORE", "title": "The subject", "force": true, "advances": []string{first},
	}, "alice")
	later := apitest.CreateIssue(t, handler, map[string]any{
		"project": "CORE", "title": "The issue written after it", "force": true, "advances": []string{first},
	}, "alice")
	held := apitest.ReadIssue(t, handler, subject.Key, "alice")
	if later.AdvancesRevision <= held.AdvancesRevision {
		t.Fatalf("%s's revision is %d and %s's is %d, want the later issue's to stand above it",
			later.Key, later.AdvancesRevision, subject.Key, held.AdvancesRevision)
	}
	for name, revision := range map[string]int64{
		"another issue's revision": later.AdvancesRevision,
		"a revision no tuple drew": later.AdvancesRevision + 1000,
	} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+subject.Key, map[string]any{
			"advances": []string{second}, "advances_revision": revision,
			"title": "Renamed by a write that must not land", "status": "backlog", "labels": []string{"moved"},
		}, "alice")
		code, text := testserver.RefusalOf(t, refused)
		if refused.Code != http.StatusConflict || code != apicode.AdvancesRevision.Name() {
			t.Fatalf("a write carrying %s: status=%d code=%s error=%q, want 409 %s",
				name, refused.Code, code, text, apicode.AdvancesRevision.Name())
		}
		if !strings.Contains(text, fmt.Sprint(held.AdvancesRevision)) {
			t.Fatalf("the refusal of %s is %q, want it to name the revision the issue holds, %d",
				name, text, held.AdvancesRevision)
		}
		after := apitest.ReadIssue(t, handler, subject.Key, "alice")
		if got := apitest.AdvanceEntries(after.Advances); !slices.Equal(got, []string{first + " own"}) {
			t.Fatalf("%s advances %v after the write carrying %s, want the set it held", subject.Key, got, name)
		}
		if after.Title != held.Title || after.Status != held.Status || !slices.Equal(after.Labels, held.Labels) {
			t.Fatalf("the write carrying %s moved the issue to %q/%q/%v, want %q/%q/%v",
				name, after.Title, after.Status, after.Labels, held.Title, held.Status, held.Labels)
		}
		if !after.UpdatedAt.Equal(held.UpdatedAt) {
			t.Fatalf("the write carrying %s stamped updated_at %v, want the %v it held",
				name, after.UpdatedAt, held.UpdatedAt)
		}
	}

	apitest.ChangeIssue(t, handler, subject.Key, map[string]any{
		"advances": []string{second}, "advances_revision": held.AdvancesRevision,
	}, "alice")
	if got := apitest.AdvanceEntries(apitest.ReadIssue(t, handler, subject.Key, "alice").Advances); !slices.Equal(got, []string{second + " own"}) {
		t.Fatalf("%s advances %v after the accepted write, want %s alone", subject.Key, got, second)
	}
}

// refuseAdvancesOnAnIssueNobodyHas reads the fourth refusal of the field: a relation stated on an
func refuseAdvancesOnAnIssueNobodyHas(t *testing.T, database *store.Store, priority string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open a transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	err = issuekit.WriteIssueAdvancesForTest(ctx, tx, "CORE-9999", nil, []string{priority},
		model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC())
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) {
		t.Fatalf("a relation on an issue nobody has answered %v, want a refusal", err)
	}
	if refusal.Code.V1Name() != apicode.AdvancesInput.V1Name() || refusal.Code.V1Status() != http.StatusBadRequest {
		t.Fatalf("the refusal = %d %s %q, want 400 %s", refusal.Code.V1Status(), refusal.Code.V1Name(), refusal.Message, apicode.AdvancesInput.V1Name())
	}
	if !strings.Contains(refusal.Message, "CORE-9999") {
		t.Fatalf("the refusal %q does not name the issue", refusal.Message)
	}
}

func TestAResentAdvanceAppendsOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	priority := apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "cut-the-queue", "title": "Cut the queue",
	}, "alice").ID
	issue := apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": "Daemon work"}, "alice").Key

	for _, request := range []string{"first request", "same request sent again"} {
		written := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"advances": []string{priority}}, "alice")
		if written.Code != http.StatusOK {
			t.Fatalf("the %s: status=%d body=%s", request, written.Code, written.Body.String())
		}
		acts, err := prioritystore.History(t.Context(), database.Pool, prioritystore.KindIssue, issue, prioritystore.RelationAdvances)
		if err != nil {
			t.Fatalf("read %s's advances history: %v", issue, err)
		}
		if len(acts) != 1 || !acts[0].Asserted || acts[0].ToID != priority {
			t.Fatalf("after the %s the log holds %+v, want the one tuple that %s advances %s", request, acts, issue, priority)
		}
	}
}

func priorityTupleRows(t *testing.T, database *store.Store) map[int64]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select seq, from_kind || '/' || from_id || ' ' || kind || ' ' || to_kind || '/' || to_id ||
			' at ' || at || ' by ' || who::text || ' event ' || source_event || ' asserted ' || asserted
		from priority_tuples order by seq
	`)
	if err != nil {
		t.Fatalf("read the priority tuples: %v", err)
	}
	log := map[int64]string{}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var written string
		if err := rows.Scan(&seq, &written); err != nil {
			t.Fatalf("read a priority tuple: %v", err)
		}
		log[seq] = written
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the priority tuples: %v", err)
	}
	if len(log) == 0 {
		t.Fatal("the log holds no tuple; a reading of it proves nothing")
	}
	return log
}

func newestIssueEvent(t *testing.T, database *store.Store, key string) (string, map[string]any) {
	t.Helper()
	var kind string
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select type, payload from events where issue_key = $1 order by id desc limit 1
	`, key).Scan(&kind, &raw); err != nil {
		t.Fatalf("read %s's newest event: %v", key, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode %s's newest event: %v", key, err)
	}
	return kind, payload
}
