package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func keptRelationshipRequest(t *testing.T, rig *privateProjectRig, authorized bool, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if authorized {
		text, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request = httptest.NewRequest(method, path, bytes.NewReader(text))
		request.Header = asUser(brokerTestPerson)
		request.Header.Set("Content-Type", "application/json")
	} else {
		request = rig.caller.presenting(t, method, path, scopedToken, body)
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return rig.serve(request)
}

func requireKeptRelationshipIssue(t *testing.T, before, after []byte, want []string) {
	t.Helper()
	var original, projected map[string]json.RawMessage
	if err := json.Unmarshal(before, &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after, &projected); err != nil {
		t.Fatal(err)
	}
	requireIssueWaits(t, "the kept reply", projected, want)
	for _, field := range []string{"parent", "priority_from"} {
		if string(projected[field]) != "null" {
			t.Errorf("the kept reply still names its hidden %s: %s", field, after)
		}
	}
	var issue model.Issue
	if err := json.Unmarshal(after, &issue); err != nil {
		t.Fatal(err)
	}
	if issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 {
		t.Errorf("the kept reply lost its inherited priority: %s", after)
	}
	for field, value := range original {
		switch field {
		case "parent", "priority_from", "blocked_by", "needs", "components", "needs_change":
			continue
		}
		if !bytes.Equal(projected[field], value) {
			t.Errorf("the projection changed the cached bytes of %s: got %s, want %s", field, projected[field], value)
		}
	}
	var originalComponents, projectedComponents map[string]json.RawMessage
	if err := json.Unmarshal(original["components"], &originalComponents); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(projected["components"], &projectedComponents); err != nil {
		t.Fatal(err)
	}
	for field, value := range originalComponents {
		if field != "inherited_from" && !bytes.Equal(projectedComponents[field], value) {
			t.Errorf("the projection changed the cached component %s: got %s, want %s", field, projectedComponents[field], value)
		}
	}
}

func TestKeptIssueRepliesFilterRelationshipsMadePrivate(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			parent := rig.issue(t, privateTestProject, "Priority parent that becomes private", map[string]any{"priority": 1})
			hidden := rig.issue(t, privateTestProject, "Dependency that becomes private", nil)
			visible := rig.issue(t, brokerTestProject, "Dependency that stays visible", nil)
			type kept struct {
				name, method, path, key string
				body                    map[string]any
				authorized              bool
				initial                 *httptest.ResponseRecorder
			}
			var replies []kept
			keys := []string{parent, hidden, visible}
			for _, operation := range []string{"create", "patch", "claim", "release", "status change"} {
				for _, authorized := range []bool{true, false} {
					name := fmt.Sprintf("%s authorized=%t", operation, authorized)
					fields := map[string]any{"parent": parent, "needs": []string{hidden, visible}, "labels": []string{"retained"}}
					call := kept{name: name, authorized: authorized, key: uuid.NewString(), method: http.MethodPost}
					base := "/api/" + version + "/issues"
					if operation == "create" {
						call.path, call.body = base, fields
						fields["project"], fields["title"], fields["force"] = brokerTestProject, name, true
					} else {
						if operation == "patch" {
							fields["needs"] = []string{visible}
						}
						issue := rig.issue(t, brokerTestProject, name, fields)
						keys = append(keys, issue)
						call.path, call.body = base+"/"+issue, map[string]any{}
						switch operation {
						case "patch":
							call.method, call.body = http.MethodPatch, map[string]any{"title": "Renamed " + name, "needs_add": []string{hidden}}
						case "claim", "release":
							call.path += "/claim"
							if operation == "release" {
								requireTaken(t, "claim before the keyed release", keptRelationshipRequest(t, rig, authorized, http.MethodPost, "/api/v1/issues/"+issue+"/claim", uuid.NewString(), map[string]any{}), http.StatusOK)
								call.method = http.MethodDelete
							} else if version == "v2" {
								call.method = http.MethodPut
							}
						case "status change":
							call.body = map[string]any{"status": "in_progress", "include_children": true}
							if version == "v1" {
								call.path += "/status-change"
							} else {
								call.method = http.MethodPatch
							}
						}
					}
					call.initial = keptRelationshipRequest(t, rig, authorized, call.method, call.path, call.key, call.body)
					status := http.StatusOK
					if operation == "create" {
						status = http.StatusCreated
					}
					requireTaken(t, "keep "+name, call.initial, status)
					if operation == "create" {
						keys = append(keys, decodeBody[model.Issue](t, call.initial).Key)
					}
					original := call.initial.Body.Bytes()
					if operation == "status change" {
						original = decodeBody[map[string]json.RawMessage](t, call.initial)["issue"]
					}
					var issue model.Issue
					if err := json.Unmarshal(original, &issue); err != nil {
						t.Fatal(err)
					}
					if issue.Parent == nil || *issue.Parent != parent || !slices.Contains(issue.Needs, hidden) || !slices.Contains(issue.Needs, visible) {
						t.Fatalf("the public reply lacks the relationships under test: %s", call.initial.Body)
					}
					replies = append(replies, call)
				}
			}
			rig.makePrivate(t)
			before := rig.written(t, keys...)
			for _, call := range replies {
				t.Run(call.name, func(t *testing.T) {
					replayed := keptRelationshipRequest(t, rig, call.authorized, call.method, call.path, call.key, call.body)
					requireTaken(t, "replay the kept answer", replayed, call.initial.Code)
					if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
						t.Fatalf("the request ran instead of replaying: %s", replayed.Body)
					}
					if call.authorized {
						if !bytes.Equal(replayed.Body.Bytes(), call.initial.Body.Bytes()) {
							t.Errorf("the authorized replay changed cached bytes: got %s, want %s", replayed.Body, call.initial.Body)
						}
						return
					}
					for _, key := range []string{parent, hidden} {
						if strings.Contains(replayed.Body.String(), key) {
							t.Errorf("the kept reply disclosed hidden relationship %s: %s", key, replayed.Body)
						}
					}
					original, projected := call.initial.Body.Bytes(), replayed.Body.Bytes()
					if strings.HasPrefix(call.name, "status change") {
						full := decodeBody[map[string]json.RawMessage](t, call.initial)
						got := decodeBody[map[string]json.RawMessage](t, replayed)
						original, projected = full["issue"], got["issue"]
						var oldEntries, entries []json.RawMessage
						if err := json.Unmarshal(full["changed"], &oldEntries); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(got["changed"], &entries); err != nil || len(entries) != 1 || len(oldEntries) != 1 {
							t.Fatalf("the kept status reply lost its committed entry: %s, err %v", replayed.Body, err)
						}
						var oldEntry, entry map[string]json.RawMessage
						if err := json.Unmarshal(oldEntries[0], &oldEntry); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(entries[0], &entry); err != nil {
							t.Fatal(err)
						}
						if string(entry["parent"]) != "null" || !bytes.Equal(entry["key"], oldEntry["key"]) {
							t.Errorf("the kept status entry lost its identity or exposed its parent: %s", entries[0])
						}
						for field, value := range oldEntry {
							if field != "parent" && field != "issue" && !bytes.Equal(entry[field], value) {
								t.Errorf("the projection changed the cached status entry %s: got %s, want %s", field, entry[field], value)
							}
						}
						requireKeptRelationshipIssue(t, oldEntry["issue"], entry["issue"], []string{visible})
					}
					requireKeptRelationshipIssue(t, original, projected, []string{visible})
					if strings.HasPrefix(call.name, "patch") {
						change := decodeBody[issuePatchAnswer](t, replayed).NeedsChange
						if change == nil || len(change.Added) != 0 || len(change.Removed) != 0 {
							t.Errorf("the kept patch disclosed its now-private dependency change: %s", replayed.Body)
						}
					}
				})
			}
			if after := rig.written(t, keys...); after != before {
				t.Errorf("replaying changed stored issues or repeated write effects: before %s, after %s", before, after)
			}
		})
	}
}

