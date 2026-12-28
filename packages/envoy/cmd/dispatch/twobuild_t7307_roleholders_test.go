//go:build twobuild

package main

// The independent tester's own drive of one clause of c-role-holders (INFRA-7307, Verification v19,
// line 25): "A change of a pair made by a statement on issue_role_holders that names no revision, as
// the build before this one writes, raises the revision." It is not part of the repository: the
// tester's Job writes it into its checkout of the head. The earlier build is the real release
// before the issue (DISPATCH_PREVIOUS_BUILD), whose PUT /api/v1/issues/{key}/role-holders names no
// revision: it sets legion.role_holders_by_session, deletes the issue's rows of
// issue_role_session_holders and issue_role_holders, then inserts the whole new set into both. It
// reuses the two-build harness (newTwoBuilds, startPrevious, startCurrent) and the served fence's
// daemon signer (newServedFence, daemonWrite: FENCEA's daemon broker token, introspected as session
// legion-daemon:FENCEA, scope legion-status, project FENCEA alone, with a fresh DPoP proof of the
// key it is bound to), for both builds. Every observation and assertion here is the tester's own.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rhProject = servedFenceA

// rhRead is one read of a role-holder route: its status, its revision (-1 where it names none), its
// pairs as sorted role=session strings, and its body.
type rhRead struct {
	status   int
	revision int64
	pairs    []string
	body     string
}

func rhDecode(answer httpAnswer) rhRead {
	var set struct {
		Holders []struct {
			Role    string `json:"role"`
			Session string `json:"session"`
		} `json:"holders"`
		Revision *int64 `json:"revision"`
	}
	read := rhRead{status: answer.status, revision: -1, pairs: []string{}, body: strings.TrimSpace(string(answer.body))}
	if json.Unmarshal(answer.body, &set) == nil {
		for _, holder := range set.Holders {
			read.pairs = append(read.pairs, holder.Role+"="+holder.Session)
		}
		slices.Sort(read.pairs)
		if set.Revision != nil {
			read.revision = *set.Revision
		}
	}
	return read
}

func rhPairs(holders []map[string]string) []string {
	pairs := make([]string, 0, len(holders))
	for _, holder := range holders {
		pairs = append(pairs, holder["role"]+"="+holder["session"])
	}
	slices.Sort(pairs)
	return pairs
}

// rhHeadReads reads the issue's per-role set through the head at /api/v1 and at /api/v2 and logs both.
func rhHeadReads(t *testing.T, head *dispatchProcess, issue, step string) (v1, v2 rhRead) {
	t.Helper()
	for _, route := range []struct {
		name string
		path string
		into *rhRead
	}{
		{"v1", "/api/v1/issues/" + issue + "/role-holders", &v1},
		{"v2", "/api/v2/issues/" + issue + "/role-holder-set", &v2},
	} {
		*route.into = rhDecode(head.send(t, http.MethodGet, route.path, "", asUser(dispatchTestLogin)))
		t.Logf("OBSERVED %s: the head's GET %s answered %d, revision %d, pairs %v, body %s",
			step, route.path, route.into.status, route.into.revision, route.into.pairs, route.into.body)
	}
	return v1, v2
}

