package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The default fixture starts its first step so a no-PR ending must finish its task.
// Lifecycle and historical-result controls can seed a standing without a plan.
func sameReadRig(t *testing.T, first bool) *waitRig {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	if first {
		firstStep(t, rig.pool, rig.engine, waitRoot)
		rig.stands(waitRoot, phase.Planning, "in_progress")
	}
	return rig
}

func sameReadOpen(t *testing.T, rig *waitRig, before record.Issue) {
	t.Helper()
	got := rig.issue(waitRoot)
	if got.Generation != changeGeneration || got.NextChange != changeGeneration || got.NextChanges != 1 {
		t.Errorf("the change stands at generation %d, next change %d of %d; want generation %d with that one change open",
			got.Generation, got.NextChange, got.NextChanges, changeGeneration)
	}
	rig.stands(waitRoot, before.Phase, before.Status)
	if !reflect.DeepEqual(got.Merge, before.Merge) || got.NextChangeFollows != before.NextChangeFollows {
		t.Errorf("the retained merge/followed PR = %+v/%d, want %+v/%d", got.Merge, got.NextChangeFollows, before.Merge, before.NextChangeFollows)
	}
	stored := rig.stored(waitRoot)
	if stored.Ended != nil || stored.Closed != nil {
		t.Errorf("the open change's stored ending/close = %+v/%+v, want neither", stored.Ended, stored.Closed)
	}
	if stored.NextChange == nil || stored.NextChange.Generation != changeGeneration {
		t.Errorf("the stored wait's next change = %+v, want generation %d", stored.NextChange, changeGeneration)
	}
	var checks int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from production_checks where issue = $1 and generation = $2`,
		waitRoot, changeGeneration).Scan(&checks); err != nil {
		t.Fatal(err)
	}
	if checks != 0 {
		t.Errorf("production checks of the still-open generation = %d, want none", checks)
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Errorf("done status writes = %d, want none", got)
	}
}

func sameReadReason(t *testing.T, rig *waitRig, check string, carried uint64) defectSeen {
	t.Helper()
	var found []defectSeen
	for _, row := range rig.defectRows(waitRoot) {
		if row.kind == record.DefectKindCheck && row.check == check {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the reasons of check %s = %+v, want exactly one", check, found)
	}
	got := found[0]
	if got.carriedBy != carried || got.merged || got.withdrawn {
		t.Fatalf("check %s has missing immediate carriage: reason %+v, want open and carried by %d in this read", check, got, carried)
	}
	return got
}

func sameReadStoredReasons(t *testing.T, rig *waitRig, ids ...int64) {
	t.Helper()
	change := rig.stored(waitRoot).NextChange
	if change == nil {
		t.Fatalf("the stored wait has no next change, want reasons %v", ids)
	}
	var got []int64
	for _, reason := range change.Reasons {
		got = append(got, reason.ID)
	}
	slices.Sort(got)
	want := slices.Clone(ids)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the stored change's complete reason IDs = %v, want %v", got, want)
	}
}

func sameReadJoinNotice(t *testing.T, rig *waitRig, before int, reasons ...defectSeen) {
	t.Helper()
	notices := noticesOfKind(t, rig.pool, waitRoot, "next-change")
	if len(notices) != before+1 {
		t.Fatalf("next-change notices = %+v, want the %d earlier notices and one join", notices, before)
	}
	notice := notices[len(notices)-1]
	if notice.Role != claim.RoleArchitect {
		t.Errorf("the join notice's role = %s, want architect", notice.Role)
	}
	for _, reason := range reasons {
		for _, text := range []string{fmt.Sprintf("%d (check)", reason.id), "check " + reason.check + ":"} {
			if !strings.Contains(notice.Reason, text) {
				t.Errorf("the join notice %q does not name %q", notice.Reason, text)
			}
		}
	}
}

func sameReadJoined(t *testing.T, rig *waitRig, before record.Issue, original defectSeen, notices int, checks ...string) {
	t.Helper()
	ids := []int64{original.id}
	var joined []defectSeen
	// Carriage is checked first: the red run must fail here, before a later read can repair it.
	for _, check := range checks {
		row := sameReadReason(t, rig, check, changeGeneration)
		if row.generation != changeGeneration || row.result != "result-"+check {
			t.Errorf("the new reason = %+v, want this generation's deciding result result-%s", row, check)
		}
		joined = append(joined, row)
		ids = append(ids, row.id)
	}
	if got := sameReadReason(t, rig, "c-after", changeGeneration); got != original {
		t.Errorf("A's reason changed: %+v, want %+v", got, original)
	}
	if got := rig.defectRows(waitRoot); len(got) != len(ids) {
		t.Errorf("all reasons = %+v, want exactly %d", got, len(ids))
	}
	sameReadOpen(t, rig, before)
	sameReadStoredReasons(t, rig, ids...)
	sameReadJoinNotice(t, rig, notices, joined...)
}

func sameReadResolvedA(t *testing.T) {
	rig := sameReadRig(t, true)
	before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
	notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge), failing("c-other", waitRootMerge)))
	sameReadJoined(t, rig, before, original, notices, "c-other")
}

func sameReadFailingA(t *testing.T) {
	rig := sameReadRig(t, true)
	before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
	notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failing("c-after", waitRootMerge), failing("c-other", waitRootMerge)))
	sameReadJoined(t, rig, before, original, notices, "c-other")
}

func sameReadRepeatedResults(t *testing.T) {
	rig := sameReadRig(t, true)
	before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
	notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
	answer := answerOf(waitRoot, nil, failing("c-after", waitRootMerge), failing("c-other", waitRootMerge))
	rig.readAt(waitRoot, changeGeneration, answer)
	sameReadJoined(t, rig, before, original, notices, "c-other")
	rows := rig.defectRows(waitRoot)
	for _, tc := range []struct {
		name   string
		result string
	}{
		{"same_deciding_result_new_read", "result-c-other"},
		{"different_deciding_result_standing_reason", "result-c-other-new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer.Results.Checks[1] = failingAt("c-other", waitRootMerge, tc.result)
			rig.readAt(waitRoot, changeGeneration, answer)
			if got := rig.defectRows(waitRoot); !reflect.DeepEqual(got, rows) {
				t.Errorf("the repeated failure's reasons = %+v, want the same identities and carriage %+v", got, rows)
			}
			if got := len(noticesOfKind(t, rig.pool, waitRoot, "next-change")); got != notices+1 {
				t.Errorf("next-change notices = %d, want %d with no repeated join", got, notices+1)
			}
			sameReadOpen(t, rig, before)
			sameReadStoredReasons(t, rig, rows[0].id, rows[1].id)
		})
	}
}

func sameReadSameCheck(t *testing.T) {
	for _, result := range []string{"result-c-after", "result-c-after-new"} {
		t.Run(result, func(t *testing.T) {
			rig := sameReadRig(t, true)
			before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)
			notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failingAt("c-after", waitRootMerge, result)))
			if got := rig.defectRows(waitRoot); !reflect.DeepEqual(got, original) {
				t.Errorf("the same check's reasons = %+v, want %+v", got, original)
			}
			if got := len(noticesOfKind(t, rig.pool, waitRoot, "next-change")); got != notices {
				t.Errorf("next-change notices = %d, want %d: no new reason joined", got, notices)
			}
			sameReadOpen(t, rig, before)
			sameReadStoredReasons(t, rig, original[0].id)
		})
	}
}

func sameReadUnresolved(t *testing.T, a, b dispatch.CheckBlock, state record.CheckState, unknownNotices int) {
	t.Helper()
	rig := sameReadRig(t, true)
	before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, a, b))
	if got := rig.defectRows(waitRoot); !reflect.DeepEqual(got, original) {
		t.Errorf("the unresolved read's reasons = %+v, want %+v and no new failed-check reason", got, original)
	}
	sameReadOpen(t, rig, before)
	sameReadStoredReasons(t, rig, original[0].id)
	stored := rig.stored(waitRoot)
	var found []record.WaitCheck
	for _, check := range stored.Checks {
		if check.ID == "c-after" {
			found = append(found, check)
		}
	}
	if len(found) != 1 || found[0].Answer != a.PassStands.Answer || found[0].Reason != a.PassStands.Reason || stored.Unread != nil {
		t.Errorf("the stored wait = %+v, want fresh A with answer/reason %q/%q", stored, a.PassStands.Answer, a.PassStands.Reason)
	}
	var view closeView
	issue := rig.issue(waitRoot)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		view, err = rig.engine.closeWait(t.Context(), tx, issue)
		return err
	})
	var states []record.CheckState
	for _, waiting := range view.wait.Checks {
		if waiting.Check == "c-after" {
			states = append(states, waiting.State)
		}
	}
	if !reflect.DeepEqual(states, []record.CheckState{state}) {
		t.Errorf("A's computed wait states = %v, want [%s]", states, state)
	}
	if got := len(noticesOfKind(t, rig.pool, waitRoot, "check-unknown")); got != unknownNotices {
		t.Errorf("check-unknown notices = %d, want %d", got, unknownNotices)
	}
}

func sameReadNonfailingB(t *testing.T) {
	for _, tc := range []struct {
		name           string
		answer, reason string
	}{
		{"yes", dispatch.PassStandsYes, ""},
		{"no_no_result", dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult},
		{"unknown", dispatch.PassStandsUnknown, dispatch.PassStandsReasonNotPlaced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sameReadUnresolved(t, failing("c-after", waitRootMerge), check("c-other", waitRootMerge, tc.answer, tc.reason), record.CheckStateFail, 0)
		})
	}
}

func sameReadNoResult(t *testing.T) {
	sameReadUnresolved(t, noResult("c-after", waitRootMerge), passing("c-other", waitRootMerge), record.CheckStateNoResult, 0)
}

func sameReadLiveUnknown(t *testing.T) {
	for _, reason := range []string{dispatch.PassStandsReasonProgramNotNamed, dispatch.PassStandsReasonNoDeploy,
		dispatch.PassStandsReasonDeployNotMerged, dispatch.PassStandsReasonNoResultFromDeploy} {
		t.Run(reason, func(t *testing.T) {
			a := check("c-after", waitRootMerge, dispatch.PassStandsUnknown, reason)
			a.Subject = dispatch.CheckSubjectProduction
			if reason != dispatch.PassStandsReasonProgramNotNamed {
				a.Program = "widget"
			}
			if reason == dispatch.PassStandsReasonDeployNotMerged || reason == dispatch.PassStandsReasonNoResultFromDeploy {
				commit := waitRootMerge
				if reason == dispatch.PassStandsReasonDeployNotMerged {
					commit = waitChildMerge
				}
				a.PassStands.Deploy = &dispatch.CheckDeploy{Program: "widget", Commit: commit, DeployedAt: waitMergedAt}
			}
			sameReadUnresolved(t, a, passing("c-other", waitRootMerge), record.CheckStateNoResult, 0)
		})
	}
}

func sameReadOtherUnknown(t *testing.T) {
	for _, tc := range []struct {
		name           string
		answer, reason string
		notices        int
	}{
		{"pass_and_fail", dispatch.PassStandsUnknown, dispatch.PassStandsReasonPassAndFail, 1},
		{"not_placed", dispatch.PassStandsUnknown, dispatch.PassStandsReasonNotPlaced, 0},
		{"read_failed", dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed, 0},
		{"empty_answer_and_reason", "", "", 0},
		{"empty_reason", dispatch.PassStandsUnknown, "", 0},
		{"unrecognized_answer", "maybe", dispatch.PassStandsReasonNoResult, 0},
		{"unrecognized_reason", dispatch.PassStandsUnknown, "not_a_reason", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := check("c-after", waitRootMerge, tc.answer, tc.reason)
			if tc.reason == dispatch.PassStandsReasonPassAndFail {
				a.PassStands.Results = []string{"result-pass", "result-c-after"}
				a.PassStands.Commit = waitRootMerge
			}
			sameReadUnresolved(t, a, passing("c-other", waitRootMerge), record.CheckStateUnknown, tc.notices)
		})
	}
}

func sameReadUnreadOutcome(t *testing.T, rig *waitRig, before record.Issue, original defectSeen) {
	t.Helper()
	sameReadUnreadHeld(t, rig, before, original)
	if rig.stored(waitRoot).Unread == nil {
		t.Error("the unread view has no unread term")
	}
}

func sameReadUnreadHeld(t *testing.T, rig *waitRig, before record.Issue, original defectSeen) {
	t.Helper()
	sameReadOpen(t, rig, before)
	sameReadStoredReasons(t, rig, original.id)
	var checks []defectSeen
	for _, row := range rig.defectRows(waitRoot) {
		if row.kind == record.DefectKindCheck {
			checks = append(checks, row)
		}
	}
	if !reflect.DeepEqual(checks, []defectSeen{original}) {
		t.Errorf("the unread view's check reasons = %+v, want only the original %+v", checks, original)
	}
}

func sameReadUnread(t *testing.T) {
	for _, name := range []string{"absent", "failed", "nil_answer", "undecodable_shape", "before_entry", "at_entry"} {
		t.Run(name, func(t *testing.T) {
			rig := sameReadRig(t, true)
			original := rig.defectRows(waitRoot)[0]
			switch name {
			case "absent", "undecodable_shape":
				// A withdrawal reaches the same judge without overwriting the seeded read.
				withdraw := rig.seedDefect(waitRoot, "The fixture's already repaired defect.")
				if name == "absent" {
					if _, err := rig.pool.Exec(t.Context(), `delete from close_reads where issue = $1`, waitRoot); err != nil {
						t.Fatal(err)
					}
				} else {
					rig.now = rig.now.Add(time.Minute)
					seedRecord(t, rig.pool, func(tx pgx.Tx) error {
						kept, err := record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{Issue: waitRoot, Generation: changeGeneration,
							ReadAt: rig.now, RecordedAt: rig.now, Answer: json.RawMessage(`{"results":5}`)})
						if err == nil && !kept {
							return errors.New("the undecodable-shape seed was not kept")
						}
						return err
					})
				}
				before := rig.issue(waitRoot)
				rig.withdraw(waitRoot, withdraw, "The fixture is repaired.")
				sameReadUnreadOutcome(t, rig, before, original)
				return
			case "failed", "nil_answer":
				// workflow/close_wait.go's failedRead: the first failed read in a row after a counted
				// read keeps that read's terms in place of Unread, and a later failed read shows Unread.
				// The read that started the change is of the generation before it, which no longer
				// counts (CL-20), so the change's own read of its generation comes first.
				rig.now = rig.now.Add(time.Minute)
				rig.runQueuedRead(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
				before := rig.issue(waitRoot)
				counted := rig.stored(waitRoot)
				if counted.Unread != nil || len(counted.Checks) == 0 {
					t.Fatalf("the counted read's stored wait = unread %+v, checks %+v; want checks and no Unread", counted.Unread, counted.Checks)
				}
				for _, read := range []string{"first", "second"} {
					rig.now = rig.now.Add(time.Minute)
					fact := intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now}
					if name == "failed" {
						fact.Failure = "Dispatch did not answer the read"
					}
					rig.fact(fact)
					if read == "second" {
						sameReadUnreadOutcome(t, rig, before, original)
						continue
					}
					sameReadUnreadHeld(t, rig, before, original)
					stored := rig.stored(waitRoot)
					if stored.Unread != nil || stored.Failed == nil || !stored.Failed.Counted || !reflect.DeepEqual(stored.Checks, counted.Checks) {
						t.Errorf("the first failed read's stored wait = unread %+v, failed %+v, checks %+v; want the counted read's checks %+v kept, with no Unread",
							stored.Unread, stored.Failed, stored.Checks, counted.Checks)
					}
				}
				return
			case "before_entry", "at_entry":
				// A read in flight crosses a newer entry; the row still goes through intake.
				issue := rig.issue(waitRoot)
				stored := rig.stored(waitRoot)
				readAt := rig.now.Add(time.Minute)
				stored.Entered = readAt
				if name == "before_entry" {
					stored.Entered = readAt.Add(time.Second)
				}
				if err := putStoredWait(&issue, stored); err != nil {
					t.Fatal(err)
				}
				seedIssue(t, rig.pool, issue)
				before := rig.issue(waitRoot)
				answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge), failing("c-other", waitRootMerge))
				rig.now = readAt
				rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: readAt, Answer: &answer})
				sameReadUnreadOutcome(t, rig, before, original)
			}
		})
	}
}

// Only the two byte forms jsonb cannot store use this read override.
// The backing read, every write and every other issue still use the real store.
type sameReadAnswerStore struct {
	record.Store
	answer json.RawMessage
}

func (s sameReadAnswerStore) NewestCheckRead(ctx context.Context, tx pgx.Tx, issue string) (*record.CheckRead, error) {
	read, err := s.Store.NewestCheckRead(ctx, tx, issue)
	if err == nil && read != nil && issue == waitRoot {
		read.Answer = s.answer
	}
	return read, err
}

func sameReadUnreadBytes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer json.RawMessage
	}{
		{"empty_bytes", nil},
		{"malformed_JSON", json.RawMessage(`{"results":`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := sameReadRig(t, true)
			before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
			rig.engine.store = sameReadAnswerStore{Store: record.NewStore(), answer: tc.answer}
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge), failing("c-other", waitRootMerge)))
			sameReadUnreadOutcome(t, rig, before, original)
		})
	}
}

func sameReadUnfreshBasis(t *testing.T) {
	for _, name := range []string{"absent", "empty_list", "empty_merge_commit", "older_merge", "unrecognized_class"} {
		t.Run(name, func(t *testing.T) {
			rig := sameReadRig(t, true)
			before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
			a := passing("c-after", waitRootMerge)
			switch name {
			case "absent":
				a.ComparedWith = nil
			case "empty_list":
				a.ComparedWith = []dispatch.CheckBasis{}
			case "empty_merge_commit":
				a.ComparedWith[0].MergeCommit = ""
			case "older_merge":
				a.ComparedWith[0].MergeCommit = waitChildMerge
			case "unrecognized_class":
				a.When = "not_a_check_class"
			}
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, a, failing("c-other", waitRootMerge)))
			sameReadUnreadOutcome(t, rig, before, original)
		})
	}
}

func sameReadCheckClasses(t *testing.T) {
	for _, name := range []string{"after_merge", "default_branch", "before_merge_subject", "before_merge_at_merge_head"} {
		t.Run(name, func(t *testing.T) {
			rig := sameReadRig(t, true)
			before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
			notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
			b := failing("c-other", waitRootMerge)
			answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge), b)
			switch name {
			case "default_branch":
				answer.Results.Checks[1].When = dispatch.CheckDefaultBranch
			case "before_merge_subject":
				b = beforeMergeNoResult("c-other", headOne)
				b.PassStands.Answer, b.PassStands.Reason = dispatch.PassStandsNo, dispatch.PassStandsReasonFail
				b.PassStands.Subjects[0].Reason = dispatch.PassStandsReasonFail
				b.PassStands.Subjects[0].Results = []string{"result-c-other"}
				answer.Results.Checks[1] = b
			case "before_merge_at_merge_head":
				answer.Results.Checks[1] = beforeMergeNoResult("c-other", headTwo)
				check := &answer.Results.Checks[1]
				check.ComparedWith = append(check.ComparedWith, dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: headOne, Merged: true})
				b.When = dispatch.CheckBeforeMerge
				b.ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisNamed, Commit: headOne}}
				b.PassStands.Commit = headOne
				answer.AtMergeHead = &dispatch.IssueResults{Issue: waitRoot, VerificationArtifactID: waitDocument, Checks: []dispatch.CheckBlock{b}}
			}
			rig.readAt(waitRoot, changeGeneration, answer)
			sameReadJoined(t, rig, before, original, notices, "c-other")
		})
	}
}

const sameReadEndLine = "workflow: a next change that opened no pull request ended"

func sameReadEnded(t *testing.T, rig *waitRig) {
	t.Helper()
	rig.stands(waitRoot, phase.Verifying, "in_progress")
	got := rig.issue(waitRoot)
	if got.Generation != changeGeneration || got.NextChange != 0 || got.NextChanges != 1 || got.Merge.SHA != waitRootMerge {
		t.Errorf("the ended change = generation %d, next change %d of %d at %s; want generation %d, none open, one started at %s",
			got.Generation, got.NextChange, got.NextChanges, got.Merge.SHA, changeGeneration, waitRootMerge)
	}
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Errorf("the stored ending = %+v, want generation %d ended with no PR", ended, changeGeneration)
	}
	var checks []record.ProductionCheck
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		checks, err = record.NewStore().ProductionChecksOf(t.Context(), tx, waitRoot, changeGeneration)
		return err
	})
	if len(checks) != 1 || !checks[0].Open() || checks[0].MergeSHA != waitRootMerge || checks[0].Generation != changeGeneration {
		t.Errorf("the ended generation's production checks = %+v, want exactly one open at %s", checks, waitRootMerge)
	}
	// Read task rows without applying another fact before the ending assertions.
	var tasks, unfinished int
	if err := rig.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where state <> 'done') from plan_tasks
		where issue = $1 and generation = $2`, waitRoot, changeGeneration).Scan(&tasks, &unfinished); err != nil {
		t.Fatal(err)
	}
	if tasks != 1 || unfinished != 0 {
		t.Errorf("the ended change's tasks = %d, unfinished %d, want its one task done", tasks, unfinished)
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Errorf("done status writes = %d, want none before the production check passes", got)
	}
}