func TestKeptStatusChangeRepliesOmitChildrenMadePrivate(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			blocker := rig.issue(t, privateTestProject, "Dependency of the changed children", nil)
			visibleBlocker := rig.issue(t, brokerTestProject, "Visible dependency of the changed children", nil)
			type kept struct {
				authorized                        bool
				named, hidden, visible, path, key string
				initial                           *httptest.ResponseRecorder
			}
			var replies []kept
			keys := []string{blocker, visibleBlocker}
			body := map[string]any{"status": "todo", "include_children": true}
			for _, authorized := range []bool{true, false} {
				named := rig.issue(t, brokerTestProject, "Visible root", map[string]any{"priority": 1})
				hidden := rig.issue(t, privateTestProject, "Child title that must disappear", map[string]any{"parent": named})
				visible := rig.issue(t, brokerTestProject, "Child title that must remain", map[string]any{"parent": named, "needs": []string{blocker, visibleBlocker}})
				keys = append(keys, named, hidden, visible)
				method, path := http.MethodPost, "/api/v1/issues/"+named+"/status-change"
				if version == "v2" {
					method, path = http.MethodPatch, "/api/v2/issues/"+named
				}
				key := uuid.NewString()
				initial := keptRelationshipRequest(t, rig, authorized, method, path, key, body)
				requireTaken(t, "keep the child status changes", initial, http.StatusOK)
				answer := decodeBody[statusChangeAnswer](t, initial)
				if len(answer.Changed) != 3 || !slices.ContainsFunc(answer.Changed, func(entry statusChangeEntry) bool {
					return entry.Key == hidden && entry.Issue != nil && entry.Issue.Title == "Child title that must disappear"
				}) {
					t.Fatalf("the original reply lacks its changed child identity and title: %s", initial.Body)
				}
				replies = append(replies, kept{authorized, named, hidden, visible, path, key, initial})
			}
			rig.makePrivate(t)
			before := rig.written(t, keys...)
			for _, call := range replies {
				method := http.MethodPost
				if version == "v2" {
					method = http.MethodPatch
				}
				replayed := keptRelationshipRequest(t, rig, call.authorized, method, call.path, call.key, body)
				requireTaken(t, "replay the child status changes", replayed, http.StatusOK)
				if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("the child changes did not replay: %s", replayed.Body)
				}
				if call.authorized {
					if !bytes.Equal(replayed.Body.Bytes(), call.initial.Body.Bytes()) {
						t.Errorf("the authorized child replay changed cached bytes: got %s, want %s", replayed.Body, call.initial.Body)
					}
					continue
				}
				for _, hidden := range []string{call.hidden, blocker, "Child title that must disappear"} {
					if strings.Contains(replayed.Body.String(), hidden) {
						t.Errorf("the kept status reply disclosed %q: %s", hidden, replayed.Body)
					}
				}
				answer := decodeBody[statusChangeAnswer](t, replayed)
				if answer.Issue.Key != call.named || len(answer.Changed) != 2 {
					t.Fatalf("the kept status reply lost visible changes: %s", replayed.Body)
				}
				for _, key := range []string{call.named, call.visible} {
					index := slices.IndexFunc(answer.Changed, func(entry statusChangeEntry) bool { return entry.Key == key })
					if index < 0 || answer.Changed[index].Issue == nil || answer.Changed[index].Issue.Status != "todo" {
						t.Fatalf("the kept status reply lost the committed issue %s: %s", key, replayed.Body)
					}
					entry := answer.Changed[index]
					if key == call.visible && (entry.Parent == nil || *entry.Parent != call.named || entry.Issue.Title != "Child title that must remain" ||
						!slices.Equal(entry.Issue.Needs, []string{visibleBlocker}) || !slices.Equal(entry.Issue.BlockedBy, []string{visibleBlocker}) ||
						entry.Issue.ResolvedPriority == nil || *entry.Issue.ResolvedPriority != 1) {
						t.Errorf("the kept child entry lost its visible parent, title, dependency or inherited priority: %s", replayed.Body)
					}
				}
			}
			if after := rig.written(t, keys...); after != before {
				t.Errorf("replaying repeated child status effects: before %s, after %s", before, after)
			}
		})
	}
}

