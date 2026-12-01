package store

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// stallReleaseMigrations is every migration of the release that tells a pull request's stalls
// (dispatch://INFRA-6565 R4), newest first: the order an operator runs their ways back in.
var stallReleaseMigrations = []int{20261130032014, 20261130005259, 20261129230310, 20261129213820, 20261129210201}

// noticeKindsBeforeTheStalls is record's validNoticeKinds as the release before the stall release
// declares it, the release this rollback goes back to. It is a copy because that release's list is
// not in the tree. That release refuses a notice of any other kind (record.DecodeOutboxPayload),
// so a row of one is a row it fails at every attempt.
var noticeKindsBeforeTheStalls = []record.NoticeKind{
	"phase-finished", "worker-died", "worker-stalled", "worker-silent", "worker-background-stalled", "held",
	"pr-blocked", "pr-merged", "pr-closed-unmerged", "pull-request-missing", "message-refused",
	"design-approved", "design-changes-requested", "carried-gate-opened",
	"basis-ended", "basis-changes-requested", "resting-root",
	"child-closed", "child-status", "children-first", "awaiting-children", "child-release-stalled", "child-not-recorded",
	"catch-up", "checks-red", "review-stuck", "status-reasserted", record.VolumeNearFullNotice,
	"session-lost", "session-forgotten", "session-store-fault", "merge-holds-changed", record.ProviderErrorsNotice,
	record.ClaimWriteRefusedNotice,
	"task-stopped", "plan-not-taken", "retro-held",
	record.WorkspaceKeptNotice, record.WorkspaceTakenNotice,
	record.HookPromptUndeliveredNotice,
}

// The ways back of the stall release, run newest first as an operator runs them, leave the outbox
// holding no row the release before refuses: no stall read, no role message carrying a stall, and
// no notice of a kind that release does not know - the architect's pull-request-read-unavailable,
// which an acquisition at its bound queues as an ordinary notice. Each such row deleted costs its
// reader one notice. A notice of a kind the release before knows stays queued.
func TestTheStallReleasesWayBackLeavesNoRowTheReleaseBeforeRefuses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tester, err := claim.NewToken("legion", "LEGION-208", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	queued := []record.OutboxPayload{
		record.Notice{Kind: "pull-request-read-unavailable", Role: claim.RoleArchitect,
			Reason: "The daemon has not read LEGION-208's pull request from GitHub for 30m."},
		record.Notice{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect, Reason: "pull request #42 closed without merging"},
		record.RoleMessage{Role: string(tester), Body: "The check unit failed.", Stall: &record.StallDelivery{Generation: 1, Phase: phase.Testing,
			Repo: "sjawhar/legion", Number: 42, Head: "head", Cause: record.StallChecksFailed, Detail: "unit", Since: now}},
		record.StallRead{What: record.StallReadAcquire, Since: now},
	}
	for _, payload := range queued {
		row, err := record.NewOutboxRow("LEGION-208", payload, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, $2, $3, 0, $4, '')`,
			string(row.Kind), row.Issue, row.Payload, now); err != nil {
			t.Fatalf("queue a %s row: %v", row.Kind, err)
		}
	}
	for _, version := range stallReleaseMigrations {
		wayBack, err := migrations.WayBack(version)
		if err != nil {
			t.Fatalf("read the way back of %d: %v", version, err)
		}
		if _, err := st.Pool().Exec(ctx, wayBack); err != nil {
			t.Fatalf("run the way back of %d: %v", version, err)
		}
	}
	rows, err := st.Pool().Query(ctx, `select kind, payload from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notices []record.NoticeKind
	for rows.Next() {
		var kind string
		var payload []byte
		if err := rows.Scan(&kind, &payload); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		switch kind {
		case string(record.OutboxKindStallRead):
			t.Errorf("a stall read survived the way back, which the release before cannot run: %s", payload)
		case string(record.OutboxKindRoleMessage):
			if _, ok := fields["stall"]; ok {
				t.Errorf("a role message carrying a stall survived the way back, which the release before refuses: %s", payload)
			}
		case string(record.OutboxKindNotice):
			var notice struct {
				Kind record.NoticeKind `json:"kind"`
			}
			if err := json.Unmarshal(payload, &notice); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(noticeKindsBeforeTheStalls, notice.Kind) {
				t.Errorf("a notice of kind %q survived the way back, which the release before refuses at every attempt: %s", notice.Kind, payload)
			}
			notices = append(notices, notice.Kind)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(notices, "pr-closed-unmerged") {
		t.Fatalf("notices after the way back = %v, want the pr-closed-unmerged notice the release before knows still queued", notices)
	}
}
