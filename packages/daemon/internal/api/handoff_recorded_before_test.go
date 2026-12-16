package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// recordedBeforeStanding is where a case of the release before's completion stands when it is sent
// again: the phase the issue's one task, the default plan's (plan.DefaultTask), stands in, and that
// task's pass, its count of returns.
type recordedBeforeStanding struct {
	at   phase.Phase
	pass int
}

// defaultTesterPlace is the place of the tester's step on the default plan's task
// (plan.DefaultStepWords: planner, implementer, tester, reviewer, then the owner's acceptance).
const defaultTesterPlace = 3

// seedStanding records key where s puts it, its default task at the place of s.at and on pass
// s.pass, with no completion of its tester.
func seedStanding(t *testing.T, h *harness, key string, s recordedBeforeStanding) {
	t.Helper()
	seedIssueAt(t, h, key, s.at)
	if s.pass == 0 {
		return
	}
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutReturnCounts(ctx, tx, key, 1, plan.DefaultTask, record.ReturnCounts{Pass: s.pass})
	}); err != nil {
		t.Fatalf("seed pass %d of %s's task %s: %v", s.pass, key, plan.DefaultTask, err)
	}
}

// testerRan records the tester's run of key's step at defaultTesterPlace under token, ended, which
// raised entry: the run the release before's completion was of (record.Store.RunOfClaim), and the
// run whose claim works that step (completionPosition.stepWorker). The tester's own claim's run is
// the seed's (seedEntryRun); a keyed agent's claim runs the step under its own token.
func testerRan(t *testing.T, h *harness, key string, token claim.Token, keyed bool, entry int64) {
	t.Helper()
	if !keyed {
		seedEntryRun(t, h, key, claim.RoleTester, record.RunEntry{Entry: entry, Task: "test " + key})
		return
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	place := record.TaskPlace{Kind: record.PlaceStep, Position: defaultTesterPlace}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, plan.DefaultTask), place, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: entry, Task: "test " + key},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: plan.DefaultTask, Step: defaultTesterPlace, Kind: record.PlaceStep, Agent: string(token), Generation: 1, StartedAt: &at}
			}})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record the keyed tester's run of %s under %s: %v", key, token, err)
	}
}

// releaseBeforeRow is the tester's phases row of key as the release before's engine wrote it when
// it took the tester's completion naming handoff record id, version 1, at headSHA: the claim, the
// commit, the record and its version, the summary and the time it took it, on the tester's step of
// the default task, with the serial 0 and the return step 0 this release's migrations gave every
// row that release wrote. That release's pass or fail then moved the issue, and no start of the
// tester since has cleared the row (workflow's clearHandoff).
func releaseBeforeRow(key string, tester claim.Token, id string) record.PhaseRow {
	return record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester, HandoffCommit: headSHA, HandoffRecord: id, HandoffVersion: 1,
		Summary: "tests pass", LastHandoff: id, CompletedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), StatesSerial: new(int64(0)),
		StepTask: plan.DefaultTask, StepPlace: defaultTesterPlace}
}

