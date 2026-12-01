package workflow

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var r4Causes = []string{"checks-failed", "checks-missing", "mergeable-null", "merge-state-unread", "merge-evidence-incomplete", "behind", "draft", "review-requested", "dequeued", "closed-unmerged", "acquisition-unavailable"}
var r4Phases = []string{"admitted", "awaiting_children", "planning", "implementing", "testing", "reviewing", "accepting", "retro", "merging"}
var r4Names = []string{"ChecksFailed", "ChecksMissing", "Null", "Unread", "Incomplete", "Behind", "Draft", "ReviewRequested", "Dequeued", "Closed", "Acquisition"}

func TestStallR4AgreesWithTheModel(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("R4 engine replay needs PostgreSQL: set LEGION_TEST_PG_DSN")
	}
	t.Run("probe catalogue", TestStallR4ProbeCatalogue)
	stallR4Engine(t)
}

func TestStallR4ModelControls(t *testing.T) {
	// Not parallel: this test runs Go child packages one at a time without sibling tests beside them.
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "python3", filepath.Join(root, "tests/models/stall-notice-stalls/conformance_controls.py"), root, t.TempDir())
	cmd.Env = append(os.Environ(), "GOMAXPROCS=4")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("R4 producer replay controls: %v\n%s", err, out)
	} else {
		t.Logf("%s", out)
	}
}

