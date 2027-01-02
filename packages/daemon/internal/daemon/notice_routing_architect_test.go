package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAWakeAboutAnArchitectReachesTheArchitectAboveIt(t *testing.T) {
	t.Parallel()
	root, parent, child, grandchild, orphan, stray, unrecorded := "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6", "LEGION-77"
	looped, loop := "LEGION-8", "LEGION-9"
	tree := map[string]record.Issue{
		root:       {Key: root, Tree: root},
		parent:     {Key: parent, Tree: root, Parent: &root},
		child:      {Key: child, Tree: root, Parent: &parent},
		grandchild: {Key: grandchild, Tree: root, Parent: &child},
		orphan:     {Key: orphan, Tree: root},
		stray:      {Key: stray, Tree: root, Parent: &unrecorded},
		looped:     {Key: looped, Tree: root, Parent: &loop},
		loop:       {Key: loop, Tree: root, Parent: &looped},
	}
	working, failed := supervise.StateWorking, supervise.StateFailed
	for _, tc := range []struct {
		name   string
		issue  string
		kind   record.NoticeKind
		role   claim.Role
		states map[string]supervise.ClaimState
		owner  string
	}{
		{name: "a sub-architect's death under its parent's running architect", issue: child, kind: "worker-died", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: failed}, owner: parent},
		{name: "a sub-architect's stall under its parent's running architect", issue: child, kind: "worker-stalled", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: parent},
		{name: "a sub-architect's run of provider errors under its parent's running architect", issue: child, kind: record.ProviderErrorsNotice, role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: parent},
		{name: "a sub-architect's run of provider errors whose parent has no running architect", issue: child, kind: record.ProviderErrorsNotice, role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{child: working}, owner: root},
		{name: "an implementer's run of provider errors on the child", issue: child, kind: record.ProviderErrorsNotice, role: claim.RoleImplementer,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: child},
		{name: "a sub-architect's refused claim write under its parent's running architect", issue: child, kind: record.ClaimWriteRefusedNotice, role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: parent},
		{name: "a sub-architect's refused claim write whose parent has no running architect", issue: child, kind: record.ClaimWriteRefusedNotice, role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{child: working}, owner: root},
		{name: "an implementer's refused claim write on the child", issue: child, kind: record.ClaimWriteRefusedNotice, role: claim.RoleImplementer,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: child},
		{name: "a sub-architect's death whose parent has no running architect", issue: child, kind: "worker-died", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: failed, child: failed}, owner: root},
		{name: "a sub-architect's stall whose parent has no running architect", issue: child, kind: "worker-stalled", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{child: working}, owner: root},
		{name: "a sub-architect's death under the nearest running architect above its parent", issue: grandchild, kind: "worker-died", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: failed, grandchild: failed}, owner: parent},
		{name: "a sub-architect's stall under the root", issue: parent, kind: "worker-stalled", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: root},
		{name: "a sub-architect's stall on a child with no parent", issue: orphan, kind: "worker-stalled", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{orphan: working}, owner: root},
		{name: "a sub-architect's stall under a parent that is not recorded", issue: stray, kind: "worker-stalled", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{stray: working}, owner: root},
		{name: "a sub-architect's stall whose parent's parent is itself", issue: looped, kind: "worker-stalled", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{looped: working, loop: failed}, owner: root},
		{name: "a planner's death on the child", issue: child, kind: "worker-died", role: claim.RolePlanner,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: child},
		{name: "an implementer's death on the child", issue: child, kind: "worker-died", role: claim.RoleImplementer,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: child},
		{name: "an implementer's stall on the child", issue: child, kind: "worker-stalled", role: claim.RoleImplementer,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: child},
		{name: "an implementer's death on a child whose architect failed", issue: child, kind: "worker-died", role: claim.RoleImplementer,
			states: map[string]supervise.ClaimState{parent: working, child: failed}, owner: parent},
		{name: "the root architect's death", issue: root, kind: "worker-died", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: root},
		{name: "the root architect's stall", issue: root, kind: "worker-stalled", role: claim.RoleArchitect,
			states: map[string]supervise.ClaimState{parent: working, child: working}, owner: root},
	} {
		t.Run(tc.name, func(t *testing.T) {
			states := map[claim.Token]supervise.ClaimState{mustClaimToken(t, root, claim.RoleArchitect): working}
			for issue, state := range tc.states {
				states[mustClaimToken(t, issue, claim.RoleArchitect)] = state
			}
			got, err := record.OwningArchitect("legion", tree, tree[tc.issue], record.NoticeStartsAtParent(tc.kind, tc.role), func(token claim.Token) bool {
				return holdsRole(supervise.ClaimView{Claim: supervise.Claim{State: states[token]}})
			})
			if want := mustClaimToken(t, tc.owner, claim.RoleArchitect); err != nil || got != want {
				t.Fatalf("owner = %s, %v; want %s", got, err, want)
			}
		})
	}
}

