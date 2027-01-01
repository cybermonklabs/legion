//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

type IssueNames map[string]string

func (n IssueNames) Name(key string) string {
	if name, named := n[key]; named {
		return name + " (" + key + ")"
	}
	return key
}

func (n IssueNames) KeyName(key string) string {
	if key == "" {
		return "none"
	}
	return n.Name(key)
}

func (n IssueNames) Reads(want apitest.ResolvedWant) string {
	switch {
	case want.Resolved == nil:
		return "none"
	case want.From == "":
		return "P" + apitest.PriorityName(want.Resolved) + ", its own"
	default:
		return "P" + apitest.PriorityName(want.Resolved) + " from " + n.Name(want.From)
	}
}

func (n IssueNames) RequireResolvedAs(t *testing.T, reader string, want apitest.ResolvedWant, own, resolved *int, from *string) {
	t.Helper()
	if apitest.PriorityName(own) != apitest.PriorityName(want.Own) {
		t.Errorf("%s: %s has priority %s, want its own, %s", reader, n.Name(want.Key), apitest.PriorityName(own), apitest.PriorityName(want.Own))
	}
	if apitest.PriorityName(resolved) != apitest.PriorityName(want.Resolved) {
		t.Errorf("%s: %s has resolved_priority %s, want %s", reader, n.Name(want.Key), apitest.PriorityName(resolved), n.Reads(want))
	}
	got := ""
	if from != nil {
		got = *from
	}
	if got != want.From {
		t.Errorf("%s: %s has priority_from %s, want %s", reader, n.Name(want.Key), n.KeyName(got), n.KeyName(want.From))
	}
}

type ResolvedSeed struct {
	IssueNames
	A, C, G, C0, M2, M2c, B, M0, M0c, N, Nc, Q, X string
}

func SeedResolvedPriorities(t *testing.T, handler http.Handler, project, other string) ResolvedSeed {
	t.Helper()
	seed := ResolvedSeed{IssueNames: IssueNames{}}
	file := func(name, in, parent string, priority *int) string {
		t.Helper()
		return FileNamed(t, handler, seed.IssueNames, name, in, parent, priority)
	}
	seed.A = file("A", project, "", new(0))
	seed.C = file("C", project, seed.A, nil)
	seed.G = file("G", project, seed.C, nil)
	seed.C0 = file("C0", project, seed.A, new(0))
	seed.M2 = file("M2", project, seed.A, new(2))
	seed.M2c = file("M2c", project, seed.M2, nil)
	seed.B = file("B", project, "", new(1))
	seed.M0 = file("M0", project, seed.B, new(0))
	seed.M0c = file("M0c", project, seed.M0, nil)
	seed.N = file("N", project, "", nil)
	seed.Nc = file("Nc", project, seed.N, nil)
	seed.Q = file("Q", other, "", new(1))
	seed.X = file("X", project, seed.Q, nil)
	return seed
}

func (s ResolvedSeed) Wants() []apitest.ResolvedWant {
	return []apitest.ResolvedWant{
		{Key: s.A, Own: new(0), Resolved: new(0)},
		{Key: s.C, Resolved: new(0), From: s.A},
		{Key: s.G, Resolved: new(0), From: s.A},
		{Key: s.C0, Own: new(0), Resolved: new(0)},
		{Key: s.M2, Own: new(2), Resolved: new(2)},
		{Key: s.M2c, Resolved: new(2), From: s.M2},
		{Key: s.B, Own: new(1), Resolved: new(1)},
		{Key: s.M0, Own: new(0), Resolved: new(0)},
		{Key: s.M0c, Resolved: new(0), From: s.M0},
		{Key: s.N},
		{Key: s.Nc},
		{Key: s.Q, Own: new(1), Resolved: new(1)},
		{Key: s.X, Resolved: new(1), From: s.Q},
	}
}

func (s ResolvedSeed) Want(t *testing.T, key string) apitest.ResolvedWant {
	t.Helper()
	for _, want := range s.Wants() {
		if want.Key == key {
			return want
		}
	}
	t.Fatalf("the seed holds no issue %s", key)
	return apitest.ResolvedWant{}
}

func (n IssueNames) RequireReadsResolved(t *testing.T, handler http.Handler, project string, want apitest.ResolvedWant) {
	t.Helper()
	read := apitest.ReadIssue(t, handler, want.Key, "alice")
	n.RequireResolvedAs(t, "GET /api/v2/issues/{key}", want, read.Priority, read.ResolvedPriority, read.PriorityFrom)
	for _, row := range apitest.ListIssues(t, handler, "project="+project, "alice") {
		if row.Key == want.Key {
			n.RequireResolvedAs(t, "GET /api/v2/issues?project="+project, want, row.Priority, row.ResolvedPriority, row.PriorityFrom)
			return
		}
	}
	t.Errorf("GET /api/v2/issues?project=%s lists no %s", project, n.Name(want.Key))
}