// The committed Quint runs, not a second transition model, supply every expected state.
func r4Traces(t *testing.T) []modelreplay.Trace {
	t.Helper()
	modelreplay.Quint(t)
	path, err := filepath.Abs("../../../../tests/models/stall-notice-stalls/stall_notice_stalls_test.qnt")
	if err != nil {
		t.Fatal(err)
	}
	fastDepth := os.Getenv("MODELS_DEPTH") == "ci"
	var keep map[string]bool
	if fastDepth {
		keep = map[string]bool{
			"ChecksFailedtesting": true, "ChecksMissingtesting": true, "Nulltesting": true,
			"Unreadtesting": true, "Incompletetesting": true, "Behindtesting": true,
			"Drafttesting": true, "ReviewRequestedtesting": true, "Dequeuedmerging": true,
			"Closedtesting": true, "Acquisitiontesting": true, "ChecksFailedawaitingchildren": true,
			"LaterLaunch": true, "DequeueFallbackReplacement": true, "PartialReadThenWhole": true,
			"MissingCheckHeadSource": true, "MissingCheckReopenSource": true,
			"HandoffAcquisitionRestart": true, "UnreceivedHeldForward": true, "UnreceivedHistoricalForward": true,
		}
	}
	scratch := t.TempDir()
	args := []string{"test", path, "--backend=typescript", "--seed=0x6565", "--max-samples=1", "--out-itf=" + filepath.Join(scratch, "r4_{test}_{seq}.itf.json")}
	if fastDepth {
		names := make([]string, 0, len(keep))
		for name := range keep {
			names = append(names, name+"Test")
		}
		sort.Strings(names)
		args = append(args, "--match=^("+strings.Join(names, "|")+")$")
	}
	cmd := exec.CommandContext(t.Context(), "quint", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("R4 model traces: %v\n%s", err, out)
	}
	var traces []modelreplay.Trace
	for ci, c := range r4Causes {
		for _, p := range r4Phases {
			name := r4Names[ci] + strings.ReplaceAll(p, "_", "")
			if fastDepth && !keep[name] {
				continue
			}
			calls := []string{}
			if c == "checks-failed" {
				calls = append(calls, "publishProgress", "progressArrives")
			} else {
				calls = append(calls, "observe")
			}
			switch c {
			case "checks-missing":
				calls = append(calls, "clock", "clock")
			case "mergeable-null":
				calls = append(calls, "clock", "secondNull")
			case "merge-state-unread", "merge-evidence-incomplete", "acquisition-unavailable":
				calls = append(calls, "clock", "clock", "clock")
			case "dequeued":
				calls = append(calls, "queueRead", "queueRead", "queueRead", "queueRead", "queueRead")
			}
			if c != "dequeued" || p == "merging" {
				calls = append(calls, "tell")
				if p == "awaiting_children" && c != "closed-unmerged" && c != "acquisition-unavailable" {
					calls = append(calls, "move")
				}
				calls = append(calls, "launch", "resume", "deliverAny")
			}
			script := stallScript{name: name}
			for _, call := range calls {
				script.steps = append(script.steps, stallScriptStep{action: call})
			}
			files, err := filepath.Glob(filepath.Join(scratch, "r4_"+name+"Test_*.itf.json"))
			if err != nil || len(files) != 1 {
				t.Fatalf("R4 trace %s: files=%v err=%v", name, files, err)
			}
			trace, err := scriptTrace(files[0], script)
			if err != nil {
				t.Fatalf("R4 trace %s: %v", name, err)
			}
			trace.Name = name
			traces = append(traces, trace)
		}
	}
	want := 99
	if fastDepth {
		want = 12
	}
	if len(traces) != want {
		t.Fatalf("UNKNOWN: got %d R4 phase/cause traces, want %d", len(traces), want)
	}
	for name, calls := range map[string][]string{
		"LaterLaunch":                 {"publishProgress", "progressArrives", "tell", "launch", "resume", "deliverAny", "retire", "launch", "deliverAny"},
		"DequeueHeldReplacement":      {"observe", "queueUnmerged", "tell", "launch", "retire", "launch", "resume", "deliverAny"},
		"DequeueNextEvent":            {"observe", "queueUnmerged", "tell", "launch", "resume", "deliverAny", "repair", "recur", "observe", "queueUnmerged", "tell", "deliverAny"},
		"DequeueRecovered":            {"observe", "queueMerged"},
		"PairedFailureRepair":         {"publishProgress", "progressArrives", "tell", "siblingFailure", "repairUnit", "launch", "resume", "deliverAny", "deliverAny"},
		"RepairedRunFailsAgain":       {"publishProgress", "progressArrives", "tell", "launch", "resume", "deliverAny", "repairUnit", "newUnitRun", "publishProgress", "progressArrives", "tell", "deliverAny"},
		"RepairCancelsRow":            {"publishProgress", "progressArrives", "tell", "repair", "launch", "resume", "deliverAny"},
		"HeadCancelsRow":              {"publishProgress", "progressArrives", "tell", "newHead", "launch", "resume", "deliverAny"},
		"GenerationCancelsRow":        {"publishProgress", "progressArrives", "tell", "newGeneration", "launch", "resume", "deliverAny"},
		"PartialReadThenWhole":        {"partialRead", "observe", "clock", "clock", "clock", "wholeRead", "tell", "launch", "resume", "deliverAny"},
		"OldApprovalNotTold":          {"oldApproval", "observe"},
		"OneNullLongBound":            {"observe", "clock", "clock", "clock", "tell", "launch", "resume", "deliverAny"},
		"ReadObservedClose":           {"readObservesClose", "tell", "launch", "resume", "deliverAny"},
		"HandoffAcquisitionRestart":   {"observe", "clock", "restart", "clock", "clock", "tell", "launch", "resume", "deliverAny"},
		"DequeueFallbackReplacement":  {"observe", "queueUnmerged", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny"},
		"ClosedTerminalRetry":         {"observe", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny"},
		"AcquisitionTerminalRetry":    {"observe", "clock", "clock", "clock", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny"},
		"HeldTerminalReplay":          {"publishProgress", "progressArrives", "tell", "launch", "resume", "retire", "endRetired", "launch", "deliverAny"},
		"UnreceivedFollowsPhase":      {"publishProgress", "progressArrives", "tell", "move", "launch", "resume", "deliverAny", "deliverAny"},
		"DeliveredDoesNotFollowPhase": {"publishProgress", "progressArrives", "tell", "launch", "resume", "deliverAny", "move"},
		"MissingCheckHeadSource":      {"observe", "clock", "clock", "tell", "launch", "resume", "deliverAny"},
		"MissingCheckReopenSource":    {"observe", "clock", "clock", "tell", "launch", "resume", "deliverAny"},
		"UnreceivedHeldForward":       {"publishProgress", "progressArrives", "tell", "launch", "resume", "deliverAny", "acceptForwards", "deliverAny"},
		"UnreceivedHistoricalForward": {"observe", "tell", "launch", "resume", "deliverAny", "acceptForwards", "deliverAny"},
	} {
		if fastDepth && !keep[name] {
			continue
		}
		files, err := filepath.Glob(filepath.Join(scratch, "r4_"+name+"Test_*.itf.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("R4 extra trace %s: %v %v", name, files, err)
		}
		script := stallScript{name: name}
		for _, call := range calls {
			script.steps = append(script.steps, stallScriptStep{action: call})
		}
		trace, err := scriptTrace(files[0], script)
		if err != nil {
			t.Fatal(err)
		}
		trace.Name = name
		traces = append(traces, trace)
	}
	if fastDepth {
		for _, trace := range traces {
			delete(keep, trace.Name)
		}
		if len(traces) != 20 || len(keep) != 0 {
			t.Fatalf("UNKNOWN: CI replay selected %d histories; missing %v", len(traces), keep)
		}
	}
	return traces
}

type r4Projection struct {
	Cause, Detail, Role, Phase string
	Delivered                  bool
	Sent                       int
}

func r4Abstract(c record.StallCause, detail string) string {
	if c == record.StallMergeState {
		return detail
	}
	return string(c)
}
func r4Detail(c, detail string) string {
	if c == "checks-failed" || c == "checks-missing" {
		return detail
	}
	return ""
}
func r4SHA(h int) string {
	if h == 0 {
		return conflictHead
	}
	return strings.Repeat("b", 40)
}
func r4Queued(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue=$1 and
		(kind=$2 or (kind=$3 and payload->'stall' is not null and payload->'stall' != 'null'::jsonb))`,
		stallKey, string(record.OutboxKindMergeQueueRemoval), string(record.OutboxKindRoleMessage)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func r4Expected(t *testing.T, s modelreplay.State) (modelreplay.Record, modelreplay.Record, []r4Projection) {
	t.Helper()
	dec := &itf{}
	var state, x modelreplay.Value
	for k, v := range s.Vars {
		if k == "d" || strings.HasSuffix(k, "::d") {
			state = v
		}
		if k == "rec" || strings.HasSuffix(k, "::rec") {
			x = v
		}
	}
	if state == nil || x == nil {
		t.Fatalf("UNKNOWN: R4 model state lacks rec/d: %v", s.Vars)
	}
	var entries []r4Projection
	for _, v := range dec.elems(dec.field(state, "entries")) {
		c := dec.str(dec.field(v, "cause"))
		if c == "closed-unmerged" || c == "acquisition-unavailable" {
			continue
		}
		entries = append(entries, r4Projection{c, r4Detail(c, dec.str(dec.field(v, "detail"))), dec.str(dec.field(v, "role")), dec.str(dec.field(v, "phase")), dec.bool(dec.field(v, "delivered")), dec.int(dec.field(v, "sent"))})
	}
	if dec.err != nil {
		t.Fatal(dec.err)
	}
	sort.Slice(entries, func(i, j int) bool { return fmt.Sprint(entries[i]) < fmt.Sprint(entries[j]) })
	return state.(modelreplay.Record), x.(modelreplay.Record), entries
}

func stallR4Engine(t *testing.T) {
	for _, trace := range r4Traces(t) {
		t.Run(trace.Name, func(t *testing.T) {
			var pool *pgxpool.Pool
			var engine *Engine
			var cause string
			var age time.Duration
			var now time.Duration
			var previous modelreplay.Record
			var runID int64 = 73
			modelreplay.Replay(t, trace, func(s modelreplay.State) error {
				data, x, want := r4Expected(t, s)
				dec := &itf{}
				cause = dec.str(data["cause"])
				defer func() { previous = data }()
				p := phase.Phase(dec.str(x["phase"]))
				if s.Action == "init" {
					initial := p
					if p == phase.AwaitingChildren {
						initial = phase.Implementing
					}
					if cause == "acquisition-unavailable" {
						pool = migratedPool(t)
						standsIn(t, pool, initial, PhaseStatus(initial))
					} else {
						pool = seedConflictIssue(t, initial, PhaseStatus(initial), record.PullRequest{})
					}
					if p == phase.AwaitingChildren {
						seedRecord(t, pool, func(tx pgx.Tx) error {
							records := record.NewStore()
							issue, err := records.Issue(t.Context(), tx, stallKey)
							if err != nil {
								return err
							}
							waited := firstConflictRead
							issue.Phase = p
							issue.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "R4 parent return", Reason: "model child wait", Since: waited}
							issue.ChildrenWaitedAt = &waited
							return records.PutIssue(t.Context(), tx, *issue)
						})
					}
					if cause == "behind" || cause == "draft" || cause == "review-requested" {
						seedPhase(t, pool, record.PhaseRow{Issue: stallKey, Role: claim.RoleReviewer, Claim: "reviewer-claim", Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
					}
					if dec.bool(x["held"]) {
						holdFrom(t, pool, stallKey, p)
					}
					engine = readsAfter(0)
					if cause == "checks-missing" {
						r4ArmCheckStart(t, pool, engine, dec.str(data["origin"]))
					}
				}
				if s.Action == "clock" {
					age = []time.Duration{0, 90 * time.Second, 883 * time.Second, 1800 * time.Second}[dec.int(data["region"])]
				}
				now = age + time.Duration(dec.int(data["episode"]))*time.Hour + time.Duration(s.Index)*time.Millisecond
				engine = readsAfter(now)
				switch s.Action {
				case "tell":
					switch cause {
					case "checks-failed":
						applyRefusingNothing(t, pool, engine, progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", runID, "completed", "failure", now), checkRun("sibling", 74, "in_progress", "", now)}))
					case "checks-missing":
						read := r4CheckStartAt(t, pool, firstConflictRead)
						applyRefusingNothing(t, pool, engine, intake.CheckStartRead{Issue: stallKey, Number: read.Number, Head: read.Head, Since: read.Since, Required: []string{"unit"}, Missing: []intake.MissingCheck{{Context: "unit"}}})
					case "mergeable-null":
						applyRefusingNothing(t, pool, readsAfter(0), nullRead(0))
						r4BoundAt(t, pool, firstConflictRead.Add(1800*time.Second))
						if dec.int(data["readCount"]) >= 2 {
							applyRefusingNothing(t, pool, engine, nullRead(now))
						} else {
							applyRefusingNothing(t, pool, engine, intake.MergeStateBound{Issue: stallKey, Number: 42, Head: conflictHead})
						}
					case "merge-state-unread":
						applyRefusingNothing(t, pool, readsAfter(0), intake.PullRequestMergeStateUnread{Repo: stallRepo, Number: 42, HeadSHA: conflictHead, Error: "unavailable"})
						r4BoundAt(t, pool, firstConflictRead.Add(1800*time.Second))
						applyRefusingNothing(t, pool, engine, intake.MergeStateBound{Issue: stallKey, Number: 42, Head: conflictHead})
					case "merge-evidence-incomplete":
						applyRefusingNothing(t, pool, readsAfter(0), mergeRead(0, record.MergeabilityMergeable, record.MergeStateBlocked, nil, record.HeadChecksConcluded))
						r4BoundAt(t, pool, firstConflictRead.Add(1800*time.Second))
						applyRefusingNothing(t, pool, engine, intake.MergeStateBound{Issue: stallKey, Number: 42, Head: conflictHead})
					case "behind":
						applyRefusingNothing(t, pool, engine, mergeRead(now, record.MergeabilityMergeable, record.MergeStateBehind, none, record.HeadChecksConcluded))
					case "draft":
						applyRefusingNothing(t, pool, engine, mergeRead(now, record.MergeabilityMergeable, record.MergeStateDraft, none, record.HeadChecksConcluded))
					case "review-requested":
						applyRefusingNothing(t, pool, engine, mergeRead(now, record.MergeabilityMergeable, record.MergeStateBlocked, two, record.HeadChecksConcluded))
					case "dequeued":
						applyRefusingNothing(t, pool, engine, intake.MergeQueueReadDone{Issue: stallKey, Number: 42, Head: conflictHead})
					case "closed-unmerged":
						applyRefusingNothing(t, pool, engine, intake.PullRequestClosed{Repo: stallRepo, Number: 42, HeadSHA: conflictHead, UpdatedAt: firstConflictRead.Add(now)})
					case "acquisition-unavailable":
						applyRefusingNothing(t, pool, engine, intake.PullRequestReadUnavailable{Issue: stallKey, Since: firstConflictRead, Error: "unavailable"})
					}
				case "siblingFailure":
					applyRefusingNothing(t, pool, engine, progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", runID, "completed", "failure", 0), checkRun("lint", 80, "completed", "failure", now)}))
				case "repairUnit", "repair":
					if cause == "checks-failed" {
						applyRefusingNothing(t, pool, engine, progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", runID, "in_progress", "", now)}))
					}
				case "newUnitRun":
					runID = 75
				case "oldApproval":
					seedPhase(t, pool, record.PhaseRow{Issue: stallKey, Role: claim.RoleReviewer, Claim: "reviewer-claim", Decision: &record.ReviewDecision{State: "approved", Head: r4SHA(1)}})
					applyRefusingNothing(t, pool, engine, mergeRead(now, record.MergeabilityMergeable, record.MergeStateBehind, none, record.HeadChecksConcluded))
				case "newHead":
					applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: stallRepo, Number: 42, Branch: "legion/" + stallKey, HeadSHA: r4SHA(1), UpdatedAt: firstConflictRead.Add(now)})
				case "newGeneration":
					applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
						issue, err := engine.store.Issue(ctx, tx, stallKey)
						if err != nil {
							return err
						}
						issue.Generation++
						return engine.store.PutIssue(ctx, tx, *issue)
					})
				case "endRetired":
					if cause == "dequeued" && !dec.bool(previous["fallback"]) {
						var id int64
						if err := pool.QueryRow(t.Context(), `select id from outbox where issue=$1 and kind=$2`, stallKey, string(record.OutboxKindMergeQueueRemoval)).Scan(&id); err != nil {
							return err
						}
						applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
							if _, err := engine.Apply(ctx, tx, intake.MergeQueueRemovalUndelivered{Issue: stallKey, Number: 42, Head: conflictHead, Row: id, Body: "removed from queue"}); err != nil {
								return err
							}
							_, err := tx.Exec(ctx, `delete from outbox where id=$1`, id)
							return err
						})
					} else if cause != "closed-unmerged" && cause != "acquisition-unavailable" {
						rows := stallRows(t, pool)
						if len(rows) != 1 {
							return fmt.Errorf("terminal-row trace expects one row, got %d", len(rows))
						}
						row := rows[0]
						applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
							if err := StallNoticeEnded(ctx, engine.store, tx, stallKey, *row.Stall, claim.Token(row.Role), false, 0, 0, firstConflictRead.Add(now)); err != nil {
								return err
							}
							_, err := tx.Exec(ctx, `delete from outbox where kind=$1 and payload->'stall'=$2::jsonb`, string(record.OutboxKindRoleMessage), row.Stall)
							return err
						})
					}
				case "move":
					// This action is the phase-entry callback; the conflict replay checks worker handoffs themselves.
					seedRecord(t, pool, func(tx pgx.Tx) error {
						issue, err := engine.store.Issue(t.Context(), tx, stallKey)
						if err != nil {
							return err
						}
						issue.Phase, issue.Hold, issue.Status, issue.ChildrenWait = p, nil, PhaseStatus(p), nil
						return engine.store.PutIssue(t.Context(), tx, *issue)
					})
					applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
						issue, err := engine.store.Issue(ctx, tx, stallKey)
						if err != nil {
							return err
						}
						return engine.stallsOnEntry(ctx, tx, *issue)
					})
				case "launch":
					role := claim.RoleArchitect
					if cause == "closed-unmerged" || cause == "acquisition-unavailable" {
						role = claim.RoleArchitect
					} else {
						role = RoleFor(p)
					}
					if role == "" {
						role = claim.RoleArchitect
					}
					launch := uint64(dec.int(dec.at(x["launches"], string(role))))
					applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: stallKey, Role: role, Launch: launch})
				case "deliverAny":
					if !dec.bool(data["accepting"]) {
						if !reflect.DeepEqual(previous["rows"], data["rows"]) || !reflect.DeepEqual(previous["receipts"], data["receipts"]) {
							return fmt.Errorf("unconfirmed model forward consumed its row or credited a receipt")
						}
						break // The daemon replay exercises the publisher's refusal/timeout here.
					}
					if cause == "dequeued" && !dec.bool(data["fallback"]) {
						command, err := pool.Exec(t.Context(), `delete from outbox where issue=$1 and kind=$2`, stallKey, string(record.OutboxKindMergeQueueRemoval))
						if err != nil {
							return err
						}
						if command.RowsAffected() != 1 {
							return fmt.Errorf("model consumed one original removal, daemon has %d", command.RowsAffected())
						}
					} else if cause != "closed-unmerged" && cause != "acquisition-unavailable" {
						var target modelreplay.Record
						for _, before := range dec.elems(previous["rows"]) {
							remains := false
							for _, after := range dec.elems(data["rows"]) {
								if reflect.DeepEqual(before, after) {
									remains = true
								}
							}
							if !remains {
								if target != nil {
									return fmt.Errorf("model removed multiple rows in one delivery")
								}
								target = before.(modelreplay.Record)
							}
						}
						if target == nil {
							return fmt.Errorf("model delivery removed no row")
						}
						matched := false
						for _, row := range stallRows(t, pool) {
							c := r4Abstract(row.Stall.Cause, row.Stall.Detail)
							if c != dec.str(target["cause"]) || r4Detail(c, row.Stall.Detail) != r4Detail(c, dec.str(target["detail"])) ||
								string(row.Stall.Phase) != dec.str(target["phase"]) || row.Role != treeRoleToken(t, stallKey, claim.Role(dec.str(target["role"]))) {
								continue
							}
							if matched {
								return fmt.Errorf("multiple concrete rows for model row %+v", target)
							}
							matched = true
							if stallStillOwed(t, pool, engine, row) {
								role := dec.str(target["role"])
								launch := uint64(dec.int(dec.at(x["launches"], role)))
								stallRowDelivered(t, pool, engine, row, launch)
							} else {
								applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
									_, err := tx.Exec(ctx, `delete from outbox where kind=$1 and payload->'stall'=$2::jsonb`, string(record.OutboxKindRoleMessage), row.Stall)
									return err
								})
							}
						}
						if !matched {
							return fmt.Errorf("model delivered missing concrete row %+v", target)
						}
					} else {
						_, err := pool.Exec(t.Context(), `delete from outbox where kind=$1 and payload->>'kind'=$2`, string(record.OutboxKindNotice), map[string]string{"closed-unmerged": "pr-closed-unmerged", "acquisition-unavailable": "pull-request-read-unavailable"}[cause])
						if err != nil {
							return err
						}
					}
				}
				var got []r4Projection
				if cause != "acquisition-unavailable" {
					pr := recordedPR(t, pool, stallKey)
					var generation uint64
					if err := pool.QueryRow(t.Context(), `select generation from issues where key=$1`, stallKey).Scan(&generation); err != nil {
						return err
					}
					for _, n := range pr.StallNotices {
						if n.Generation != generation || n.Head != pr.HeadSHA {
							continue
						}
						role := ""
						for _, r := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
							if string(n.Owner) == treeRoleToken(t, stallKey, r) {
								role = string(r)
							}
						}
						c := r4Abstract(n.Cause, n.Detail)
						got = append(got, r4Projection{c, r4Detail(c, n.Detail), role, string(n.Phase), n.Delivered, int(n.SentLaunch)})
					}
				}
				sort.Slice(got, func(i, j int) bool { return fmt.Sprint(got[i]) < fmt.Sprint(got[j]) })
				if !reflect.DeepEqual(orEmpty(want), orEmpty(got)) {
					return fmt.Errorf("R4 %s: model entries %+v, daemon %+v", s.Action, want, got)
				}
				if cause != "closed-unmerged" && cause != "acquisition-unavailable" && r4Queued(t, pool) != len(dec.elems(data["rows"])) {
					return fmt.Errorf("queued R4 rows: model %d, daemon %d", len(dec.elems(data["rows"])), r4Queued(t, pool))
				}
				// Historical Notices are checked separately from the current-action entries and never counted as receipts.
				if cause == "closed-unmerged" || cause == "acquisition-unavailable" {
					var n int
					kind := map[string]string{"closed-unmerged": "pr-closed-unmerged", "acquisition-unavailable": "pull-request-read-unavailable"}[cause]
					if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind=$1 and payload->>'kind'=$2`, string(record.OutboxKindNotice), kind).Scan(&n); err != nil {
						return err
					}
					count := len(dec.elems(data["entries"]))
					if n != count {
						return fmt.Errorf("historical %s: model queued %d, daemon %d", cause, count, n)
					}
				}
				return dec.err
			})
		})
	}
}

