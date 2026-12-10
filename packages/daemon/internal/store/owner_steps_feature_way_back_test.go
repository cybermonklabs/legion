package store

import (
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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ownerStepsOfAnyRoleExtract is this package's copy of the queued-row block the rollback guide
// gives under "Rolling back the release whose owner does a step of any role".
const ownerStepsOfAnyRoleExtract = "owner_steps_way_back_extract.txt"

// readBefore is row's payload as the prior release's reader decodes it: a merge-forward message by
// its fields' names, which reads a cover this release no longer writes (the review's cover of the
// landed, which record.DecodeOutboxPayload refuses), and every other row by this release's decode.
func readBefore(t *testing.T, row record.OutboxRow) record.OutboxPayload {
	t.Helper()
	if row.Kind != record.OutboxKindMergeForward {
		return decodedRow(t, row)
	}
	var message record.MergeForwardMessage
	if err := json.Unmarshal(row.Payload, &message); err != nil {
		t.Fatalf("decode merge-forward row %d: %v", row.ID, err)
	}
	return message
}

// queuedAs is payload queued on issue at at: as this release queues it (record.NewOutboxRow), or,
// for a review that covers the landed, which no writer of this release makes and its
// NewOutboxRow refuses, as an earlier release queued it, its JSON alone. The way back strips the
// cover from such a row as it strips every cover.
func queuedAs(t *testing.T, issue string, payload record.OutboxPayload, at time.Time) record.OutboxRow {
	t.Helper()
	if message, ok := payload.(record.MergeForwardMessage); ok && message.Step == record.MergeForwardReview && message.Covers == record.MergeForwardLanded {
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		return record.OutboxRow{Kind: record.OutboxKindMergeForward, Issue: issue, Payload: encoded, NextAt: at}
	}
	row, err := record.NewOutboxRow(issue, payload, at)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// This is the prior release's strict reader, not a claim that its binary ran.
func refusedBeforeOwnerStepsOfAnyRole(t *testing.T, row record.OutboxRow) string {
	t.Helper()
	switch value := readBefore(t, row).(type) {
	case record.SuperviseRequest:
		if !slices.Contains([]record.SuperviseOp{"start", "suspend", "release", "step_stop", "tree_close", "issue_close", "retire_task", "retire_look", "pause_stop"}, value.Op) {
			return fmt.Sprintf("unknown supervise operation %q", value.Op)
		}
	case record.Notice:
		if !slices.Contains([]record.NoticeKind{"phase-finished", "worker-died", "worker-stalled", "worker-silent", "worker-background-stalled", "held", "pr-blocked", "pr-merged", "pr-closed-unmerged", "pull-request-missing", "message-refused", "design-approved", "design-changes-requested", "carried-gate-opened", "basis-ended", "basis-changes-requested", "resting-root", "child-closed", "child-status", "children-first", "awaiting-children", "child-release-stalled", "child-not-recorded", "catch-up", "checks-red", "review-stuck", "status-reasserted", record.VolumeNearFullNotice, "session-lost", "session-forgotten", "session-store-fault", "merge-holds-changed", record.ProviderErrorsNotice, record.ClaimWriteRefusedNotice, "task-stopped", "plan-not-taken", "retro-held", record.WorkspaceKeptNotice, record.WorkspaceTakenNotice, record.HookPromptUndeliveredNotice, record.OwnerStepNotice}, value.Kind) {
			return fmt.Sprintf("unknown notice kind %q", value.Kind)
		}
	case record.ControllerNotice:
		// Every architect notice was valid for the controller too in that release.
		if !slices.Contains([]record.NoticeKind{record.TriageNotice, record.SlotFreeNotice, record.TodoNotice, record.TickNotice, record.ParkedDecisionNotice, record.UpdateStalledNotice, record.TreeStalledNotice, record.ArchitectStalledNotice, record.PodWaitHeldNotice, record.MemoryGuardKillNotice, record.ProjectPausedNotice, record.ProjectResumedNotice, record.IntakeGaveUpNotice}, value.Kind) {
			asNotice, _ := record.NewOutboxRow(row.Issue, record.Notice{Kind: value.Kind, Role: value.Role, Phase: value.Phase, Reason: value.Reason}, row.NextAt)
			return refusedBeforeOwnerStepsOfAnyRole(t, asNotice)
		}
	case record.MergeForwardMessage:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload, &fields); err != nil {
			t.Fatal(err)
		}
		for key := range fields {
			if !slices.Contains([]string{"role", "claim", "step", "head", "landed", "base", "phase", "pullRequest", "why", "sentLaunch", "worker", "oneAgent"}, key) {
				return fmt.Sprintf("unknown field %q", key)
			}
		}
		if (value.Step == record.MergeForwardHold || value.Step == record.MergeForwardLanded) && value.Phase != phase.Step && record.TodaysRole(value.Phase) != value.Role {
			return "hold or landed names another role than the phase's worker"
		}
	}
	return ""
}

func TestTheOwnerDoesAStepWayBackLeavesItsProjectOnlyRowsTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	type action int
	const (
		keep action = iota
		drop
		strip
	)
	type queued struct {
		name    string
		payload record.OutboxPayload
		action  action
	}
	rowsOf := func(project string) []queued {
		key := project + "-208"
		token := func(role claim.Role) claim.Token {
			t.Helper()
			value, err := claim.NewToken(strings.ToLower(project), key, role)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
		return []queued{
			{"slot write-back", record.SuperviseRequest{Op: "slot_credential", Tree: key, Role: claim.RoleArchitect, Claim: token(claim.RoleArchitect), Generation: 1}, drop},
			{"queued default owner acceptance", record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleAcceptance, Phase: phase.Accepting, Reason: "Continue root. Issue: " + key + ". Phase: accepting.", OwnerStep: &record.NoticeStep{Task: "default", Kind: record.PlaceStep, Place: 5, Starts: 1}}, keep},
			{"task stopped", record.Notice{Kind: "task-stopped", Role: claim.RoleTester, Phase: phase.Testing, StoppedBy: token(claim.RoleArchitect), Reason: "task a was stopped"}, keep},
			{"phase finished", record.Notice{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing}, keep},
			{"suspend", record.SuperviseRequest{Op: "suspend", Tree: key, Role: claim.RoleImplementer, Generation: 1}, keep},
			{"merge forward lost", record.Notice{Kind: record.MergeForwardLostNotice, Role: claim.RoleImplementer, Phase: phase.Testing, Reason: "the ask did not reach its agent"}, drop},
			{"review covers landed", record.MergeForwardMessage{Role: claim.RoleReviewer, Claim: token(claim.RoleReviewer), Step: record.MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing, PullRequest: 42, Covers: record.MergeForwardLanded}, strip},
			{"owner ask covers hold", record.MergeForwardMessage{Role: claim.RoleImplementer, Claim: token(claim.RoleArchitect), Step: record.MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Reviewing, PullRequest: 42, Why: record.ConflictCheckNotGreen, Covers: record.MergeForwardHold}, strip},
			{"uncovered ask", record.MergeForwardMessage{Role: claim.RoleImplementer, Claim: token(claim.RoleImplementer), Step: record.MergeForwardAsk, Head: "beef", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: record.ConflictCheckNotGreen}, keep},
			{"acceptance landed", record.MergeForwardMessage{Role: claim.RoleAcceptance, Claim: token(claim.RoleArchitect), Step: record.MergeForwardLanded, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Accepting, PullRequest: 42}, drop},
			{"acceptance hold", record.MergeForwardMessage{Role: claim.RoleAcceptance, Claim: token(claim.RoleArchitect), Step: record.MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Accepting, PullRequest: 42, Why: record.ConflictCheckNotGreen}, drop},
		}
	}
	scoped := extractBlock(t, ownerStepsOfAnyRoleExtract)
	unscoped := strings.ReplaceAll(scoped, ownerStepsProjectPredicate, "")
	if unscoped == scoped {
		t.Fatal("rollback has no project predicate for its control")
	}
	for _, scopedOnly := range []bool{false, true} {
		t.Run(fmt.Sprint("project scoped: ", scopedOnly), func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			at := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
			type stored struct {
				project string
				queued
				id int64
			}
			var rows []stored
			for _, project := range []string{"LEGION", "OTHER"} {
				for _, q := range rowsOf(project) {
					row := queuedAs(t, project+"-208", q.payload, at)
					if refused := refusedBeforeOwnerStepsOfAnyRole(t, row); (refused != "") != (q.action != keep) {
						t.Fatalf("prior reader of %s = %q", q.name, refused)
					}
					var id int64
					if err := st.Pool().QueryRow(t.Context(), `insert into outbox (kind,issue,payload,attempts,next_at,last_error) values ($1,$2,$3,0,$4,'') returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt).Scan(&id); err != nil {
						t.Fatal(err)
					}
					rows = append(rows, stored{project: project, queued: q, id: id})
				}
			}
			block := unscoped
			if scopedOnly {
				block = scoped
			}
			if _, err := st.Pool().Exec(t.Context(), strings.ReplaceAll(block, "<PROJECT>", "LEGION"), pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			for _, q := range rows {
				rolledBack := q.project == "LEGION" || !scopedOnly
				var kind string
				var payload []byte
				err := st.Pool().QueryRow(t.Context(), `select kind,payload from outbox where id=$1`, q.id).Scan(&kind, &payload)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatal(err)
				}
				gone := rolledBack && q.action == drop
				if (err == nil) == gone {
					t.Errorf("%s of %s exists %t, want %t", q.name, q.project, err == nil, !gone)
				}
				if err != nil || gone {
					continue
				}
				row := record.OutboxRow{ID: q.id, Kind: record.OutboxKind(kind), Issue: q.project + "-208", Payload: payload}
				want := q.payload
				if message, ok := want.(record.MergeForwardMessage); ok && rolledBack && q.action == strip {
					message.Covers = ""
					want = message
				}
				before := queuedAs(t, row.Issue, want, at)
				if !reflect.DeepEqual(readBefore(t, row), readBefore(t, before)) {
					t.Errorf("%s of %s changed payload to %s, want %+v", q.name, q.project, payload, want)
				}
				if refused := refusedBeforeOwnerStepsOfAnyRole(t, row); rolledBack && refused != "" {
					t.Errorf("prior reader still refuses %s: %s", q.name, refused)
				}
			}
		})
	}
}
