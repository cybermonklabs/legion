package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

const (
	// shadowPlantedStaging is the staging of the planted fault's group that shadowRecord adds, a
	// copy of 01…02 with #301, which the train merged, and #302, which left for its own failure.
	shadowPlantedStaging = "01a2a77e-6001-7000-8000-000000000001"
	shadowCommentID      = "01a2a7a7-77e0-7000-8000-000000000c10"
	shadowReaderID       = "01a2a7e7-8e20-7000-8000-000000000d10"
	shadowOlderReaderID  = "01a2a7b8-6000-7000-8000-000000000e10"
	// shadowReaderSession is the UUIDv7 of a session that started at 2026-12-24T11:40:00Z, and
	// shadowEarlySession of one that started at 2026-12-24T11:00:00Z.
	shadowReaderSession = "01a2a7d9-d280-7000-8000-000000000a10"
	shadowEarlySession  = "01a2a7b5-3380-7000-8000-000000000b10"
)

// shadowRecord is build-shadow's pass.json with the groups a PASS needs. pass.json holds the
// passed group 01…01 (#101 and #102, which the train merged), the failed group 01…02 (#103, which
// the train merged, and #104, which left for its own failure) as the planted fault's group, and
// the session's record of both. shadowRecord counts 01…02 as a failed group, adds copies of
// 01…01, the k-th as staging 01a2a77e-5<k>-… with #(198+2k+1) and #(200+2k), its own merges
// and runs, and adds a copy of 01…02 as the planted fault's group. With 24 copies, the record
// counts 26 groups.
func shadowRecord(t *testing.T, copies int) map[string]any {
	t.Helper()
	r := readFixture[map[string]any](t, "build-shadow", "pass")
	for k := 1; k <= copies; k++ {
		shadowAddCopy(r, shadowPassed, fmt.Sprintf("01a2a77e-5%03d-7000-8000-%012d", k, k), fmt.Sprintf("6c0e0000-0000-5000-8000-%012d", k), k,
			map[int]int{101: 200 + 2*k - 1, 102: 200 + 2*k})
	}
	shadowAddCopy(r, shadowFailed, shadowPlantedStaging, "6c0e0000-0000-5000-9000-000000000001", 100, map[int]int{103: 301, 104: 302})
	failed := shadowGroup(r, shadowFailed)
	failed["counted"] = true
	delete(failed, "reason")
	stackSet(r, shadowPlantedStaging, "session", "planted", "staging")
	stackSet(r, 302, "session", "planted", "member")
	stackSet(r, "Planted fault: #302 fails //c:c_test on purpose, so the bot must fail its group with the cause leaves #302.", "planted_comment", "body")
	shadowReaderNames(r)
	return r
}

// shadowReaderNames has the reader's comment name each staging of the session's record that it
// does not name yet, as the comment of a reader that checked each comparison and cause does.
func shadowReaderNames(r map[string]any) {
	c := shadowAt(r, "id", shadowReaderID, "reader_comments")
	body := c["body"].(string)
	var ids []string
	for _, g := range stackValue(r, "session", "groups").([]any) {
		for _, s := range stackValue(g, "stagings").([]any) {
			if id := s.(map[string]any)["id"].(string); !strings.Contains(body, id) && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) > 0 {
		c["body"] = body + " Stagings checked: " + strings.Join(ids, ", ") + "."
	}
}

// shadowAddCopy adds a copy of staging from as staging id of the bot's group group: the staging,
// its evidence, its group's mode, its members' check runs, its record group, and its members'
// pull requests and merge commits. Member n becomes numbers[n], at head d<n> and merged as e<n>
// (in hex, four digits repeated); the parent outside the group becomes f<k>.
func shadowAddCopy(r map[string]any, from, id, group string, k int, numbers map[int]int) {
	staging := shadowAt(r, "id", from, "stagings")
	words := map[string]string{from: id, staging["group_id"].(string): group}
	var merges []string
	for _, raw := range staging["members"].([]any) {
		m := raw.(map[string]any)
		old := int(m["number"].(float64))
		words[m["head"].(string)] = sha(fmt.Sprintf("%04x", 0xd000+numbers[old]))
		pull := shadowAt(r, "number", old, "pulls")
		if merge, ok := pull["merge_commit_sha"].(string); ok && pull["merged"] == true {
			words[merge] = sha(fmt.Sprintf("%04x", 0xe000+numbers[old]))
			merges = append(merges, merge)
		}
	}
	for _, merge := range merges {
		for _, p := range shadowAt(r, "sha", merge, "commits")["parents"].([]any) {
			if parent := p.(map[string]any)["sha"].(string); words[parent] == "" {
				words[parent] = sha(fmt.Sprintf("%04x", 0xf000+k))
			}
		}
	}
	rename := func(v any) any { return shadowRename(v, "", words, numbers) }
	recordAppend(r, rename(staging), "stagings")
	for _, read := range stackValue(r, "groups").([]any) {
		if read.(map[string]any)["staging"] == from {
			recordAppend(r, rename(read), "groups")
		}
	}
	recordAppend(r, map[string]any{"id": group, "pass_at": "2026-12-24T09:59:00Z", "mode": "stage"}, "group_modes")
	checks := r["merge_bot_checks"].(map[string]any)
	for _, raw := range staging["members"].([]any) {
		checks[words[raw.(map[string]any)["head"].(string)]] = []any{}
	}
	recordAppend(r, rename(shadowGroup(r, from)), "session", "groups")
	for _, old := range slices.Sorted(maps.Keys(numbers)) {
		recordAppend(r, rename(shadowAt(r, "number", old, "pulls")), "pulls")
	}
	for _, merge := range merges {
		recordAppend(r, rename(shadowAt(r, "sha", merge, "commits")), "commits")
	}
}

// shadowRename copies a JSON value with each word of words replaced in its strings, and each
// member number under a number, member or cause_members key renumbered.
func shadowRename(v any, key string, words map[string]string, numbers map[int]int) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, value := range x {
			out[k] = shadowRename(value, k, words, numbers)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, value := range x {
			out[i] = shadowRename(value, key, words, numbers)
		}
		return out
	case string:
		for old, renamed := range words {
			x = strings.ReplaceAll(x, old, renamed)
		}
		return x
	case float64:
		if n, renamed := numbers[int(x)]; renamed && (key == "number" || key == "member" || key == "cause_members") {
			return float64(n)
		}
	}
	return v
}

// shadowAt returns the object of the list at path whose field has value.
func shadowAt(r map[string]any, field string, value any, path ...any) map[string]any {
	for _, item := range stackValue(r, path...).([]any) {
		if m := item.(map[string]any); fmt.Sprint(m[field]) == fmt.Sprint(value) {
			return m
		}
	}
	panic(fmt.Sprintf("no object of %v has %s %v", path, field, value))
}

// shadowGroup returns the session's record group whose first staging is id.
func shadowGroup(r map[string]any, id string) map[string]any {
	for _, g := range stackValue(r, "session", "groups").([]any) {
		if group := g.(map[string]any); stackValue(group, "stagings", 0, "id") == id {
			return group
		}
	}
	panic("the session's record holds no group of staging " + id)
}