// rhTables reads the three tables for the issue, logs them, and answers the stored revision (0
// where issue_role_holder_revisions has no row) and the whole reading as one string.
func rhTables(t *testing.T, database *store.Store, issue, step string) (int64, string) {
	t.Helper()
	ctx := context.Background()
	read := func(query string) []string {
		rows, err := database.Pool.Query(ctx, query, issue)
		if err != nil {
			t.Fatalf("TESTER: %s: %v", query, err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("TESTER: scan: %v", err)
			}
			out = append(out, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("TESTER: %s: %v", query, err)
		}
		return out
	}
	holders := read(`select format('{role %s session %s recorded_at %s}', role, session, recorded_at) from issue_role_holders where issue_key = $1 order by role, session`)
	sessions := read(`select format('{role %s session %s claim %L works_step %s recorded_at %s}', role, session, claim, works_step, recorded_at) from issue_role_session_holders where issue_key = $1 order by role, session`)
	revisions := read(`select format('{revision %s xid %s}', revision, xid) from issue_role_holder_revisions where issue_key = $1`)
	var revision, lastSeq int64
	if err := database.Pool.QueryRow(ctx, `select coalesce((select revision from issue_role_holder_revisions where issue_key = $1), 0)`, issue).Scan(&revision); err != nil {
		t.Fatalf("TESTER: read the stored revision: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select last_seq from issues where key = $1`, issue).Scan(&lastSeq); err != nil {
		t.Fatalf("TESTER: read the issue's last_seq: %v", err)
	}
	t.Logf("OBSERVED %s: table issue_role_holders: %v", step, holders)
	t.Logf("OBSERVED %s: table issue_role_session_holders: %v", step, sessions)
	t.Logf("OBSERVED %s: table issue_role_holder_revisions: %v (stored revision %d); issues.last_seq %d", step, revisions, revision, lastSeq)
	return revision, fmt.Sprint(holders, sessions, revisions, lastSeq)
}

// rhTriggers names each user trigger on issue_role_holders.
func rhTriggers(t *testing.T, database *store.Store) []string {
	t.Helper()
	var names []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(tgname::text order by tgname), '{}')
		from pg_trigger where tgrelid = 'public.issue_role_holders'::regclass and not tgisinternal`).Scan(&names); err != nil {
		t.Fatalf("TESTER: read the triggers on issue_role_holders: %v", err)
	}
	return names
}

// rhPut sends a role-holder PUT as FENCEA's daemon to sender's process and logs the answer.
func rhPut(t *testing.T, sender *servedFence, who, path string, holders []map[string]string, expected *int64, step string) rhRead {
	t.Helper()
	body := map[string]any{"holders": holders, "actor": servedDaemonActor(rhProject)}
	if expected != nil {
		body["expected_revision"] = *expected
	}
	encoded := encodedBody(t, body)
	answer := sender.daemonWrite(t, rhProject, http.MethodPut, path, "", nil, encoded)
	read := rhDecode(answer)
	t.Logf("OBSERVED %s: PUT %s to the %s as FENCEA's daemon (broker token + DPoP), body %s, answered %d, code %q, body %s",
		step, path, who, encoded, answer.status, answer.code(), read.body)
	return read
}

func TestT7307TesterEarlierBuildRoleHolderStatement(t *testing.T) {
	builds := newTwoBuilds(t)
	head := defectsCheckoutCommit(t)
	t.Logf("OBSERVED setup: the earlier build is commit %s (DISPATCH_PREVIOUS_BUILD=%s); the head checkout is commit %s",
		builds.build.commit, builds.build.dir, head)
	if builds.build.commit == head {
		t.Fatalf("CHECK FAIL setup: the earlier build is the head's own commit")
	}
	testerBinding(t, builds)
	t.Logf("OBSERVED setup: triggers on issue_role_holders: %v", rhTriggers(t, builds.database))

	fence := newServedFence(t, builds.database)
	previous := builds.startPrevious(t, fence.settings(t))
	current := builds.startCurrent(t, fence.settings(t))
	fence.process = current
	earlier := &servedFence{database: builds.database, broker: fence.broker, daemon: fence.daemon, process: previous}
	t.Logf("OBSERVED setup: the earlier build's /healthz names commit %q; the head's names %q",
		defectsServerCommit(t, previous), defectsServerCommit(t, current))

	current.createProject(t, rhProject, "Tester c-role-holders")
	for _, route := range []rhRoute{
		{name: "v1", suffix: "/role-holders", version: "/api/v1/issues/", rewrites: true},
		{name: "v2", suffix: "/role-holder-session-set", version: "/api/v2/issues/", claims: true},
	} {
		t.Run(route.name, func(t *testing.T) { rhEarlierBuildAt(t, route, builds, current, fence, earlier) })
	}
}

// rhRoute is a route of the earlier build that writes the role-holder set. The daemon's client uses
// v2 and names each holder's claim. v1 rewrites the stored pairs when it is sent them again, which
// raises the revision; v2 answers from a read and writes nothing.
type rhRoute struct {
	name     string
	version  string
	suffix   string
	claims   bool
	rewrites bool
}

func (r rhRoute) holders(issue string, pairs ...string) []map[string]string {
	var out []map[string]string
	for _, pair := range pairs {
		role, session, _ := strings.Cut(pair, "=")
		holder := map[string]string{"role": role, "session": session}
		if r.claims {
			holder["claim"] = "legion-fencea-" + strings.ToLower(issue) + "-" + role
		}
		out = append(out, holder)
	}
	return out
}

func rhEarlierBuildAt(t *testing.T, route rhRoute, builds *twoBuilds, current *dispatchProcess, fence, earlier *servedFence) {
	// Step 1: the project and the issue through the head; the set reads revision 0.
	issue, _ := current.createIssueIn(t, rhProject, "Tester role holders beside the earlier build", "The work.\n")
	v1Path := "/api/v1/issues/" + issue + "/role-holders"
	earlierPath := route.version + issue + route.suffix
	t.Logf("OBSERVED step 1: the head created project %s and issue %s", rhProject, issue)
	v1, v2 := rhHeadReads(t, current, issue, "step 1")
	rhTables(t, builds.database, issue, "step 1")
	if v1.status != http.StatusOK || v2.status != http.StatusOK || v1.revision != 0 || v2.revision != 0 || len(v1.pairs) != 0 || len(v2.pairs) != 0 {
		t.Fatalf("CHECK FAIL step 1: a set never written reads v1 %d revision %d %v, v2 %d revision %d %v; want 200, revision 0, no pair at both",
			v1.status, v1.revision, v1.pairs, v2.status, v2.revision, v2.pairs)
	}
	t.Logf("PASS step 1: the head reads revision 0 and no pair at /api/v1 and /api/v2")

	// requireEarlierStored checks one PUT of the earlier build: it answered 200 with want, and the
	// head's reads answer exactly want at a revision above after (or, where rise is false, report
	// whether it rose).
	headAfterEarlier := func(step string, want []string, after int64, rise bool) int64 {
		t.Helper()
		v1, v2 := rhHeadReads(t, current, issue, step)
		stored, _ := rhTables(t, builds.database, issue, step)
		if v1.status != http.StatusOK || v2.status != http.StatusOK {
			t.Fatalf("CHECK FAIL %s: the head's reads answered %d and %d, want 200", step, v1.status, v2.status)
		}
		if !slices.Equal(v1.pairs, want) || !slices.Equal(v2.pairs, want) {
			t.Fatalf("CHECK FAIL %s: the head answers pairs %v (v1) and %v (v2), want exactly the earlier build's %v", step, v1.pairs, v2.pairs, want)
		}
		if v1.revision != v2.revision || v1.revision != stored {
			t.Fatalf("CHECK FAIL %s: the head answers revision %d (v1) and %d (v2), and issue_role_holder_revisions holds %d", step, v1.revision, v2.revision, stored)
		}
		if rise && v1.revision <= after {
			t.Fatalf("CHECK FAIL %s: the earlier build's change of a pair, a statement on issue_role_holders that names no revision, left the head's revision at %d (it was %d before): the revision did not rise", step, v1.revision, after)
		}
		return v1.revision
	}

	// Step 2: the earlier build PUTs new pairs, naming no revision.
	first := route.holders(issue, "implementer=ses-i-1", "tester=ses-t-1")
	if answer := rhPut(t, earlier, "earlier build", earlierPath, first, nil, "step 2"); answer.status != http.StatusOK || !slices.Equal(answer.pairs, rhPairs(first)) {
		t.Fatalf("CHECK FAIL step 2: the earlier build's PUT answered %d %s, want 200 with %v", answer.status, answer.body, rhPairs(first))
	}
	r2 := headAfterEarlier("step 2", rhPairs(first), 0, true)
	t.Logf("PASS step 2: after the earlier build's PUT of new pairs the head reads revision %d (from 0) and exactly %v", r2, rhPairs(first))

	// Step 3: the earlier build changes one pair.
	// TESTER-CONTROL-POINT: the negative control's patch drops the three revision triggers here.
	t.Logf("OBSERVED step 3: triggers on issue_role_holders before the earlier build's change: %v", rhTriggers(t, builds.database))
	second := route.holders(issue, "implementer=ses-i-2", "tester=ses-t-1")
	if answer := rhPut(t, earlier, "earlier build", earlierPath, second, nil, "step 3"); answer.status != http.StatusOK || !slices.Equal(answer.pairs, rhPairs(second)) {
		t.Fatalf("CHECK FAIL step 3: the earlier build's PUT answered %d %s, want 200 with %v", answer.status, answer.body, rhPairs(second))
	}
	r3 := headAfterEarlier("step 3", rhPairs(second), r2, true)
	t.Logf("PASS step 3: after the earlier build's change of one pair the head reads revision %d (from %d) and exactly %v", r3, r2, rhPairs(second))

	// Step 4: the earlier build PUTs the stored pairs again.
	if answer := rhPut(t, earlier, "earlier build", earlierPath, second, nil, "step 4"); answer.status != http.StatusOK || !slices.Equal(answer.pairs, rhPairs(second)) {
		t.Fatalf("CHECK FAIL step 4: the earlier build's PUT answered %d %s, want 200 with %v", answer.status, answer.body, rhPairs(second))
	}
	// Spec R4: the release before this one rewrites every pair, so its publication of the stored
	// pairs raises the revision too.
	r4 := headAfterEarlier("step 4", rhPairs(second), r3, route.rewrites)
	if r4 < r3 {
		t.Fatalf("CHECK FAIL step 4: the head's revision fell from %d to %d", r3, r4)
	}
	t.Logf("OBSERVED step 4: the earlier build's PUT of the stored pairs moved the head's revision from %d to %d (rose: %t); the pairs stay %v", r3, r4, r4 > r3, rhPairs(second))

	// Step 5: the head, naming the older revision r2, then the current one.
	third := []map[string]string{{"role": "implementer", "session": "ses-i-5"}, {"role": "reviewer", "session": "ses-r-5"}}
	_, before := rhTables(t, builds.database, issue, "step 5 (before the stale PUT)")
	stale := r2
	if answer := rhPut(t, fence, "head", v1Path, third, &stale, "step 5 (expected_revision older)"); answer.status != http.StatusConflict || !strings.Contains(answer.body, `"code":"ROLE_HOLDERS_CHANGED"`) {
		t.Fatalf("CHECK FAIL step 5: the head's PUT naming the older revision %d answered %d %s, want 409 ROLE_HOLDERS_CHANGED", stale, answer.status, answer.body)
	}
	v1, v2 = rhHeadReads(t, current, issue, "step 5 (after the 409)")
	_, after := rhTables(t, builds.database, issue, "step 5 (after the 409)")
	if after != before || v1.revision != r4 || !slices.Equal(v1.pairs, rhPairs(second)) || v2.revision != r4 || !slices.Equal(v2.pairs, rhPairs(second)) {
		t.Fatalf("CHECK FAIL step 5: the 409 stored something: the tables, revision or pairs moved (revision %d/%d, pairs %v/%v, want %d and %v)", v1.revision, v2.revision, v1.pairs, v2.pairs, r4, rhPairs(second))
	}
	t.Logf("PASS step 5: the head's PUT naming the older revision %d answered 409 ROLE_HOLDERS_CHANGED and stored nothing", stale)
	currentRevision := r4
	answer := rhPut(t, fence, "head", v1Path, third, &currentRevision, "step 5 (expected_revision current)")
	if answer.status != http.StatusOK || answer.revision <= r4 || !slices.Equal(answer.pairs, rhPairs(third)) {
		t.Fatalf("CHECK FAIL step 5: the head's PUT naming the current revision %d answered %d %s, want 200 with a higher revision and %v", r4, answer.status, answer.body, rhPairs(third))
	}
	v1, v2 = rhHeadReads(t, current, issue, "step 5 (after the 200)")
	r5, _ := rhTables(t, builds.database, issue, "step 5 (after the 200)")
	if v1.revision != answer.revision || v2.revision != answer.revision || r5 != answer.revision || !slices.Equal(v1.pairs, rhPairs(third)) || !slices.Equal(v2.pairs, rhPairs(third)) {
		t.Fatalf("CHECK FAIL step 5: the 200 answered revision %d, and the reads answer %d/%d (stored %d) with %v/%v", answer.revision, v1.revision, v2.revision, r5, v1.pairs, v2.pairs)
	}
	t.Logf("PASS step 5: the head's PUT naming the current revision %d answered 200 with revision %d, which its reads answer with %v", r4, answer.revision, rhPairs(third))
}
