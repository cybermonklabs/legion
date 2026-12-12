package raw

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

const (
	candidateCommit39  = "0101acdfdd582af9e4ff787b145b7335effe893a"
	candidateCommit108 = "9d1aabcf25c5a5a043e67941ccbccdbbfd6d53fb"
	candidateCommit112 = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"
	candidateCommit134 = "fca92741bccbcdcfc2028e90bc0b89a4b1fe72bf"
)

func hasUnreadable(w window.Window, kind, subject, substr string) bool {
	return slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
		return (kind == "" || u.Kind == kind) && (subject == "" || u.Subject == subject) &&
			strings.Contains(u.Reason+" "+u.Detail, substr)
	})
}

// TestCandidateReleasePreFirstPartPhaseAndStartDistinctions verifies pre-first-part
// build selection, start moves, step/verifying/past-review slot distinctions,
// candidate agreement/disagreement, and unknown-commit refusal (no label inference).
func TestCandidateReleasePreFirstPartPhaseAndStartDistinctions(t *testing.T) {
	t.Parallel()
	at := func(clock string) string { return "2001-03-05T" + clock + "Z" }

	t.Run("non-planning first step starts a run under 0101acdf but not v22.14.1", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			commit string
			starts bool
		}{
			{name: "0101acdf starts on admitted->implementing", commit: candidateCommit39, starts: true},
			{name: "v22.14.1 does not start on admitted->implementing", commit: reentryCommits["legion-v22.14.1"], starts: false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				m, boot := lateFirstPart(t, "legion-v26.39.2", candidateCommit39, "10:30:00")
				w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", row.commit}), map[string]string{
					RawLogFile: jsonLines(
						moved("09:30:00", "admitted", "implementing", "gate_opened"),
						moved("10:00:00", "implementing", "done", "pull_request_merged"),
						boot),
					RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
				})
				segs := w.Issues["ACME-1"].Timeline.Segments
				startedAtMove := slices.ContainsFunc(segs, func(s window.WorkSegment) bool {
					return s.Phase == "implementing" && s.Start.Equal(mustAt(t, at("09:30:00")))
				})
				if startedAtMove != row.starts {
					t.Fatalf("implementing segment at 09:30 = %t, want %t; segments=%+v unreadable=%+v", startedAtMove, row.starts, segs, w.Unreadable)
				}
			})
		}
	})

	t.Run("step phase exists and keeps slot at 9d1aabcf but is absent at 0101acdf", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
		files := map[string]string{
			RawLogFile: jsonLines(
				moved("09:30:00", "admitted", "step", "gate_opened"),
				`{"time":"2001-03-05T09:40:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				`{"time":"2001-03-05T09:50:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-implementer","generation":1}`,
				moved("10:45:00", "step", "accepting", "review_approved"),
				boot),
			RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
		}
		w108 := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), files)
		if hasUnreadable(w108, "", "ACME-1", "has no step phase") {
			t.Fatalf("9d1aabcf unexpectedly refused step phase: %+v", w108.Unreadable)
		}
		if !slices.ContainsFunc(w108.Issues["ACME-1"].Timeline.Segments, func(s window.WorkSegment) bool {
			return s.Phase == "step" && s.Start.Equal(mustAt(t, at("09:30:00")))
		}) {
			t.Fatalf("9d1aabcf lost admitted->step work start: segments=%+v", w108.Issues["ACME-1"].Timeline.Segments)
		}

		w39 := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39}), files)
		if !hasUnreadable(w39, "workflow-start", "ACME-1", "has no step phase") {
			t.Fatalf("0101acdf must leave admitted->step unread (no step phase); unreadable=%+v", w39.Unreadable)
		}

		wDisagree := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39, candidateCommit108}), files)
		if !hasUnreadable(wDisagree, "workflow-start", "ACME-1", "has no step phase") {
			t.Fatalf("candidates [0101acdf, 9d1aabcf] must leave step unread; unreadable=%+v", wDisagree.Unreadable)
		}
	})

	t.Run("accepting slot ends at 9d1aabcf but stays unread without approval binding at 4803fa09 and fca92741", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name        string
			commit      string
			rule        string
			wantUnknown bool
		}{
			{name: "9d1aabcf releases at accepting", commit: candidateCommit108, rule: "legion-v26.108.2", wantUnknown: false},
			{name: "4803fa09 leaves accepting slot unread without binding", commit: candidateCommit112, rule: "legion-v26.112.0", wantUnknown: true},
			{name: "fca92741 leaves accepting slot unread without binding", commit: candidateCommit134, rule: "legion-v26.134.1", wantUnknown: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				m, boot := lateFirstPart(t, row.rule, row.commit, "10:30:00")
				w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", row.commit}), map[string]string{
					RawLogFile: jsonLines(
						moved("09:30:00", "reviewing", "accepting", "review_approved"),
						moved("10:45:00", "accepting", "done", "sign_off"),
						boot),
					RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
					phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`)),
				})
				slots := w.Issues["ACME-1"].Timeline.Slots
				if len(slots) != 1 {
					t.Fatalf("slots = %+v; want 1 inferred slot", slots)
				}
				if slots[0].Unknown != row.wantUnknown {
					t.Fatalf("slot.Unknown = %t (reason %q), want %t; unreadable=%+v", slots[0].Unknown, slots[0].Reason, row.wantUnknown, w.Unreadable)
				}
				if !row.wantUnknown && !slots[0].End.Equal(mustAt(t, at("09:30:00"))) {
					t.Fatalf("slot.End = %s, want 09:30:00", slots[0].End)
				}
				if row.wantUnknown && !hasUnreadable(w, window.UnplacedSlotInput, "ACME-1", "missing live approval binding") {
					t.Fatalf("want missing live approval binding unreadable input; got %+v", w.Unreadable)
				}
			})
		}
	})

	t.Run("in-part ruleSpecFor distinguishes legion-v26.39.2 from legion-v26.108.2 on step", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			rule    string
			commit  string
			endTime string
		}{
			{rule: "legion-v26.39.2", commit: candidateCommit39, endTime: "09:30:00"},
			{rule: "legion-v26.108.2", commit: candidateCommit108, endTime: "10:15:00"},
		} {
			t.Run(row.rule, func(t *testing.T) {
				t.Parallel()
				m := shortWindow(t)
				m.Parts[0].Release, m.Parts[0].Commit, m.Parts[0].Rule = row.rule, row.commit, row.rule
				w, err := Build(writeRawDir(t, m, map[string]string{
					RawLogFile: jsonLines(bootLine,
						moved("09:30:00", "reviewing", "step", "review_approved"),
						moved("10:15:00", "step", "accepting", "review_approved")),
					RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
					phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`)),
				}), BuildOptions{})
				if err != nil {
					t.Fatal(err)
				}
				slots := w.Issues["ACME-1"].Timeline.Slots
				if len(slots) != 1 || !slots[0].End.Equal(mustAt(t, at(row.endTime))) {
					t.Fatalf("%s slots = %+v; want slot ending at %s", row.rule, slots, row.endTime)
				}
			})
		}
	})

	t.Run("unknown commit with candidate release label is refused and not inferred", func(t *testing.T) {
		t.Parallel()
		unknown := strings.Repeat("f", 40)
		m, boot := lateFirstPart(t, "legion-v26.39.2", candidateCommit39, "10:30:00")
		opts := reentryOptions(t, fmt.Sprintf(`[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":%q,"release":"legion-v26.39.2"}],"evidence":["synthetic"]}]`, unknown))
		w := lateBuild(t, m, opts, map[string]string{
			RawLogFile: jsonLines(
				moved("09:30:00", "admitted", "planning", "gate_opened"),
				boot),
			RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
		})
		if !hasUnreadable(w, "workflow-start", "ACME-1", "unread candidate build "+unknown) {
			t.Fatalf("unknown commit with release label must stay unread; unreadable=%+v", w.Unreadable)
		}
	})
}

// TestCandidateReleaseGenerationQualificationAndTaskPhaseFences verifies issue-run vs
// tree-run vs claim-launch generation qualification, openRetroOn capture, endogenous
// next-change fence, and multi-task phase guard.
func TestCandidateReleaseGenerationQualificationAndTaskPhaseFences(t *testing.T) {
	t.Parallel()

	t.Run("architect stall and outbox supervise current respect TreeRun after 0101acdf", func(t *testing.T) {
		t.Parallel()
		stallLine := `{"time":"2001-03-05T09:20:00Z","msg":"admission: the controller was told a root's architect has stalled","issue":"ACME-1","phase":"admitted","generation":7,"reason":"quiet"}`
		superviseRootArch := `{"time":"2001-03-05T09:25:00Z","msg":"outbox supervise row serves an earlier generation; finished without acting","row":1,"issue":"ACME-1","generation":1,"current":7,"op":"start","role":"architect"}`
		superviseImpl := `{"time":"2001-03-05T09:26:00Z","msg":"outbox supervise row serves an earlier generation; finished without acting","row":2,"issue":"ACME-1","generation":1,"current":9,"op":"start","role":"implementer"}`
		superviseMissingQual := `{"time":"2001-03-05T09:27:00Z","msg":"outbox supervise row serves an earlier generation; finished without acting","row":3,"issue":"ACME-1","generation":1,"current":9}`
		branchLine := `{"time":"2001-03-05T09:28:00Z","msg":"outbox issue branch serves an earlier generation; finished without acting","row":4,"issue":"ACME-1","generation":1,"current":5}`
		claimTurn := `{"time":"2001-03-05T09:29:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":99}`

		// Under 0101acdf, stallLine numbers own generation (7).
		m, boot := lateFirstPart(t, "legion-v26.39.2", candidateCommit39, "10:30:00")
		w39 := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39}), map[string]string{
			RawLogFile:                     jsonLines(stallLine, claimTurn, boot),
			RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo"),
		})
		if got := w39.Issues["ACME-1"].Timeline.Entries[0].Generation; got != 7 {
			t.Fatalf("0101acdf stall generation = %d, want 7", got)
		}

		// Under 9d1aabcf, stallLine and root-architect start supervise row name TreeRun, not own generation.
		m108, boot108 := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
		w108 := lateBuild(t, m108, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile:                     jsonLines(stallLine, superviseRootArch, claimTurn, boot108),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(11, "08:00:00", "backlog") + reentryState(12, "08:30:00", "todo"),
		})
		last := w108.Issues["ACME-1"].Timeline.Entries[len(w108.Issues["ACME-1"].Timeline.Entries)-1]
		if last.Generation == 7 || last.Generation == 99 {
			t.Fatalf("9d1aabcf must not treat TreeRun (7) or claim launch (99) as own generation; entries=%+v", w108.Issues["ACME-1"].Timeline.Entries)
		}

		// Under 9d1aabcf, implementer supervise row and branch row DO name own generation.
		wImpl := lateBuild(t, m108, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile:                     jsonLines(superviseImpl, boot108),
			RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo"),
		})
		if got := wImpl.Issues["ACME-1"].Timeline.Entries[0].Generation; got != 9 {
			t.Fatalf("9d1aabcf implementer supervise current = %d, want 9", got)
		}
		wBranch := lateBuild(t, m108, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile:                     jsonLines(branchLine, boot108),
			RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo"),
		})
		if got := wBranch.Issues["ACME-1"].Timeline.Entries[0].Generation; got != 5 {
			t.Fatalf("9d1aabcf branch current = %d, want 5", got)
		}

		// Missing op/role on supervise row under 9d1aabcf stays unread.
		wMissing := lateBuild(t, m108, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile:                     jsonLines(superviseMissingQual, boot108),
			RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo"),
		})
		if !reentryUnread(wMissing, "ACME-1", "missing supervise op or role") {
			t.Fatalf("missing op/role must stay unread under 9d1aabcf; unreadable=%+v", wMissing.Unreadable)
		}

		// Disagreement between 0101acdf (own generation) and 9d1aabcf (TreeRun) on stall line stays unread.
		wSplit := lateBuild(t, m108, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39, candidateCommit108}), map[string]string{
			RawLogFile:                     jsonLines(stallLine, boot108),
			RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo"),
		})
		if !reentryUnread(wSplit, "ACME-1", "candidate builds disagree") {
			t.Fatalf("candidates [0101acdf, 9d1aabcf] must disagree on architect stall generation; unreadable=%+v", wSplit.Unreadable)
		}
	})

	t.Run("openRetroOn captures per-run retroBesideMerge and StartNextChange opens the named generation", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v26.112.0", candidateCommit112, "10:30:00")
		lines := jsonLines(
			`{"time":"2001-03-05T09:15:00Z","msg":"workflow: the retro beside the merge opened","issue":"ACME-1","run":2,"agent":"legion-acme-acme-1-implementer","bound":"2001-03-05T10:15:00Z","running":false}`,
			`{"time":"2001-03-05T09:20:00Z","msg":"workflow: the next change of an issue starts","issue":"ACME-1","tree":"ACME-1","generation":3,"changes":1,"reasons":[42]}`,
			moved("09:21:00", "admitted", "implementing", "gate_opened"),
			boot)
		events := reentryState(1, "07:00:00", "todo")
		w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit112}), map[string]string{
			RawLogFile:                     lines,
			RawEventsDir + "/ACME-1.jsonl": events,
		})
		retros := w.Issues["ACME-1"].Timeline.RetroLines
		if len(retros) != 1 || retros[0].Generation != 2 || !retros[0].BesideMerge {
			t.Fatalf("RetroLines = %+v; want single positive witness for run 2", retros)
		}
		entries := w.Issues["ACME-1"].Timeline.Entries
		if len(entries) != 2 || entries[0].Generation != 1 ||
			entries[1].Generation != 3 || entries[1].Source != "native-next-change" ||
			!entries[1].At.Equal(mustAt(t, "2001-03-05T09:20:00Z")) {
			t.Fatalf("Entries = %+v; want gen 1 then the committed native-next-change gen 3", entries)
		}
		if hasUnreadable(w, "reentry-history", "ACME-1", "") {
			t.Fatalf("unexpected reentry-history unreadable input after StartNextChange: %+v", w.Unreadable)
		}

		// Under 0101acdf (which has no StartNextChange), the same line stays unread.
		m39, boot39 := lateFirstPart(t, "legion-v26.39.2", candidateCommit39, "10:30:00")
		w39 := lateBuild(t, m39, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:20:00Z","msg":"workflow: the next change of an issue starts","issue":"ACME-1","tree":"ACME-1","generation":3,"changes":1,"reasons":[42]}`,
				boot39),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if !reentryUnread(w39, "ACME-1", "has no source-proven next-change transition") {
			t.Fatalf("0101acdf must refuse next-change transition; unreadable=%+v", w39.Unreadable)
		}
	})

	t.Run("multi-task phase move preserves TaskMoves and aggregate issuePhase without overwriting physical phase", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
		w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile: jsonLines(
				moved("09:10:00", "admitted", "testing", "gate_opened"),
				`{"time":"2001-03-05T09:25:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t2","from":"planning","to":"implementing","issuePhase":"testing","trigger":"planner_completed","status":"in_progress"}`,
				`{"time":"2001-03-05T09:35:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t1","from":"testing","to":"done","issuePhase":"implementing","trigger":"tester_passed","status":"in_progress"}`,
				`{"time":"2001-03-05T09:45:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t2","from":"implementing","to":"done","issuePhase":"done","trigger":"implementation_ready","status":"in_progress"}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		taskMoves := w.Issues["ACME-1"].Timeline.TaskMoves
		if len(taskMoves) != 3 || taskMoves[0].Task != "t2" || taskMoves[0].To != "implementing" || taskMoves[0].IssuePhase != "testing" {
			t.Fatalf("TaskMoves = %+v; want 3 retained multi-task moves", taskMoves)
		}
		segs := w.Issues["ACME-1"].Timeline.Segments
		if len(segs) != 2 || segs[0].Phase != "testing" || !segs[0].Start.Equal(mustAt(t, "2001-03-05T09:10:00Z")) ||
			!segs[0].End.Equal(mustAt(t, "2001-03-05T09:35:00Z")) ||
			segs[1].Phase != "implementing" || !segs[1].End.Equal(mustAt(t, "2001-03-05T09:45:00Z")) {
			t.Fatalf("Segments = %+v; want aggregate testing [09:10,09:35] then implementing [09:35,09:45]", segs)
		}
		if hasUnreadable(w, "move", "ACME-1", "") || hasUnreadable(w, "reentry-history", "ACME-1", "") {
			t.Fatalf("unexpected move/reentry unreadable on valid multi-task emitter: %+v", w.Unreadable)
		}

		// Missing aggregate issuePhase under 9d1aabcf stays unread.
		wMissing := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile: jsonLines(
				moved("09:10:00", "admitted", "testing", "gate_opened"),
				`{"time":"2001-03-05T09:25:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t2","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if !reentryUnread(wMissing, "ACME-1", "missing aggregate issuePhase") {
			t.Fatalf("missing aggregate issuePhase must stay unread; unreadable=%+v", wMissing.Unreadable)
		}

		// Task emitter under 0101acdf stays unread.
		m39, boot39 := lateFirstPart(t, "legion-v26.39.2", candidateCommit39, "10:30:00")
		w39 := lateBuild(t, m39, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39}), map[string]string{
			RawLogFile: jsonLines(
				moved("09:10:00", "admitted", "testing", "gate_opened"),
				`{"time":"2001-03-05T09:25:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t2","from":"planning","to":"implementing","issuePhase":"testing","trigger":"planner_completed","status":"in_progress"}`,
				boot39),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if !reentryUnread(w39, "ACME-1", "has no source-proven task/aggregate phase emitter") {
			t.Fatalf("0101acdf must refuse multi-task emitter; unreadable=%+v", w39.Unreadable)
		}
	})
}