// Check the production producer's durable deadline, not a hand-copied scheduler input.
func r4BoundAt(t *testing.T, pool *pgxpool.Pool, want time.Time) {
	t.Helper()
	var got time.Time
	if err := pool.QueryRow(t.Context(), `select next_at from outbox where issue=$1 and kind=$2 and payload->>'what'=$3 order by next_at limit 1`,
		stallKey, string(record.OutboxKindStallRead), string(record.StallReadMergeBound)).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatalf("model merge-bound deadline %s, producer queued %s", want, got)
	}
}

func r4ArmCheckStart(t *testing.T, pool *pgxpool.Pool, engine *Engine, origin string) {
	t.Helper()
	if origin == "head" || origin == "reopen" {
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := engine.store.PullRequest(ctx, tx, stallKey)
			if err != nil {
				return err
			}
			if origin == "head" {
				pr.HeadSHA = "before-r4-head"
			} else {
				pr.State = record.PullRequestClosed
			}
			return engine.store.PutPullRequest(ctx, tx, *pr)
		})
		if origin == "head" {
			applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: stallRepo, Number: 42, Branch: "legion/" + stallKey, Base: "main", HeadSHA: conflictHead, Before: "before-r4-head", UpdatedAt: firstConflictRead})
		} else {
			applyRefusingNothing(t, pool, engine, intake.PullRequestOpened{Repo: stallRepo, Number: 42, Branch: "legion/" + stallKey, Base: "main", HeadSHA: conflictHead, Reopened: true, UpdatedAt: firstConflictRead})
		}
	} else {
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.ArmCheckStarts(ctx, tx)
			return err
		})
	}
	r4CheckStartAt(t, pool, firstConflictRead)
}

