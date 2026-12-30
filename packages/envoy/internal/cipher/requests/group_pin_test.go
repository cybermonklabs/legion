package requests

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const pinReviewers = "reviewers@example.com"

// changingGroups is a broker's group members that run next right after the first membership check
// they answer: a set told on another goroutine, committed before the next check unless a lock
// holds it for three seconds, so one decision's checks straddle it where nothing fences them.
type changingGroups struct {
	*groups.Directory
	next func()
}

func (d *changingGroups) Membership(group, login string) (bool, bool) {
	listed, fresh := d.Directory.Membership(group, login)
	if next := d.next; next != nil {
		d.next = nil
		next()
	}
	return listed, fresh
}

// TestADecisionIsMadeOnOneRevisionOfTheGroupMembers: MIXED_KEY is owned by approversGroup and
// lists pinReviewers as its requesters. With the member in pinReviewers alone, the member's request
// waits for an approval; with the member in approversGroup alone, it is denied. A set moving the
// member from the one to the other commits between the decision's requester check and its owner
// check, or waits for the decision to end: the decision is still one of the two, never the
// automatic grant that only the mix of both would give.
func TestADecisionIsMadeOnOneRevisionOfTheGroupMembers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	members := &changingGroups{Directory: &groups.Directory{Pool: st.Pool}}
	if _, err := members.Replace(ctx, read, map[string][]string{approversGroup: {}, pinReviewers: {groupMember}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	local := memory.New(policytest.ListedSecret("MIXED_KEY", approversForm, policy.TierAgent, record.GroupPrefix+pinReviewers, "mixed-v1"))
	loader := policytest.Loader(local)
	loader.Groups = members
	current, err := policy.NewCurrent(ctx, policytest.Bind(loader, st), time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	m := &Machine{Store: st, Policy: current, Secrets: local, PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute, Replay: replayer(st), Groups: members}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, m.Policy)
	m.Chain.Groups = members
	ask := func() Request {
		t.Helper()
		enr, key := newEnrollment(t, st, "session", "box-"+t.Name(), new(groupMember), nil)
		req, err := m.Create(context.Background(), fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 3600, "MIXED_KEY"), "")
		if err != nil {
			t.Fatalf("Create(MIXED_KEY): %v", err)
		}
		return req
	}
	if got := ask(); got.State != "pending" {
		t.Fatalf("with the member a requester alone, the request is %s; want pending, waiting for an approval", got.State)
	}
	moved := make(chan error, 1)
	members.next = func() {
		go func() {
			_, err := members.Replace(ctx, read.Add(time.Second), map[string][]string{approversGroup: {groupMember}, pinReviewers: {}}, "group-sync")
			moved <- err
		}()
		select {
		case err := <-moved:
			moved <- err
		case <-time.After(3 * time.Second):
		}
	}
	got := ask()
	if err := <-moved; err != nil {
		t.Fatalf("Replace between the checks: %v", err)
	}
	if got.GrantID != nil {
		t.Fatalf("with the member moved between the decision's checks, the request is %s with grant %s; want no grant: neither revision grants it at once", got.State, *got.GrantID)
	}
	if got.State != "pending" && got.State != "denied" {
		t.Errorf("with the member moved between the decision's checks, the request is %s; want pending or denied, one revision's answer", got.State)
	}
}

// TestAFormerApproverIsRefusedOnAProcessTheChangeReachedByNoNotification: two broker processes
// over one database, each with its own group members and no listener. The set that removes
// groupMember from approversGroup is told on the first; on the second, which no notification
// reached, groupMember lists no grant of the group's and may not revoke it, while secondMember,
// still listed, lists it.
func TestAFormerApproverIsRefusedOnAProcessTheChangeReachedByNoNotification(t *testing.T) {
	t.Parallel()
	f := newGroupFixture(t)
	ctx := t.Context()
	_, grant := f.approvedTeamKey(t)
	a := &groups.Directory{Pool: f.m.Store.Pool}
	b := &groups.Directory{Pool: f.m.Store.Pool}
	read := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	if _, err := a.Replace(ctx, read, map[string][]string{approversGroup: {groupMember, secondMember}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if err := b.Load(ctx); err != nil {
		t.Fatalf("Load: %v", err)
	}
	f.m.Groups = b
	if listed, err := f.m.GrantsForApprover(ctx, groupMember); err != nil || len(listed) != 1 {
		t.Fatalf("before the change, process B lists %d grants for %s (%v); want 1", len(listed), groupMember, err)
	}
	if _, err := a.Replace(ctx, read.Add(time.Second), map[string][]string{approversGroup: {secondMember}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if listed, _ := b.Membership(approversGroup, groupMember); !listed {
		t.Fatal("process B's group members followed the write before any call: this test's control cannot fail")
	}
	if listed, err := f.m.GrantsForApprover(ctx, groupMember); err != nil || len(listed) != 0 {
		t.Errorf("after the change, process B lists %d grants for %s (%v); want none", len(listed), groupMember, err)
	}
	if err := f.m.RevokeByApprover(ctx, grant, groupMember, groupMember); !errors.Is(err, ErrNotApprover) {
		t.Errorf("after the change, process B lets %s revoke the grant: %v; want %v", groupMember, err, ErrNotApprover)
	}
	if listed, err := f.m.GrantsForApprover(ctx, secondMember); err != nil || len(listed) != 1 {
		t.Errorf("after the change, process B lists %d grants for %s, still a member (%v); want 1", len(listed), secondMember, err)
	}
}