// TestCandidateReleaseSnapshotCheckRoleAndPostCloseRetroFences verifies snapshot catch-up
// unread fencing, configurable production_check role proof, and post-close retro handling.
func TestCandidateReleaseSnapshotCheckRoleAndPostCloseRetroFences(t *testing.T) {
	t.Parallel()

	t.Run("snapshot catch-up remains unread across all four candidate builds", func(t *testing.T) {
		t.Parallel()
		for _, commit := range []string{candidateCommit39, candidateCommit108, candidateCommit112, candidateCommit134} {
			t.Run(commit[:8], func(t *testing.T) {
				t.Parallel()
				m, boot := lateFirstPart(t, "legion-v26.134.1", candidateCommit134, "10:30:00")
				opts := reentryOptions(t, fmt.Sprintf(`[
					{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T07:30:00Z","daemon":"running","builds":[{"commit":%q}],"evidence":["synthetic"]},
					{"from":"2001-03-05T07:30:00Z","to":"2001-03-05T08:30:00Z","daemon":"stopped","catchUp":"snapshot","builds":[],"evidence":["synthetic stop"]},
					{"from":"2001-03-05T08:30:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":%q}],"evidence":["synthetic"]}
				]`, commit, commit))
				w := lateBuild(t, m, opts, map[string]string{
					RawLogFile: jsonLines(boot),
					RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") +
						reentryState(2, "07:45:00", "backlog") +
						reentryState(3, "08:00:00", "todo"),
				})
				if !reentryUnread(w, "ACME-1", "unread boot-listing catch-up path of build "+commit) {
					t.Fatalf("snapshot catch-up under %s must stay unread; unreadable=%+v", commit[:8], w.Unreadable)
				}
			})
		}
	})

	t.Run("production check close needs observed check opening under configurable check builds", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
		base := []string{
			`{"time":"2001-03-05T09:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
			`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":1}`,
			`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
			boot,
		}
		wUnproved := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile:                     jsonLines(base...),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if len(wUnproved.Issues["ACME-1"].Timeline.Turns) != 1 || !wUnproved.Issues["ACME-1"].Timeline.Turns[0].EndUnknown {
			t.Fatalf("without observed check opening, tester turn must be EndUnknown; turns=%+v", wUnproved.Issues["ACME-1"].Timeline.Turns)
		}
		if !hasUnreadable(wUnproved, window.TurnEndInput, "ACME-1", "production_check=off") {
			t.Fatalf("want turn-end unreadable input noting configurable check; got %+v", wUnproved.Unreadable)
		}

		opened := []string{
			`{"time":"2001-03-05T09:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
			`{"time":"2001-03-05T09:11:00Z","msg":"workflow: production check opened","issue":"ACME-1","mergeCommit":"abc","pullRequest":7,"role":"tester","bound":"2001-03-05T10:11:00Z","firstLook":"live"}`,
			`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":1}`,
			`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
			boot,
		}
		wProved := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile:                     jsonLines(opened...),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if turns := wProved.Issues["ACME-1"].Timeline.Turns; len(turns) != 1 || turns[0].EndUnknown || !turns[0].End.Equal(mustAt(t, "2001-03-05T09:20:00Z")) {
			t.Fatalf("with observed check opening, tester turn must retire at 09:20; turns=%+v unreadable=%+v", turns, wProved.Unreadable)
		}
	})

	t.Run("production check role fences closed checks and new runs while honoring a proved persisted non-default role", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")

		// Stale opening closed at 09:12 cannot retire a later turn under an unproved check at 09:20.
		wClosed := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				`{"time":"2001-03-05T09:11:00Z","msg":"workflow: production check opened","issue":"ACME-1","generation":1,"mergeCommit":"abc","pullRequest":7,"role":"tester","bound":"2001-03-05T10:11:00Z","firstLook":"live"}`,
				`{"time":"2001-03-05T09:12:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
				`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":2}`,
				`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"def","outcome":"recorded","looks":1}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if turns := wClosed.Issues["ACME-1"].Timeline.Turns; len(turns) != 1 || !turns[0].EndUnknown {
			t.Fatalf("closed earlier check must not retire a later unproved check turn; turns=%+v", turns)
		}

		// New run (admitted->implementing at 09:13) fences an earlier check opening.
		wNewRun := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				`{"time":"2001-03-05T09:11:00Z","msg":"workflow: production check opened","issue":"ACME-1","generation":1,"mergeCommit":"abc","pullRequest":7,"role":"tester","bound":"2001-03-05T10:11:00Z","firstLook":"live"}`,
				moved("09:13:00", "admitted", "implementing", "gate_opened"),
				`{"time":"2001-03-05T09:14:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":2}`,
				`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if turns := wNewRun.Issues["ACME-1"].Timeline.Turns; len(turns) != 1 || !turns[0].EndUnknown {
			t.Fatalf("new run must fence earlier check opening; turns=%+v", turns)
		}

		// Unrelated role (planner) stays open without TurnEndInput at check close.
		wPlanner := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-planner","generation":1}`,
				`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
		})
		if turns := wPlanner.Issues["ACME-1"].Timeline.Turns; len(turns) != 1 || turns[0].EndUnknown || !turns[0].End.IsZero() {
			t.Fatalf("planner turn must not be retired or marked EndUnknown by check close; turns=%+v unreadable=%+v", turns, wPlanner.Unreadable)
		}

		// Persisted non-default role (implementer) proved by look started excuses post-done turn until close, not after.
		events := reentryState(1, "07:00:00", "todo") +
			reentryState(2, "07:15:00", "in_progress") +
			reentryState(3, "08:00:00", "done")
		wPersisted := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:05:00Z","msg":"workflow: production check look started","issue":"ACME-1","mergeCommit":"abc","look":2,"role":"implementer","cause":"wake","detail":"","last":false}`,
				`{"time":"2001-03-05T09:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-implementer","generation":1}`,
				`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":2}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": events,
		})
		if leaves := wPersisted.Issues["ACME-1"].Timeline.Leaves; len(leaves) != 1 || leaves[0].Status != "done" {
			t.Fatalf("proved persisted implementer check must excuse post-done turn; leaves=%+v unreadable=%+v", leaves, wPersisted.Unreadable)
		}
		wAfterClose := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:05:00Z","msg":"workflow: production check look started","issue":"ACME-1","mergeCommit":"abc","look":2,"role":"implementer","cause":"wake","detail":"","last":false}`,
				`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":2}`,
				`{"time":"2001-03-05T09:25:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":2}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": events,
		})
		if !reentryUnread(wAfterClose, "ACME-1", "contrary native activity") {
			t.Fatalf("turn after check close must not be excused by closed persisted check; unreadable=%+v", wAfterClose.Unreadable)
		}
	})

	t.Run("post-close retro line does not contradict done exit while an unqualified turn stays unread", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v26.39.2", candidateCommit39, "10:30:00")
		events := reentryState(1, "07:00:00", "todo") +
			reentryState(2, "07:15:00", "in_progress") +
			reentryState(3, "08:00:00", "done")
		wRetro := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:10:00Z","msg":"workflow: the retro after the close opened","issue":"ACME-1","run":1,"agent":"legion-acme-acme-1-implementer","bound":"2001-03-05T10:10:00Z","running":false}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": events,
		})
		if len(wRetro.Issues["ACME-1"].Timeline.Leaves) != 1 || wRetro.Issues["ACME-1"].Timeline.Leaves[0].Status != "done" {
			t.Fatalf("explicit retro-after-close line must not refute done exit; leaves=%+v unreadable=%+v", wRetro.Issues["ACME-1"].Timeline.Leaves, wRetro.Unreadable)
		}

		wTurn := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit39}), map[string]string{
			RawLogFile: jsonLines(
				`{"time":"2001-03-05T09:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": events,
		})
		if !reentryUnread(wTurn, "ACME-1", "post-close retro") {
			t.Fatalf("unqualified turn after done under 0101acdf must remain unread with post-close retro detail; unreadable=%+v", wTurn.Unreadable)
		}
	})
}

func TestCandidateReleaseCarriedTaskPhysicalPhase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, taskTo, aggregate, commit, want string
	}{
		{"completed task leaves aggregate open", "done", "implementing", candidateCommit108, "implementing"},
		{"task destination is not aggregate", "implementing", "testing", candidateCommit108, "testing"},
		{"missing aggregate", "implementing", "", candidateCommit108, "missing aggregate issuePhase"},
		{"unsupported emitter", "implementing", "testing", candidateCommit39, "no source-proven task/aggregate"},
		{"aggregate done is an exit", "implementing", "done", candidateCommit108, "open physical phase"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
			payload := fmt.Sprintf(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t1","from":"testing","to":%q,"issuePhase":%q,"trigger":"tester_passed","status":"in_progress"}`, row.taskTo, row.aggregate)
			dir := writeRawDir(t, m, map[string]string{
				RawLogFile: jsonLines(boot), phaseCarryTestFile: jsonLines(phaseCarryRecord(payload)),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			})
			w, err := Build(dir, recordOf(t, []string{"06:00:00", "10:30:00", row.commit}))
			if row.aggregate == "done" {
				if err == nil || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("Build = %v; want aggregate-exit refusal", err)
				}
				if _, err := ReadWork(dir, m); err == nil || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("ReadWork = %v; want aggregate-exit refusal", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			if row.aggregate == "" || row.commit == candidateCommit39 {
				if !reentryUnread(w, "ACME-1", row.want) || len(in.Segments) != 0 {
					t.Fatalf("missing/unsupported physical fact became work: %+v; unread=%+v", in, w.Unreadable)
				}
				return
			}
			if len(in.Segments) != 1 || in.Segments[0].Phase != row.want ||
				!in.Segments[0].Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) {
				t.Fatalf("carried task overwrote aggregate work: %+v", in.Segments)
			}
			if len(in.TaskMoves) != 1 || in.TaskMoves[0].To != row.taskTo ||
				len(in.Moves) != 1 || in.Moves[0].To != row.aggregate || in.Moves[0].From != "" ||
				len(in.Ready) != 0 || len(in.Waits) != 0 || len(in.FreshRetries) != 0 {
				t.Fatalf("carry lost its task pair or replayed a transition/ready mark: %+v", in)
			}
		})
	}
}