func (rig *LegionStatusRig) FreshSeed(t *testing.T) ResolvedSeed {
	t.Helper()
	return SeedResolvedPriorities(t, rig.Handler, apitest.BrokerTestProject, apitest.LegionOtherProject)
}

func (rig *LegionStatusRig) InheritingPair(t *testing.T, seed ResolvedSeed, name, parent string) (string, string) {
	t.Helper()
	fields := map[string]any{}
	if parent != "" {
		fields["parent"] = parent
	}
	issue := rig.PersonIssue(t, fields).Key
	child := rig.PersonIssue(t, map[string]any{"parent": issue}).Key
	seed.IssueNames[issue], seed.IssueNames[child] = name, name+"'s child"
	return issue, child
}

type resolvedState struct {
	parent, from  *string
	status        string
	own, resolved *int
	lastSeq       int
}

func (s resolvedState) String() string {
	parent, from := "none", "none"
	if s.parent != nil {
		parent = *s.parent
	}
	if s.from != nil {
		from = *s.from
	}
	return fmt.Sprintf("parent %s, status %s, priority %s, last_seq %d, resolved_priority %s from %s",
		parent, s.status, apitest.PriorityName(s.own), s.lastSeq, apitest.PriorityName(s.resolved), from)
}

func (s resolvedState) equal(other resolvedState) bool {
	return core.StringPointersEqualForTest(s.parent, other.parent) && s.status == other.status &&
		apitest.PriorityName(s.own) == apitest.PriorityName(other.own) && s.lastSeq == other.lastSeq &&
		apitest.PriorityName(s.resolved) == apitest.PriorityName(other.resolved) && core.StringPointersEqualForTest(s.from, other.from)
}

func (r *BrokerTokenRig) ReadResolvedStates(t *testing.T, keys ...string) map[string]resolvedState {
	t.Helper()
	states := make(map[string]resolvedState, len(keys))
	for _, key := range keys {
		var state resolvedState
		if err := r.Database.Pool.QueryRow(context.Background(),
			`select parent_key, status, priority, last_seq from issues where key = $1`, key,
		).Scan(&state.parent, &state.status, &state.own, &state.lastSeq); err != nil {
			t.Fatalf("read issue %s: %v", key, err)
		}
		read := apitest.ReadIssue(t, r.Handler, key, "alice")
		state.resolved, state.from = read.ResolvedPriority, read.PriorityFrom
		states[key] = state
	}
	return states
}

func (r *BrokerTokenRig) RequireResolvedStatesKept(t *testing.T, names IssueNames, before map[string]resolvedState) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if after := r.ReadResolvedStates(t, key)[key]; !after.equal(before[key]) {
			t.Errorf("%s after the refused write: %s; want it as it was: %s", names.Name(key), after, before[key])
		}
	}
}

func (rig *LegionStatusRig) FileChild(t *testing.T, send func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder, project, parent, session string, fields map[string]any) (string, *httptest.ResponseRecorder) {
	t.Helper()
	title := rig.Title()
	body := map[string]any{"project": project, "title": title, "parent": parent, "force": true}
	maps.Copy(body, fields)
	if session != "" {
		body["actor"] = map[string]any{"kind": "session", "id": session}
	}
	return title, send(t, http.MethodPost, "/api/v2/issues", body)
}

func (n IssueNames) RequireFiledAs(t *testing.T, handler http.Handler, what string, response *httptest.ResponseRecorder, want apitest.ResolvedWant) {
	t.Helper()
	want.Key = apitest.CreatedIssue(t, what, response).Key
	n[want.Key] = what
	read := apitest.ReadIssue(t, handler, want.Key, "alice")
	n.RequireResolvedAs(t, "GET /api/v2/issues/{key}", want, read.Priority, read.ResolvedPriority, read.PriorityFrom)
}

func (rig *LegionStatusRig) PublishSeedRoles(t *testing.T, seed ResolvedSeed) {
	t.Helper()
	rig.PublishRoles(t, seed.A, ArchitectOf(apitest.ArchitectOfA))
	rig.PublishRoles(t, seed.M0, ArchitectOf(apitest.ArchitectOfM0), issues.IssueRoleHolderForTest{Role: "implementer", Session: apitest.ImplementerOfM0})
	rig.PublishRoles(t, seed.B, ArchitectOf(apitest.ArchitectOfB))
	apitest.RequireTaken(t, "the claim of M0", rig.Credential(t, apitest.LegionSharedToken).Send(t, http.MethodPut, "/api/v2/issues/"+seed.M0+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody(apitest.ClaimantOfM0, "Implementer"),
	}), http.StatusOK)
}
