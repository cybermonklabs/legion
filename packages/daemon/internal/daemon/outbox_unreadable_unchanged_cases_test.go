package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// unchangedCases is a case of each statement that changes stored outbox rows.
func unchangedCases() []unchangedCase {
	allCauses := superviseStartCauses
	statusCauses := map[unreadableCause]causeEdit{
		causeCrit:        critEdit,
		causeEnum:        setKey("kind", `"probe-unknown-word"`),
		causeType:        setKey("status", `5`),
		causeRequired:    {drop: []string{"status"}},
		causeCombination: {set: map[string]string{"kind": `"reassert"`, "reason": `"moved"`}},
		causeUndecodable: setKey("closeGeneration", `1.5`),
		causeAlias:       aliasKey("status"),
	}
	mergeForwardCauses := map[unreadableCause]causeEdit{
		causeCrit:        critEdit,
		causeEnum:        setKey("why", `"probe-unknown-word"`),
		causeType:        setKey("head", `5`),
		causeRequired:    {drop: []string{"head"}},
		causeGrammar:     setKey("role", `"Not A Role"`),
		causeCombination: setKey("step", `"hold"`),
		causeUndecodable: setKey("pullRequest", `1.5`),
		causeAlias:       aliasKey("head"),
	}
	stateCauses := map[unreadableCause]causeEdit{
		causeCrit:        critEdit,
		causeEnum:        setKey("changes", `[{"field":"probe-unknown-word","old":null,"new":"planning"}]`),
		causeType:        setKey("run", `5`),
		causeRequired:    {drop: []string{"run"}},
		causeGrammar:     setKey("issue", `"probe unknown word"`),
		causeCombination: setKey("changes", `[{"field":"phase","role":"implementer","old":null,"new":"planning"}]`),
		causeAlias:       aliasKey("run"),
	}
	taskBranchCauses := map[unreadableCause]causeEdit{
		causeCrit:        critEdit,
		causeType:        setKey("heads", `5`),
		causeRequired:    {drop: []string{"task"}},
		causeGrammar:     setKey("heads", `{"legion/LEGION-1.a":"probe unknown word"}`),
		causeUndecodable: setKey("attempt", `1.5`),
		causeAlias:       aliasKey("task"),
	}
	noEnumNoCombination := map[unreadableCause]string{
		causeEnum:        "a task branch holds no enumerated value",
		causeCombination: "a task branch's values are checked one at a time",
	}
	return []unchangedCase{
		projectReleaseDropCase("dropTakenReleaseRows", "a marked release finishes only readable checks", "OTHER-208", true),
		projectReleaseDropCase("dropProjectCloseChecks", "a project release finishes only readable unmarked checks", "LEGION-208", false),
		{
			owner: "internal/record/store_outbox_queue.go:enqueueGatewayClass", name: "a trigger coalesces only into a readable row",
			kind: record.OutboxKindGatewayClass, issue: issuePerRow("LEGION-"),
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.GatewayClass{Issue: issue, SandboxUID: "uid-1"}
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:        critEdit,
				causeType:        setKey("issue", `5`),
				causeGrammar:     setKey("sandboxUid", `" uid-1"`),
				causeCombination: setKey("controller", `true`),
				causeAlias:       aliasKey("issue"),
			},
			cannot: map[unreadableCause]string{
				causeEnum:        "a gateway class names no enumerated value",
				causeRequired:    "its three target alternatives have no individually required key",
				causeUndecodable: "its string and boolean fields decode any value of their JSON type",
			},
			due: time.Minute, leased: true,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				if row.kind != string(record.OutboxKindGatewayClass) {
					return nil // the partial index does not include a row of another kind
				}
				trigger := row.outboxRow()
				trigger.NextAt = env.now
				id, err := env.records.EnqueueID(env.ctx, tx, trigger)
				if err == nil && id != row.id {
					return fmt.Errorf("the trigger returned row %d, want its conflict row %d", id, row.id)
				}
				return err
			}),
			changed: func(t *testing.T, env *unchangedEnv, row unchangedRow, before, after outboxState) {
				nextAtMovedToNow(t, env, row, before, after)
				if after.leaseToken != before.leaseToken+"+queued-again" {
					t.Errorf("coalesced row lease = %q, want the running lease marked queued again", after.leaseToken)
				}
			},
		},
		{
			owner: "internal/record/intake_failures.go:countIntakeGiveUp", name: "a give-up joins the readable notice",
			kind: record.OutboxKindControllerNotice, issue: oneIssue("LEGION"),
			payload: func(*unchangedEnv, string) record.OutboxPayload {
				return record.ControllerNotice{Kind: record.IntakeGaveUpNotice, Count: 1, GiveUps: []record.NoticeGiveUp{{ID: 1, Consumer: "consumer", Subject: "subject"}}}
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:        critEdit,
				causeEnum:        setKey("decision", `"probe-unknown-word"`),
				causeType:        setKey("reason", `5`),
				causeRequired:    {drop: []string{"count"}},
				causeCombination: setKey("root", `"LEGION-1"`),
				causeUndecodable: setKey("count", `1.5`),
				causeAlias:       aliasKey("count"),
			},
			cannot: map[unreadableCause]string{causeGrammar: "an intake-gave-up notice holds no word of a grammar"},
			due:    time.Minute,
			setup: func(t *testing.T, env *unchangedEnv) {
				token, err := claim.ProjectToken("LEGION")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := env.st.Pool().Exec(env.ctx, `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
					values ($1, $2, 1, 'ses-controller', $3, now())`, token, []byte("capability"), []byte("secret")); err != nil {
					t.Fatal(err)
				}
			},
			run: once(func(t *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				_, recorded, err := env.records.RecordUndecodable(env.ctx, tx, record.IntakeMessage{Project: "LEGION", Consumer: "legion-go-LEGION-dispatch",
					Subject: "notifications.dispatch.issue.LEGION-7.issue.updated", StreamSeq: 41, StoredAt: env.now, Payload: []byte(`{`)},
					1, "the payload is not JSON", env.now)
				if err == nil && !recorded {
					err = errors.New("the give-up was recorded already")
				}
				return err
			}),
			changed: keyBecomes("count", "2"),
		},
		{
			owner: "internal/record/merge_reads.go:TakeOverMergeRead", name: "a later request takes the readable read over",
			kind: record.OutboxKindMergeRead, issue: issuePerRow("LEGION-"), payload: mergeReadPayload, causes: mergeReadCauses,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				return env.records.TakeOverMergeRead(env.ctx, tx, row.issue, claim.RoleArchitect, "the later request", "")
			}),
			changed: keyBecomes("request", `"the later request"`),
		},
		{
			owner: "internal/record/merge_reads.go:RefreshMergeRead", name: "a refresh asks the readable read again",
			kind: record.OutboxKindMergeRead, issue: issuePerRow("LEGION-"), payload: mergeReadPayload, causes: mergeReadCauses, due: time.Hour,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				refreshed, err := env.records.RefreshMergeRead(env.ctx, tx, row.issue, env.now)
				if err == nil && refreshed != readable {
					err = fmt.Errorf("the refresh of %s answered %t", row.name(), refreshed)
				}
				return err
			}),
			changed: nextAtMovedToNow,
		},
		{
			owner: "internal/record/merge_reads.go:CancelMergeRead", name: "a cancel deletes the readable read",
			kind: record.OutboxKindMergeRead, issue: issuePerRow("LEGION-"), payload: mergeReadPayload, causes: mergeReadCauses,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				return env.records.CancelMergeRead(env.ctx, tx, row.issue)
			}),
			changed: rowGone,
		},
		{
			owner: "internal/record/merge_reads.go:MarkMergeUnreadTold", name: "the controller is told of the readable read",
			kind: record.OutboxKindMergeRead, issue: issuePerRow("LEGION-"), payload: mergeReadPayload, causes: mergeReadCauses,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				return env.records.MarkMergeUnreadTold(env.ctx, tx, row.id, env.now)
			}),
			changed: func(t *testing.T, env *unchangedEnv, readable unchangedRow, _, after outboxState) {
				if !after.present || env.payloadKey(t, readable.id, "toldAt") == "" {
					t.Errorf("%s is %s, want it to say when the controller was told", readable.name(), after)
				}
			},
		},
		{
			owner: "internal/record/rename.go:RenameIssueRepository", name: "a rename writes the readable row's repository",
			kind: record.OutboxKindMergeForward, issue: oneIssue("LEGION-1"),
			payload: func(*unchangedEnv, string) record.OutboxPayload {
				return record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "c0de", Base: "main",
					Phase: phase.Implementing, PullRequest: 42, Why: record.ConflictCheckNotGreen, Repo: "acme/old"}
			},
			causes: mergeForwardCauses,
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				_, err := record.RenameIssueRepository(env.ctx, tx, "LEGION-1", "acme/old", "acme/new")
				return err
			}),
			changed: keyBecomes("repo", `"acme/new"`),
		},
		{
			owner: "internal/record/run_retro.go:DropRetroQueued", name: "a stopped retro drops the readable start",
			kind: record.OutboxKindSupervise, issue: oneIssue("LEGION-1"),
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleReviewer, Generation: 1, Task: "Rate the run.", RetroRun: 3}
			},
			causes: allCauses,
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				return env.records.DropRetroQueued(env.ctx, tx, "LEGION-1", 3)
			}),
			changed: rowGone,
		},
		{
			owner: "internal/record/slot_binding.go:clearSlotBindings", name: "a cleared binding unmarks the readable start",
			kind: record.OutboxKindSupervise, issue: oneIssue("LEGION-1"),
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging, Task: "Merge.", NeedsSlot: true}
			},
			causes: allCauses,
			setup: func(t *testing.T, env *unchangedEnv) {
				env.inTx(t, func(tx pgx.Tx) error {
					if _, err := tx.Exec(env.ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-1', 'LEGION-1', 'LEGION', 'issue', 'merging', 1, 'in_progress', 'A', 1)`); err != nil {
						return err
					}
					return env.records.BindSlot(env.ctx, tx, "LEGION-1", record.SlotBinding{Tree: "LEGION-1", Generation: 1, Task: "task",
						PullRequest: 42, ReviewEntry: 1, Head: "c0de", ApprovedAt: env.now})
				})
			},
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				return env.records.ClearSlotBinding(env.ctx, tx, "LEGION-1")
			}),
			changed: keyBecomes("needsSlot", ""),
		},
		{
			owner: "internal/record/store_outbox_leases.go:ClaimRow", name: "a lane claims the readable row",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses, due: -time.Minute,
			run: eachRow(func(t *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				started := time.Now()
				_, claimed, err := env.records.ClaimRow(env.ctx, tx, row.id, env.now, 30*time.Second)
				t.Logf("ClaimRow of %s took %s", row.name(), time.Since(started))
				if err == nil && claimed != readable {
					err = fmt.Errorf("the claim of %s answered %t", row.name(), claimed)
				}
				return err
			}),
			changed: func(t *testing.T, _ *unchangedEnv, readable unchangedRow, _, after outboxState) {
				if !after.present || after.leaseToken == "" || after.leaseUntil == nil {
					t.Errorf("%s is %s, want it leased", readable.name(), after)
				}
			},
		},
		{
			owner: "internal/record/store_outbox_readers.go:MarkPauseHeldRows", name: "a resume marks the readable row held",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses, due: -time.Minute,
			setup: pauseLEGION,
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				_, err := env.records.MarkPauseHeldRows(env.ctx, tx, "LEGION", env.pause, env.now)
				return err
			}),
			changed: func(t *testing.T, env *unchangedEnv, readable unchangedRow, _, after outboxState) {
				if !after.present || after.heldByPause == nil || *after.heldByPause != env.pause {
					t.Errorf("%s is %s, want it held by pause %d", readable.name(), after, env.pause)
				}
			},
		},
		{
			owner: "internal/record/store_outbox_catchups.go:DropCatchUps", name: "a newer catch-up drops the readable one",
			kind: record.OutboxKindNotice, issue: oneIssue("LEGION-1"), payload: catchUpNotice, causes: noticeCauses, cannot: catchUpCannot,
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				_, err := env.records.DropCatchUps(env.ctx, tx, "LEGION-1")
				return err
			}),
			changed: rowGone,
		},
		{
			owner: "internal/record/store_outbox_catchups.go:ReleaseHeldCatchUp", name: "the wake pacing lets the readable catch-up out",
			kind: record.OutboxKindNotice, issue: oneIssue("LEGION-1"), payload: catchUpNotice, causes: noticeCauses, cannot: catchUpCannot,
			plant: func(t *testing.T, env *unchangedEnv, rows []unchangedRow) []unchangedRow {
				for i := range rows {
					if err := env.st.Pool().QueryRow(env.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ($1, $2, $3, 0, $4, '') returning id`, rows[i].kind, rows[i].issue, string(rows[i].payload), record.CatchUpHeldAt).Scan(&rows[i].id); err != nil {
						t.Fatal(err)
					}
				}
				return rows
			},
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				released, err := record.ReleaseHeldCatchUp(env.ctx, tx, row.id, record.CatchUpLetOut{At: env.now, Turns: 2})
				if err == nil && released != readable {
					err = fmt.Errorf("the let-out of %s answered %t", row.name(), released)
				}
				return err
			}),
			changed: nextAtMovedToNow,
		},
		{
			owner: "internal/record/store_outbox_leases.go:RenewOutboxLease", name: "a lane renews the readable row's lease",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses, leased: true,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				renewed, finished, err := env.records.RenewOutboxLease(env.ctx, tx, row.id, env.lease, env.now.Add(2*time.Hour))
				if err == nil && (renewed != readable || finished) {
					err = fmt.Errorf("the renewal of %s answered renewed %t, gone %t", row.name(), renewed, finished)
				}
				return err
			}),
			changed: func(t *testing.T, env *unchangedEnv, readable unchangedRow, _, after outboxState) {
				if want := env.now.Add(2 * time.Hour); !after.present || after.leaseUntil == nil || !after.leaseUntil.Equal(want) {
					t.Errorf("%s is %s, want its lease until %s", readable.name(), after, want)
				}
			},
		},
		{
			owner: "internal/record/store_outbox_leases.go:ExpediteOutbox", name: "a wake makes the readable row due",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses, due: time.Hour,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				moved, err := env.records.ExpediteOutbox(env.ctx, tx, row.outboxRow(), env.now)
				if err == nil && moved != readable {
					err = fmt.Errorf("the expedite of %s answered %t", row.name(), moved)
				}
				return err
			}),
			changed: nextAtMovedToNow,
		},
		finishCase("its run's finish deletes the readable row", false, rowGone),
		finishCase("its run's finish frees the readable row queued again", true,
			func(t *testing.T, _ *unchangedEnv, readable unchangedRow, _, after outboxState) {
				if !after.present || after.leaseToken != "" || after.leaseUntil != nil {
					t.Errorf("%s is %s, want it freed of its lease", readable.name(), after)
				}
			}),
		{
			owner: "internal/record/store_outbox_leases.go:FinishStateRows", name: "the head's finish takes the readable rows of its message",
			kind: record.OutboxKindStateChange, issue: oneIssue("LEGION"),
			payload: func(*unchangedEnv, string) record.OutboxPayload {
				return record.StateChange{Project: "LEGION", Run: "0b9f5c2e-4f1d-4c8a-9d57-2f3a6e8b1c40", Issue: "LEGION-1",
					Changes: []record.StateFieldChange{{Field: record.StateFieldPhase, Old: json.RawMessage(`null`), New: json.RawMessage(`"planning"`)}}}
			},
			causes: stateCauses, leased: true,
			cannot: map[unreadableCause]string{
				causeUndecodable: "a state change holds strings and raw JSON, and a value of the right JSON type of either decodes",
			},
			plant: plantStateRows,
			run: func(t *testing.T, env *unchangedEnv, readable unchangedRow, causes []unchangedRow) {
				seqs := map[int64]int64{}
				for _, row := range append(slices.Clone(causes), readable) {
					seqs[row.id] = stateSeqOf(t, env, row.id)
				}
				env.inTx(t, func(tx pgx.Tx) error { return env.records.FinishStateRows(env.ctx, tx, env.head, seqs[readable.id]) })
				for _, row := range causes {
					head := env.head
					head.ID, head.StateSeq = row.id, seqs[row.id]
					var err error
					env.inTx(t, func(tx pgx.Tx) error {
						err = env.records.FinishStateRows(env.ctx, tx, head, head.StateSeq)
						return nil
					})
					if !errors.Is(err, record.ErrOutboxLeaseLost) {
						t.Errorf("the finish of %s as its message's head = %v, want %v", row.name(), err, record.ErrOutboxLeaseLost)
					}
				}
			},
			changed: func(t *testing.T, env *unchangedEnv, readable unchangedRow, before, after outboxState) {
				rowGone(t, env, readable, before, after)
				if head := env.state(t, env.head.ID); head.present {
					t.Errorf("the head of the message is %s, want it finished", head)
				}
			},
		},
		{
			owner: "internal/record/store_outbox_leases.go:RetryOutbox", name: "a failed run retries the readable row",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses, leased: true,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				return env.records.RetryOutbox(env.ctx, tx, row.id, env.lease, env.now.Add(time.Minute), "the run failed", nil)
			}),
			changed: func(t *testing.T, _ *unchangedEnv, readable unchangedRow, _, after outboxState) {
				if !after.present || after.attempts != 1 || after.leaseToken != "" || after.lastError != "the run failed" {
					t.Errorf("%s is %s, want one attempt, its error and no lease", readable.name(), after)
				}
			},
		},
		{
			owner: "internal/record/store_outbox_leases.go:HoldOutbox", name: "a project release puts back only the readable row",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses, leased: true,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				held, err := env.records.HoldOutbox(env.ctx, tx, row.id, env.lease, env.now.Add(time.Minute), "the project released")
				if err != nil {
					return err
				}
				if held != readable {
					return fmt.Errorf("hold changed a row = %t, want %t", held, readable)
				}
				return nil
			}),
			changed: func(t *testing.T, env *unchangedEnv, readable unchangedRow, before, after outboxState) {
				if !after.present || after.attempts != before.attempts || after.leaseToken != "" || after.leaseUntil != nil ||
					!after.nextAt.Equal(env.now.Add(time.Minute)) || after.lastError != "the project released" {
					t.Errorf("%s is %s, want its attempts unchanged, due at the hold's time with its error and no lease", readable.name(), after)
				}
			},
		},
		{
			owner: "internal/record/store_outbox_queue.go:EnqueueGatedSteps", name: "a boot writes its gated steps over the readable row",
			kind: record.OutboxKindGatedStepsPublish, issue: projectPerRow,
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.GatedStepsPublish{Project: issue, Steps: []record.DesignStep{record.DesignStepCriteria}}
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:     critEdit,
				causeEnum:     setKey("steps", `["probe-unknown-word"]`),
				causeType:     setKey("project", `5`),
				causeRequired: {drop: []string{"project"}},
				causeAlias:    aliasKey("project"),
			},
			cannot: map[unreadableCause]string{
				causeGrammar:     "a gated-steps publish holds no word of a grammar",
				causeCombination: "a gated-steps publish's values are checked one at a time",
				causeUndecodable: "a gated-steps publish holds strings alone, and a string decodes",
			},
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				return env.records.EnqueueGatedSteps(env.ctx, tx, record.GatedStepsPublish{Project: row.issue,
					Steps: []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}}, env.now)
			}),
			changed: keyBecomes("steps", `["criteria", "spec"]`),
		},
		{
			owner: "internal/record/store_outbox_queue.go:EnqueueProjectController", name: "a registration makes the readable publication due",
			kind: record.OutboxKindProjectControllerPublish, issue: projectPerRow,
			payload: func(*unchangedEnv, string) record.OutboxPayload { return record.ProjectControllerPublish{} },
			causes: map[unreadableCause]causeEdit{
				causeCrit: critEdit,
				causeType: {whole: `[]`},
				// The publication has no fields of its own; the decoder also reads the top-level crit key.
				causeAlias: {set: map[string]string{"crit": `[]`}, aliasOf: "crit"},
			},
			cannot: map[unreadableCause]string{
				causeEnum:        "a controller publication holds no key",
				causeRequired:    "a controller publication holds no key",
				causeGrammar:     "a controller publication holds no key",
				causeCombination: "a controller publication holds no key",
				causeUndecodable: "a controller publication holds no key",
			},
			due: time.Hour,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				return env.records.EnqueueProjectController(env.ctx, tx, row.issue, env.now)
			}),
			changed: nextAtMovedToNow,
		},
		{
			owner: "internal/record/store_outbox_queue.go:EnqueueDesignGates", name: "a gate change writes its set over the readable row",
			kind: record.OutboxKindDesignGatesPublish, issue: issuePerRow("LEGION-"),
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.DesignGatesPublish{Issue: issue, Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: "artifact-1"}}}
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:        critEdit,
				causeEnum:        setKey("gates", `[{"step":"probe-unknown-word","artifactId":"artifact-1","holds":null}]`),
				causeType:        setKey("issue", `5`),
				causeRequired:    {drop: []string{"issue"}},
				causeCombination: setKey("gates", `[{"step":"spec","artifactId":"artifact-1","holds":null},{"step":"spec","artifactId":"artifact-2","holds":null}]`),
				causeAlias:       aliasKey("issue"),
			},
			cannot: map[unreadableCause]string{
				causeGrammar:     "a design-gates publish holds no word of a grammar",
				causeUndecodable: "a design-gates publish holds strings and a boolean, and a value of the right JSON type of either decodes",
			},
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				return env.records.EnqueueDesignGates(env.ctx, tx, record.DesignGatesPublish{Issue: row.issue,
					Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: "artifact-2"}}}, env.now)
			}),
			changed: keyBecomes("gates", `[{"step": "spec", "holds": null, "artifactId": "artifact-2"}]`),
		},
		{
			owner: "internal/record/store_outbox_queue.go:supersedeTaskBranchHeads", name: "a newer task branch row takes the readable row's heads off",
			kind: record.OutboxKindTaskBranch, issue: oneIssue("LEGION-1"),
			payload: func(*unchangedEnv, string) record.OutboxPayload {
				return record.TaskBranch{Generation: 2, Task: "b", Heads: map[string]string{"legion/LEGION-1.a": taskBranchHead}}
			},
			causes: withCauses(taskBranchCauses, nil, map[unreadableCause]string{causeRequired: ""}),
			cannot: map[unreadableCause]string{
				causeEnum:        noEnumNoCombination[causeEnum],
				causeCombination: noEnumNoCombination[causeCombination],
				causeRequired:    "task is the one key a task branch requires, and the statement selects by it",
			},
			run: once(func(t *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				row, err := record.NewOutboxRow("LEGION-1", record.TaskBranch{Generation: 2, Task: "b"}, env.now)
				if err != nil {
					return err
				}
				return env.records.Enqueue(env.ctx, tx, row)
			}),
			changed: keyBecomes("heads", ""),
		},
		{
			owner: "internal/record/store_outbox_queue.go:EnqueueStart", name: "a later start takes the readable owed start's place",
			kind: record.OutboxKindSupervise, issue: oneIssue("LEGION-1"),
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Task: "Implement."}
			},
			causes: allCauses, due: time.Hour,
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				row, err := record.NewOutboxRow("LEGION-1", record.SuperviseRequest{Op: "start", Tree: "LEGION-1", Role: claim.RoleImplementer,
					Generation: 1, Phase: phase.Implementing, Task: "Implement again."}, env.now)
				if err != nil {
					return err
				}
				_, err = env.records.EnqueueStart(env.ctx, tx, row)
				return err
			}),
			changed: func(t *testing.T, env *unchangedEnv, readable unchangedRow, before, after outboxState) {
				rowGone(t, env, readable, before, after)
				var task string
				if err := env.st.Pool().QueryRow(env.ctx, `select payload->>'task' from outbox where issue = 'LEGION-1' and kind = 'supervise'
					and next_at = $1 and id > $2`, before.nextAt, readable.id).Scan(&task); err != nil || task != "Implement again." {
					t.Errorf("the start written in the readable row's place = %q, %v; want the later task at its due time", task, err)
				}
			},
		},
		{
			owner: "internal/record/store_outbox_queue.go:DropStatusWrites", name: "a drop deletes the readable status write",
			kind: record.OutboxKindDispatchStatus, issue: oneIssue("LEGION-1"),
			payload: func(*unchangedEnv, string) record.OutboxPayload {
				return record.OrdinaryStatusWrite("testing", "in_progress", "")
			},
			causes: statusCauses,
			cannot: map[unreadableCause]string{causeGrammar: "a status write holds no word of a grammar"},
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				return env.records.DropStatusWrites(env.ctx, tx, "LEGION-1")
			}),
			changed: rowGone,
		},
		{
			owner: "internal/record/store_outbox_queue.go:DropSetBacksOver", name: "a drop deletes the readable set-back",
			kind: record.OutboxKindDispatchStatus, issue: oneIssue("LEGION-1"),
			payload: func(*unchangedEnv, string) record.OutboxPayload {
				return record.ReassertStatusWrite("testing", "in_progress", 7)
			},
			causes: withCauses(statusCauses, map[unreadableCause]causeEdit{
				causeCombination: setKey("reason", `"moved"`),
				causeUndecodable: setKey("observedSeq", `1.5`),
			}, map[unreadableCause]string{causeEnum: ""}),
			cannot: map[unreadableCause]string{
				causeEnum:    "kind is a status write's one enumerated key, and the statement selects set-backs by it",
				causeGrammar: "a status write holds no word of a grammar",
			},
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				return env.records.DropSetBacksOver(env.ctx, tx, "LEGION-1", "in_progress")
			}),
			changed: rowGone,
		},
		{
			owner: "internal/record/store_outbox_queue.go:DropEndedCorePoints", name: "an ended obligation drops its readable point",
			kind: record.OutboxKindCorePoint, issue: oneIssue("LEGION-1"),
			payload: func(env *unchangedEnv, _ string) record.OutboxPayload {
				return record.CorePoint{Core: "workflow", Project: "LEGION", ID: 2, Due: env.now.UnixMilli(), Obligation: endedObligation, Point: "work"}
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:        critEdit,
				causeEnum:        setKey("point", `"probe-unknown-word"`),
				causeType:        setKey("project", `5`),
				causeRequired:    {drop: []string{"point"}},
				causeCombination: setKey("due", `-1`),
				causeUndecodable: setKey("id", `1.5`),
				causeAlias:       aliasKey("point"),
			},
			cannot: map[unreadableCause]string{causeGrammar: "a core point holds no word of a grammar"},
			run: func(t *testing.T, env *unchangedEnv, readable unchangedRow, _ []unchangedRow) {
				if err := store.TransactScoped(env.ctx, env.st.Pool(), "drop ended points", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
					return env.records.DropEndedCorePoints(ctx, tx, "LEGION", readable.issue, "workflow", endedObligation)
				}); err != nil {
					t.Fatal(err)
				}
			},
			changed: rowGone,
		},
		{
			owner: "internal/record/store_outbox_queue.go:DropOutboxRow", name: "a drop deletes the readable row",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				dropped, err := env.records.DropOutboxRow(env.ctx, tx, row.outboxRow())
				if err == nil && dropped != readable {
					err = fmt.Errorf("the drop of %s answered %t", row.name(), dropped)
				}
				return err
			}),
			changed: rowGone,
		},
		{
			owner: "internal/record/store_outbox_queue.go:DropOutboxRows", name: "a drop deletes the readable row of its ids",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: allCauses,
			run: func(t *testing.T, env *unchangedEnv, readable unchangedRow, causes []unchangedRow) {
				ids := []int64{readable.id}
				for _, row := range causes {
					ids = append(ids, row.id)
				}
				env.inTx(t, func(tx pgx.Tx) error { return env.records.DropOutboxRows(env.ctx, tx, ids) })
			},
			changed: rowGone,
		},
		{
			owner: "internal/record/store_outbox_queue.go:DropUnfencedCheckWakes", name: "a drop deletes the readable unfenced wake",
			kind: record.OutboxKindCheckWake, issue: oneIssue("LEGION-1"),
			payload: func(*unchangedEnv, string) record.OutboxPayload {
				return record.CheckWakeDue{Look: 2, OpenedAt: unfencedWakeOpenedAt, Reason: "the tester's own wake"}
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:        critEdit,
				causeType:        setKey("reason", `5`),
				causeRequired:    {drop: []string{"reason"}},
				causeUndecodable: setKey("look", `1.5`),
				causeAlias:       aliasKey("reason"),
			},
			cannot: map[unreadableCause]string{
				causeEnum:        "a check wake holds no enumerated value",
				causeGrammar:     "a check wake holds no word of a grammar",
				causeCombination: "a check wake's values are checked one at a time",
			},
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				return env.records.DropUnfencedCheckWakes(env.ctx, tx, record.ProductionCheck{Issue: "LEGION-1", OpenedAt: unfencedWakeOpenedAt, Generation: 1})
			}),
			changed: rowGone,
		},
		{
			owner: "internal/record/store_outbox_queue.go:NameUndeliveredHookPrompt", name: "a prompt joins the readable message",
			kind: record.OutboxKindDispatchMessage, issue: oneIssue("LEGION-1"),
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.UndeliveredHookPrompts{Role: claim.RoleTester, Paragraphs: []string{"first"}}.Message(issue)
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:        critEdit,
				causeType:        setKey("body", `5`),
				causeRequired:    {drop: []string{"body"}},
				causeGrammar:     setKey("artifact", `{"name":"Not A Slug","content":"words"}`),
				causeCombination: setKey("hook_prompts", `{"role":"tester","paragraphs":[]}`),
				causeAlias:       aliasKey("hook_prompts"),
			},
			cannot: map[unreadableCause]string{
				causeEnum:        "a message holds no enumerated value",
				causeUndecodable: "a message holds strings alone, and a string decodes",
			},
			due: time.Hour,
			run: once(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx) error {
				_, opened, err := env.records.NameUndeliveredHookPrompt(env.ctx, tx, "LEGION-1", claim.RoleTester, "second", env.now, time.Hour)
				if err == nil && opened {
					err = errors.New("the prompt opened a message of its own beside the readable one")
				}
				return err
			}),
			changed: func(t *testing.T, env *unchangedEnv, readable unchangedRow, _, after outboxState) {
				if got := env.payloadKey(t, readable.id, "hook_prompts"); !after.present || got != `{"role": "tester", "paragraphs": ["first", "second"]}` {
					t.Errorf("%s holds the prompts %s, want the second named after the first", readable.name(), got)
				}
			},
		},
		{
			owner: "internal/store/merge_read_slot.go:CheckpointMergeRead", name: "a turn saves the readable read's progress",
			kind: record.OutboxKindMergeRead, issue: issuePerRow("LEGION-"), payload: mergeReadPayload, causes: mergeReadCauses, leased: true,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				saved, err := store.CheckpointMergeRead(env.ctx, tx, row.id, env.lease, json.RawMessage(`{"stage":"links"}`))
				if err == nil && saved != readable {
					err = fmt.Errorf("the checkpoint of %s answered %t", row.name(), saved)
				}
				return err
			}),
			changed: keyBecomes("progress", `{"stage": "links"}`),
		},
		{
			owner: "internal/store/pause.go:Resume", name: "a resume deletes the readable stop",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: pauseStopPayload, causes: pauseStopCauses("role"),
			due: -time.Minute, setup: pauseLEGION,
			run: func(t *testing.T, env *unchangedEnv, _ unchangedRow, _ []unchangedRow) {
				if _, err := env.st.Resume(env.ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: env.now}); err != nil {
					t.Fatal(err)
				}
			},
			changed: rowGone,
		},
		{
			owner: "internal/store/pause_stops.go:ExpeditePauseStopRowsTx", name: "a stop recorded makes the readable stop due",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: pauseStopPayload, causes: pauseStopCauses("pause"),
			due: time.Hour, setup: pauseLEGION,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				_, err := store.ExpeditePauseStopRowsTx(env.ctx, tx, "LEGION", row.issue, claim.RoleImplementer, env.now)
				return err
			}),
			changed: nextAtMovedToNow,
		},
		{
			owner: "internal/store/pause_stops.go:ExpeditePauseStops", name: "a paused boot makes the readable stop due",
			kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: pauseStopPayload, causes: pauseStopCauses("role"),
			due: time.Hour, setup: pauseLEGION,
			run: func(t *testing.T, env *unchangedEnv, _ unchangedRow, _ []unchangedRow) {
				if moved, err := env.st.ExpeditePauseStops(env.ctx, env.pause, env.now); err != nil || moved != 1 {
					t.Errorf("the expedite of pause %d's stops = %d, %v; want the readable one moved", env.pause, moved, err)
				}
			},
			changed: nextAtMovedToNow,
		},
		{
			owner: "internal/store/release_cancel.go:dropWakesUnderRelease", name: "a cancel deletes the readable wake's start",
			kind: record.OutboxKindSupervise, issue: oneIssue(releasedRoot), payload: wakeStart, causes: allCauses,
			setup: wakesUnderARelease,
			run: func(t *testing.T, env *unchangedEnv, _ unchangedRow, _ []unchangedRow) {
				if _, err := env.st.CancelIssueRelease(env.ctx, "legion", releasedRoot, releaseResumeRow, record.OutOfWorkflow,
					store.ReleaseCancelPause{At: env.now}); err != nil {
					t.Fatal(err)
				}
			},
			changed: rowGone,
		},
		{
			owner: "internal/store/release_records.go:retellStarts", name: "the release's record tells the readable wake's task again",
			kind: record.OutboxKindSupervise, issue: oneIssue(releasedRoot), payload: wakeStart, causes: allCauses,
			setup: wakesUnderARelease,
			run: func(t *testing.T, env *unchangedEnv, _ unchangedRow, _ []unchangedRow) {
				if _, _, err := env.st.RecordPodRelease(env.ctx, store.PodRelease{Project: "legion", Issue: releasedRoot, Generation: 1,
					Roles: []string{string(claim.RoleArchitect), string(claim.RoleImplementer)}, At: env.now,
					WakeTask: func(_, _, _ string) string { return "the task told again" }}); err != nil {
					t.Fatal(err)
				}
			},
			changed: keyBecomes("task", `"the task told again"`),
		},
		{
			owner: "internal/store/role_holders.go:EnqueueRoleHolders", name: "a holder's change makes the readable publication due",
			kind: record.OutboxKindRoleHoldersPublish, issue: issuePerRow("LEGION-"),
			payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
				return record.RoleHoldersPublish{Issue: issue}
			},
			causes: map[unreadableCause]causeEdit{
				causeCrit:     critEdit,
				causeType:     setKey("issue", `5`),
				causeRequired: {drop: []string{"issue"}},
				causeAlias:    aliasKey("issue"),
			},
			cannot: map[unreadableCause]string{
				causeEnum:        "a role-holders publish holds the issue alone",
				causeGrammar:     "a role-holders publish holds the issue alone",
				causeCombination: "a role-holders publish holds the issue alone",
				causeUndecodable: "a role-holders publish holds the issue alone",
			},
			due: time.Hour,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, _ bool) error {
				_, err := store.EnqueueRoleHolders(env.ctx, tx, "LEGION", row.issue, env.now)
				return err
			}),
			changed: nextAtMovedToNow,
		},
		{
			owner: "internal/store/task_branch_heads.go:CheckpointTaskBranch", name: "a turn keeps the heads on the readable row",
			kind: record.OutboxKindTaskBranch, issue: issuePerRow("LEGION-"),
			payload: func(*unchangedEnv, string) record.OutboxPayload { return record.TaskBranch{Generation: 2, Task: "b"} },
			causes:  taskBranchCauses, cannot: noEnumNoCombination, leased: true,
			run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
				held, kept, err := store.CheckpointTaskBranch(env.ctx, tx, row.id, env.lease, map[string]string{"legion/LEGION-1.a": taskBranchHead})
				if err == nil && (held != readable || kept != readable) {
					err = fmt.Errorf("the checkpoint of %s answered held %t, kept %t", row.name(), held, kept)
				}
				return err
			}),
			changed: keyBecomes("heads", `{"legion/LEGION-1.a": "`+taskBranchHead+`"}`),
		},
	}
}

func projectReleaseDropCase(owner, name, issue string, marked bool) unchangedCase {
	return unchangedCase{
		owner: "internal/store/project_release.go:" + owner, name: name,
		kind: record.OutboxKindIssueBundle, issue: oneIssue(issue),
		payload: func(_ *unchangedEnv, issue string) record.OutboxPayload {
			return record.IssueWorkspaceCheck{Tree: issue, Generation: 1, TreeGeneration: 1, Role: claim.RoleImplementer}
		},
		causes: map[unreadableCause]causeEdit{
			causeCrit:        critEdit,
			causeType:        setKey("tree", `5`),
			causeRequired:    {drop: []string{"tree"}},
			causeGrammar:     setKey("claim", `"probe unknown word"`),
			causeCombination: setKey("launcher", `true`),
			causeUndecodable: setKey("generation", `1.5`),
			causeAlias:       aliasKey("tree"),
		},
		cannot: map[unreadableCause]string{causeEnum: "a workspace check has no enumerated field"},
		run: func(t *testing.T, env *unchangedEnv, readable unchangedRow, causes []unchangedRow) {
			env.st.Pool().UseProject("LEGION")
			if marked {
				// A historical mark can name a foreign issue; the project-wide
				// close-check delete does not select it.
				first := causes[0].id
				if _, err := env.st.Pool().Exec(env.ctx, `insert into issue_releases
					(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, kind, marked_at)
					values ('legion', $1, 1, $2, $2, $3, 0, 'implementer', '{}', 'idle', $4)`,
					issue, first, readable.id, env.now); err != nil {
					t.Fatal(err)
				}
			}
			_, _, _, err := env.st.StartProjectRelease(env.ctx, "LEGION", func() time.Time { return env.now }, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
		},
		changed: rowGone,
	}
}

// unfencedWakeOpenedAt is when the production check of the unfenced wakes opened.
var unfencedWakeOpenedAt = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// finishCase is the case of finishLease: the finish of a run that still holds its row, or, where
// marked, of one whose row an enqueue queued again while it ran.
func finishCase(name string, marked bool, changed func(*testing.T, *unchangedEnv, unchangedRow, outboxState, outboxState)) unchangedCase {
	return unchangedCase{
		owner: "internal/record/store_outbox_leases.go:finishLease", name: name,
		kind: record.OutboxKindSupervise, issue: issuePerRow("LEGION-"), payload: superviseStart, causes: superviseStartCauses,
		leased: true, marked: marked,
		run: eachRow(func(_ *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error {
			err := env.records.FinishLeasedOutbox(env.ctx, tx, row.id, env.lease)
			if readable || !errors.Is(err, record.ErrOutboxLeaseLost) {
				return err
			}
			return nil
		}),
		changed: changed,
	}
}

// stateSeqOf is the sequence the commit of its transaction gave state row id.
func stateSeqOf(t *testing.T, env *unchangedEnv, id int64) int64 {
	t.Helper()
	var seq int64
	if err := env.st.Pool().QueryRow(env.ctx, `select coalesce(state_seq, 0) from outbox where id = $1`, id).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

// plantStateRows plants one message's state rows in one transaction, so its commit gives each the
// same transaction and a sequence of its own: the head, which the test's lease holds, the row of
// each cause, then the readable row. The row of an unknown kind is planted as a state row, which
// is what gives it its sequence, and given its kind after the commit, as a newer build's row
// would hold it.
func plantStateRows(t *testing.T, env *unchangedEnv, rows []unchangedRow) []unchangedRow {
	t.Helper()
	head := rows[len(rows)-1]
	tc := unchangedCase{leased: true}
	env.inTx(t, func(tx pgx.Tx) error {
		env.head = head.outboxRow()
		env.head.ID = tc.insertOutboxRow(t, env, tx, head, env.now)
		for i := range rows {
			planted := rows[i]
			if planted.kind == unknownOutboxKind {
				planted.kind = string(record.OutboxKindStateChange)
			}
			rows[i].id = tc.insertOutboxRow(t, env, tx, planted, env.now)
		}
		return nil
	})
	for _, row := range rows {
		if row.kind == unknownOutboxKind {
			if _, err := env.st.Pool().Exec(env.ctx, `update outbox set kind = $2 where id = $1`, row.id, unknownOutboxKind); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := env.st.Pool().QueryRow(env.ctx, `select lease_token, state_seq, state_tx from outbox where id = $1`, env.head.ID).
		Scan(&env.head.LeaseToken, &env.head.StateSeq, &env.head.StateTx); err != nil {
		t.Fatalf("read the head's sequence: %v", err)
	}
	return rows
}

// pauseLEGION pauses the project LEGION, as the operator does, and keeps the pause's id.
func pauseLEGION(t *testing.T, env *unchangedEnv) {
	t.Helper()
	pause, _, err := env.st.Pause(env.ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is down", At: env.now.Add(-time.Hour),
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, errors.New("the project holds no claim to stop")
		}})
	if err != nil {
		t.Fatal(err)
	}
	env.pause = pause.ID
}

// releasedRoot is the issue whose pod wakesUnderARelease releases.
const releasedRoot = "LEGION-208"

// wakesUnderARelease is a release of releasedRoot's pod whose two stops have recorded the
// implementer and the architect as `released`, and a wake of each taken since, as the idle tick,
// the release's lane and a wake leave them. The case plants the wakes' starts above the release's
// rows.
func wakesUnderARelease(t *testing.T, env *unchangedEnv) {
	t.Helper()
	if _, err := env.st.OpenTreeLifecycle(env.ctx, "legion", releasedRoot, "workflow"); err != nil {
		t.Fatal(err)
	}
	recordtest.Seed(t, env.st.Pool(), record.Issue{Key: releasedRoot, Tree: releasedRoot, Project: "LEGION", Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}, phase.Implementing)
	roles := []claim.Role{claim.RoleImplementer, claim.RoleArchitect}
	putClaim := func(role claim.Role, state supervise.ClaimState, by supervise.SuspendSource) {
		if err := env.st.PutClaim(env.ctx, supervise.Claim{Token: releasedToken(t, role), Project: "legion", Tree: releasedRoot,
			Issue: releasedRoot, Role: role, TreeEpoch: 1, Generation: 1, State: state, SuspendedBy: by}); err != nil {
			t.Fatalf("seed the %s %s: %v", state, role, err)
		}
	}
	for _, role := range roles {
		putClaim(role, supervise.StateIdle, "")
	}
	marked, err := env.st.ReleaseIdleIssue(env.ctx, "legion", releasedRoot, func(pods.IdleView) (store.IdleReleaseMark, error) {
		return store.IdleReleaseMark{Generation: 1, Role: claim.RoleImplementer, Rows: []store.IdleReleaseRow{
			{Kind: "issue_bundle", Lane: "lifecycle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"implementer"}`)},
			{Kind: "supervise", Lane: "lifecycle", Payload: []byte(`{"op":"release","tree":"LEGION-208","role":"implementer","generation":1}`), Boundary: true},
			{Kind: "supervise", Lane: "lifecycle", Payload: []byte(`{"op":"release","tree":"LEGION-208","role":"architect","generation":1}`)},
			{Kind: "issue_release", Lane: "lifecycle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`)},
		}}, nil
	}, nil)
	if err != nil || !marked {
		t.Fatalf("mark the release = %t, %v", marked, err)
	}
	if err := env.st.Pool().QueryRow(env.ctx, `select last_row from issue_releases where project = 'legion' and issue = $1`, releasedRoot).Scan(&env.last); err != nil {
		t.Fatal(err)
	}
	stops := map[claim.Role]int64{}
	rows, err := env.st.Pool().Query(env.ctx, `select payload->>'role', id from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'release'`, releasedRoot)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var role string
		var id int64
		if err := rows.Scan(&role, &id); err != nil {
			t.Fatal(err)
		}
		stops[claim.Role(role)] = id
	}
	rows.Close()
	if _, err := env.st.Pool().Exec(env.ctx, `delete from outbox where issue = $1 and kind = 'issue_bundle'`, releasedRoot); err != nil {
		t.Fatal(err)
	}
	for _, role := range roles {
		putClaim(role, supervise.StateSuspended, supervise.SuspendedByReleased)
		if err := env.st.ReleaseSuspendedClaim(env.ctx, "legion", releasedRoot, releasedToken(t, role), stops[role]); err != nil {
			t.Fatalf("record the %s's suspension: %v", role, err)
		}
		if _, err := env.st.Pool().Exec(env.ctx, `delete from outbox where id = $1`, stops[role]); err != nil {
			t.Fatal(err)
		}
	}
	for _, wake := range []struct {
		role claim.Role
		kind string
	}{{claim.RoleArchitect, pods.WakeRoleMessage}, {claim.RoleImplementer, pods.WakeChecks}} {
		if taken, err := env.st.TakePodWake(env.ctx, "legion", releasedRoot, releasedToken(t, wake.role), wake.role, wake.kind, env.now, 0); err != nil || !taken {
			t.Fatalf("take the %s wake of the %s = %t, %v", wake.kind, wake.role, taken, err)
		}
	}
}

func releasedToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken("legion", releasedRoot, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// releaseResumeRow is the resume a cancel queues for a claim its release stopped.
func releaseResumeRow(_ claim.Token, role claim.Role, run store.IssueRun, _ store.DroppedWake) (store.IdleReleaseRow, error) {
	return store.IdleReleaseRow{Kind: "supervise", Lane: "lifecycle", Payload: []byte(fmt.Sprintf(
		`{"op":"start","tree":%q,"role":%q,"generation":%d,"releaseResume":true}`, run.Tree, role, run.Generation))}, nil
}