func TestCandidateReleaseTaskStartSurvivesAggregateMovement(t *testing.T) {
	t.Parallel()
	for _, unchanged := range []bool{false, true} {
		t.Run(fmt.Sprintf("aggregate unchanged=%t", unchanged), func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
			before := moved("09:10:00", "admitted", "held", "gate_opened")
			if unchanged {
				// The retained aggregate standing is not this task's first-step
				// start. The explicit slot release below prevents reach-slot
				// inference from independently supplying earlier work.
				before = moved("09:10:00", "held", "implementing", "gate_opened")
			}
			w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}), map[string]string{
				RawLogFile: jsonLines(
					`{"time":"2001-03-05T09:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
					`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
					before,
					`{"time":"2001-03-05T09:25:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t2","from":"admitted","to":"implementing","issuePhase":"implementing","trigger":"gate_opened","status":"in_progress"}`,
					boot),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			})
			in := w.Issues["ACME-1"].Timeline
			if !slices.ContainsFunc(in.Segments, func(s window.WorkSegment) bool {
				return s.Phase == "implementing" && s.Start.Equal(mustAt(t, "2001-03-05T09:25:00Z"))
			}) || slices.ContainsFunc(in.Segments, func(s window.WorkSegment) bool {
				return s.Phase == "implementing" && s.Start.Before(mustAt(t, "2001-03-05T09:25:00Z"))
			}) {
				t.Fatalf("task start was lost or moved before its proof: %+v", in.Segments)
			}
			if len(in.Slots) != 1 || in.Slots[0].Unknown || in.Slots[0].Inferred ||
				!in.Slots[0].Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) ||
				!in.Slots[0].End.Equal(mustAt(t, "2001-03-05T09:05:00Z")) {
				t.Fatalf("task proof changed the independent native slot history: %+v", in.Slots)
			}
			if len(in.Ready) != 0 {
				t.Fatalf("unchanged aggregate fabricated a ready mark: %+v", in.Ready)
			}
		})
	}
	for _, unknownSlot := range []bool{false, true} {
		t.Run(fmt.Sprintf("later task proof preserves earlier unread start; unknown slot=%t", unknownSlot), func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
			unknown := strings.Repeat("e", 40)
			record := recordOf(t,
				[]string{"06:00:00", "09:06:00", candidateCommit108},
				[]string{"09:06:00", "09:20:00", unknown},
				[]string{"09:20:00", "10:30:00", candidateCommit108})
			lines := []string{
				`{"time":"2001-03-05T09:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				moved("09:10:00", "admitted", "implementing", "gate_opened"),
			}
			if unknownSlot {
				record = recordOf(t,
					[]string{"06:00:00", "09:05:00", unknown},
					[]string{"09:05:00", "10:30:00", candidateCommit108})
				// With no native slot history, the held standing at the reach
				// infers an unknown slot. Its uncertainty must survive the
				// later independently readable task start.
				lines = []string{moved("09:10:00", "held", "implementing", "gate_opened")}
			}
			lines = append(lines,
				`{"time":"2001-03-05T09:25:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t2","from":"admitted","to":"implementing","issuePhase":"implementing","trigger":"gate_opened","status":"in_progress"}`,
				boot)
			w := lateBuild(t, m, record, map[string]string{
				RawLogFile:                     jsonLines(lines...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			})
			in := w.Issues["ACME-1"].Timeline
			if !slices.ContainsFunc(in.Segments, func(s window.WorkSegment) bool {
				return s.Phase == "implementing" && s.Start.Equal(mustAt(t, "2001-03-05T09:10:00Z"))
			}) || !hasUnreadable(w, "workflow-start", "ACME-1", "2001-03-05T09:10:00Z") {
				t.Fatalf("later task proof erased the earlier unread work: segments=%+v unread=%+v", in.Segments, w.Unreadable)
			}
			if unknownSlot && !slices.ContainsFunc(in.Slots, func(s window.SlotSpan) bool {
				return s.Unknown && !s.Start.After(mustAt(t, "2001-03-05T09:10:00Z"))
			}) {
				t.Fatalf("fixture lost the earlier unknown slot: %+v", in.Slots)
			}
		})
	}
	t.Run("history bounds start but invents no reach work or earlier anchor", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v26.108.2", candidateCommit108, "10:30:00")
		w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit108}),
			withHistory(map[string]string{
				RawLogFile:                     jsonLines(boot),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			}, []string{"ACME-1"},
				`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t2","from":"admitted","to":"implementing","issuePhase":"implementing","trigger":"gate_opened","status":"in_progress"}`))
		in := w.Issues["ACME-1"].Timeline
		if len(in.Segments) != 0 || len(in.Slots) != 0 || len(in.Ready) != 0 ||
			!slices.ContainsFunc(in.Workflow, func(s window.WorkflowSpan) bool {
				return s.State == window.WorkflowAnchorUnknown && s.From.Equal(mustAt(t, "2001-03-05T08:40:00Z"))
			}) {
			t.Fatalf("history replayed work or invented an exact earlier anchor: %+v", in)
		}
	})
}