func sameReadOmittedCheck(t *testing.T) {
	for _, name := range []string{"no_document", "zero_checks", "omitted_carried_A"} {
		t.Run(name, func(t *testing.T) {
			rig := sameReadRig(t, true)
			answer := answerOf(waitRoot, nil)
			if name == "no_document" {
				answer.Results.VerificationArtifactID = ""
			}
			if name == "omitted_carried_A" {
				answer = answerOf(waitRoot, nil, passing("c-other", waitRootMerge))
			}
			logged := rig.logTo()
			rig.readAt(waitRoot, changeGeneration, answer)
			sameReadEnded(t, rig)
			if got := strings.Count(logged.String(), sameReadEndLine); got != 1 {
				t.Errorf("no-PR ending log count = %d, want one", got)
			}
		})
	}
}

func sameReadResolved(t *testing.T) {
	rig := sameReadRig(t, true)
	logged := rig.logTo()
	answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
	rig.readAt(waitRoot, changeGeneration, answer)
	sameReadEnded(t, rig)
	check := rig.check(waitRoot)
	rig.readAt(waitRoot, changeGeneration, answer)
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 || got.NextChanges != 1 {
		t.Errorf("the repeated pass's change = %+v, want the same ended generation", got)
	}
	if got := rig.check(waitRoot); !reflect.DeepEqual(got, check) {
		t.Errorf("the repeated pass's production check = %+v, want %+v", got, check)
	}
	var checks int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from production_checks where issue = $1 and generation = $2`,
		waitRoot, changeGeneration).Scan(&checks); err != nil {
		t.Fatal(err)
	}
	if checks != 1 {
		t.Errorf("production checks after the repeated pass = %d, want exactly one", checks)
	}
	if got := strings.Count(logged.String(), sameReadEndLine); got != 1 {
		t.Errorf("no-PR ending log count after both reads = %d, want one", got)
	}
}

func sameReadPredecessor(t *testing.T) {
	rig := sameReadRig(t, true)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitRoot, Repo: waitRepo, Number: waitRootNumber,
		Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne, MergeSHA: waitRootMerge, MergedAt: waitMergedAt, Failing: []string{}})
	logged := rig.logTo()
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	sameReadEnded(t, rig)
	if got := strings.Count(logged.String(), sameReadEndLine); got != 1 {
		t.Errorf("no-PR ending log count = %d, want one", got)
	}
}

func sameReadOwnPullRequest(t *testing.T) {
	for _, state := range []record.PullRequestState{record.PullRequestOpen, record.PullRequestClosed, record.PullRequestMerged} {
		t.Run(string(state), func(t *testing.T) {
			rig := sameReadRig(t, true)
			before := rig.issue(waitRoot)
			pr := record.PullRequest{State: state, Issue: waitRoot, Repo: waitRepo, Number: 44,
				Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headTwo, Failing: []string{}}
			if state == record.PullRequestMerged {
				pr.MergeSHA, pr.MergedAt = waitLaterMerge, rig.now
			}
			seedPR(t, rig.pool, pr)
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			sameReadOpen(t, rig, before)
		})
	}
	for _, own := range []bool{true, false} {
		name := "first_task_predecessor_merging_task_open"
		if !own {
			name = "first_task_open_merging_task_has_no_PR"
		}
		t.Run(name, func(t *testing.T) {
			rig := sameReadRig(t, false)
			seedTasks(t, rig.pool, waitRoot, changeGeneration,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			branches := map[string]string{}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				for _, task := range []string{"b", "a"} {
					records := record.NewStore()
					branch, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, waitRoot, changeGeneration, task))
					if err != nil {
						return err
					}
					branches[task] = branch
				}
				return nil
			})
			rig.standIn(waitRoot, phase.Implementing, "in_progress")
			if branches["a"] != claim.IssueBranch(waitRoot) || branches["b"] == branches["a"] {
				t.Fatalf("the two tasks' branches = %v, want a on the issue's branch and b on its own", branches)
			}
			a := record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
				Branch: branches["a"], Base: "main", HeadSHA: headOne, Failing: []string{}}
			if own {
				a.State, a.Number, a.MergeSHA = record.PullRequestMerged, waitRootNumber, waitRootMerge
				seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 45,
					Branch: branches["b"], Base: "main", HeadSHA: headTwo, Failing: []string{}})
			}
			seedPR(t, rig.pool, a)
			before := rig.issue(waitRoot)
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			if own {
				sameReadOpen(t, rig, before)
			} else {
				rig.stands(waitRoot, phase.Verifying, before.Status)
				if got := rig.issue(waitRoot); got.NextChange != 0 || got.Generation != changeGeneration || got.NextChanges != 1 {
					t.Errorf("the merging task with no PR left the change %+v, want its no-PR ending", got)
				}
				if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
					t.Errorf("the merging task with no PR's ending = %+v, want this change ended without a PR", ended)
				}
			}
		})
	}
}

// The expected boundary is data, not AcceptedPhase's answer to the fixture.
type sameReadStanding struct {
	name   string
	at     phase.Phase
	from   phase.Phase
	status string
	reason record.HoldReason
	joins  bool
}

func sameReadLifecycle(t *testing.T) {
	rows := []sameReadStanding{
		{"J16_direct_admitted", phase.Admitted, "", "todo", "", true},
		{"J16_direct_awaiting_person", phase.AwaitingPerson, "", "in_progress", "", true},
		{"J16_direct_awaiting_children", phase.AwaitingChildren, "", "in_progress", "", true},
		{"J16_direct_planning", phase.Planning, "", "in_progress", "", true},
		{"J16_direct_implementing", phase.Implementing, "", "in_progress", "", true},
		{"J16_direct_testing", phase.Testing, "", "testing", "", true},
		{"J16_direct_reviewing", phase.Reviewing, "", "needs_review", "", true},
		{"J16_direct_step", phase.Step, "", "in_progress", "", true},
		{"J16_direct_accepting", phase.Accepting, "", "needs_review", "", true},
		{"J17_direct_retro", phase.Retro, "", "retro", "", false},
		{"J17_direct_merging", phase.Merging, "", "retro", "", false},
		{"J16_held_from_admitted", phase.Held, phase.Admitted, "todo", "", true},
		{"J16_held_from_planning", phase.Held, phase.Planning, "in_progress", "", true},
		{"J16_held_from_implementing", phase.Held, phase.Implementing, "in_progress", "", true},
		{"J16_held_from_testing", phase.Held, phase.Testing, "testing", "", true},
		{"J16_held_from_reviewing", phase.Held, phase.Reviewing, "needs_review", "", true},
		{"J16_held_from_step", phase.Held, phase.Step, "in_progress", "", true},
		{"J16_held_from_accepting", phase.Held, phase.Accepting, "needs_review", "", true},
		{"J17_held_from_retro", phase.Held, phase.Retro, "retro", "", false},
		{"J17_held_from_merging", phase.Held, phase.Merging, "retro", "", false},
		{"J16_held_without_From", phase.Held, "", "in_progress", "", true},
		{"J17_held_for_children_from_retro", phase.Held, phase.Retro, "retro", record.HoldForChildren, false},
		{"J17_held_for_children_from_merging", phase.Held, phase.Merging, "retro", record.HoldForChildren, false},
	}
	t.Run("phase_All_inventory_guard", func(t *testing.T) {
		direct, held := map[phase.Phase]bool{}, map[phase.Phase]bool{}
		for _, row := range rows {
			if row.at != phase.Held || row.from == "" || row.reason == record.HoldForChildren {
				direct[row.at] = true
			}
			if row.at == phase.Held && row.from != "" && row.reason == "" {
				held[row.from] = true
			}
		}
		directExcluded := map[phase.Phase]string{
			phase.Verifying: "an issue on an open change never stands in verifying",
			phase.Done:      "an issue on an open change never stands in done",
		}
		heldExcluded := map[phase.Phase]string{
			phase.AwaitingPerson:   "issues_held_from_check refuses awaiting_person",
			phase.AwaitingChildren: "issues_held_from_check refuses awaiting_children",
			phase.Verifying:        "issues_held_from_check refuses verifying",
			phase.Held:             "issues_held_from_check refuses held",
			phase.Done:             "the schema permits done, but an open change is not held from done",
		}
		for _, member := range phase.All {
			t.Run(string(member), func(t *testing.T) {
				if direct[member] == (directExcluded[member] != "") {
					t.Errorf("phase %s needs exactly one direct row or named exclusion (row %t, exclusion %q)", member, direct[member], directExcluded[member])
				}
				if held[member] == (heldExcluded[member] != "") {
					t.Errorf("phase %s needs exactly one held-from row or named exclusion (row %t, exclusion %q)", member, held[member], heldExcluded[member])
				}
			})
		}
	})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rig := sameReadRig(t, false)
			if row.at == phase.Step || row.from == phase.Step {
				seedStepsPlanDefining(t, rig.pool, waitRoot, changeGeneration, map[string]plan.Type{"checker": plan.TypeTesting},
					"implementer", "checker")
				withDeployment(rig.engine)
			}
			issue := rig.issue(waitRoot)
			issue.Phase, issue.Status = row.at, row.status
			switch {
			case row.at == phase.AwaitingPerson:
				issue.Awaiting = &record.Awaiting{Ask: "waiting-person", Since: record.EventMark{Seq: 1, At: rig.now}}
				seedAt(t, rig.pool, issue, row.at)
			case row.at == phase.AwaitingChildren:
				issue.SetChildrenWait(&record.ChildrenWait{Start: phase.Planning, Task: "T1", Reason: "children",
					Since: rig.now, Children: []string{"LEGION-999"}})
				seedAt(t, rig.pool, issue, row.at)
			case row.at == phase.Held && (row.from == "" || row.from == phase.Admitted):
				// Legacy holds at no act retain either an unknown origin or admitted.
				// Put the task at no act first, then hold it as the step-run upgrade does.
				seedAt(t, rig.pool, issue, phase.Planning)
				issue = rig.issue(waitRoot)
				issue.Status = row.status
				seedAt(t, rig.pool, issue, phase.Admitted)
				if _, err := rig.pool.Exec(t.Context(), `update plan_tasks set state = 'held', hold_origin_unknown = $3
					where issue = $1 and generation = $2`, waitRoot, int64(changeGeneration), row.from == ""); err != nil {
					t.Fatal(err)
				}
				standAsRows(t, rig.pool, waitRoot)
			case row.reason == record.HoldForChildren:
				// As retroHeld holds a parent: a last step that is not acceptance, an open child holding
				// it, and from merging only on the line of the retro beside the merge.
				if row.from == phase.Merging {
					seedRecord(t, rig.pool, func(tx pgx.Tx) error {
						return record.NewStore().MarkRunStarted(t.Context(), tx, waitRoot, changeGeneration, waitRoot, rig.now, true)
					})
				}
				seedStepsPlan(t, rig.pool, waitRoot, changeGeneration, "implementer", "tester")
				mirrorChild(t, rig.pool, waitChild, waitRoot, "todo", 1)
				issue.Hold = &record.Hold{From: row.from, Reason: row.reason}
				seedAt(t, rig.pool, issue, row.at)
				held := record.TaskPlace{Kind: record.PlaceRetro}
				if row.from == phase.Merging {
					held.Kind = record.PlaceMerge
				}
				if w := walkOf(t, rig.pool, rig.engine, waitRoot); w.RetroBesideMerge != (row.from == phase.Merging) || w.Place != held ||
					w.HoldReason != record.HoldForChildren {
					t.Fatalf("premise: the walk of %s = %+v, want its task held for its children at %+v", waitRoot, w, held)
				}
			default:
				if row.at == phase.Held {
					issue.Hold = &record.Hold{From: row.from, Reason: row.reason}
				}
				seedAt(t, rig.pool, issue, row.at)
			}
			before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
			notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failing("c-after", waitRootMerge), failing("c-other", waitRootMerge)))
			if row.joins {
				sameReadJoined(t, rig, before, original, notices, "c-other")
			} else {
				b := sameReadReason(t, rig, "c-other", 0)
				if b.generation != changeGeneration || b.result != "result-c-other" {
					t.Errorf("the late reason = %+v, want this generation's first result-c-other failure", b)
				}
				if got := sameReadReason(t, rig, "c-after", changeGeneration); got != original || len(rig.defectRows(waitRoot)) != 2 {
					t.Errorf("the late read changed A or added extra reasons: %+v", rig.defectRows(waitRoot))
				}
				sameReadOpen(t, rig, before)
				sameReadStoredReasons(t, rig, original.id)
				if got := len(noticesOfKind(t, rig.pool, waitRoot, "next-change")); got != notices {
					t.Errorf("late reason's next-change notices = %d, want %d with no join", got, notices)
				}
			}
		})
	}
}

func sameReadPersistentReason(t *testing.T) {
	for _, kind := range []record.DefectKind{record.DefectKindDefect, record.DefectKindRequest} {
		t.Run(string(kind), func(t *testing.T) {
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			var persistent int64
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				role := claim.RoleImplementer
				if kind == record.DefectKindRequest {
					role = record.RequesterPerson
				}
				var err error
				persistent, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitRoot, Generation: waitGeneration,
					Kind: kind, Role: role, Text: "Keep the earlier reason until the work answers it.", Head: headOne, ReportedAt: rig.now})
				return err
			})
			rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
			rig.started(waitRoot, changeGeneration, 1)
			firstStep(t, rig.pool, rig.engine, waitRoot)
			before := rig.issue(waitRoot)
			original := rig.defectRows(waitRoot)
			notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge), failing("c-other", waitRootMerge)))
			b := sameReadReason(t, rig, "c-other", changeGeneration)
			got := rig.defectRows(waitRoot)
			if len(got) != 3 || !reflect.DeepEqual(got[:2], original) || got[0].id != persistent || got[0].carriedBy != changeGeneration {
				t.Fatalf("persistent reason and A after the read = %+v, want %+v kept plus B", got, original)
			}
			sameReadOpen(t, rig, before)
			sameReadStoredReasons(t, rig, persistent, original[1].id, b.id)
			sameReadJoinNotice(t, rig, notices, b)
		})
	}
}

func sameReadHeldResult(t *testing.T) {
	for _, name := range []string{"open_change", "ended_change", "merged_change"} {
		t.Run(name, func(t *testing.T) {
			rig := sameReadRig(t, false)
			if name == "ended_change" {
				rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
				rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failing("c-other", waitRootMerge)))
				rig.started(waitRoot, changeGeneration+1, 2)
			}
			merge := waitRootMerge
			if name == "merged_change" {
				rig.changeMerges(waitRoot, 44, waitLaterMerge, headTwo)
				merge = waitLaterMerge
				rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failing("c-other", merge)))
				rig.started(waitRoot, changeGeneration+1, 2)
			}
			before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)
			notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
			// A's original deciding result is held even when its carrying change has ended.
			checks := []dispatch.CheckBlock{failing("c-after", merge)}
			if name != "open_change" {
				checks = append(checks, failing("c-other", merge))
			}
			rig.readAt(waitRoot, before.Generation, answerOf(waitRoot, nil, checks...))
			if got := rig.defectRows(waitRoot); !reflect.DeepEqual(got, original) {
				t.Errorf("held-result read's reasons = %+v, want %+v", got, original)
			}
			if got := rig.issue(waitRoot); got.Generation != before.Generation || got.NextChange != before.NextChange || got.NextChanges != before.NextChanges {
				t.Errorf("held-result read changed generation/change/count: %+v, want %+v", got, before)
			}
			if got := len(noticesOfKind(t, rig.pool, waitRoot, "next-change")); got != notices {
				t.Errorf("held-result read's next-change notices = %d, want %d", got, notices)
			}
		})
	}
}

func sameReadTwoChecks(t *testing.T) {
	rig := sameReadRig(t, true)
	before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
	notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge), failing("c-other", waitRootMerge), failing("c-third", waitRootMerge)))
	sameReadJoined(t, rig, before, original, notices, "c-other", "c-third")
}