func shadowMember(r map[string]any, staging string, number int) map[string]any {
	return shadowAt(shadowGroup(r, staging), "number", number, "members")
}

// shadowJoin moves the stagings and members of the record group of staging from into the record
// group of staging into.
func shadowJoin(r map[string]any, into, from string) {
	target, moved := shadowGroup(r, into), shadowGroup(r, from)
	target["stagings"] = append(slices.Clone(target["stagings"].([]any)), moved["stagings"].([]any)...)
	target["members"] = append(slices.Clone(target["members"].([]any)), moved["members"].([]any)...)
	groups := slices.DeleteFunc(slices.Clone(stackValue(r, "session", "groups").([]any)), func(g any) bool {
		return stackValue(g, "stagings", 0, "id") == from
	})
	stackSet(r, groups, "session", "groups")
}

// shadowUncount records the group of staging id as one that does not count, for reason.
func shadowUncount(r map[string]any, id, reason string) {
	g := shadowGroup(r, id)
	g["counted"], g["reason"] = false, reason
}

// shadowFailures is a run's failures of //a:a_test with status and records.
func shadowFailures(status string, records ...string) []any {
	failure := map[string]any{"label": "//a:a_test", "status": status}
	if len(records) > 0 {
		list := make([]any, len(records))
		for i, record := range records {
			list[i] = record
		}
		failure["records"] = list
	}
	return []any{failure}
}

