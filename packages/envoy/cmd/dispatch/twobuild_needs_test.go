//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// The previous build first writes a dependency alone: no needs tuple identifies a predecessor,
// and one asserted tuple identifies a writer, including this tree as dispatch-two-builds-same's
// previous build. The probe stays in the census and in the conversion's counts.
//
//  1. Both builds create and replace dependency lists while serving together. Each reads the rows
//     the other wrote; this build answers the same list under needs and blocked_by.
//  2. The issue_needs census names exactly the predecessor's four rows, or no difference beside a
//     writer. The current build's writes leave no difference, including a retracted target.
//  3. The previous build drains before backfill-graph-store and backfill-issue-needs run, in that
//     order. Four predecessor keys append and four current keys read equal, or all eight read
//     equal beside a writer. The populated issue_needs census then reads zero both ways.
//  4. This build replaces, clears, adds, closes without clearing, and creates. The census stays at
//     zero, and a second conversion reads all eleven keys equal and appends nothing.
//  5. This build stops and the previous build restarts alone, as in the issue_resolved two-build
//     test. Its replacement and clear invalidate conversion beside a predecessor: one row lacks
//     a tuple and two tuples lack rows, on exactly those two issues. A writer keeps zero.
//  6. The previous build stops and this build restarts. The ordered conversion appends the three
//     changed keys beside a predecessor, or none beside a writer. The census reads zero again,
//     and one more write through this build keeps it there.
//
// Beside a predecessor, C1 switches issueRowSelect's blocked_by subselect to current needs tuples:
// step 1's read through this build then answers an empty list for an issue the predecessor wrote.
// C2 disables the needs queue in this build's create and PATCH: step 2's census then names this
// build's rows too. C3 skips step 3's runNeedsConversion command: that step's census still names
// the predecessor's four rows instead of reading zero. No step waits out a timer or a sleep.
func TestTwoBuildsNeedsRollback(t *testing.T) {
	// A restarted process belongs to the whole scenario, not the subtest that starts it.
	scenario := t
	builds := newTwoBuilds(t)
	builds.startPrevious(t, nil)
	writesNeeds, probe, probeTarget := previousWritesIssueNeeds(t, builds)
	t.Logf("the %s writes needs tuples: %t", builds.previousName(), writesNeeds)
	keys := []string{probeTarget, probe}
	project := uniqueProjectKey(t, "NEED")
	builds.previous().createProject(t, project, "Two builds' dependency conversion and rollback")

	create := func(t *testing.T, process *dispatchProcess, title string, targets []string) string {
		t.Helper()
		write := newIssue(project, title, "")
		if targets != nil {
			fields := write.body.(map[string]any)
			fields["blocked_by"] = targets
			if process == builds.current() {
				fields["needs"] = targets
			}
		}
		answer := sendTwoBuildNeeds(t, builds, process, write)
		key := issueKeyOf(t, answer)
		keys = append(keys, key)
		requireTwoBuildNeedsAnswer(t, builds, process, key, targets, answer)
		return key
	}
	replace := func(t *testing.T, process *dispatchProcess, key string, targets []string) {
		t.Helper()
		fields := map[string]any{"blocked_by": targets}
		if process == builds.current() {
			fields["needs"] = targets
		}
		answer := sendTwoBuildNeeds(t, builds, process, patchIssue(key, fields))
		requireTwoBuildNeedsAnswer(t, builds, process, key, targets, answer)
	}
	read := func(t *testing.T, process *dispatchProcess, key string, targets []string) {
		t.Helper()
		requireTwoBuildNeedsAnswer(t, builds, process, key, targets,
			getJSON(t, process, "/api/v1/issues/"+key, nil))
	}
	rowDifference := func(issue, target string) string {
		return "census: store kind=issue_needs difference at issue_link " + issue + " needs -> issue " + target + ": a row no tuple states"
	}
	tupleDifference := func(issue, target string) string {
		return "census: store kind=issue_needs difference at issue:" + issue + " needs -> issue:" + target + ": a tuple no row projects"
	}

	var a, b, c, previousCreated, previousPatched, currentCreated, currentPatched, added string
	var predecessorRows []string
	if !t.Run("both builds serve and both read the rows", func(t *testing.T) {
		builds.startCurrent(scenario, nil)
		previous, current := builds.previous(), builds.current()
		a = create(t, previous, "The first dependency target", nil)
		b = create(t, previous, "The second dependency target", nil)
		c = create(t, previous, "The third dependency target", nil)
		previousCreated = create(t, previous, "Created waiting through the previous build", []string{a})
		previousPatched = create(t, previous, "Patched through the previous build", nil)
		replace(t, previous, previousPatched, []string{a, b})
		currentCreated = create(t, current, "Created waiting under both dependency spellings", []string{a})
		currentPatched = create(t, current, "Replaced and partly cleared through this build", nil)
		replace(t, current, currentPatched, []string{a, b})
		replace(t, current, currentPatched, []string{b, c})
		replace(t, current, currentPatched, []string{c})
		for _, issue := range []struct {
			key     string
			targets []string
		}{
			{probeTarget, nil}, {probe, []string{probeTarget}},
			{a, nil}, {b, nil}, {c, nil},
			{previousCreated, []string{a}}, {previousPatched, []string{a, b}},
			{currentCreated, []string{a}}, {currentPatched, []string{c}},
		} {
			for _, process := range []*dispatchProcess{previous, current} {
				read(t, process, issue.key, issue.targets)
			}
		}
		predecessorRows = []string{
			rowDifference(probe, probeTarget), rowDifference(previousCreated, a),
			rowDifference(previousPatched, a), rowDifference(previousPatched, b),
		}
	}) {
		return
	}

	if !t.Run("the census names only what the predecessor left", func(t *testing.T) {
		if writesNeeds {
			requireTwoBuildNeedsCensus(t, builds, keys, 6, 6, nil, nil)
		} else {
			requireTwoBuildNeedsCensus(t, builds, keys, 6, 2, predecessorRows, nil)
		}
	}) {
		return
	}

	if !t.Run("the previous build stops the conversion runs and the census reads zero", func(t *testing.T) {
		stop(t, builds.previous())
		runCurrentCommand(t, builds, []int{0}, "backfill-graph-store")
		if writesNeeds {
			runNeedsConversion(t, builds, keys, 9, 0, 8)
		} else {
			runNeedsConversion(t, builds, keys, 9, 4, 4)
		}
		requireTwoBuildNeedsCensus(t, builds, keys, 6, 6, nil, nil)
	}) {
		return
	}

	if !t.Run("this build's writes keep the census at zero", func(t *testing.T) {
		current := builds.current()
		replace(t, current, currentCreated, []string{b})
		replace(t, current, previousCreated, []string{})
		replace(t, current, previousPatched, []string{a, b, c})
		closed := sendTwoBuildNeeds(t, builds, current, patchIssue(currentPatched, map[string]any{"status": "done"}))
		requireTwoBuildNeedsAnswer(t, builds, current, currentPatched, []string{c}, closed)
		var status struct {
			Status   string  `json:"status"`
			ClosedAt *string `json:"closed_at"`
		}
		if err := json.Unmarshal(closed, &status); err != nil || status.Status != "done" || status.ClosedAt == nil {
			t.Fatalf("the %s's close of %s waiting on %s answers %s (decode error %v), want status done and closed_at set",
				builds.buildName(current), currentPatched, c, closed, err)
		}
		read(t, current, currentPatched, []string{c})
		added = create(t, current, "Created after the conversion", []string{a})
		requireTwoBuildNeedsCensus(t, builds, keys, 7, 7, nil, nil)
		runNeedsConversion(t, builds, keys, 10, 0, 11)
	}) {
		return
	}

	if !t.Run("a rollback to the predecessor invalidates the conversion", func(t *testing.T) {
		stop(t, builds.current())
		previous := builds.startPrevious(scenario, nil)
		replace(t, previous, currentCreated, []string{c})
		replace(t, previous, added, []string{})
		read(t, previous, currentCreated, []string{c})
		read(t, previous, added, []string{})
		if writesNeeds {
			t.Logf("the %s restarted alone and replaced %s with [%s] and cleared %s; it writes needs tuples, so the census stays at zero",
				builds.previousName(), currentCreated, c, added)
			requireTwoBuildNeedsCensus(t, builds, keys, 6, 6, nil, nil)
		} else {
			requireTwoBuildNeedsCensus(t, builds, keys, 6, 7,
				[]string{rowDifference(currentCreated, c)},
				[]string{tupleDifference(currentCreated, b), tupleDifference(added, a)})
		}
	}) {
		return
	}

	t.Run("rolling forward again needs the conversion again and it reads zero", func(t *testing.T) {
		stop(t, builds.previous())
		current := builds.startCurrent(scenario, nil)
		runCurrentCommand(t, builds, []int{0}, "backfill-graph-store")
		if writesNeeds {
			runNeedsConversion(t, builds, keys, 10, 0, 12)
		} else {
			runNeedsConversion(t, builds, keys, 10, 3, 9)
		}
		requireTwoBuildNeedsCensus(t, builds, keys, 6, 6, nil, nil)
		read(t, current, currentCreated, []string{c})
		read(t, current, added, []string{})
		replace(t, current, added, []string{b})
		read(t, current, added, []string{b})
		requireTwoBuildNeedsCensus(t, builds, keys, 7, 7, nil, nil)
	})
}