func TestKeptIssueRepliesOmitUnverifiedRelationshipArrays(t *testing.T) {
	t.Parallel()
	for _, statusChange := range []bool{false, true} {
		t.Run(fmt.Sprintf("status_change=%t", statusChange), func(t *testing.T) {
			lost := &failingStatement{marker: "select k.key from unnest($1::text[]) with ordinality"}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: lost})
			parent := rig.issue(t, privateTestProject, "Unverified priority parent", map[string]any{"priority": 1})
			hidden := rig.issue(t, privateTestProject, "Unverified hidden dependency", nil)
			visible := rig.issue(t, brokerTestProject, "Unverified visible dependency", nil)
			issue := rig.issue(t, brokerTestProject, "Committed issue", map[string]any{"parent": parent, "needs": []string{hidden, visible}})
			method, path, body := http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Committed renamed issue"}
			if statusChange {
				method, path, body = http.MethodPost, path+"/status-change", map[string]any{"status": "in_progress"}
			}
			key := uuid.NewString()
			initial := keptRelationshipRequest(t, rig, false, method, path, key, body)
			requireTaken(t, "keep the committed answer", initial, http.StatusOK)
			if !strings.Contains(initial.Body.String(), hidden) || !strings.Contains(initial.Body.String(), visible) {
				t.Fatalf("the original reply lacks the dependencies under test: %s", initial.Body)
			}
			rig.makePrivate(t)
			before, failures := rig.written(t, issue), lost.failed.Load()
			replayed := keptRelationshipRequest(t, rig, false, method, path, key, body)
			requireTaken(t, "replay without unverified relationships", replayed, http.StatusOK)
			if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || lost.failed.Load() != failures+1 {
				t.Fatalf("replay did not perform exactly one failed visibility lookup: failures %d, answer %s", lost.failed.Load()-failures, replayed.Body)
			}
			for _, key := range []string{parent, hidden, visible} {
				if strings.Contains(replayed.Body.String(), key) {
					t.Errorf("the kept reply disclosed unverified relationship %s: %s", key, replayed.Body)
				}
			}
			original, projected := initial.Body.Bytes(), replayed.Body.Bytes()
			if statusChange {
				original = decodeBody[map[string]json.RawMessage](t, initial)["issue"]
				projected = decodeBody[map[string]json.RawMessage](t, replayed)["issue"]
				if changed := decodeBody[statusChangeAnswer](t, replayed).Changed; changed == nil || len(changed) != 0 {
					t.Errorf("the kept reply disclosed unverified changed entries: %s", replayed.Body)
				}
			}
			requireKeptRelationshipIssue(t, original, projected, []string{})
			if after := rig.written(t, issue); after != before {
				t.Errorf("the failed visibility lookup repeated a committed write: before %s, after %s", before, after)
			}
		})
	}
}