// Each case is shadowRecord with one change, so the rule it names is the only one that can
// decide it. Copy 1 (01a2a77e-5001-…) is a counted passed group of #201 at d0c9… and #202 at
// d0ca…: the train merged #201 as e0c9… on f001… and #202 as e0ca… on e0c9….
func TestBuildShadowJudgesTheRecordsGroups(t *testing.T) {
	t.Parallel()
	const (
		copy1   = "01a2a77e-5001-7000-8000-000000000001"
		copy2   = "01a2a77e-5002-7000-8000-000000000002"
		copy23  = "01a2a77e-5023-7000-8000-000000000023"
		copy24  = "01a2a77e-5024-7000-8000-000000000024"
		planted = "01a2a77e-6001-7000-8000-000000000001"
		comment = "01a2a7a7-77e0-7000-8000-000000000c10"
		reader  = "01a2a7e7-8e20-7000-8000-000000000d10"
		other   = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
		window  = "from 2026-12-24T09:00:00Z to 2026-12-24T12:00:00Z"
	)
	pass := "PASS: build-shadow"
	counts := func(groups, counted, clean, uncounted int) string {
		return fmt.Sprintf("the session's record holds %d groups: %d counted, %d of them with no fault, and %d that do not count", groups, counted, clean, uncounted)
	}
	// unmerge records #201 of copy 1 as a member the train did not merge.
	unmerge := func(r map[string]any) {
		m := shadowMember(r, copy1, 201)
		m["merged"] = false
		for _, key := range []string{"merge_commit", "parent", "merge_run", "parent_run"} {
			delete(m, key)
		}
	}
	// otherHead has GitHub show #201 merged at another head than copy 1 tested.
	otherHead := func(r map[string]any) { stackSet(shadowAt(r, "number", 201, "pulls"), other, "head", "sha") }
	// late records copy 1's result after the cutover, so the group has no outcome.
	late := func(r map[string]any) {
		s := shadowAt(r, "id", copy1, "stagings")
		stackSet(s, "2026-12-24T12:05:00Z", "pushes", 0, "build", "result", "recorded_at")
		s["ended_at"] = "2026-12-24T12:06:00Z"
		delete(stackValue(shadowGroup(r, copy1), "stagings", 0).(map[string]any), "result")
	}
	// newFailure gives #202's merge commit a failure of //a:a_test that its parent lacks.
	newFailure := func(r map[string]any) {
		stackSet(shadowMember(r, copy1, 202), shadowFailures("FAILED", "a.TestA"), "merge_run", "failures")
	}
	// otherChanges has #202 of copy 1 merged on 0f0f…, not on #201's merge commit.
	otherChanges := func(r map[string]any) {
		m := shadowMember(r, copy1, 202)
		m["parent"] = other
		stackSet(m, other, "parent_run", "commit")
		stackSet(shadowAt(r, "sha", sha("e0ca"), "commits"), []any{map[string]any{"sha": other}}, "parents")
	}
	both := func(edits ...func(map[string]any)) func(map[string]any) {
		return func(r map[string]any) {
			for _, edit := range edits {
				edit(r)
			}
		}
	}
	for _, tc := range []struct {
		name     string
		copies   int
		edit     func(map[string]any)
		code     int
		lines    []string
		verdicts int
	}{
		// At least 25 groups count, and the 25th may end after the stage period closed.
		{name: "pass", lines: []string{
			"27 stage-mode groups on the build service " + window + ": 25 passed, 2 failed, 0 with no accepted result",
			counts(27, 26, 26, 1),
			"the reader's comment " + reader + " names merge-bot-record-json@v3: its session " + shadowReaderSession +
				" started at 2026-12-24T11:40:00Z, after release v1.2.0 (published 2026-12-24T08:00:00Z), the newest before the last staging ended at 2026-12-24T11:20:00Z",
			pass}},
		{name: "pass-with-25-counted-groups", copies: 23, lines: []string{counts(26, 25, 25, 1), pass}},
		{name: "24-counted-groups", copies: 22, code: 1, lines: []string{"FAIL: the record holds 24 counted groups; at least 25 must count"}},
		{name: "25-counted-groups-one-with-a-fault", copies: 23, edit: func(r map[string]any) { delete(shadowMember(r, copy1, 201), "parent_run") }, code: 1, verdicts: 2, lines: []string{
			"FAIL: group " + copy1 + " is counted with a run of main missing for #201: no run at its parent " + sha("f001"),
			"FAIL: the record holds 25 counted groups, 1 of them with a fault; at least 25 must count with none"}},
		{name: "25th-group-ended-after-the-stage-period-closed", copies: 23, edit: func(r map[string]any) {
			s := shadowAt(r, "id", copy23, "stagings")
			stackSet(s, "2026-12-24T11:50:00Z", "pushes", 0, "build", "result", "recorded_at")
			s["ended_at"] = "2026-12-24T11:50:00Z"
			const landing, landGroup = "01a2a77e-4a00-7000-8000-000000000005", "5d3c1e7a-0b2f-5a4e-9c61-7f8e2d4b6a05"
			land := recordCopy(r, "stagings", 1)
			land["id"], land["group_id"], land["started_at"], land["ended_at"] = landing, landGroup, "2026-12-24T11:31:00Z", "2026-12-24T11:45:00Z"
			stackSet(land, "checks/staged-build/"+landing+"/1", "pushes", 0, "ref")
			recordAppend(r, land, "stagings")
			recordAppend(r, map[string]any{"id": landGroup, "pass_at": "2026-12-24T11:30:00Z", "mode": "land"}, "group_modes")
		}, lines: []string{
			"1 build-service stagings " + window + " left out, as their groups are not in stage mode: 1 in land mode",
			counts(26, 25, 25, 1),
			"the reader's comment " + reader + " names merge-bot-record-json@v3: its session " + shadowReaderSession +
				" started at 2026-12-24T11:40:00Z, after release v1.3.0 (published 2026-12-24T11:30:00Z), the newest before the last staging ended at 2026-12-24T11:50:00Z",
			pass}},

		// A group counts once: its second runs and split halves are part of it.
		{name: "group-counted-twice-as-a-split-half", edit: func(r map[string]any) { shadowAt(r, "id", copy2, "stagings")["half_of"] = copy1 }, code: 1, lines: []string{
			"FAIL: the session's record counts a group twice: staging " + copy2 + " is a split half of staging " + copy1 + ", which is in another of the record's groups"}},
		{name: "split-half-in-the-group-it-split-from", edit: func(r map[string]any) {
			shadowAt(r, "id", copy2, "stagings")["half_of"] = copy1
			shadowJoin(r, copy1, copy2)
		}, lines: []string{counts(26, 25, 25, 1), pass}},
		{name: "group-counted-twice-as-a-second-run", edit: func(r map[string]any) {
			shadowAt(r, "id", copy2, "stagings")["group_id"] = "6c0e0000-0000-5000-8000-000000000001"
		}, code: 1, lines: []string{
			"FAIL: the session's record counts a group twice: staging " + copy2 + " is a second run of group 6c0e0000-0000-5000-8000-000000000001, whose staging " + copy1 + " is in another of the record's groups"}},
		{name: "second-run-in-its-group", edit: func(r map[string]any) {
			shadowAt(r, "id", copy2, "stagings")["group_id"] = "6c0e0000-0000-5000-8000-000000000001"
			shadowJoin(r, copy1, copy2)
		}, lines: []string{counts(26, 25, 25, 1), pass}},
		{name: "staging-named-twice", edit: func(r map[string]any) {
			recordAppend(r, recordCopy(shadowGroup(r, copy1), "stagings", 0), "session", "groups", 3, "stagings")
		}, code: 1, lines: []string{"FAIL: the session's record names staging " + copy1 + " twice, so its group is counted twice"}},
		{name: "stagings-of-two-groups-in-one-record-group", copies: 25, edit: func(r map[string]any) { shadowJoin(r, copy1, copy2) }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " of the session's record holds staging " + copy2 + " of another of the bot's groups"}},
		{name: "stage-mode-staging-left-out", edit: func(r map[string]any) { stackDrop(r, 2, "session", "groups") }, code: 1, lines: []string{
			"FAIL: the session's record leaves out stage-mode staging " + copy1}},
		{name: "staging-the-journal-does-not-hold", edit: func(r map[string]any) {
			recordAppend(r, map[string]any{"id": shadowAbsent, "commit": sha("5a5a"), "result": "passed"}, "session", "groups", 2, "stagings")
			shadowReaderNames(r)
		}, code: 1, lines: []string{
			"FAIL: the session's record names staging " + shadowAbsent + ", but the journal holds no stage-mode group " + shadowAbsent + " on the build service " + window}},
		{name: "staging-of-the-github-tester", edit: func(r map[string]any) {
			recordAppend(r, map[string]any{"id": shadowGitHub, "commit": sha("7c7c"), "result": "passed"}, "session", "groups", 2, "stagings")
			shadowReaderNames(r)
		}, code: 1, lines: []string{
			"FAIL: the session's record names staging " + shadowGitHub + ", but the journal holds no stage-mode group " + shadowGitHub + " on the build service " + window}},
		{name: "group-with-no-staging", edit: func(r map[string]any) {
			recordAppend(r, map[string]any{"stagings": []any{}, "members": []any{}, "counted": false, "reason": "no_result"}, "session", "groups")
		}, code: 1, lines: []string{"FAIL: the session's record holds a group with no staging (groups[27])"}},

		// The record gives each staging's commit, result and cause as the journal holds them, and
		// each member each staging tested.
		{name: "staging-with-another-commit", edit: func(r map[string]any) { stackSet(shadowGroup(r, copy1), other, "stagings", 0, "commit") }, code: 1, lines: []string{
			"FAIL: the session's record gives staging " + copy1 + " the commit " + other + ", but the journal gives " + sha("5a5a")}},
		{name: "staging-with-another-result", edit: func(r map[string]any) { stackSet(shadowGroup(r, copy1), "failed", "stagings", 0, "result") }, code: 1, lines: []string{
			"FAIL: the session's record gives staging " + copy1 + " the result failed, but the journal records its run passed"}},
		{name: "cause-of-a-passed-staging", edit: func(r map[string]any) {
			s := stackValue(shadowGroup(r, copy1), "stagings", 0).(map[string]any)
			s["cause"], s["cause_members"] = "leaves", []any{201}
		}, code: 1, lines: []string{
			"FAIL: the session's record judges the cause leaves #201 of staging " + copy1 + ", but the journal records its run passed"}},
		{name: "member-left-out", edit: func(r map[string]any) { stackDrop(shadowGroup(r, copy1), 0, "members") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " of the session's record leaves out #201 at " + sha("d0c9") + ", which staging " + copy1 + " tested"}},
		{name: "member-no-staging-tested", edit: func(r map[string]any) {
			recordAppend(shadowGroup(r, copy1), map[string]any{"number": 299, "head": sha("d12b"), "merged": false}, "members")
			recordAppend(r, map[string]any{"number": 299, "merged": false, "merged_at": nil, "head": map[string]any{"sha": sha("d12b")}, "merge_commit_sha": nil}, "pulls")
		}, code: 1, lines: []string{
			"FAIL: group " + copy1 + " of the session's record names #299 at " + sha("d12b") + ", which no staging of the group tested"}},
		{name: "member-named-twice", edit: func(r map[string]any) {
			recordAppend(shadowGroup(r, copy1), recordCopy(shadowGroup(r, copy1), "members", 1), "members")
		}, code: 1, lines: []string{"FAIL: group " + copy1 + " of the session's record names #202 at " + sha("d0ca") + " twice"}},

		// Each merge the record gives is GitHub's, and a merge it leaves out is not one.
		{name: "merged-member-github-shows-not-merged", edit: func(r map[string]any) {
			p := shadowAt(r, "number", 201, "pulls")
			p["merged"], p["merged_at"], p["merge_commit_sha"] = false, nil, nil
			shadowUncount(r, copy1, "not_merged_at_tested_head")
		}, code: 1, lines: []string{"FAIL: the session's record says the train merged #201 at " + sha("d0c9") + ", but GitHub shows #201 not merged"}},
		{name: "merged-member-at-another-head", edit: both(otherHead, func(r map[string]any) { shadowUncount(r, copy1, "not_merged_at_tested_head") }), code: 1, lines: []string{
			"FAIL: the session's record says the train merged #201 at its tested head " + sha("d0c9") + ", but GitHub shows it merged at head " + other}},
		{name: "merge-commit-differs", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 201)
			m["merge_commit"] = other
			stackSet(m, other, "merge_run", "commit")
		}, code: 1, lines: []string{"FAIL: the session's record gives #201's merge commit as " + other + ", but GitHub gives " + sha("e0c9")}},
		{name: "parent-differs", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 202)
			m["parent"] = other
			stackSet(m, other, "parent_run", "commit")
		}, code: 1, lines: []string{
			"FAIL: the session's record gives #202's parent as " + other + ", but the first parent of its merge commit " + sha("e0ca") + " on GitHub is " + sha("e0c9")}},
		{name: "unmerged-member-github-merged", edit: unmerge, code: 1, lines: []string{
			"FAIL: the session's record says the train did not merge #201 at " + sha("d0c9") + ", but GitHub shows it merged at that head, so the record owes its comparison"}},
		{name: "pulls-unread", edit: func(r map[string]any) { r["pulls"] = nil }, code: 3, lines: []string{
			"UNKNOWN: GitHub's pull requests of the members the session's record names were not read"}},
		{name: "merge-commit-unread", edit: func(r map[string]any) {
			commits := stackValue(r, "commits").([]any)
			stackSet(r, slices.DeleteFunc(slices.Clone(commits), func(c any) bool { return c.(map[string]any)["sha"] == sha("e0c9") }), "commits")
		}, code: 3, lines: []string{"UNKNOWN: GitHub's commit " + sha("e0c9") + ", #201's merge commit, was not read"}},

		// A counted group ended with a pass or a failure, the train merged each member of its passed
		// stagings at its tested head, and the record has main's runs for each merge.
		{name: "counted-group-with-no-result", edit: late, code: 1, lines: []string{
			"push 1 of stage-mode group " + copy1 + " has a passed result recorded at 2026-12-24T12:05:00Z, not before 2026-12-24T12:00:00Z, so it is not counted",
			"FAIL: group " + copy1 + " is counted, but its last staging " + copy1 + " did not end with a pass or a failure"}},
		{name: "no_result-holds", edit: both(late, func(r map[string]any) { shadowUncount(r, copy1, "no_result") }), lines: []string{counts(27, 25, 25, 2), pass}},
		{name: "no_result-does-not-hold", edit: func(r map[string]any) { shadowUncount(r, copy1, "no_result") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " does not count as no_result, but its last staging " + copy1 + " ended passed"}},
		{name: "passed-group-with-a-member-not-merged-at-its-tested-head", edit: both(otherHead, unmerge), code: 1, lines: []string{
			"FAIL: group " + copy1 + " is counted as a passed group with #201, which the train did not merge at its tested head " + sha("d0c9")}},
		{name: "not_merged_at_tested_head-holds", edit: both(otherHead, unmerge, func(r map[string]any) { shadowUncount(r, copy1, "not_merged_at_tested_head") }),
			lines: []string{counts(27, 25, 25, 2), pass}},
		{name: "not_merged_at_tested_head-does-not-hold", edit: func(r map[string]any) { shadowUncount(r, copy1, "not_merged_at_tested_head") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " does not count as not_merged_at_tested_head, but GitHub shows each member of its passed stagings merged at its tested head"}},
		{name: "run-of-main-missing", edit: func(r map[string]any) { delete(shadowMember(r, copy1, 201), "parent_run") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " is counted with a run of main missing for #201: no run at its parent " + sha("f001")}},
		{name: "run-of-main-at-another-commit", edit: func(r map[string]any) { stackSet(shadowMember(r, copy1, 201), other, "merge_run", "commit") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " is counted with a run of main missing for #201: the run at its merge commit " + sha("e0c9") + " is of commit " + other}},
		{name: "failures-of-a-run-of-main-unread", edit: func(r map[string]any) { recordDelete(shadowMember(r, copy1, 202), "failures", "merge_run") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " is counted with a run of main missing for #202: the failures of the run at its merge commit " + sha("e0ca") + " were not read"}},
		{name: "run-of-main-with-no-run-id", edit: func(r map[string]any) { stackSet(shadowMember(r, copy1, 201), " ", "merge_run", "run") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " is counted with a run of main missing for #201: the run at its merge commit " + sha("e0c9") + " gives no run id"}},
		{name: "runs_missing-holds-for-a-run-with-no-run-id", edit: func(r map[string]any) {
			stackSet(shadowMember(r, copy1, 201), "", "parent_run", "run")
			shadowUncount(r, copy1, "runs_missing")
		}, lines: []string{counts(27, 25, 25, 2), pass}},
		{name: "runs_missing-holds", edit: func(r map[string]any) {
			delete(shadowMember(r, copy1, 201), "parent_run")
			shadowUncount(r, copy1, "runs_missing")
		}, lines: []string{counts(27, 25, 25, 2), pass}},
		{name: "runs_missing-does-not-hold", edit: func(r map[string]any) { shadowUncount(r, copy1, "runs_missing") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " does not count as runs_missing, but the session's record gives main's runs at the merge commit and the parent, with their failures, of each member the train merged"}},

		// No counted group that the bot passed has a member whose merge commit has a failure its
		// parent lacks, as R5 counts a failure.
		{name: "new-failure-at-a-merge-commit", edit: newFailure, code: 1, lines: []string{
			"FAIL: the bot passed group " + copy1 + ", but #202's merge commit " + sha("e0ca") + " has failures its parent lacks: //a:a_test"}},
		{name: "new-record-in-a-test-that-failed-at-the-parent", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 202)
			stackSet(m, shadowFailures("FAILED", "a.TestA", "a.TestB"), "merge_run", "failures")
			stackSet(m, shadowFailures("FAILED", "a.TestA"), "parent_run", "failures")
		}, code: 1, lines: []string{
			"FAIL: the bot passed group " + copy1 + ", but #202's merge commit " + sha("e0ca") + " has failures its parent lacks: //a:a_test"}},
		{name: "new-failure-with-no-records", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 202)
			stackSet(m, shadowFailures("FAILED"), "merge_run", "failures")
			stackSet(m, shadowFailures("FAILED", "a.TestA"), "parent_run", "failures")
		}, code: 1, lines: []string{
			"FAIL: the bot passed group " + copy1 + ", but #202's merge commit " + sha("e0ca") + " has failures its parent lacks: //a:a_test"}},
		{name: "timeout-that-the-parent-has-too", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 202)
			stackSet(m, shadowFailures("TIMEOUT", "a.TestA"), "merge_run", "failures")
			stackSet(m, shadowFailures("TIMEOUT", "a.TestA"), "parent_run", "failures")
		}, code: 1, lines: []string{
			"FAIL: the bot passed group " + copy1 + ", but #202's merge commit " + sha("e0ca") + " has failures its parent lacks: //a:a_test"}},
		{name: "record-twice-that-the-parent-has-once", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 202)
			stackSet(m, shadowFailures("FAILED", "a.TestA", "a.TestA"), "merge_run", "failures")
			stackSet(m, shadowFailures("FAILED", "a.TestA"), "parent_run", "failures")
		}, code: 1, lines: []string{
			"FAIL: the bot passed group " + copy1 + ", but #202's merge commit " + sha("e0ca") + " has failures its parent lacks: //a:a_test"}},
		{name: "failure-its-parent-has-with-the-same-records", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 202)
			stackSet(m, shadowFailures("FAILED", "a.TestA"), "merge_run", "failures")
			stackSet(m, shadowFailures("FAILED", "a.TestA"), "parent_run", "failures")
		}, lines: []string{counts(27, 26, 26, 1), pass}},
		{name: "failure-whose-records-are-among-its-parents", edit: func(r map[string]any) {
			m := shadowMember(r, copy1, 202)
			stackSet(m, shadowFailures("FAILED", "a.TestB"), "merge_run", "failures")
			stackSet(m, shadowFailures("FAILED", "a.TestA", "a.TestB"), "parent_run", "failures")
		}, lines: []string{counts(27, 26, 26, 1), pass}},
		{name: "failure-with-a-status-r5-does-not-count", edit: func(r map[string]any) {
			stackSet(shadowMember(r, copy1, 202), shadowFailures("FLAKY", "a.TestA"), "merge_run", "failures")
		}, code: 3, lines: []string{
			`UNKNOWN: the session's record gives #202's run at ` + sha("e0ca") + ` a failure of //a:a_test with status "FLAKY", which is none of FAILED, TIMEOUT and FAILED_TO_BUILD`}},
		{name: "run-of-main-missing-beside-a-failure-with-a-status-r5-does-not-count", edit: func(r map[string]any) {
			delete(shadowMember(r, copy1, 201), "parent_run")
			stackSet(shadowMember(r, copy1, 202), shadowFailures("FLAKY", "a.TestA"), "merge_run", "failures")
		}, code: 1, verdicts: 2, lines: []string{
			"FAIL: group " + copy1 + " is counted with a run of main missing for #201: no run at its parent " + sha("f001"),
			`UNKNOWN: the session's record gives #202's run at ` + sha("e0ca") + ` a failure of //a:a_test with status "FLAKY", which is none of FAILED, TIMEOUT and FAILED_TO_BUILD`}},
		{name: "new-failure-beside-a-failure-with-no-label", edit: func(r map[string]any) {
			newFailure(r)
			stackSet(shadowMember(r, copy1, 201), []any{map[string]any{"label": "", "status": "FAILED", "records": []any{"a.TestA"}}}, "parent_run", "failures")
		}, code: 1, verdicts: 2, lines: []string{
			"FAIL: the bot passed group " + copy1 + ", but #202's merge commit " + sha("e0ca") + " has failures its parent lacks: //a:a_test",
			"UNKNOWN: the session's record gives #201's run at " + sha("f001") + " a failure with no label"}},
		{name: "new-failure-with-other-changes", edit: both(otherChanges, newFailure), code: 1, lines: []string{
			"FAIL: group " + copy1 + " is counted where other changes that the train merged between its members can cause the failure at #202's merge commit: " + other + " is not #201's merge commit"}},
		{name: "other_changes-holds", edit: both(otherChanges, newFailure, func(r map[string]any) { shadowUncount(r, copy1, "other_changes") }),
			lines: []string{counts(27, 25, 25, 2), pass}},
		{name: "other_changes-does-not-hold", edit: func(r map[string]any) { shadowUncount(r, copy1, "other_changes") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " does not count as other_changes, but no member the train merged has a new failure with other changes at or before it"}},
		{name: "new-failure-of-a-member-of-a-failed-group", edit: func(r map[string]any) {
			stackSet(shadowMember(r, shadowFailed, 103), shadowFailures("FAILED", "a.TestA"), "merge_run", "failures")
		}, lines: []string{counts(27, 26, 26, 1), pass}},

		// A group that does not count gives a reason the evidence shows, and a counted one gives none.
		{name: "counted-group-with-a-reason", edit: func(r map[string]any) { shadowGroup(r, copy1)["reason"] = "runs_missing" }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " is counted, but gives the reason runs_missing"}},
		{name: "group-that-does-not-count-with-no-reason", edit: func(r map[string]any) { shadowGroup(r, copy1)["counted"] = false }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " does not count, and the session's record gives no reason"}},
		{name: "reason-outside-the-codes", edit: func(r map[string]any) { shadowUncount(r, copy1, "flaky") }, code: 1, lines: []string{
			`FAIL: group ` + copy1 + ` gives the reason "flaky", which is none of no_result, runs_missing, not_merged_at_tested_head, other_changes and planted_fault`}},
		{name: "counted-group-with-a-reason-outside-the-codes", edit: func(r map[string]any) { shadowGroup(r, copy1)["reason"] = "flaky" }, code: 1, verdicts: 2, lines: []string{
			`FAIL: group ` + copy1 + ` gives the reason "flaky", which is none of no_result, runs_missing, not_merged_at_tested_head, other_changes and planted_fault`,
			"FAIL: group " + copy1 + " is counted, but gives the reason flaky"}},
		{name: "counted-group-with-a-reason-outside-the-codes-and-a-run-missing", edit: func(r map[string]any) {
			shadowGroup(r, copy1)["reason"] = "flaky"
			delete(shadowMember(r, copy1, 201), "parent_run")
		}, code: 1, verdicts: 3, lines: []string{
			`FAIL: group ` + copy1 + ` gives the reason "flaky", which is none of no_result, runs_missing, not_merged_at_tested_head, other_changes and planted_fault`,
			"FAIL: group " + copy1 + " is counted with a run of main missing for #201: no run at its parent " + sha("f001"),
			"FAIL: group " + copy1 + " is counted, but gives the reason flaky"}},
		{name: "planted_fault-of-another-group", edit: func(r map[string]any) { shadowUncount(r, copy1, "planted_fault") }, code: 1, lines: []string{
			"FAIL: group " + copy1 + " does not count as planted_fault, but the planted fault names staging " + planted + " of another group"}},
		{name: "planted-group-with-another-reason", edit: func(r map[string]any) { shadowGroup(r, planted)["reason"] = "no_result" }, code: 1, lines: []string{
			"FAIL: the planted fault's group " + planted + " gives the reason no_result, not planted_fault"}},

		// One group has a planted fault, which the bot failed with that cause, and a comment from
		// before its start gives the member and the cause.
		{name: "no-planted-fault", edit: func(r map[string]any) {
			recordDelete(r, "planted", "session")
			g := shadowGroup(r, planted)
			g["counted"] = true
			delete(g, "reason")
		}, code: 1, lines: []string{"FAIL: the session's record names no planted fault"}},
		{name: "planted-group-passed", edit: func(r map[string]any) {
			stackSet(r, copy24, "session", "planted", "staging")
			stackSet(r, 247, "session", "planted", "member")
			shadowUncount(r, copy24, "planted_fault")
			g := shadowGroup(r, planted)
			g["counted"] = true
			delete(g, "reason")
			stackSet(r, "Planted fault: #247 fails //a:a_test on purpose, so the bot must fail its group with the cause leaves #247.", "planted_comment", "body")
			stackSet(r, "2026-12-24T09:45:00Z", "planted_comment", "created_at")
		}, code: 1, lines: []string{"FAIL: the bot passed the planted fault's group " + copy24}},
		{name: "planted-group-failed-for-another-member", edit: func(r map[string]any) {
			stackSet(r, 301, "session", "planted", "member")
			stackSet(r, "Planted fault: #301 fails //c:c_test on purpose, so the bot must fail its group with the cause leaves #301.", "planted_comment", "body")
		}, code: 1, lines: []string{"FAIL: the bot gave the planted fault's group " + planted + " the cause leaves #302, not leaves #301"}},
		{name: "planted-group-failed-for-the-member-and-another", edit: func(r map[string]any) {
			s := shadowAt(r, "id", planted, "stagings")
			left := maps.Clone(stackValue(s, "left", 0).(map[string]any))
			left["number"], left["head"] = float64(301), shadowAt(s, "number", 301, "members")["head"]
			s["left"] = append(slices.Clone(s["left"].([]any)), left)
			stackSet(shadowGroup(r, planted), []any{float64(301), float64(302)}, "stagings", 0, "cause_members")
		}, code: 1, lines: []string{"FAIL: the bot gave the planted fault's group " + planted + " the cause leaves #301, #302, not leaves #302"}},
		{name: "planted-group-failed-with-another-verdict", edit: func(r map[string]any) {
			stackSet(r, "splits", "session", "planted", "cause")
			stackSet(r, "Planted fault: #302 fails //c:c_test on purpose, so the bot must fail its group with the cause splits #302.", "planted_comment", "body")
		}, code: 1, lines: []string{"FAIL: the bot gave the planted fault's group " + planted + " the cause leaves #302, not splits #302"}},
		{name: "planted-comment-after-the-start", edit: func(r map[string]any) { stackSet(r, "2026-12-24T11:05:00Z", "planted_comment", "created_at") }, code: 1, lines: []string{
			"FAIL: the planted fault's comment " + comment + " came at 2026-12-24T11:05:00Z, not before its group " + planted + " started at 2026-12-24T11:00:00Z"}},
		{name: "planted-comment-edited-after-the-start", edit: func(r map[string]any) { stackSet(r, "2026-12-24T11:30:00Z", "planted_comment", "edited_at") }, code: 1, lines: []string{
			"FAIL: the planted fault's comment " + comment + " was edited at 2026-12-24T11:30:00Z, not before its group " + planted + " started at 2026-12-24T11:00:00Z"}},
		{name: "planted-comment-edited-before-the-start", edit: func(r map[string]any) { stackSet(r, "2026-12-24T10:50:00Z", "planted_comment", "edited_at") },
			lines: []string{pass}},
		{name: "planted-comment-deleted", edit: func(r map[string]any) { stackSet(r, "2026-12-24T11:30:00Z", "planted_comment", "deleted_at") }, code: 1, lines: []string{
			"FAIL: the planted fault's comment " + comment + " is deleted"}},
		{name: "planted-comment-on-another-issue", edit: func(r map[string]any) { stackSet(r, "INFRA-1", "planted_comment", "issue_key") }, code: 1, lines: []string{
			"FAIL: the planted fault's comment " + comment + " is on INFRA-1, not on INFRA-7964"}},
		{name: "planted-comment-names-another-member", edit: func(r map[string]any) {
			stackSet(r, "Planted fault: #3021 fails //c:c_test on purpose; the cause is leaves.", "planted_comment", "body")
		}, code: 1, lines: []string{"FAIL: the planted fault's comment " + comment + " does not name #302"}},
		{name: "planted-comment-names-no-cause", edit: func(r map[string]any) {
			stackSet(r, "Planted fault: #302 fails //c:c_test on purpose, and the group must not pass.", "planted_comment", "body")
		}, code: 1, lines: []string{"FAIL: the planted fault's comment " + comment + " does not name the cause leaves"}},
		{name: "planted-group-counted", edit: func(r map[string]any) {
			g := shadowGroup(r, planted)
			g["counted"] = true
			delete(g, "reason")
		}, code: 1, lines: []string{"FAIL: the planted fault's group " + planted + " counts among the 25"}},
		{name: "planted-staging-not-a-stage-mode-group", edit: func(r map[string]any) {
			stackSet(r, shadowGitHub, "session", "planted", "staging")
			g := shadowGroup(r, planted)
			g["counted"] = true
			delete(g, "reason")
		}, code: 1, lines: []string{
			"FAIL: the session's record names staging " + shadowGitHub + " as the planted fault's, but the journal holds no stage-mode group " + shadowGitHub + " on the build service " + window}},
		{name: "planted-comment-unread", edit: func(r map[string]any) { r["planted_comment"] = nil }, code: 3, lines: []string{
			"UNKNOWN: the planted fault's comment " + comment + " was not read"}},

		// A reader's comment names the version of the record that the check reads, and the reader's
		// session started after the newest release that ran a group of this evidence.
		{name: "no-reader-comment", edit: func(r map[string]any) { r["reader_comments"] = []any{} }, code: 1, lines: []string{
			"FAIL: no reader's comment names merge-bot-record-json@v3"}},
		{name: "reader-comment-names-an-older-version", edit: func(r map[string]any) { stackDrop(r, 1, "reader_comments") }, code: 1, lines: []string{
			"FAIL: no reader's comment names merge-bot-record-json@v3: comment " + shadowOlderReaderID + " names merge-bot-record-json@v2, an older version of the record"}},
		{name: "reader-comment-names-another-version", edit: func(r map[string]any) {
			stackDrop(r, 0, "reader_comments")
			stackSet(r, "Reader's check of merge-bot-record-json@v31: each comparison holds.", "reader_comments", 0, "body")
		}, code: 1, lines: []string{"FAIL: no reader's comment names merge-bot-record-json@v3"}},
		{name: "reader-comment-names-v3beta", edit: func(r map[string]any) {
			stackDrop(r, 0, "reader_comments")
			c := shadowAt(r, "id", reader, "reader_comments")
			c["body"] = strings.Replace(c["body"].(string), "merge-bot-record-json@v3:", "merge-bot-record-json@v3beta:", 1)
		}, code: 1, lines: []string{"FAIL: no reader's comment names merge-bot-record-json@v3"}},
		{name: "reader-comment-names-v3-at-the-end-of-a-sentence", edit: func(r map[string]any) {
			c := shadowAt(r, "id", reader, "reader_comments")
			c["body"] = strings.Replace(c["body"].(string), "merge-bot-record-json@v3:", "the record:", 1) + " Read merge-bot-record-json@v3."
		}, lines: []string{
			"the reader's comment " + reader + " names merge-bot-record-json@v3: its session " + shadowReaderSession +
				" started at 2026-12-24T11:40:00Z, after release v1.2.0 (published 2026-12-24T08:00:00Z), the newest before the last staging ended at 2026-12-24T11:20:00Z",
			pass}},
		{name: "reader-comment-leaves-out-a-staging", edit: func(r map[string]any) {
			c := shadowAt(r, "id", reader, "reader_comments")
			c["body"] = strings.ReplaceAll(c["body"].(string), copy1, "")
		}, code: 1, lines: []string{
			"FAIL: the reader's comment " + reader + " does not name staging " + copy1 + " of the session's record, so it does not show the reader checked their comparisons and causes"}},
		{name: "reader-comment-leaves-out-seven-stagings", edit: func(r map[string]any) {
			c := shadowAt(r, "id", reader, "reader_comments")
			for k := 1; k <= 7; k++ {
				c["body"] = strings.ReplaceAll(c["body"].(string), fmt.Sprintf("01a2a77e-5%03d-7000-8000-%012d", k, k), "")
			}
		}, code: 1, lines: []string{
			"FAIL: the reader's comment " + reader + " does not name stagings " + copy1 + ", " + copy2 +
				", 01a2a77e-5003-7000-8000-000000000003, 01a2a77e-5004-7000-8000-000000000004, 01a2a77e-5005-7000-8000-000000000005 and 2 more of the session's record, so it does not show the reader checked their comparisons and causes"}},
		{name: "reader-session-started-before-the-newest-release", edit: func(r map[string]any) {
			stackSet(r, shadowEarlySession, "reader_comments", 1, "author", "id")
			recordAppend(r, map[string]any{"tag_name": "v1.2.1", "published_at": "2026-12-24T11:10:00Z", "draft": false}, "releases")
		}, code: 1, lines: []string{
			"FAIL: the reader's session " + shadowEarlySession + " started at 2026-12-24T11:00:00Z, before release v1.2.1 (published 2026-12-24T11:10:00Z), which can have run group " + shadowFailed}},
		{name: "reader-by-a-person", edit: func(r map[string]any) { stackSet(r, "person", "reader_comments", 1, "author", "kind") }, code: 1, lines: []string{
			"FAIL: the reader's comment " + reader + " is by a person, not a session"}},
		{name: "reader-session-not-proven", edit: func(r map[string]any) { stackSet(r, false, "reader_comments", 1, "author", "proven") }, code: 1, lines: []string{
			"FAIL: the reader's comment " + reader + " is by session " + shadowReaderSession + ", which Dispatch does not prove"}},
		{name: "reader-session-not-a-uuidv7", edit: func(r map[string]any) {
			stackSet(r, "6ba7b810-9dad-41d1-80b4-00c04fd430c8", "reader_comments", 1, "author", "id")
		}, code: 1, lines: []string{
			"FAIL: the reader's comment " + reader + " is by session 6ba7b810-9dad-41d1-80b4-00c04fd430c8, which is no UUIDv7, so its start is unread"}},
		{name: "reader-comment-deleted", edit: func(r map[string]any) { stackSet(r, "2026-12-24T11:58:00Z", "reader_comments", 1, "deleted_at") }, code: 1, lines: []string{
			"FAIL: the reader's comment " + reader + " is deleted"}},
		{name: "one-of-two-reader-comments-passes", edit: func(r map[string]any) {
			c := recordCopy(r, "reader_comments", 1)
			c["id"] = "01a2a7e0-0000-7000-8000-000000000d20"
			stackSet(c, "person", "author", "kind")
			stackSet(r, append([]any{c}, stackValue(r, "reader_comments").([]any)...), "reader_comments")
		}, lines: []string{
			"the reader's comment " + reader + " names merge-bot-record-json@v3: its session " + shadowReaderSession +
				" started at 2026-12-24T11:40:00Z, after release v1.2.0 (published 2026-12-24T08:00:00Z), the newest before the last staging ended at 2026-12-24T11:20:00Z",
			pass}},
		{name: "record-read-from-a-session-file", edit: func(r map[string]any) { r["session_source"] = nil }, code: 3, lines: []string{
			"UNKNOWN: a --session file has no Dispatch version for a reader's comment to name"}},
		{name: "reader-comments-unread", edit: func(r map[string]any) { r["reader_comments"] = nil }, code: 3, lines: []string{
			"UNKNOWN: the comments of INFRA-7964 were not read"}},
		{name: "releases-unread", edit: func(r map[string]any) { r["releases"] = nil }, code: 3, lines: []string{
			"UNKNOWN: GitHub's releases of acme/widgets were not read"}},
		{name: "no-release-before-the-last-staging-ended", edit: func(r map[string]any) { stackDrop(r, 2, "releases") }, code: 3, lines: []string{
			"UNKNOWN: GitHub lists no release of acme/widgets published before 2026-12-24T11:20:00Z, when the last staging ended, so the release that ran the groups is unread"}},
		{name: "stage-mode-staging-with-no-end", edit: func(r map[string]any) { shadowAt(r, "id", planted, "stagings")["ended_at"] = nil }, code: 3, lines: []string{
			"UNKNOWN: stage-mode staging " + planted + " has no end time, so the newest release before the last staging ended is unread"}},

		// A record with no group reads UNKNOWN.
		{name: "session-with-no-group", edit: func(r map[string]any) { stackSet(r, []any{}, "session", "groups") }, code: 3, lines: []string{
			"UNKNOWN: the session's record holds no group"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := shadowRecord(t, cmp.Or(tc.copies, 24))
			if tc.edit != nil {
				tc.edit(r)
			}
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, tc.code, ""}, code, text)
			for _, line := range tc.lines {
				if !strings.Contains(text, line+"\n") {
					t.Errorf("output lacks the line %q:\n%s", line, text)
				}
			}
			verdicts := 0
			for line := range strings.Lines(text) {
				if strings.HasPrefix(line, "FAIL: ") || strings.HasPrefix(line, "UNKNOWN: ") {
					verdicts++
				}
			}
			want := tc.verdicts
			if want == 0 && tc.code != 0 {
				want = 1
			}
			if verdicts != want {
				t.Errorf("%d verdict lines, want %d:\n%s", verdicts, want, text)
			}
		})
	}
}