func TestAChildArchitectFailureNoticeFollowsTheCurrentParent(t *testing.T) {
	t.Parallel()
	const root, parent, otherParent, child = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"
	legacyFailure := &record.NoticeFailure{Cause: string(supervise.CauseLaunchRefused), Detail: "the launch was repeatedly refused",
		LaunchFailures: record.FailureBudget{Count: 3, Limit: 3}}
	claimFailedEarlier := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Admitted, Failure: legacyFailure,
		Reason: child + "'s own architect failed; its notices come to you until it runs again, and the daemon starts it again at " + child + "'s next phase start"}
	taskLaunchFailedEarlier := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Failure: legacyFailure,
		Reason: "Task plan, attempt earlier-attempt, launch 3."}
	for _, tc := range []struct {
		name          string
		parentState   supervise.ClaimState
		newParent     string
		childRecovers bool
		queuedEarlier *record.Notice
		want          string
		mayWait       bool
		keptFirst     bool
		rollsBack     bool
		oldFirst      bool
	}{
		{name: "the available parent", parentState: supervise.StateReady, want: parent},
		{name: "the unavailable parent", parentState: supervise.StateFailed, want: parent, mayWait: true},
		{name: "the new parent", parentState: supervise.StateReady, newParent: otherParent, want: otherParent},
		{name: "the new parent after the first publish was kept", parentState: supervise.StateReady, newParent: otherParent, keptFirst: true, want: otherParent},
		{name: "the child recovered", parentState: supervise.StateReady, childRecovers: true},
		{name: "a claim failure an earlier daemon queued", parentState: supervise.StateReady, queuedEarlier: &claimFailedEarlier, want: parent},
		{name: "rollback removes the unsent retry promise", parentState: supervise.StateReady, queuedEarlier: &claimFailedEarlier, want: parent, rollsBack: true},
		{name: "rollback keeps the older daemon's first publish", parentState: supervise.StateReady, queuedEarlier: &claimFailedEarlier, want: parent, rollsBack: true, oldFirst: true},
		{name: "a claim failure an earlier daemon queued before the child recovered", parentState: supervise.StateReady, childRecovers: true, queuedEarlier: &claimFailedEarlier},
		{name: "a task launch failure an earlier daemon queued", parentState: supervise.StateReady, queuedEarlier: &taskLaunchFailedEarlier, want: parent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			issue := func(key string, parent *string) record.Issue {
				return record.Issue{Key: key, Tree: root, Parent: parent, Phase: phase.Admitted,
					Generation: 1, Status: "in_progress", Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "V"}
			}
			rig := newTodoMoveRig(t, issue(root, nil), issue(parent, new(root)), issue(otherParent, new(root)), issue(child, new(parent)))
			architectClaimOn(t, rig.sup, root, supervise.StateReady, "ses_grandparent")
			architectClaimOn(t, rig.sup, parent, tc.parentState, "ses_parent")
			architectClaimOn(t, rig.sup, otherParent, supervise.StateReady, "ses_other_parent")
			st := openOutboxStore(t, rig.pool)
			rig.sup.store = st
			failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Role: claim.RoleArchitect,
				Issue: child, Tree: root, Project: "legion", State: supervise.StateFailed, Generation: 7,
				Failure: "the launch was repeatedly refused", FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now()}
			if _, err := st.PutClaim(ctx, failed); err != nil {
				t.Fatal(err)
			}
			if tc.queuedEarlier != nil {
				enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, child, *tc.queuedEarlier, time.Now()))
			} else {
				applyFact(t, rig.pool, "supervise", terminalEventID(failed, failed.State),
					intake.ClaimFailedOf(failed, rig.sup.deps.Limits), rig.engine)
			}
			if n := len(queuedNotices(t, rig.pool)); n != 1 {
				t.Fatalf("the failed child queued %d notices, want one failure notice", n)
			}
			var source int64
			var queuedAt time.Time
			if err := rig.pool.QueryRow(ctx, `select id, created_at from outbox where kind = 'notice' and issue = $1`, child).Scan(&source, &queuedAt); err != nil {
				t.Fatal(err)
			}
			if tc.keptFirst {
				first, err := json.Marshal(record.FirstPublish{Message: "m", Payload: `{"kind":"worker-died","role":"architect"}`, DedupeKey: record.OutboxPublishKey(source, queuedAt),
					Topic: architectTopic(t, parent)})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.pool.Exec(ctx, `update outbox set first_publish = $2::jsonb where id = $1`, source, string(first)); err != nil {
					t.Fatal(err)
				}
			}
			var oldFirst record.FirstPublish
			if tc.oldFirst {
				oldFirst = record.FirstPublish{Message: "previous daemon's notice",
					Payload:   `{"kind":"worker-died","role":"architect","reason":"LEGION-4's own architect failed; the daemon starts it again at its next phase start"}`,
					DedupeKey: record.OutboxPublishKey(source, queuedAt)}
				if _, err := rig.pool.Exec(ctx, `update outbox set first_publish = $2::jsonb where id = $1`, source, oldFirst); err != nil {
					t.Fatal(err)
				}
			}
			if tc.newParent != "" {
				if _, err := rig.pool.Exec(ctx, `update issues set parent = $2 where key = $1`, child, tc.newParent); err != nil {
					t.Fatal(err)
				}
			}
			if tc.childRecovers {
				recovered := failed
				recovered.State, recovered.Generation = supervise.StateReady, failed.Generation+1
				recovered.Failure, recovered.FailureCause, recovered.FailedAt = "", "", time.Time{}
				if _, err := st.PutClaim(ctx, recovered); err != nil {
					t.Fatal(err)
				}
			}

			publisher := &rollbackNoticePublisher{}
			if tc.rollsBack {
				publisher.answers(errors.New("publisher stopped before sending the first publication"))
			}
			rig.runner.notices = publisher
			if drained, _ := rig.runner.drain(ctx, child, record.LaneKinds(record.LaneBoard)); !drained {
				t.Fatal("the child's notice lane did not drain")
			}
			var want []string
			if tc.want != "" {
				want = []string{architectTopic(t, tc.want)}
			}
			if got := publisher.topics(); !slices.Equal(got, want) && !(tc.mayWait && len(got) == 0) {
				t.Fatalf("the failure notice was sent to %v, want %v", got, want)
			}
			if tc.rollsBack {
				var kept record.FirstPublish
				if err := rig.pool.QueryRow(ctx, `select first_publish from outbox where kind = 'notice' and issue = $1`, child).Scan(&kept); err != nil {
					t.Fatalf("read the publication kept before the refused send: %v", err)
				}
				if tc.oldFirst {
					attempt := publisher.publishes()[0]
					if got, ok := publisher.raw.(json.RawMessage); kept != oldFirst || attempt.key != oldFirst.DedupeKey ||
						attempt.message != oldFirst.Message || !ok || string(got) != oldFirst.Payload {
						t.Fatalf("the older daemon's kept publication changed before rollback: kept %+v, attempted %+v, want %+v", kept, attempt, oldFirst)
					}
				} else if !strings.Contains(kept.Payload, "The daemon retries the failed claim after its retry delay.") {
					t.Fatalf("the outbox kept %q before sending, want the automatic retry promise", kept.Payload)
				}
				statement, err := os.ReadFile("../store/child_architect_retry_way_back.sql")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.pool.Exec(ctx, strings.ReplaceAll(string(statement), "<PROJECT>", "LEGION"), pgx.QueryExecModeSimpleProtocol); err != nil {
					t.Fatalf("roll back automatic child architect retries: %v", err)
				}
				var after record.FirstPublish
				err = rig.pool.QueryRow(ctx, `select first_publish from outbox where kind = 'notice' and issue = $1`, child).Scan(&after)
				if tc.oldFirst {
					if err != nil || after != oldFirst {
						t.Fatalf("after rollback the older daemon's publication is %+v (%v), want %+v", after, err, oldFirst)
					}
				} else if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("rollback left the unsent automatic retry promise: %+v (%v)", after, err)
				}
			}
			if tc.keptFirst {
				id, at, _, ok := record.ParseOutboxKey(publisher.publish[0].key)
				if !ok || id == source || !at.Equal(queuedAt) {
					t.Fatalf("the rerouted notice was sent under key %q, want a fresh row that keeps the failure's time %v (row %d)",
						publisher.publish[0].key, queuedAt, source)
				}
			}
		})
	}
}

type rollbackNoticePublisher struct {
	outboxPublisher
	raw any
}

func (p *rollbackNoticePublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	p.raw = payload
	return p.outboxPublisher.Publish(ctx, topic, message, payload, key)
}