func TestCandidateReleaseNextChangeEchoRequiresNativeIdentity(t *testing.T) {
	t.Parallel()
	const writeID = "00000000-0000-4000-8000-000000000043"
	for _, row := range []struct {
		name, commit, write, proofWrite, proofSeq string
		delayed, wantUnread                       bool
	}{
		{"unrelated daemon todo", candidateCommit134, "", "", "", false, true},
		{"write id without retained match", candidateCommit134, writeID, "", "", false, true},
		{"proved match", candidateCommit134, writeID, writeID, "3", false, false},
		{"proved delayed match after leave", candidateCommit134, writeID, writeID, "3", true, false},
		{"proved delayed match after a newer run", candidateCommit134, writeID, writeID, "3", true, false},
		{"wrong write", candidateCommit134, writeID, "00000000-0000-4000-8000-000000000044", "3", false, true},
		{"wrong sequence", candidateCommit134, writeID, writeID, "4", false, true},
		{"B has no marked matcher", candidateCommit108, writeID, writeID, "3", false, true},
		{"C has no marked matcher", candidateCommit112, writeID, writeID, "3", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v26.134.1", candidateCommit134, "10:30:00")
			lines := []string{
				`{"time":"2001-03-05T08:20:00Z","msg":"workflow: the next change of an issue starts","issue":"ACME-1","tree":"ACME-1","generation":3,"changes":1,"reasons":[42]}`,
				moved("08:21:00", "admitted", "implementing", "gate_opened"),
			}
			if row.delayed {
				lines = append(lines, `{"time":"2001-03-05T08:23:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`)
			}
			if row.name == "proved delayed match after a newer run" {
				lines = append(lines,
					`{"time":"2001-03-05T08:24:00Z","msg":"workflow: the next change of an issue starts","issue":"ACME-1","tree":"ACME-1","generation":4,"changes":2,"reasons":[43]}`,
					moved("08:25:00", "admitted", "implementing", "gate_opened"))
			}
			if row.proofWrite != "" {
				lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T08:30:01Z","msg":"workflow: the event of a next change's own todo write moves nothing","issue":"ACME-1","write":%q,"seq":3,"write_seq":%s,"generation":3,"phase":"implementing","status":"in_progress"}`, row.proofWrite, row.proofSeq))
			}
			lines = append(lines, boot)
			event := reentryEvent("ACME-1", 3, "08:30:00", "todo", "", reentryDaemon, `["legion"]`)
			if row.write != "" {
				event = strings.Replace(event, `"payload":{`, fmt.Sprintf(`"payload":{"write_id":%q,`, row.write), 1)
			}
			w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", row.commit}), map[string]string{
				RawLogFile: jsonLines(lines...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") +
					reentryState(2, "07:10:00", "in_progress") + event,
			})
			unread := reentryUnread(w, "ACME-1", "daemon-authored todo") ||
				reentryUnread(w, "ACME-1", "marked next-change matcher")
			if unread != row.wantUnread {
				t.Fatalf("todo identity unread=%t, want %t: entries=%+v unread=%+v", unread, row.wantUnread,
					w.Issues["ACME-1"].Timeline.Entries, w.Unreadable)
			}
			wantEntries := 2
			if row.name == "proved delayed match after a newer run" {
				wantEntries = 3
			}
			if !row.wantUnread && len(w.Issues["ACME-1"].Timeline.Entries) != wantEntries {
				t.Fatalf("matched delayed echo opened another run: %+v", w.Issues["ACME-1"].Timeline.Entries)
			}
		})
	}
	t.Run("in-reach delayed matched echo stays harmless after leave while unmatched todo opens a run", func(t *testing.T) {
		t.Parallel()
		for _, matched := range []bool{false, true} {
			t.Run(fmt.Sprintf("matched=%t", matched), func(t *testing.T) {
				t.Parallel()
				m, boot := lateFirstPart(t, "legion-v26.134.1", candidateCommit134, "10:30:00")
				lines := []string{
					`{"time":"2001-03-05T09:20:00Z","msg":"workflow: the next change of an issue starts","issue":"ACME-1","tree":"ACME-1","generation":3,"changes":1,"reasons":[42]}`,
					moved("09:21:00", "admitted", "implementing", "gate_opened"),
					`{"time":"2001-03-05T09:23:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
				}
				event := reentryEvent("ACME-1", 3, "09:30:00", "todo", "", reentryDaemon, `["legion"]`)
				if matched {
					event = strings.Replace(event, `"payload":{`, fmt.Sprintf(`"payload":{"write_id":%q,`, writeID), 1)
					lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T09:30:01Z","msg":"workflow: the event of a next change's own todo write moves nothing","issue":"ACME-1","write":%q,"seq":3,"write_seq":3,"generation":3,"phase":"done","status":"backlog"}`, writeID))
				}
				lines = append(lines, boot)
				w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", candidateCommit134}), map[string]string{
					RawLogFile: jsonLines(lines...),
					RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") +
						reentryState(2, "07:10:00", "in_progress") + event,
				})
				wantEntries := 3
				if matched {
					wantEntries = 2
				}
				if got := w.Issues["ACME-1"].Timeline.Entries; len(got) != wantEntries {
					t.Fatalf("matched=%t entries=%+v, want %d", matched, got, wantEntries)
				}
			})
		}
	})
}