func r4CheckStartAt(t *testing.T, pool *pgxpool.Pool, seen time.Time) record.StallRead {
	t.Helper()
	var current []queuedStallRead
	for _, queued := range stallReads(t, pool) {
		if queued.read.What == record.StallReadCheckStart && queued.read.Head == conflictHead {
			current = append(current, queued)
		}
	}
	if len(current) != 1 {
		t.Fatalf("R4 check-start source queued %d current reads, want one", len(current))
	}
	queued := current[0]
	pr := recordedPR(t, pool, stallKey)
	if queued.read.Number != 42 || !queued.read.Since.Equal(seen) || !queued.due.Equal(seen.Add(883*time.Second)) ||
		pr.CheckStart.Head != queued.read.Head || !pr.CheckStart.Since.Equal(queued.read.Since) {
		t.Fatalf("R4 check-start source read=%+v due=%s record=%+v; want head at %s and deadline 883s later", queued.read, queued.due, pr.CheckStart, seen)
	}
	return queued.read
}

// Refusal catalogue: each new daemon action names a rollback fence or an explicit non-engine boundary.
func TestStallR4ProbeCatalogue(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../../tests/models/stall-notice-stalls/stall_notice_stalls.qnt")
	if err != nil {
		t.Fatal(err)
	}
	catalogue := map[string]string{
		"initWith": "fixture", "init": "fixture", "tell": "current head/open life/standing role via StallNoticeAt; producer facts above",
		"publishProgress": "Envoy producer, not engine", "progressArrives": "transport to intake; applied at tell", "observe": "external read result; applied at tell",
		"clock": "scheduler age region; exact boundaries in reads replay", "secondNull": "read result; applied at tell", "queueRead": "scheduler five-attempt path",
		"restart": "persistent records compare unchanged", "launch": "ClaimReady replay", "retire": "supervisor environment", "resume": "project-pause environment",
		"move": "stallsOnEntry and stale-owner fence", "hold": "standing phase unchanged", "deliver": "StallNoticeAt and StallNoticeEnded",
		"deliverAny": "wrapper", "repair": "producer reliable repair; stale row fence", "recur": "new source episode", "newHead": "head fence", "step": "wrapper", "frame": "inactive protocol frame",
		"ready":         "ClaimReady same-launch deduplication",
		"partialRead":   "a partial read cannot prove required-check absence",
		"wholeRead":     "an authoritative snapshot repairs incomplete evidence",
		"oldApproval":   "current-head approval fence",
		"newGeneration": "issue-generation fence",
		"queueMerged":   "authoritative merge ends the removal", "queueUnmerged": "a successful unmerged answer ends the recheck",
		"siblingFailure": "independent required-context failure", "repairUnit": "repair only the named context",
		"newUnitRun": "a repaired context fails in a new episode", "readObservesClose": "deadline reader applies the observed lifecycle",
		"endRetired": "terminal original removal converts to held debt; historical row waits; held debt survives ordinary row",
		"liveInit":   "stable-suffix fixture for every cause and phase", "liveStep": "stable-suffix scheduler",
		"returnParent": "ReturnFromChildren owed phase-entry callback",
		"initIn":       "parameterized fixture", "scenarioInit": "disjoint scenario fixture",
		"ciInit": "CI scenario union", "deepInit": "deep scenario union", "ciStep": "scenario-budget wrapper",
		"acceptForwards": "transport eventually confirms forwards; publisher failures are exercised in the daemon delivery replay",
		"appMismatch":    "App-scoped read is unresolved; actual successors are checked by the daemon read replay",
		"appRecheck":     "same App/run basis retains a distinct successor read",
		"matchingApp":    "authoritative matching-App read settles the pending context",
	}
	check := func(source string) error {
		seen := map[string]bool{}
		for _, m := range stallActionDeclaration.FindAllStringSubmatch(source, -1) {
			if catalogue[m[1]] == "" {
				return fmt.Errorf("uncatalogued %s", m[1])
			}
			seen[m[1]] = true
		}
		if len(seen) == 0 {
			return fmt.Errorf("UNKNOWN: no actions")
		}
		for name := range catalogue {
			if !seen[name] {
				return fmt.Errorf("missing action %s", name)
			}
		}
		return nil
	}
	if err := check(string(data) + "\naction uncataloguedDaemonDecision = true\n"); err == nil {
		t.Fatal("new-action control passed")
	}
	if err := check(""); err == nil {
		t.Fatal("empty-source control passed")
	}
	if err := check(string(data)); err != nil {
		t.Fatal(err)
	}
}