// shadowCopyAt adds a copy of 01…01 as staging id of the bot's group group, started at start,
// and, unless named, leaves it out of the session's record; named, the reader's comment names it.
func shadowCopyAt(r map[string]any, id, group string, k int, numbers map[int]int, start string, named bool) {
	shadowAddCopy(r, shadowPassed, id, group, k, numbers)
	shadowAt(r, "id", id, "stagings")["started_at"] = start
	if !named {
		shadowForget(r, id)
		return
	}
	shadowReaderNames(r)
}

// shadowForget leaves the record group of staging id out of the session's record.
func shadowForget(r map[string]any, id string) {
	groups := slices.DeleteFunc(slices.Clone(stackValue(r, "session", "groups").([]any)), func(g any) bool {
		return stackValue(g, "stagings", 0, "id") == id
	})
	stackSet(r, groups, "session", "groups")
}

// A group belongs to the window of its first staging, with its second runs and split halves. The
// groups whose first staging started before --since are the smoke window: none of them counts,
// the record names none of them, and the planted fault's group is not one of them. Each accepted
// run of the window names the one shared remote cache.
func TestBuildShadowCountsGroupsInTheWindowOfTheirFirstStaging(t *testing.T) {
	t.Parallel()
	const (
		early   = "01a2a77e-7001-7000-8000-000000000001"
		half    = "01a2a77e-7002-7000-8000-000000000002"
		retest  = "01a2a77e-7003-7000-8000-000000000003"
		copy2   = "01a2a77e-5002-7000-8000-000000000002"
		copy24  = "01a2a77e-5024-7000-8000-000000000024"
		planted = "01a2a77e-6001-7000-8000-000000000001"
		unread  = "01a2a77e-4800-7000-8000-000000000008"
		before  = "2026-12-24T08:59:59Z"
	)
	pass := "PASS: build-shadow"
	counts := func(groups, counted, clean, uncounted int) string {
		return fmt.Sprintf("the session's record holds %d groups: %d counted, %d of them with no fault, and %d that do not count", groups, counted, clean, uncounted)
	}
	smoke := func(n int) string {
		return fmt.Sprintf("%d build-service stagings left out, as their groups started before --since 2026-12-24T09:00:00Z, in the smoke window", n)
	}
	// earlyGroup adds a group whose first staging, early, started a second before --since.
	earlyGroup := func(named bool) func(map[string]any) {
		return func(r map[string]any) {
			shadowCopyAt(r, early, "6c0e0000-0000-5000-a000-000000000001", 61, map[int]int{101: 401, 102: 402}, before, named)
		}
	}
	// splitHalf adds half, a split half of early that started after --since.
	splitHalf := func(named bool) func(map[string]any) {
		return func(r map[string]any) {
			earlyGroup(false)(r)
			shadowCopyAt(r, half, "6c0e0000-0000-5000-a000-000000000002", 62, map[int]int{101: 403, 102: 404}, "2026-12-24T10:00:00Z", named)
			shadowAt(r, "id", half, "stagings")["half_of"] = early
		}
	}
	for _, tc := range []struct {
		name   string
		copies int
		edit   func(map[string]any)
		code   int
		lines  []string
	}{
		{name: "24-counted-groups-and-one-a-second-before-since", copies: 22, edit: earlyGroup(false), code: 1, lines: []string{
			smoke(1), "FAIL: the record holds 24 counted groups; at least 25 must count"}},
		{name: "25th-group-at-since", copies: 22, edit: func(r map[string]any) {
			shadowCopyAt(r, early, "6c0e0000-0000-5000-a000-000000000001", 61, map[int]int{101: 401, 102: 402}, "2026-12-24T09:00:00Z", true)
		}, lines: []string{counts(26, 25, 25, 1), pass}},
		{name: "group-before-since-named", copies: 23, edit: earlyGroup(true), code: 1, lines: []string{
			"FAIL: the session's record names staging " + early + ", but its group started before --since: its first staging " + early +
				" started at 2026-12-24T08:59:59Z, before 2026-12-24T09:00:00Z"}},
		{name: "planted-group-before-since", edit: func(r map[string]any) {
			shadowAt(r, "id", planted, "stagings")["started_at"] = before
			shadowForget(r, planted)
		}, code: 1, lines: []string{
			"FAIL: the planted fault's group started before --since: its first staging " + planted + " started at 2026-12-24T08:59:59Z, before 2026-12-24T09:00:00Z"}},
		{name: "split-half-after-since-of-a-group-before-since", edit: splitHalf(false), lines: []string{smoke(2), counts(27, 26, 26, 1), pass}},
		{name: "split-half-after-since-of-a-group-before-since-named", edit: splitHalf(true), code: 1, lines: []string{
			"FAIL: the session's record names staging " + half + ", but its group started before --since: its first staging " + early +
				" started at 2026-12-24T08:59:59Z, before 2026-12-24T09:00:00Z"}},
		{name: "second-run-after-since-of-a-group-before-since-named", edit: func(r map[string]any) {
			earlyGroup(false)(r)
			shadowCopyAt(r, retest, "6c0e0000-0000-5000-a000-000000000003", 63, map[int]int{101: 405, 102: 406}, "2026-12-24T10:00:00Z", true)
			shadowAt(r, "id", retest, "stagings")["group_id"] = "6c0e0000-0000-5000-a000-000000000001"
		}, code: 1, lines: []string{
			"FAIL: the session's record names staging " + retest + ", but its group started before --since: its first staging " + early +
				" started at 2026-12-24T08:59:59Z, before 2026-12-24T09:00:00Z"}},
		{name: "split-half-of-an-unread-staging", edit: func(r map[string]any) { shadowAt(r, "id", copy2, "stagings")["half_of"] = unread }, code: 3, lines: []string{
			"UNKNOWN: staging " + copy2 + " is a split half of staging " + unread + ", which the bot's stagings read from 2026-12-23 do not hold, so whether its group started before --since is unread"}},
		{name: "group-formed-before-the-stagings-read", edit: func(r map[string]any) {
			shadowAt(r, "id", "6c0e0000-0000-5000-8000-000000000002", "group_modes")["pass_at"] = "2026-12-22T23:00:00Z"
		}, code: 3, lines: []string{
			"UNKNOWN: staging " + copy2 + "'s group 6c0e0000-0000-5000-8000-000000000002 formed at 2026-12-22T23:00:00Z, before 2026-12-23, the first day of the bot's stagings read, so whether its group started before --since is unread"}},
		{name: "two-cache-names-across-the-window", edit: func(r map[string]any) {
			stackSet(shadowAt(r, "staging", copy24, "groups"), "grpcs://other-cache.example", "evidence", "parts", 0, "bep", "options", "remote_cache")
		}, code: 1, lines: []string{`FAIL: the parts name 2 remote caches, "grpcs://cache.example" and "grpcs://other-cache.example", not one shared cache`}},
		{name: "another-cache-name-in-the-smoke-window", edit: func(r map[string]any) {
			earlyGroup(false)(r)
			stackSet(shadowAt(r, "staging", early, "groups"), "grpcs://other-cache.example", "evidence", "parts", 0, "bep", "options", "remote_cache")
		}, lines: []string{smoke(1), counts(27, 26, 26, 1), pass}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := shadowRecord(t, cmp.Or(tc.copies, 24))
			tc.edit(r)
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, tc.code, ""}, code, text)
			checkVerdictLines(t, fixtureCase{tc.name, tc.code, ""}, text, nil)
			for _, line := range tc.lines {
				if !strings.Contains(text, line+"\n") {
					t.Errorf("output lacks the line %q:\n%s", line, text)
				}
			}
		})
	}
}