// previousWritesIssueNeeds probes only the previous build, before this build starts. The probe's
// one dependency remains for every census and conversion, so none silently excludes an old row.
func previousWritesIssueNeeds(t *testing.T, builds *twoBuilds) (writer bool, issue, target string) {
	t.Helper()
	previous := builds.previous()
	project := uniqueProjectKey(t, "NWR")
	previous.createProject(t, project, "Which writer of needs tuples the previous build is")
	target, _ = previous.createIssueIn(t, project, "The probe's dependency target", "")
	issue, _ = previous.createIssueIn(t, project, "The probe that waits on its target", "")
	answer := sendTwoBuildNeeds(t, builds, previous, patchIssue(issue, map[string]any{"blocked_by": []string{target}}))
	requireTwoBuildNeedsAnswer(t, builds, previous, issue, []string{target}, answer)
	var tuples []string
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(to_id || ' asserted=' || asserted::text order by seq), '{}')
		from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $1
	`, graphstore.KindIssue, issue, graphstore.TupleNeeds).Scan(&tuples); err != nil {
		t.Fatalf("read the %s's needs tuples of %s waiting on %s: %v", builds.previousName(), issue, target, err)
	}
	t.Logf("the %s alone set %s's blocked_by to [%s]; graph_tuples needs lines: %q", builds.previousName(), issue, target, tuples)
	switch {
	case len(tuples) == 0:
		return false, issue, target
	case slices.Equal(tuples, []string{target + " asserted=true"}):
		return true, issue, target
	default:
		t.Fatalf("the %s alone set %s's blocked_by to [%s], but its needs tuple lines read %q; want none from a predecessor or one %q from a writer",
			builds.previousName(), issue, target, tuples, target+" asserted=true")
		return false, issue, target
	}
}

// sendTwoBuildNeeds keeps the build and the request's issue and target keys in a failed write.
func sendTwoBuildNeeds(t *testing.T, builds *twoBuilds, process *dispatchProcess, write sourceWrite) []byte {
	t.Helper()
	answer, err := write.send(process)
	if err != nil {
		t.Fatalf("the %s: %s with fields %v: %v", builds.buildName(process), write.what, write.body, err)
	}
	return answer
}

func requireTwoBuildNeedsAnswer(t *testing.T, builds *twoBuilds, process *dispatchProcess, issue string, want []string, answer []byte) {
	t.Helper()
	var got struct {
		BlockedBy []string `json:"blocked_by"`
		Needs     []string `json:"needs"`
	}
	if err := json.Unmarshal(answer, &got); err != nil {
		t.Fatalf("the %s's answer for %s waiting on %v is invalid JSON: %v:\n%s", builds.buildName(process), issue, want, err, answer)
	}
	// This checks membership, not the database's collation of otherwise identical lists.
	want = slices.Clone(want)
	slices.Sort(want)
	slices.Sort(got.BlockedBy)
	slices.Sort(got.Needs)
	if got.BlockedBy == nil || !slices.Equal(got.BlockedBy, want) ||
		(process == builds.current() && (got.Needs == nil || !slices.Equal(got.Needs, want))) {
		t.Fatalf("the %s answers %s with blocked_by %v and needs %v, want blocked_by %v and this build's needs equal to it:\n%s",
			builds.buildName(process), issue, got.BlockedBy, got.Needs, want, answer)
	}
}

// requireTwoBuildNeedsCensus reads only issue_needs lines of the shared command's report. Other
// kinds can refuse an otherwise empty test database, so its exit status alone is not the check.
func requireTwoBuildNeedsCensus(t *testing.T, builds *twoBuilds, keys []string, rows, tuples int, missingRows, missingTuples []string) {
	t.Helper()
	census := runTwoBuildStoreCensus(t, builds)
	const prefix = "census: store kind=issue_needs "
	var lines, summaries, differences []string
	for _, line := range strings.Split(census, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		lines = append(lines, line)
		if strings.HasPrefix(line, prefix+"tuples=") {
			summaries = append(summaries, line)
		}
		if strings.HasPrefix(line, prefix+"difference at ") {
			differences = append(differences, line)
		}
	}
	t.Logf("the %s's census after writes by it and the %s, issues %v:\n%s", builds.currentName(), builds.previousName(), keys, strings.Join(lines, "\n"))
	wantSummary := fmt.Sprintf("%stuples=%d rows=%d table=issue_links rows_without_a_tuple=%d tuples_without_a_row=%d addresses_past_bound=0",
		prefix, tuples, rows, len(missingRows), len(missingTuples))
	if !slices.Equal(summaries, []string{wantSummary}) {
		t.Fatalf("the %s's issue_needs census for issues %v written by it and the %s reads summary lines %q, want %q; issue_needs lines:\n%s",
			builds.currentName(), keys, builds.previousName(), summaries, wantSummary, strings.Join(lines, "\n"))
	}
	wantDifferences := slices.Concat(missingRows, missingTuples)
	slices.Sort(wantDifferences)
	slices.Sort(differences)
	if !slices.Equal(differences, wantDifferences) {
		t.Fatalf("the %s's issue_needs census for issues %v written by it and the %s reads difference lines %q, want exactly %q; issue_needs lines:\n%s",
			builds.currentName(), keys, builds.previousName(), differences, wantDifferences, strings.Join(lines, "\n"))
	}
}

// runNeedsConversion runs the finite command, logs its whole report (zero-cause lines included),
// and requires every report line, including zero counts, no refusal and complete conversion.
func runNeedsConversion(t *testing.T, builds *twoBuilds, keys []string, issues, caused, equal int) {
	t.Helper()
	report := runCurrentCommand(t, builds, []int{0}, "backfill-issue-needs")
	t.Logf("the %s's backfill-issue-needs after writes by it and the %s, issues %v:\n%s", builds.currentName(), builds.previousName(), keys, report)
	var lines []string
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, "backfill-issue-needs:") {
			lines = append(lines, line)
		}
	}
	var want []string
	for _, kind := range []string{
		"issue", "needs_caused", "needs_zero_eventless", "needs_zero_log", "needs_zero_unproven",
		"needs_zero_unorderable", "needs_zero_superseded", "needs_zero_inverted", "needs_equal",
	} {
		rows, appended := 0, 0
		switch kind {
		case "issue":
			rows = issues
		case "needs_caused":
			rows, appended = caused, caused
		case "needs_equal":
			rows = equal
		}
		want = append(want, fmt.Sprintf("backfill-issue-needs: kind=%s rows=%d tuples=%d skipped=0 remaining=0 complete=true", kind, rows, appended))
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("the %s's conversion of issues %v after writes by it and the %s reads report lines:\n%s\nwant exactly these lines, with no refusal:\n%s",
			builds.currentName(), keys, builds.previousName(), strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}