func TestCandidateReleaseRetroTerminalIdentityReleasesCheckTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, commit, retro, terminal, run, agent string
		wantUnknown                               bool
	}{
		{"bound after close B", candidateCommit108, "after the close", "ended at its bound with no report", "1", "implementer", false},
		{"reported beside merge D", candidateCommit134, "beside the merge", "reported", "1", "implementer", false},
		{"bound beside merge D", candidateCommit134, "beside the merge", "ended at its bound with no report", "1", "implementer", false},
		{"wrong run does not close current retro", candidateCommit134, "beside the merge", "reported", "2", "implementer", true},
		{"wrong agent does not close current retro", candidateCommit134, "beside the merge", "reported", "1", "tester", true},
		{"missing run does not guess an end", candidateCommit134, "beside the merge", "reported", "0", "implementer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v26.134.1", candidateCommit134, "10:30:00")
			w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", row.commit}), map[string]string{
				RawLogFile: jsonLines(
					`{"time":"2001-03-05T09:00:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
					fmt.Sprintf(`{"time":"2001-03-05T09:01:00Z","msg":"workflow: the retro %s opened","issue":"ACME-1","run":1,"agent":"legion-acme-acme-1-implementer","bound":"2001-03-05T09:10:00Z","running":false}`, row.retro),
					fmt.Sprintf(`{"time":"2001-03-05T09:10:00Z","msg":"workflow: the retro %s %s","issue":"ACME-1","run":%s,"agent":"legion-acme-acme-1-%s","bound":"2001-03-05T09:10:00Z"}`, row.retro, row.terminal, row.run, row.agent),
					`{"time":"2001-03-05T09:11:00Z","msg":"workflow: production check look started","issue":"ACME-1","mergeCommit":"abc","look":2,"role":"implementer","cause":"wake","detail":"","last":false}`,
					`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
					`{"time":"2001-03-05T09:20:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":2}`,
					boot),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			})
			turns := w.Issues["ACME-1"].Timeline.Turns
			if len(turns) != 1 || turns[0].EndUnknown != row.wantUnknown ||
				!row.wantUnknown && !turns[0].End.Equal(mustAt(t, "2001-03-05T09:20:00Z")) {
				t.Fatalf("terminal identity retired the wrong claim or held an ended retro: turns=%+v unread=%+v", turns, w.Unreadable)
			}
		})
	}
}