// leftBefore writes what the release before left of a tester's completion of key: the tester's
// row, row, and the key its route stored, stored, in processed_events by plain SQL, as that
// release's intake writes it (record's MarkProcessed).
func leftBefore(t *testing.T, h *harness, row record.PhaseRow, stored string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().PutPhase(ctx, tx, row); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('api', $1)`, stored)
		return err
	}); err != nil {
		t.Fatalf("record what the release before left of the tester's completion of %s: %v", row.Issue, err)
	}
}

// recordsNothingOf holds that the refused or answered completion of key recorded nothing: facts
// applied none, the completion hook was told nothing, the only completion key of key is stored,
// the tester's row is row as it stood, and the issue stands in at.
func recordsNothingOf(t *testing.T, h *harness, facts *factRecorder, key, stored string, row *record.PhaseRow, at phase.Phase) {
	t.Helper()
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the completion of %s applied %#v, want no fact", key, got)
	}
	if got := facts.completions(); len(got) != 0 {
		t.Fatalf("the completion of %s told the hook %+v, want nothing", key, got)
	}
	if got := completionKeys(t, h, key); len(got) != 1 || got[0] != stored {
		t.Fatalf("the completion keys of %s = %q, want only the release before's [%q]", key, got, stored)
	}
	if after := phaseRowOf(t, h, key, claim.RoleTester); !reflect.DeepEqual(after, row) {
		t.Fatalf("the tester's row of %s = %+v, want it as it stood, %+v", key, after, row)
	}
	if got, _, _ := handoffRecord(t, h, key); got != at {
		t.Fatalf("%s stands in %s, want %s", key, got, at)
	}
}

// A tester's completion the release before took, sent again after the upgrade naming the same test
// record at the same version, whose record carries no check states serial, as every record of that
// release does, is answered HANDOFF_ALREADY_RECORDED wherever that release's verdict moved the issue,
// and records nothing. That release keyed the completion where the issue stood when it arrived, with
// the verdict the tester sent, and the tester's row still holds the completion it took (the claim,
// the record and its version), which no start of the tester has cleared since. Each row stores one
// such key and the row that release wrote, then stands the issue where that release's move left it:
//
//   - a pass, the issue in reviewing at the same pass;
//   - a fail, the issue back in implementing a pass on;
//   - a fail naming its return step, the issue back in implementing two passes on;
//   - a late report the release before keyed while the issue was held from testing, the issue since
//     moved back to implementing a pass on;
//   - a fail nine passes back, which the lookup reaches past its first read of eight passes;
//   - a pass taken behind its run's entry at the recorded head, the tester's claim still on the
//     entry before, the issue in reviewing, where the entry fence refuses it;
//   - a keyed agent's pass, sent by the claim whose agent is implementer but whose role is tester,
//     under the old key's literal tester@implementer identity, with its task in reviewing.
//
// Every issue stands on the default plan of one task (plan.DefaultTask), which its key names, and
// the tester's run of its step ended with that release's move (testerRan).
//
// The answer names the phase and the pass of the key that release stored. No fact is applied, the
// completion hook is told nothing, no key of this release's is stored, the tester's row and the
// issue's phase stay as they stood. TestACompletionRecordedBeforeTheReleaseIsAnsweredAlreadyRecorded
// is the same completion while the issue still stands in testing.
//
// The fault it catches is a lookup of the release before's keys at the task's position now alone,
// which a move of that release's changed: each row, whose record carries no serial and whose
// completion no verdict, is refused TESTER_VERDICT_REQUIRED, the behind one by the entry fence (its
// control: keyedBefore's walk of the positions the resent completion can have been keyed at
// removed).
func TestACompletionRecordedBeforeTheReleaseIsAnsweredAlreadyRecordedWhereverItsVerdictMovedTheIssue(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	for n, tc := range []struct {
		name     string
		standing recordedBeforeStanding
		// stored is the key the release before stored, from the record's id.
		stored   func(id string) string
		returnTo *int
		// keyed uses the tester step's agent claim rather than the role's own claim.
		keyed bool
		// behind puts the tester's run on entry 2 and its claim on entry 1.
		behind bool
		// says is the phase and the pass the answer names.
		says string
	}{
		{
			name: "a pass, the issue in reviewing", standing: recordedBeforeStanding{at: phase.Reviewing},
			stored: func(id string) string { return ":testing:default:0:" + id + ":pass" }, says: "phase testing of task default (pass 0 through it)",
		},
		{
			name: "a fail, the issue back in implementing a pass on", standing: recordedBeforeStanding{at: phase.Implementing, pass: 1},
			stored: func(id string) string { return ":testing:default:0:" + id + ":fail" }, says: "phase testing of task default (pass 0 through it)",
		},
		{
			name:     "a fail naming its return step, the issue back in implementing two passes on",
			standing: recordedBeforeStanding{at: phase.Implementing, pass: 2},
			stored:   func(id string) string { return ":testing:default:1:" + id + ":fail:1" }, returnTo: new(1),
			says: "phase testing of task default (pass 1 through it)",
		},
		{
			name: "a late report keyed while the issue was held, the issue since back in implementing a pass on", standing: recordedBeforeStanding{at: phase.Implementing, pass: 1},
			stored: func(id string) string { return ":held:default:0:" + id + ":pass" }, says: "phase held of task default (pass 0 through it)",
		},
		{
			name: "a fail nine passes back", standing: recordedBeforeStanding{at: phase.Implementing, pass: 9},
			stored: func(id string) string { return ":testing:default:0:" + id + ":fail" }, says: "phase testing of task default (pass 0 through it)",
		},
		{
			name: "a pass taken behind its run's entry, the issue in reviewing", standing: recordedBeforeStanding{at: phase.Reviewing}, behind: true,
			stored: func(id string) string { return ":testing:default:0:" + id + ":pass" }, says: "phase testing of task default (pass 0 through it)",
		},
		{
			name:     "a keyed agent's pass, the task in reviewing",
			standing: recordedBeforeStanding{at: phase.Reviewing}, keyed: true,
			stored: func(id string) string { return ":testing:default:0:" + id + ":pass" }, says: "phase testing of task default (pass 0 through it)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := fmt.Sprintf("LEGION-%d", 301+n)
			seedStanding(t, h, key, tc.standing)
			token, err := claim.NewToken(testProject, key, claim.RoleTester)
			if tc.keyed {
				token, err = claim.NewToken(testProject, key, claim.RoleImplementer)
			}
			if err != nil {
				t.Fatal(err)
			}
			entry := int64(1)
			if tc.behind {
				entry = 2
			}
			testerRan(t, h, key, token, tc.keyed, entry)
			tester := newLiveClaim(t, h, key, claim.RoleTester)
			who := "tester"
			if tc.keyed {
				tester = liveClaimOnRole(t, h, key, token, claim.RoleTester)
				who = "tester@implementer"
			}
			written := tester.writeUnserialedTestHandoff(1)
			original := h.handoffs.handoffs[written]
			row := releaseBeforeRow(key, tester.token, written)
			if tc.behind {
				takeTask(t, h, tester.token, "outbox:77-"+key, "test "+key, 1, 1)
			}
			stored := "handoff:" + key + ":1:1:1:" + who + tc.stored(written)
			leftBefore(t, h, row, stored)
			before := phaseRowOf(t, h, key, claim.RoleTester)

			refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Commit: headSHA, HandoffID: written, HandoffVersion: 1,
				ReturnTo: tc.returnTo}),
				http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
				"the tester completion of "+tc.says+" naming handoff record "+written+" (test version 1) was already received; this call changed nothing")
			recordsNothingOf(t, h, facts, key, stored, before, tc.standing.at)
			if after := h.handoffs.handoffs[written]; after.CheckStatesSerial != nil || !reflect.DeepEqual(after, original) {
				t.Fatalf("the resent completion changed the serial-less test record: before %+v, after %+v", original, after)
			}
		})
	}
}

// The resent completion's lookup of the release before's keys takes no key but that completion's
// own: every part of the key but the issue's position and the verdict is the resent call's, and the
// lookup at an earlier position is made only while the tester's row holds the claim's own
// completion naming the same record at the same version. So each completion below, whose test record
// carries no check states serial and which names no verdict, is answered as it is with no such key
// stored: the release before stored a key of the same record at testing, and the issue stands in
// reviewing, or back in implementing a pass on, where the key differs from the completion's own by
// the tree's generation, the issue's, the run, the task, the return step it names or does not, or
// where the row holds another claim's completion or another version of the record; each is
// refused TESTER_VERDICT_REQUIRED, since its record leaves the move to the tester's verdict. A
// tester whose next start of testing cleared its row, now behind
// that start's run's entry, is refused HANDOFF_STALE_ENTRY by the entry fence, as a new entry's
// completion is. A record another session wrote is refused HANDOFF_SESSION_MISMATCH: the record is
// held to the claim's session before any completion is answered as received. None records
// anything. Every issue stands on the default plan of one task (plan.DefaultTask), and the
// tester's run of its step is the one the release before's completion was of (testerRan).
func TestAResentCompletionTakesNoOtherCompletionsKeyOfTheReleaseBefore(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	reviewing := recordedBeforeStanding{at: phase.Reviewing}
	for n, tc := range []struct {
		name     string
		standing recordedBeforeStanding
		// stored is the key the release before stored, from the issue and the record's id.
		stored   func(key, id string) string
		returnTo *int
		// row changes the tester's row the release before wrote, nil for none.
		row func(row *record.PhaseRow)
		// author is the session that wrote the test record, "" for the tester's own.
		author string
		// behind puts the tester's claim on entry 1, its run on entry 2.
		behind       bool
		status       int
		code, writes string
	}{
		{
			name: "a key of another tree generation", standing: reviewing,
			stored: func(key, id string) string {
				return "handoff:" + key + ":2:1:1:tester:testing:default:0:" + id + ":pass"
			},
		},
		{
			name: "a key of another generation of the issue", standing: reviewing,
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:2:1:tester:testing:default:0:" + id + ":pass"
			},
		},
		{
			name: "a key of another run", standing: reviewing,
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:2:tester:testing:default:0:" + id + ":pass"
			},
		},
		{
			name: "a key of another claim of the tester role", standing: reviewing,
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:1:tester@implementer:testing:default:0:" + id + ":pass"
			},
		},
		{
			name: "a key of another task", standing: recordedBeforeStanding{at: phase.Implementing, pass: 2},
			stored: func(key, id string) string { return "handoff:" + key + ":1:1:1:tester:testing:b:1:" + id + ":fail" },
		},
		{
			name: "a key naming another return step", standing: recordedBeforeStanding{at: phase.Implementing, pass: 1}, returnTo: new(1),
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:1:tester:testing:default:0:" + id + ":fail:2"
			},
		},
		{
			name: "a key naming a return step, sent again naming none", standing: recordedBeforeStanding{at: phase.Implementing, pass: 1},
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:1:tester:testing:default:0:" + id + ":fail:1"
			},
		},
		{
			name: "a row holding another claim's completion", standing: reviewing,
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:1:tester:testing:default:0:" + id + ":pass"
			},
			row: func(row *record.PhaseRow) { row.Claim = "another-tester-claim" },
		},
		{
			name: "a row holding another version of the record", standing: reviewing,
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:1:tester:testing:default:0:" + id + ":pass"
			},
			row: func(row *record.PhaseRow) { row.HandoffVersion = 2 },
		},
		{
			name: "a row its next start of testing cleared, the tester behind that entry", standing: recordedBeforeStanding{at: phase.Testing, pass: 1},
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:1:tester:testing:default:0:" + id + ":fail"
			},
			row: func(row *record.PhaseRow) {
				row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Summary, row.CompletedAt, row.StatesSerial = "", "", 0, "", time.Time{}, nil
			},
			behind: true, status: http.StatusConflict, code: "HANDOFF_STALE_ENTRY",
		},
		{
			name: "a record another session wrote", standing: reviewing, author: "ses_someone_else",
			stored: func(key, id string) string {
				return "handoff:" + key + ":1:1:1:tester:testing:default:0:" + id + ":pass"
			},
			status: http.StatusForbidden, code: "HANDOFF_SESSION_MISMATCH", writes: "written by session ses_someone_else",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := fmt.Sprintf("LEGION-%d", 321+n)
			seedStanding(t, h, key, tc.standing)
			token, err := claim.NewToken(testProject, key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			entry := int64(1)
			if tc.behind {
				entry = 2
			}
			testerRan(t, h, key, token, false, entry)
			tester := newLiveClaim(t, h, key, claim.RoleTester)
			written := tester.writeUnserialedTestHandoff(1)
			if tc.author != "" {
				handoff := h.handoffs.handoffs[written]
				handoff.Author.ID = tc.author
				h.handoffs.handoffs[written] = handoff
			}
			row := releaseBeforeRow(key, tester.token, written)
			if tc.row != nil {
				tc.row(&row)
			}
			if tc.behind {
				takeTask(t, h, tester.token, "outbox:77-"+key, "test "+key, 1, 1)
			}
			stored := tc.stored(key, written)
			leftBefore(t, h, row, stored)
			before := phaseRowOf(t, h, key, claim.RoleTester)

			status, code, says := tc.status, tc.code, tc.writes
			if code == "" {
				status, code, says = http.StatusBadRequest, "TESTER_VERDICT_REQUIRED", "carries no check states serial"
			}
			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Commit: headSHA, HandoffID: written, HandoffVersion: 1,
				ReturnTo: tc.returnTo}), status, code)
			if says != "" && !strings.Contains(message, says) {
				t.Fatalf("the %s refusal of %s = %q, want it to say %q", code, key, message, says)
			}
			recordsNothingOf(t, h, facts, key, stored, before, tc.standing.at)
		})
	}
}