// A version a reader's comment names is <artifact>@v<N> where the name starts a word and the
// digits end it: at the end of the text, a space, or a mark other than -, _ and a . that a letter
// or digit follows.
func TestBuildShadowReadsTheVersionsAReaderNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body string
		want []int
	}{
		{"Read merge-bot-record-json@v3", []int{3}},
		{"Read merge-bot-record-json@v3.", []int{3}},
		{"Read merge-bot-record-json@v3. Then the stagings.", []int{3}},
		{"Read merge-bot-record-json@v3, each comparison.", []int{3}},
		{"Read merge-bot-record-json@v3\nnext line", []int{3}},
		{"(merge-bot-record-json@v3)", []int{3}},
		{"merge-bot-record-json@v2 and merge-bot-record-json@v3", []int{2, 3}},
		{"Read merge-bot-record-json@v3beta", nil},
		{"Read merge-bot-record-json@v3.1", nil},
		{"Read merge-bot-record-json@v3.x", nil},
		{"Read merge-bot-record-json@v3_x", nil},
		{"Read merge-bot-record-json@v3-rc", nil},
		{"Read old-merge-bot-record-json@v3", nil},
		{"Read merge-bot-record-json@v", nil},
	} {
		if got := shadowArtifactVersions(tc.body, "merge-bot-record-json"); !slices.Equal(got, tc.want) {
			t.Errorf("the versions %q names = %v, want %v", tc.body, got, tc.want)
		}
	}
}