func TestCandidateReleaseLivenessNeedsLifecycleOrNativeAlternative(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		proof      []string
		wantLive   bool
		wantUnread bool
	}{
		{name: "open admitted visit is not lifecycle", wantUnread: true},
		{name: "awaiting_person phase without native wait record is not lifecycle",
			proof:      []string{`{"time":"2001-03-05T07:10:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"admitted","to":"awaiting_person","trigger":"ask_opened","status":"in_progress"}`},
			wantUnread: true},
		{name: "lingering root is definitively not live",
			proof: []string{`{"time":"2001-03-05T07:10:00Z","msg":"workflow: tree lingers","tree":"ACME-9","generation":1,"until":"2001-03-06T07:10:00Z"}`}},
		{name: "native queued-root proof",
			proof:    []string{`{"time":"2001-03-05T07:10:00Z","msg":"workflow: a person's decision on a tree waiting for its slot is kept for its architect's start","issue":"ACME-9","root":"ACME-9","ask":"ask-1","decision":"ask-reply","ref":"dispatch://ACME-9/comment/reply-1","actor":"user:person-1"}`},
			wantLive: true},
		{name: "native person-wait proof",
			proof: []string{
				`{"time":"2001-03-05T07:09:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"admitted","to":"awaiting_person","trigger":"ask_opened","status":"in_progress"}`,
				`{"time":"2001-03-05T07:10:00Z","msg":"workflow: root waits on a person and keeps its admission slot","issue":"ACME-9","tree":"ACME-9","reason":"question q-1 is awaiting an answer","since_seq":1}`,
			},
			wantLive: true},
	} {
		for _, commit := range []string{candidateCommit39, candidateCommit108, candidateCommit112, candidateCommit134} {
			t.Run(row.name+"/"+commit[:8], func(t *testing.T) {
				t.Parallel()
				m, boot := lateFirstPart(t, "legion-v26.134.1", candidateCommit134, "10:30:00")
				lines := append(slices.Clone(row.proof), boot)
				w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", commit}), map[string]string{
					RawLogFile:                     jsonLines(lines...),
					RawEventsDir + "/ACME-9.jsonl": reentryEvent("ACME-9", 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`),
					RawEventsDir + "/ACME-1.jsonl": reentryEvent("ACME-1", 1, "07:20:00", "todo", "ACME-9", reentryPerson, `[]`),
				})
				in := w.Issues["ACME-1"].Timeline
				switch {
				case row.wantLive:
					if len(in.Entries) != 1 || in.Entries[0].Tree != "ACME-9" {
						t.Fatalf("native alternative lost live membership: %+v; unread=%+v", in, w.Unreadable)
					}
				case row.wantUnread:
					if !reentryUnread(w, "ACME-1", "lifecycle authority/cleanup") || len(in.Entries) != 0 {
						t.Fatalf("unproved root fabricated lifecycle authority: %+v; unread=%+v", in, w.Unreadable)
					}
				default:
					if len(in.Entries) != 0 || reentryUnread(w, "ACME-1", "lifecycle authority/cleanup") {
						t.Fatalf("lingering root should be definitively not live: %+v; unread=%+v", in, w.Unreadable)
					}
				}
			})
		}
	}
}
