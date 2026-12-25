package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheNoticeCoreKeepsNoHolderOfARoleWithNoNotice(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, true)
	var rows []int64
	for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
			rows = append(rows, r.queue(issue, record.CapPrompt{Role: role, Claim: mustClaimToken(t, issue, role), Body: "Read the task."}))
		}
	}
	r.run()
	r.run()
	for _, id := range rows {
		if _, found := outboxRowOf(t, r.pool, id); found {
			t.Fatalf("row %d is still queued; want all notices to have ended\nlog:\n%s", id, r.logged.String())
		}
	}
	state := persistedNoticeHolderState(t, r)
	if want := (notice.Holder{State: notice.Running, Eligible: true}); state.Controller != want {
		t.Fatalf("controller holder = %+v after the role notices ended, want %+v", state.Controller, want)
	}
	if len(state.Notices) != 0 || len(state.Holders) != 0 {
		t.Fatalf("the notice core holds %d notices and %d role holders after every notice ended, want none of either", len(state.Notices), len(state.Holders))
	}
}

func TestTheNoticeCoreKeepsTheHolderWhileAnyNoticeTargetsItsRole(t *testing.T) {
	t.Parallel()
	const issue, session = "LEGION-2", "ses_planner"
	r := newCoreRig(t, false, false)
	token := mustClaimToken(t, issue, claim.RolePlanner)
	topic := notify.RoleTopicPrefix + string(token)
	if _, _, err := createPinnedForTest(t, r.sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1",
		Issue: issue, Role: claim.RolePlanner, State: supervise.StateWorking, Session: session}, ""); err != nil {
		t.Fatal(err)
	}
	r.listener.holds(string(token), session)
	queue := func(body string) int64 {
		return r.queue(issue, record.CapPrompt{Claim: token, Role: claim.RolePlanner, Body: body})
	}
	first, second := queue("Read the first prompt."), queue("Read the second prompt.")
	tester := mustClaimToken(t, issue, claim.RoleTester)
	ended := r.queue(issue, record.CapPrompt{Claim: tester, Role: claim.RoleTester, Body: "Read the test prompt."})
	r.run()
	r.run()
	if _, found := outboxRowOf(t, r.pool, ended); found {
		t.Fatalf("notice %d to the role with no claim is still queued", ended)
	}
	sent := r.listener.to(topic)
	if len(sent) != 2 || sent[0].key != rowKey(t, r.pool, first) || sent[1].key != rowKey(t, r.pool, second) {
		t.Fatalf("publishes to the planner = %+v, want one for each of rows %d and %d in order", sent, first, second)
	}

	takePublishedNotice(t, r.runner, sent[0], r.clock)
	state := persistedNoticeHolderState(t, r)
	if len(state.Notices) != 1 || state.Notices[0].ID != record.NoticeID(second) {
		t.Fatalf("held notices after the first take = %+v, want only row %d", state.Notices, second)
	}
	want := notice.RoleHolder{Role: string(token), Holder: notice.Holder{State: notice.Running, Eligible: true, LiveEligible: true}}
	if !slices.Contains(state.Holders, want) {
		t.Fatalf("holders after the first take = %+v, want to keep %+v for the second notice", state.Holders, want)
	}
	if len(state.Holders) != 1 {
		t.Fatalf("holders with only the second planner notice held = %+v, want only the planner's holder", state.Holders)
	}

	takePublishedNotice(t, r.runner, sent[1], r.clock)
	state = persistedNoticeHolderState(t, r)
	if len(state.Notices) != 0 || len(state.Holders) != 0 {
		t.Fatalf("the last take left notices %+v and holders %+v, want neither", state.Notices, state.Holders)
	}
	third := queue("Read the new prompt.")
	r.run()
	if sent := r.listener.to(topic); len(sent) != 3 || sent[2].key != rowKey(t, r.pool, third) {
		t.Fatalf("publishes after a fresh raise = %+v, want a new publish to the planner for row %d", sent, third)
	}
	state = persistedNoticeHolderState(t, r)
	if len(state.Holders) != 1 || state.Holders[0] != want {
		t.Fatalf("holders after a fresh raise = %+v, want the reread planner holder %+v", state.Holders, want)
	}
}

func persistedNoticeHolderState(t *testing.T, r *coreRig) notice.State {
	t.Helper()
	var run noticeRun
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		run, err = lockNoticeRun(ctx, tx, r.runner.dispatchProject)
		return err
	}); err != nil {
		t.Fatalf("read the saved notice state: %v", err)
	}
	return run.State
}
