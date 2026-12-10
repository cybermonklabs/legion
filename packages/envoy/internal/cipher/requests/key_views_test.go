package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func requireOwnKeyRecord(t *testing.T, m *Machine, r Request, login, own, hidden string, actionable bool) {
	t.Helper()
	d, err := m.ReadRecordFor(t.Context(), *r.RecordID, login)
	if err != nil || !slices.Equal(d.Identifiers, []string{own}) || len(d.Keys) != 1 || d.Keys[0].Name != own || d.Keys[0].Actionable != actionable {
		t.Fatalf("%s's record = %+v,%v; want %s only, actionable=%v", login, d, err, own, actionable)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if hidden != "" && strings.Contains(string(raw), hidden) {
		t.Fatalf("%s's record disclosed companion %s: %s", login, hidden, raw)
	}
}

func testPartialKeyViews(t *testing.T) {
	t.Helper()
	for orientation, unresolved := range []string{"DEEL_API_KEY", secondJudgeKey} {
		t.Run(fmt.Sprintf("page-own-subset/orientation-%d", orientation), func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
			owners := map[string]string{"DEEL_API_KEY": fixtureOperator, secondJudgeKey: otherPerson}
			for _, owner := range owners {
				rows, err := m.PendingForApprover(t.Context(), owner, PendingStates{Pending: true})
				if err != nil || len(rows) != 0 {
					t.Fatalf("held list of %s = %+v,%v", owner, rows, err)
				}
			}
			completed := "DEEL_API_KEY"
			if unresolved == completed {
				completed = secondJudgeKey
			}
			keyResult(t, m, keyClaim(t, m, r, completed), "grant")
			if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
				t.Fatal(err)
			}
			for _, states := range []PendingStates{{}, {Pending: true}, {Pending: true, Expired: true}} {
				rows, err := m.PendingForApprover(t.Context(), owners[unresolved], states)
				if err != nil || len(rows) != 1 || rows[0].RecordID != *r.RecordID || !slices.Equal(rows[0].Identifiers, []string{unresolved}) || len(rows[0].Keys) != 1 || !rows[0].Keys[0].Actionable {
					t.Fatalf("unresolved owner's list = %+v,%v", rows, err)
				}
				rows, err = m.PendingForApprover(t.Context(), owners[completed], states)
				if err != nil || len(rows) != 0 {
					t.Fatalf("completed owner's list = %+v,%v", rows, err)
				}
			}
			requireOwnKeyRecord(t, m, r, owners[unresolved], unresolved, completed, true)
			requireOwnKeyRecord(t, m, r, owners[completed], completed, unresolved, false)
			session, err := m.signInToThePage(t.Context(), owners[unresolved])
			if err != nil {
				t.Fatal(err)
			}
			before := keyState(t, m, r)
			if _, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, completed), true, session); err == nil {
				t.Fatal("a page decided a completed companion")
			}
			if !reflect.DeepEqual(before, keyState(t, m, r)) {
				t.Fatal("refused companion action wrote state")
			}
			if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, unresolved), true, session); err != nil || d.GrantID == "" {
				t.Fatalf("admitted owner decision = %+v,%v", d, err)
			}
		})
	}
	t.Run("page-denied-parent-unresolved-companion", func(t *testing.T) {
		m, _, _ := newScopedFixture(t)
		enr, key := newEnrollment(t, m.Store, "session", "denied-requester-"+t.Name(), new(outsider), nil)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		session, err := m.signInToThePage(t.Context(), fixtureOperator)
		if err != nil {
			t.Fatal(err)
		}
		if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "DEEL_API_KEY"), false, session); err != nil || d.State != "denied" {
			t.Fatalf("owner denial = %+v,%v", d, err)
		}
		state := keyState(t, m, r)
		if k := state.Keys[keyIndex(state, secondJudgeKey)]; k.Result != "pending" || k.Controller != "person" {
			t.Fatal("denial changed the other owner's unresolved row")
		}
		for _, owner := range []string{fixtureOperator, otherPerson} {
			rows, err := m.PendingForApprover(t.Context(), owner, PendingStates{Pending: true, Expired: true})
			if err != nil || len(rows) != 0 {
				t.Fatalf("denied parent on %s's list = %+v,%v", owner, rows, err)
			}
		}
		requireOwnKeyRecord(t, m, r, otherPerson, secondJudgeKey, fixtureOperator, false)
	})
	t.Run("group-fresh-list-and-decision", func(t *testing.T) {
		f := newGroupFixture(t)
		m := f.m
		m.Judge = func(PendingRequest) {}
		policytest.JudgeTags(t, f.local, m.Policy, "TEAM_KEY", 900, "ordinary")
		retag(t, m, policytest.Judged(policytest.Secret(secondJudgeKey, otherPerson, policy.TierJudge, "second-value"), 900, "ordinary"))
		r := scopedPending(t, m, f.asker, f.askerKey, "TEAM_KEY", secondJudgeKey)
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		requireOwnKeyRecord(t, m, r, groupMember, "TEAM_KEY", secondJudgeKey, true)
		printed := personScopes(t, m, r, "TEAM_KEY")
		session, err := m.signInToThePage(t.Context(), groupMember)
		if err != nil {
			t.Fatal(err)
		}
		f.directory.MarkStale(approversGroup)
		rows, err := m.PendingForApprover(t.Context(), groupMember, PendingStates{Pending: true})
		if err != nil || len(rows) != 0 {
			t.Fatalf("stale group list = %+v,%v", rows, err)
		}
		if _, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, printed, true, session); err == nil {
			t.Fatal("a stale group approved a native key")
		}
		f.directory.Set(approversGroup, groupMember, secondMember)
		rows, err = m.PendingForApprover(t.Context(), groupMember, PendingStates{Pending: true})
		if err != nil || len(rows) != 1 || !slices.Equal(rows[0].Identifiers, []string{"TEAM_KEY"}) {
			t.Fatalf("fresh group list = %+v,%v", rows, err)
		}
		if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, printed, true, session); err != nil || d.GrantID != "" || d.Key.Actor != record.HumanActor(groupMember) {
			t.Fatalf("group's independent decision = %+v,%v", d, err)
		}
	})
	t.Run("shared-responsibility-is-not-authority", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", "SHARED_KEY")
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true})
		if err != nil || len(rows) != 1 || len(rows[0].Identifiers) != 2 {
			t.Fatalf("responsible person's list = %+v,%v", rows, err)
		}
		rows, err = m.PendingForApprover(t.Context(), otherPerson, PendingStates{Pending: true})
		if err != nil || len(rows) != 0 {
			t.Fatalf("unrelated person's shared notification = %+v,%v", rows, err)
		}
		requireOwnKeyRecord(t, m, r, otherPerson, "SHARED_KEY", "DEEL_API_KEY", true)
		session, err := m.signInToThePage(t.Context(), otherPerson)
		if err != nil {
			t.Fatal(err)
		}
		if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "SHARED_KEY"), true, session); err != nil || d.GrantID != "" {
			t.Fatalf("shared decision by a non-responsible person = %+v,%v", d, err)
		}
	})
	t.Run("page-private-companion-and-shared-fallback", func(t *testing.T) {
		m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		m.Judge = func(PendingRequest) {}
		retag(t, m,
			policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierJudge, "own-value"), 900, "ordinary"),
			policytest.Judged(taggedSecret("SHARED_KEY", policy.OwnerShared, policy.TierJudge, teamProject, "shared-value"), 900, "ordinary"))
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", "SHARED_KEY")
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		answerFrom(t, m, dispatchRows(privateTeam(insider)))
		requireOwnKeyRecord(t, m, r, fixtureOperator, "DEEL_API_KEY", "SHARED_KEY", true)
		requireOwnKeyRecord(t, m, r, insider, "SHARED_KEY", "DEEL_API_KEY", true)
		rows, err := m.PendingForApprover(t.Context(), insider, PendingStates{Pending: true})
		if err != nil || len(rows) != 1 || !slices.Equal(rows[0].Identifiers, []string{"SHARED_KEY"}) {
			t.Fatalf("shared private-project fallback = %+v,%v", rows, err)
		}
		if _, err := m.ReadRecordFor(t.Context(), *r.RecordID, outsider); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("private native record to outsider = %v", err)
		}
	})
}

func TestAnOwnerListsAndRevokesItsJudgedGrants(t *testing.T) {
	t.Parallel()
	for _, own := range []string{"DEEL_API_KEY", secondJudgeKey} {
		t.Run("own-subset/"+own, func(t *testing.T) {
			m, _, _ := newScopedFixture(t)
			retag(t, m, policytest.Secret("NATIVE_AUTO", policy.OwnerShared, policy.TierAgent, "auto-value"))
			enr, key := newEnrollment(t, m.Store, "session", "requester-"+t.Name(), new(outsider), nil)
			r, grant := scopedGrant(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey, "NATIVE_AUTO")
			companion, login := secondJudgeKey, fixtureOperator
			if own == secondJudgeKey {
				companion, login = "DEEL_API_KEY", otherPerson
			}
			otherEnr, otherKey := newEnrollment(t, m.Store, "session", "other-"+t.Name(), new(outsider), nil)
			other, otherGrant := scopedGrant(t, m, otherEnr, otherKey, companion)
			before, otherBefore := keyState(t, m, r), keyState(t, m, other)
			rows, err := m.GrantsForApprover(t.Context(), login)
			i := slices.IndexFunc(rows, func(g ApproverGrant) bool { return g.GrantID == grant })
			if err != nil || i < 0 || !slices.Equal(rows[i].Names, []string{own}) || !slices.Equal(rows[i].RevokeNames, []string{own}) || rows[i].RevokeWhole || len(rows[i].Keys) != 1 || rows[i].Keys[0].Actor != record.JudgeActor(judgeModel) {
				t.Fatalf("owner's aggregate grant = %+v,%v", rows, err)
			}
			operated, err := m.GrantsForApprover(t.Context(), outsider)
			i = slices.IndexFunc(operated, func(g ApproverGrant) bool { return g.GrantID == grant })
			if err != nil || i < 0 || !operated[i].RevokeWhole || len(operated[i].Names) != 3 {
				t.Fatalf("operator's complete aggregate = %+v,%v", operated, err)
			}
			if err := m.RevokeByApprover(t.Context(), grant, login, record.HumanActor(login)); err != nil {
				t.Fatal(err)
			}
			after := keyState(t, m, r)
			for _, k := range after.Keys {
				original := before.Keys[keyIndex(before, k.Name)]
				if k.Name == own {
					if k.RevokedAt == nil || k.RevokedBy != record.HumanActor(login) {
						t.Fatalf("owner's scoped revocation = %+v", k)
					}
					k.RevokedAt, k.RevokedBy = nil, ""
				}
				if !reflect.DeepEqual(original, k) {
					t.Fatalf("revocation replaced positive decision or companion: before %+v, after %+v", original, k)
				}
			}
			if !grantRevoked(t, m, grant) || grantRevoked(t, m, otherGrant) || !reflect.DeepEqual(otherBefore, keyState(t, m, other)) {
				t.Fatal("revocation failed to stop its aggregate alone")
			}
			var withholds, ownEvents, companionEvents int
			if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from withheld_secrets),(select count(*) from credential_request_events where record_id=$1 and event='revoked'),(select count(*) from credential_request_events where record_id=$2 and event='revoked')`, before.Keys[keyIndex(before, own)].RecordID, before.Keys[keyIndex(before, companion)].RecordID).Scan(&withholds, &ownEvents, &companionEvents); err != nil || withholds != 0 || ownEvents != 1 || companionEvents != 0 {
				t.Fatalf("withholds/scoped events = %d/%d/%d,%v", withholds, ownEvents, companionEvents, err)
			}
			if err := m.RevokeByApprover(t.Context(), grant, login, record.HumanActor(login)); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, keyState(t, m, r)) {
				t.Fatal("a repeated revoke replaced its first scoped fact")
			}
		})
	}
	t.Run("group-stale-judge-is-not-a-member", func(t *testing.T) {
		f := newGroupFixture(t)
		f.m.Judge = func(PendingRequest) {}
		policytest.JudgeTags(t, f.local, f.m.Policy, "TEAM_KEY", 900, "ordinary")
		_, grant := scopedGrant(t, f.m, f.asker, f.askerKey, "TEAM_KEY")
		f.directory.MarkStale(approversGroup)
		rows, err := f.m.GrantsForApprover(t.Context(), groupMember)
		if err != nil || len(rows) != 1 || rows[0].Keys[0].Actor != record.JudgeActor(judgeModel) {
			t.Fatalf("stale group's judged grant = %+v,%v", rows, err)
		}
		if err := f.m.RevokeByApprover(t.Context(), grant, groupOutsider, record.HumanActor(groupOutsider)); !errors.Is(err, ErrNotApprover) {
			t.Fatalf("non-member revoke = %v", err)
		}
		if err := f.m.RevokeByApprover(t.Context(), grant, groupMember, record.HumanActor(groupMember)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("operator-whole-grant-and-withhold", func(t *testing.T) {
		m, _, _ := newScopedFixture(t)
		retag(t, m, policytest.Secret("NATIVE_AUTO", policy.OwnerShared, policy.TierAgent, "auto-value"))
		enr, key := newEnrollment(t, m.Store, "session", "op-withhold-"+t.Name(), new(outsider), nil)
		autoOnly, err := m.Create(t.Context(), enr, signRequest(t, m, key, "auto only", "NATIVE_AUTO"), "")
		if err != nil || autoOnly.GrantID == nil {
			t.Fatalf("auto grant = %+v,%v", autoOnly, err)
		}
		r, grant := scopedGrant(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey, "NATIVE_AUTO")
		before := keyState(t, m, r)
		if err := m.RevokeByApprover(t.Context(), grant, outsider, record.HumanActor(outsider)); err != nil {
			t.Fatal(err)
		}
		if !grantRevoked(t, m, grant) || !grantRevoked(t, m, *autoOnly.GrantID) {
			t.Fatal("operator revoke did not stop the aggregate grant and withhold its automatic source")
		}
		if !reflect.DeepEqual(before, keyState(t, m, r)) {
			t.Fatal("operator revoke mutated owners' scoped key decisions")
		}
		var withholds int
		if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from withheld_secrets where enrollment_id=$1 and name='NATIVE_AUTO'`, enr).Scan(&withholds); err != nil || withholds != 1 {
			t.Fatalf("withheld automatic rows = %d,%v", withholds, err)
		}
	})
}

// TestAPerKeyGrantListsSharedKeysOnlyToItsCurrentOperator keeps the list's relationship rule
// separate from revocation by id, including when an owned key admits a grant with a shared sibling.
// Removing the pod mapping removes its operator view but must leave its key owner's view intact.
func TestAPerKeyGrantListsSharedKeysOnlyToItsCurrentOperator(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	m.PodOperators = map[string]string{samisPod.account: samisPod.person}
	enr, key := samisPod.enroll(t, m.Store, "per-key-list-"+t.Name())
	_, grant := scopedGrant(t, m, enr, key, "DEEL_API_KEY", "SHARED_KEY")
	listed := func(login string, names []string, whole bool) {
		t.Helper()
		rows, err := m.GrantsForApprover(t.Context(), login)
		if err != nil {
			t.Fatalf("GrantsForApprover(%s): %v", login, err)
		}
		if len(names) == 0 {
			if len(rows) != 0 {
				t.Fatalf("unrelated person's grant list = %+v; want no shared-key grant", rows)
			}
			return
		}
		if len(rows) != 1 || rows[0].GrantID != grant || !slices.Equal(rows[0].Names, names) || len(rows[0].Keys) != len(names) || rows[0].RevokeWhole != whole {
			t.Fatalf("related person's grant list = %+v; want keys %v, revoke-whole=%v", rows, names, whole)
		}
		if !whole && !slices.Equal(rows[0].RevokeNames, names) {
			t.Fatalf("owner's revoke names = %v; want %v", rows[0].RevokeNames, names)
		}
	}
	listed(fixtureOperator, []string{"DEEL_API_KEY", "SHARED_KEY"}, true)
	listed(otherPerson, nil, false)
	delete(m.PodOperators, samisPod.account)
	listed(fixtureOperator, []string{"DEEL_API_KEY"}, false)
	listed(otherPerson, nil, false)
}

func TestScopedRevokeGuardMissRollsBackEveryChange(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	const laterOwnKey = "EXTRA_OWN_KEY"
	retag(t, m, policytest.Judged(policytest.Secret(laterOwnKey, fixtureOperator, policy.TierJudge, "extra-own-value"), 900, "ordinary"))
	enr, key := newEnrollment(t, m.Store, "session", "guarded-revoke-"+t.Name(), new(outsider), nil)
	r, grant := scopedGrant(t, m, enr, key, "DEEL_API_KEY", laterOwnKey, secondJudgeKey)
	listed, err := m.GrantsForApprover(t.Context(), fixtureOperator)
	if err != nil || len(listed) != 1 || listed[0].GrantID != grant || !slices.Equal(listed[0].RevokeNames, []string{"DEEL_API_KEY", laterOwnKey}) {
		t.Fatalf("owner's grant before revoke = %+v,%v", listed, err)
	}
	// The first owned key's revocation reaches its event, row and audit.
	// Suppressing the second key's update must roll all of those back too.
	if _, err := m.Store.Pool.Exec(t.Context(), `create function skip_key_revocation() returns trigger language plpgsql as $$ begin return null; end $$;
		create trigger skip_key_revocation before update of key_revoked_at on request_secrets
		for each row when (old.name = 'EXTRA_OWN_KEY') execute function skip_key_revocation()`); err != nil {
		t.Fatal(err)
	}
	if tag, err := m.Store.Pool.Exec(t.Context(), `update request_secrets set key_revoked_at=key_revoked_at where request_id=$1 and name=$2`, r.ID, laterOwnKey); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("trigger's guarded update changed %d rows,%v; want none", tag.RowsAffected(), err)
	}
	before, committed := keyState(t, m, r), committedOf(t, m)
	if err := m.RevokeByApprover(t.Context(), grant, fixtureOperator, record.HumanActor(fixtureOperator)); !errors.Is(err, ErrTerminal) {
		t.Fatalf("guarded no-row scoped revoke = %v; want %v", err, ErrTerminal)
	}
	if after := committedOf(t, m); after != committed {
		t.Fatalf("failed revoke leaked an event, audit or grant change: before=%+v after=%+v", committed, after)
	}
	if after := keyState(t, m, r); !reflect.DeepEqual(after, before) {
		t.Fatalf("failed revoke changed an owned or companion key: before=%+v after=%+v", before, after)
	}
	if grantRevoked(t, m, grant) {
		t.Fatal("failed revoke stopped the aggregate grant")
	}
	if after, err := m.GrantsForApprover(t.Context(), fixtureOperator); err != nil || !reflect.DeepEqual(after, listed) {
		t.Fatalf("owner's grant changed after an unsuccessful revoke: before=%+v after=%+v,%v", listed, after, err)
	}
	if _, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); err != nil {
		t.Fatalf("failed revoke made the aggregate grant unusable: %v", err)
	}
}

func TestNativeKeyViewsRespectMemberStanding(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"owner", "group", "shared"} {
		for _, kind := range []string{projectaccess.MemberRestricted, "unknown-kind", projectaccess.MemberFull} {
			t.Run(arm+"/"+kind, func(t *testing.T) {
				f := newGroupFixture(t)
				m := f.m
				m.Judge = func(PendingRequest) {}
				owner := guestMember
				if arm == "group" {
					owner = approversForm
					f.directory.Set(approversGroup, guestMember)
				} else if arm == "shared" {
					owner = policy.OwnerShared
				}
				retag(t, m, policytest.Judged(policytest.Secret("TEAM_KEY", owner, policy.TierJudge, "team-value"), 900, "ordinary"))
				askEnr := func(tag string) (string, *ecdsa.PrivateKey) {
					if arm == "shared" {
						return newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, tag+"-"+t.Name())
					}
					return newEnrollment(t, m.Store, "session", tag+"-"+t.Name(), new(groupAsker), nil)
				}
				if arm == "shared" {
					m.ServicesByAccount = map[string]string{fixtureSubject: fixtureService}
				}
				grantEnr, grantKey := askEnr("grant")
				_, grant := scopedGrant(t, m, grantEnr, grantKey, "TEAM_KEY")
				enr, key := askEnr("pending")
				r := scopedPending(t, m, enr, key, "TEAM_KEY")
				if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
					t.Fatal(err)
				}
				expEnr, expKey := askEnr("expired")
				expired := scopedPending(t, m, expEnr, expKey, "TEAM_KEY")
				pastDeadline(t, m, expired.ID)
				dispatch := projectaccesstest.NewServer(t, nil, map[string]string{guestMember: kind, groupAsker: projectaccess.MemberFull})
				m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
				full := kind == projectaccess.MemberFull
				for _, states := range []PendingStates{{Pending: true}, {Expired: true}} {
					rows, err := m.PendingForApprover(t.Context(), guestMember, states)
					want := 0
					if full {
						want = 1
					}
					if err != nil || len(rows) != want {
						t.Fatalf("native pending/expired list = %+v,%v; want %d", rows, err, want)
					}
				}
				// A shared key is listed only to its session's person; this service pod has none.
				// A full member's revoke by id below stays allowed even though their list is empty.
				grants, err := m.GrantsForApprover(t.Context(), guestMember)
				wantGrants := 0
				if full && arm != "shared" {
					wantGrants = 1
				}
				if err != nil || len(grants) != wantGrants {
					t.Fatalf("native grant list = %+v,%v; want %d", grants, err, wantGrants)
				}
				session, err := m.signInToThePage(t.Context(), guestMember)
				if err != nil {
					t.Fatal(err)
				}
				_, decideErr := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "TEAM_KEY"), true, session)
				_, dismissErr := m.Dismiss(t.Context(), *expired.RecordID, guestMember)
				revokeErr := m.RevokeByApprover(t.Context(), grant, guestMember, record.HumanActor(guestMember))
				for what, err := range map[string]error{"decision": decideErr, "dismissal": dismissErr, "revoke": revokeErr} {
					if full && err != nil || !full && err == nil {
						t.Fatalf("native %s = %v; full=%v", what, err, full)
					}
					if kind == "unknown-kind" && !errors.As(err, new(*projectaccess.MemberKindUncheckable)) {
						t.Fatalf("native %s unknown kind = %v", what, err)
					}
				}
				if !full && (grantRevoked(t, m, grant) || dismissals(t, m, *expired.RecordID) != 0 || keyState(t, m, r).Keys[0].Result != "pending") {
					t.Fatal("a refused native action changed state")
				}
			})
		}
		t.Run(arm+"/outage-revoke", func(t *testing.T) {
			f := newGroupFixture(t)
			m := f.m
			m.Judge = func(PendingRequest) {}
			owner := guestMember
			if arm == "group" {
				owner = approversForm
				f.directory.Set(approversGroup, guestMember)
			} else if arm == "shared" {
				owner = policy.OwnerShared
			}
			retag(t, m, policytest.Judged(policytest.Secret("TEAM_KEY", owner, policy.TierJudge, "team-value"), 900, "ordinary"))
			_, grant := scopedGrant(t, m, f.asker, f.askerKey, "TEAM_KEY")
			dispatch := projectaccesstest.NewServer(t, nil, nil)
			dispatch.SetDown(true)
			m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
			err := m.RevokeByApprover(t.Context(), grant, guestMember, record.HumanActor(guestMember))
			if arm == "owner" {
				if err != nil {
					t.Fatalf("named owner outage revoke = %v; want nil", err)
				}
				requireMemberKindUnchecked(t, m, grant, true)
				return
			}
			if !errors.As(err, new(*projectaccess.MemberKindUncheckable)) || grantRevoked(t, m, grant) {
				t.Fatalf("%s outage revoke = %v, revoked=%v; want MemberKindUncheckable and live grant", arm, err, grantRevoked(t, m, grant))
			}
		})
	}
}

func TestNativePendingQueryAvoidsSequentialScansOnRequestSecrets(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []struct{ name, types, query, args string }{
		{"nativePending", "text, text, text[]", pendingForApproverQuery,
			fmt.Sprintf("'nobody@example.com', '%s', array['%sapprovers@example.com']", record.AnyoneApprover, record.GroupPrefix)},
		{"nativePendingOrExpired", "text, text, text[], boolean, boolean", pendingOrExpiredForApproverQuery,
			fmt.Sprintf("'nobody@example.com', '%s', array['%sapprovers@example.com'], true, true", record.AnyoneApprover, record.GroupPrefix)},
	} {
		t.Run(statement.name, func(t *testing.T) {
			tx, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "prepare "+statement.name+" ("+statement.types+") as "+statement.query); err != nil {
				t.Fatal(err)
			}
			execute := "execute " + statement.name + "(" + statement.args + ")"
			for range 6 {
				if _, err := tx.Exec(ctx, execute); err != nil {
					t.Fatal(err)
				}
			}
			var planJSON []byte
			if err := tx.QueryRow(ctx, "explain (format json) "+execute).Scan(&planJSON); err != nil {
				t.Fatal(err)
			}
			var plans []struct {
				Plan json.RawMessage `json:"Plan"`
			}
			if err := json.Unmarshal(planJSON, &plans); err != nil || len(plans) != 1 {
				t.Fatalf("explain decode = %v, %d", err, len(plans))
			}
			for _, relation := range []string{"credential_requests", "credential_request_events", "credential_request_dismissals", "request_secrets"} {
				if explaintest.SeqScansRelation(t, plans[0].Plan, relation) {
					t.Fatalf("%s sequentially scans %s:\n%s", statement.name, relation, planJSON)
				}
			}
		})
	}
}

func TestNativePendingLeavesOutAnotherBrokerAndDismissesOwn(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	ctx := t.Context()
	current := m.Audience
	m.Audience = "https://other-broker.example"
	stale, err := m.Create(ctx, enr, signJudgeable(t, m, key, "asked on another broker", 600, "DEEL_API_KEY"), "")
	m.Audience = current
	if err != nil || stale.RecordID == nil {
		t.Fatalf("Create on other broker = %+v,%v", stale, err)
	}
	endHold(t, m, stale.ID)
	rows, err := m.PendingForApprover(ctx, fixtureOperator, PendingStates{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("other-broker native row listed = %+v,%v", rows, err)
	}
	pastDeadline(t, m, stale.ID)
	if _, err := m.Dismiss(ctx, *stale.RecordID, otherPerson); !errors.Is(err, record.ErrNotApprover) {
		t.Fatalf("wrong owner native dismiss = %v; want ErrNotApprover", err)
	}
	if d, err := m.Dismiss(ctx, *stale.RecordID, fixtureOperator); err != nil || !d.Wrote {
		t.Fatalf("owner native dismiss of other-broker expired request = %+v,%v", d, err)
	}
}

func TestNativeOwnerSeparatesModelReasonFromAdmissionError(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	enr, key := newEnrollment(t, m.Store, "session", "diagnostic-recovery", new(outsider), nil)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	own, companion := keyClaim(t, m, r, "DEEL_API_KEY"), keyClaim(t, m, r, secondJudgeKey)
	if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets(enrollment_id,name) values($1,$2)`, enr, secondJudgeKey); err != nil {
		t.Fatal(err)
	}
	// Obtain a real broker admission error naming the companion, then save a
	// paid one-key answer after that request-wide authority failure.
	_, failure := m.ApplyJudgeKeyResult(t.Context(), companion, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
	if failure == nil || !strings.Contains(failure.Error(), secondJudgeKey) {
		t.Fatalf("companion admission prerequisite = %v", failure)
	}
	const reason = "the model read only the admitted key's guidance"
	answer := JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: reason}
	if _, err := m.SaveJudgeKeyEvidence(t.Context(), own, answer, failure.Error()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, fmt.Sprintf("%s: %s; %s: no verdict", own.Name, failure.Error(), companion.Name), false); err != nil {
		t.Fatal(err)
	}
	before := keyState(t, m, r)
	m = restartedScoped(m)
	detail, err := m.ReadRecordFor(t.Context(), *r.RecordID, fixtureOperator)
	if err != nil || len(detail.Keys) != 1 || detail.Keys[0].Reason != reason || detail.Keys[0].Error != "" || detail.Keys[0].HandoverReason != "" {
		t.Fatalf("restarted owner diagnostic projection = %+v,%v", detail, err)
	}
	raw, err := json.Marshal(detail)
	if err != nil || strings.Contains(string(raw), secondJudgeKey) {
		t.Fatalf("owner's record disclosed companion evidence: %s,%v", raw, err)
	}
	pending, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true})
	if err != nil || len(pending) != 1 || len(pending[0].Keys) != 1 || pending[0].Keys[0].Reason != reason ||
		pending[0].Keys[0].Error != "" || pending[0].Keys[0].HandoverReason != "" {
		t.Fatalf("owner's pending evidence = %+v,%v", pending, err)
	}
	full, err := m.ReadRecord(t.Context(), *r.RecordID)
	if err != nil || len(full.Keys) != 2 {
		t.Fatalf("complete record = %+v,%v", full, err)
	}
	i := slices.IndexFunc(full.Keys, func(k wire.KeyDecisionResp) bool { return k.Name == own.Name })
	if i < 0 || full.Keys[i].Reason != reason || full.Keys[i].Error != failure.Error() || full.Keys[i].HandoverReason == "" {
		t.Fatalf("complete evidence changed: %+v", full.Keys)
	}
	var reasonScope, errorScope, auditedReason, auditedError string
	if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'reason_scope',detail->>'error_scope',detail->>'reason',detail->>'error' from audit where request_id=$1 and kind='request.judged' and detail->>'key'=$2`, r.ID, own.Name).
		Scan(&reasonScope, &errorScope, &auditedReason, &auditedError); err != nil || reasonScope != "key" || errorScope != "request" || auditedReason != reason || auditedError != failure.Error() {
		t.Fatalf("stored diagnostic provenance = %s/%s %q/%q,%v", reasonScope, errorScope, auditedReason, auditedError, err)
	}
	if after := keyState(t, m, r); !reflect.DeepEqual(before, after) {
		t.Fatal("owner projection or restart changed stored key evidence")
	}
	for _, owner := range []struct{ name, login string }{{"DEEL_API_KEY", fixtureOperator}, {secondJudgeKey, otherPerson}} {
		session, err := m.signInToThePage(t.Context(), owner.login)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, owner.name), true, session); err != nil {
			t.Fatal(err)
		}
	}
	grants, err := m.GrantsForApprover(t.Context(), fixtureOperator)
	if err != nil || len(grants) != 1 || len(grants[0].Keys) != 1 || grants[0].Keys[0].Reason != reason ||
		grants[0].Keys[0].Error != "" || grants[0].Keys[0].HandoverReason != "" {
		t.Fatalf("owner's recovered grant evidence = %+v,%v", grants, err)
	}
}

func TestNativeOwnerRequiresRecordedDiagnosticProvenance(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	enr, key := newEnrollment(t, m.Store, "session", "historic-diagnostics", new(outsider), nil)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	claim := keyClaim(t, m, r, "DEEL_API_KEY")
	state := keyState(t, m, r)
	const reason = "a whole-request check named " + secondJudgeKey
	const keyError = secondJudgeKey + " could not be admitted"
	// Model an earlier native writer: the evidence and audit were durable,
	// but its audit had no diagnostic-scope members. Do not rewrite that audit.
	_, err := m.keyedTx(t.Context(), state, nil, []string{claim.Name}, keyedFacts{}, func(tx pgx.Tx, s *KeyRequestState, _ bool) (KeyDecision, error) {
		k, err := matchingJudgeKey(t.Context(), tx, s, claim)
		if err != nil {
			return KeyDecision{}, err
		}
		answer := JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Reason: reason, Error: keyError}
		if err := writeJudgeEvidence(t.Context(), tx, s, k, answer, ""); err != nil {
			return KeyDecision{}, err
		}
		err = audit(t.Context(), tx, judgedKind, s.EnrollmentID, s.RequestID, nil, record.JudgeActor(judgeModel),
			auditDetail{"key": k.Name, "attempt_id": k.AttemptID, "reason": k.Reason, "error": k.Error})
		return KeyDecision{Key: *k}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "DEEL_API_KEY: "+keyError, false); err != nil {
		t.Fatal(err)
	}
	detail, err := m.ReadRecordFor(t.Context(), *r.RecordID, fixtureOperator)
	if err != nil || len(detail.Keys) != 1 || detail.Keys[0].Reason != "" || detail.Keys[0].Error != "" || detail.Keys[0].HandoverReason != "" {
		t.Fatalf("unproven historic diagnostics reached an owner: %+v,%v", detail, err)
	}
	raw, err := json.Marshal(detail)
	if err != nil || strings.Contains(string(raw), secondJudgeKey) {
		t.Fatalf("historic owner projection disclosed its companion: %s,%v", raw, err)
	}
	full, err := m.ReadRecord(t.Context(), *r.RecordID)
	i := slices.IndexFunc(full.Keys, func(k wire.KeyDecisionResp) bool { return k.Name == claim.Name })
	if err != nil || i < 0 || full.Keys[i].Reason != reason || full.Keys[i].Error != keyError {
		t.Fatalf("historic full evidence changed: %+v,%v", full.Keys, err)
	}
	var auditedReason, auditedError string
	var hasScope bool
	if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'reason',detail->>'error',detail ? 'reason_scope' or detail ? 'error_scope' from audit where request_id=$1 and kind='request.judged'`, r.ID).
		Scan(&auditedReason, &auditedError, &hasScope); err != nil || auditedReason != reason || auditedError != keyError || hasScope {
		t.Fatalf("historic audit was rewritten: %q/%q, scope=%v,%v", auditedReason, auditedError, hasScope, err)
	}
}

// TestAPerKeyGrantSignedForAnotherBrokerLeavesTheGrantListReadable: a per-key grant whose record
// this broker cannot verify (made while BROKER_PUBLIC_URL named another address, or by a second
// broker on the same database) does not take down the grant list of every person it is listed
// to. PendingForApprover leaves such a record out and lists the rest
// (TestNativePendingLeavesOutAnotherBrokerAndDismissesOwn); the grant list does too, so the
// key's owner and the session's operator can still list and revoke their other grants.
func TestAPerKeyGrantSignedForAnotherBrokerLeavesTheGrantListReadable(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	here, hereKey := newEnrollment(t, m.Store, "session", "here-"+t.Name(), new(outsider), nil)
	_, listed := scopedGrant(t, m, here, hereKey, "DEEL_API_KEY")

	there, thereKey := newEnrollment(t, m.Store, "session", "there-"+t.Name(), new(outsider), nil)
	current := m.Audience
	m.Audience = anotherBroker
	_, other := scopedGrant(t, m, there, thereKey, "DEEL_API_KEY")
	m.Audience = current

	// The key's owner (fixtureOperator, DEEL_API_KEY's approver) and the sessions' operator.
	for _, login := range []string{fixtureOperator, outsider} {
		rows, err := m.GrantsForApprover(t.Context(), login)
		if err != nil {
			t.Fatalf("GrantsForApprover(%s) beside the grant %s signed for %s = %v; want the list answered without that grant", login, other, anotherBroker, err)
		}
		if !slices.ContainsFunc(rows, func(g ApproverGrant) bool { return g.GrantID == listed }) {
			t.Fatalf("GrantsForApprover(%s) = %+v; want this broker's own grant %s on it", login, rows, listed)
		}
	}
}

// TestAPendingListWhoseKeyReadFailsAnswersTheFailure: a store that fails the read of a per-key
// request's key rows fails the pending list, as a failed read of the list's own rows does (GET
// /v1/pending answers it 500 and Dispatch's Inbox shows the failure). It never answers a list
// without the handed-over request, which the Inbox reads as nothing waiting for the person. Only
// a record that does not verify for this broker is left out. The fault is a column only
// ReadKeyRequest selects, renamed in this test's own database.
func TestAPendingListWhoseKeyReadFailsAnswersTheFailure(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	enr, key := newEnrollment(t, m.Store, "session", "unread-"+t.Name(), new(outsider), nil)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true})
	if err != nil || len(rows) != 1 || rows[0].RecordID != *r.RecordID {
		t.Fatalf("handed-over owner's list = %+v, %v; want the request: the test is blind", rows, err)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `alter table request_secrets rename column judge_reason to judge_reason_unread`); err != nil {
		t.Fatal(err)
	}
	rows, err = m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true})
	if err == nil {
		t.Fatalf("pending list whose key read failed = %+v, nil; want the read's failure, not a list that leaves out the handed-over request %s", rows, *r.RecordID)
	}
}

// TestAPendingListLogsAKeyItLeavesOutBesideAListedKey: a per-key request holds DEEL_API_KEY and
// TEAM_TOKEN, tagged TEAM, both the fixture's operator's and both handed over to them. Dispatch
// then answers nothing of TEAM, so the operator's list cannot say whether they may see TEAM_TOKEN:
// it lists the request with DEEL_API_KEY alone, failing closed for TEAM_TOKEN, and drops nothing
// in silence. One WARN line names the record, the key left off and the read's error, however often
// the list is read, as the list logs a whole-request row it leaves out (logRowUnanswered).
func TestAPendingListLogsAKeyItLeavesOutBesideAListedKey(t *testing.T) {
	t.Parallel()
	m, enr, key, dispatch := newProjectFixture(t, bound(), publicTeam)
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "ordinary")
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "TEAM_TOKEN", 900, "ordinary")
	m.Judge = func(PendingRequest) {}
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", "TEAM_TOKEN")
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true})
	if err != nil || len(rows) != 1 || !slices.Equal(rows[0].Identifiers, []string{"DEEL_API_KEY", "TEAM_TOKEN"}) {
		t.Fatalf("the owner's list while Dispatch answers = %+v, %v; want %s with both keys: the test is blind", rows, err, *r.RecordID)
	}
	dispatch.SetProjectsDown(true)
	m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	capture := captureRecords(m)
	for range 2 {
		rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true})
		if err != nil || len(rows) != 1 || rows[0].RecordID != *r.RecordID || !slices.Equal(rows[0].Identifiers, []string{"DEEL_API_KEY"}) {
			t.Fatalf("the owner's list while Dispatch answers nothing of TEAM = %+v, %v; want %s listed with DEEL_API_KEY alone", rows, err, *r.RecordID)
		}
	}
	lines := linesOf(capture, rowUnansweredMessage)
	if len(lines) != 1 || lines[0]["level"] != slog.LevelWarn.String() || lines[0]["record"] != *r.RecordID || lines[0]["key"] != "TEAM_TOKEN" || lines[0]["error"] == "" {
		t.Fatalf("%q lines after two lists = %v; want one WARN naming record %s, key TEAM_TOKEN and the read's error", rowUnansweredMessage, lines, *r.RecordID)
	}
}

// TestAPerKeyGrantLeftOutOfTheGrantListIsLoggedOnce: the grant list that leaves out a per-key grant
// signed for another broker (TestAPerKeyGrantSignedForAnotherBrokerLeavesTheGrantListReadable)
// drops nothing in silence: one WARN line names the grant, its record and the reason, however
// often and by whomever the list is read, and this broker's own grant is listed each time.
func TestAPerKeyGrantLeftOutOfTheGrantListIsLoggedOnce(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	here, hereKey := newEnrollment(t, m.Store, "session", "here-"+t.Name(), new(outsider), nil)
	_, listed := scopedGrant(t, m, here, hereKey, "DEEL_API_KEY")
	there, thereKey := newEnrollment(t, m.Store, "session", "there-"+t.Name(), new(outsider), nil)
	current := m.Audience
	m.Audience = anotherBroker
	r, other := scopedGrant(t, m, there, thereKey, "DEEL_API_KEY")
	m.Audience = current
	capture := captureRecords(m)
	for range 2 {
		for _, login := range []string{fixtureOperator, outsider} {
			rows, err := m.GrantsForApprover(t.Context(), login)
			if err != nil || !slices.ContainsFunc(rows, func(g ApproverGrant) bool { return g.GrantID == listed }) ||
				slices.ContainsFunc(rows, func(g ApproverGrant) bool { return g.GrantID == other }) {
				t.Fatalf("GrantsForApprover(%s) = %+v, %v; want %s listed and %s, signed for %s, left out", login, rows, err, listed, other, anotherBroker)
			}
		}
	}
	lines := linesOf(capture, GrantLeftOutMessage)
	if len(lines) != 1 || lines[0]["level"] != slog.LevelWarn.String() || lines[0]["grant"] != other || lines[0]["record_id"] != *r.RecordID ||
		!strings.Contains(lines[0]["reason"], record.ErrAudienceMismatch.Error()) {
		t.Fatalf("%q lines after four lists = %v; want one WARN naming grant %s, record_id %s and the reason %q", GrantLeftOutMessage, lines, other, *r.RecordID, record.ErrAudienceMismatch)
	}
}

// TestAPendingListLeavesOutAPerKeyRequestWhoseKeysDoNotVerify: a per-key request whose key rows no
// longer match its signed parent (one of them gone) answers ErrGrantChainInvalid to every read of
// its keys. The pending list leaves out that request alone, with one WARN line naming it, and lists
// the rest, as it leaves out a whole-request record that does not verify
// (TestPendingForApproverLeavesOutARecordThatDoesNotVerify). Every other failed read of a request's
// keys fails the list (TestAPendingListWhoseKeyReadFailsAnswersTheFailure).
func TestAPendingListLeavesOutAPerKeyRequestWhoseKeysDoNotVerify(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	capture := captureRecords(m)
	var made []Request
	for _, box := range []string{"kept", "broken"} {
		enr, key := newEnrollment(t, m.Store, "session", box+"-"+t.Name(), new(outsider), nil)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		made = append(made, r)
	}
	kept, broken := *made[0].RecordID, *made[1].RecordID
	if _, err := m.Store.Pool.Exec(t.Context(), `delete from request_secrets where request_id=$1 and name=$2`, made[1].ID, secondJudgeKey); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReadKeyRequest(t.Context(), broken); !errors.Is(err, ErrGrantChainInvalid) {
		t.Fatalf("ReadKeyRequest of the request missing a key row = %v; want ErrGrantChainInvalid: the test is blind", err)
	}
	for range 2 {
		rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true})
		if err != nil || len(rows) != 1 || rows[0].RecordID != kept {
			t.Fatalf("PendingForApprover = %+v, %v; want only %s, never %s, whose keys do not verify", rows, err, kept, broken)
		}
	}
	lines := linesOf(capture, PendingLeftOutMessage)
	if len(lines) != 1 || lines[0]["level"] != slog.LevelWarn.String() || lines[0]["record_id"] != broken {
		t.Fatalf("%q lines after two lists = %v; want one WARN naming record_id %s", PendingLeftOutMessage, lines, broken)
	}
}

// TestAnOwnersDismissalLeavesACoOwnersExpiredRequestListed: an expired per-key request holds a key
// of fixtureOperator's and one of otherPerson's. fixtureOperator's dismissal takes it off their own
// list alone: otherPerson still lists it, with just their key, until they dismiss it too. A second
// dismissal by fixtureOperator answers their first unchanged. One dismissal for the whole record,
// as a whole-request record has, would take it off otherPerson's list with the first.
func TestAnOwnersDismissalLeavesACoOwnersExpiredRequestListed(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	enr, key := newEnrollment(t, m.Store, "session", "co-owned-"+t.Name(), new(outsider), nil)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	pastDeadline(t, m, r.ID)
	listed := func(login string) []string {
		t.Helper()
		rows, err := m.PendingForApprover(t.Context(), login, PendingStates{Pending: true, Expired: true})
		if err != nil {
			t.Fatalf("PendingForApprover(%s) = %v", login, err)
		}
		for _, row := range rows {
			if row.RecordID == *r.RecordID {
				if row.State != "expired" {
					t.Fatalf("%s's list holds the request as %q; want expired", login, row.State)
				}
				return row.Identifiers
			}
		}
		return nil
	}
	for login, own := range map[string]string{fixtureOperator: "DEEL_API_KEY", otherPerson: secondJudgeKey} {
		if got := listed(login); !slices.Equal(got, []string{own}) {
			t.Fatalf("%s's list before any dismissal holds %v of the expired request; want [%s]: the test is blind", login, got, own)
		}
	}
	first, err := m.Dismiss(t.Context(), *r.RecordID, fixtureOperator)
	if err != nil || !first.Wrote || first.RecordID != *r.RecordID || first.DismissedBy != record.CanonicalLogin(fixtureOperator) || first.DismissedAt.IsZero() {
		t.Fatalf("Dismiss by %s = %+v, %v; want this call's dismissal by them", fixtureOperator, first, err)
	}
	if got := listed(fixtureOperator); got != nil {
		t.Fatalf("%s's list after their dismissal holds %v of the request; want it gone", fixtureOperator, got)
	}
	if got := listed(otherPerson); !slices.Equal(got, []string{secondJudgeKey}) {
		t.Fatalf("%s's list after %s's dismissal holds %v of the request; want [%s], the key nobody of theirs dismissed", otherPerson, fixtureOperator, got, secondJudgeKey)
	}
	again, err := m.Dismiss(t.Context(), *r.RecordID, fixtureOperator)
	if err != nil || again.Wrote || again.DismissedBy != first.DismissedBy || !again.DismissedAt.Equal(first.DismissedAt) {
		t.Fatalf("a second Dismiss by %s = %+v, %v; want the first one's values %+v, written again by neither", fixtureOperator, again, err, first)
	}
	second, err := m.Dismiss(t.Context(), *r.RecordID, otherPerson)
	if err != nil || !second.Wrote || second.DismissedBy != record.CanonicalLogin(otherPerson) {
		t.Fatalf("Dismiss by %s = %+v, %v; want this call's dismissal by them", otherPerson, second, err)
	}
	if got := listed(otherPerson); got != nil {
		t.Fatalf("%s's list after their dismissal holds %v of the request; want it gone", otherPerson, got)
	}
}

// TestAGroupMembersDismissalOfAKeyIsTheGroups: an expired per-key request for a key whose approver
// is a group is dismissed for the group by one member, as a whole-request record is for its one
// approver: once groupMember dismisses it, secondMember's list no longer holds it either, and
// secondMember's own dismissal answers groupMember's unchanged.
func TestAGroupMembersDismissalOfAKeyIsTheGroups(t *testing.T) {
	t.Parallel()
	f := newGroupFixture(t)
	m := f.m
	m.Judge = func(PendingRequest) {}
	policytest.JudgeTags(t, f.local, m.Policy, "TEAM_KEY", 900, "ordinary")
	r := scopedPending(t, m, f.asker, f.askerKey, "TEAM_KEY")
	pastDeadline(t, m, r.ID)
	holds := func(login string) bool {
		t.Helper()
		rows, err := m.PendingForApprover(t.Context(), login, PendingStates{Expired: true})
		if err != nil {
			t.Fatalf("PendingForApprover(%s) = %v", login, err)
		}
		return slices.ContainsFunc(rows, func(p PendingSummary) bool { return p.RecordID == *r.RecordID })
	}
	for _, member := range []string{groupMember, secondMember} {
		if !holds(member) {
			t.Fatalf("%s's list before any dismissal does not hold the group's expired request: the test is blind", member)
		}
	}
	first, err := m.Dismiss(t.Context(), *r.RecordID, groupMember)
	if err != nil || !first.Wrote || first.DismissedBy != groupMember {
		t.Fatalf("Dismiss by %s = %+v, %v; want this call's dismissal by them", groupMember, first, err)
	}
	for _, member := range []string{groupMember, secondMember} {
		if holds(member) {
			t.Fatalf("%s's list after %s's dismissal of the group's key still holds the request", member, groupMember)
		}
	}
	again, err := m.Dismiss(t.Context(), *r.RecordID, secondMember)
	if err != nil || again.Wrote || again.DismissedBy != groupMember || !again.DismissedAt.Equal(first.DismissedAt) {
		t.Fatalf("Dismiss by %s after %s = %+v, %v; want %s's dismissal %+v", secondMember, groupMember, again, err, groupMember, first)
	}
}

// TestAHandedOverSharedKeyIsListedForItsResponsiblePersonAlone: a per-key request for a shared key,
// whose approver is anyone, from a session whose responsible person is outsider, is handed over to
// a person. GET /v1/pending lists it for outsider, whom the key's row names (key_notify, as a
// whole-request record's notify names them), and for no other person who may see it. The list
// says whose Inbox holds the key, not who may decide it: otherPerson, whose list does not hold it,
// still approves it on the page. A list that holds the key for everyone fails here.
func TestAHandedOverSharedKeyIsListedForItsResponsiblePersonAlone(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	enr, key := newEnrollment(t, m.Store, "session", "shared-"+t.Name(), new(outsider), nil)
	r := scopedPending(t, m, enr, key, "SHARED_KEY")
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	if s := keyState(t, m, r); s.Keys[0].Approver != record.AnyoneApprover || s.Keys[0].Notify != record.CanonicalLogin(outsider) || !s.PersonControls("SHARED_KEY") {
		t.Fatalf("handed-over shared key = %+v; want anyone's to decide, naming %s responsible, in a person's hands", s.Keys[0], outsider)
	}
	holds := func(rows []PendingSummary) bool {
		return slices.ContainsFunc(rows, func(p PendingSummary) bool { return p.RecordID == *r.RecordID })
	}
	for _, states := range []PendingStates{{}, {Pending: true}, {Pending: true, Expired: true}} {
		rows, err := m.PendingForApprover(t.Context(), outsider, states)
		if err != nil || len(rows) != 1 || rows[0].RecordID != *r.RecordID || !slices.Equal(rows[0].Identifiers, []string{"SHARED_KEY"}) {
			t.Fatalf("PendingForApprover(%s, %+v) = %+v, %v; want the shared key's request, which names them responsible", outsider, states, rows, err)
		}
		for _, other := range []string{otherPerson, fixtureOperator} {
			if rows, err := m.PendingForApprover(t.Context(), other, states); err != nil || holds(rows) {
				t.Fatalf("PendingForApprover(%s, %+v) = %+v, %v; want no %s, whose responsible person %s may see it", other, states, rows, err, *r.RecordID, outsider)
			}
		}
	}
	session, err := m.signInToThePage(t.Context(), otherPerson)
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "SHARED_KEY"), true, session)
	if err != nil || d.GrantID == "" || d.Key.Actor != record.HumanActor(otherPerson) {
		t.Fatalf("%s's approval of the shared key on the page = %+v, %v; want it granted by them", otherPerson, d, err)
	}
}

// spentFallbackClock is the real clock but for a pending list's clock of the rows another person
// is responsible for (listFallbackBound), which it hands out already run out, as a list finds it
// once slow reads of earlier such rows have spent it.
type spentFallbackClock struct{ clock.Clock }

func (c spentFallbackClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d == listFallbackBound {
		return context.WithDeadline(ctx, time.Now().Add(-time.Second))
	}
	return c.Clock.WithTimeout(ctx, d)
}

// TestAPerKeyRowWhoseSharedKeyTheFallbackClockLeftUnreadIsCountedAndTheListGoesOn: a handed-over
// per-key request for a shared key names outsider responsible (key_notify), so fixtureOperator's
// list reads that key on the clock of the rows another person is responsible for
// (listedInStead), as it reads a whole-request row in the same place. Once that clock has run
// out the key is left unread, and the row, with no other key listed, is left off and counted in
// the list's one line (logFallbackCut), as such a whole-request row is; the list goes on and
// answers fixtureOperator's own per-key request. A list that answered the clock's error for the
// row failed every reader it reached, one slow Dispatch read emptying their Inbox.
func TestAPerKeyRowWhoseSharedKeyTheFallbackClockLeftUnreadIsCountedAndTheListGoesOn(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	sharedEnr, sharedKey := newEnrollment(t, m.Store, "session", "shared-"+t.Name(), new(outsider), nil)
	cut := scopedPending(t, m, sharedEnr, sharedKey, "SHARED_KEY")
	ownEnr, ownKey := newEnrollment(t, m.Store, "session", "own-"+t.Name(), new(outsider), nil)
	listed := scopedPending(t, m, ownEnr, ownKey, "DEEL_API_KEY")
	for _, r := range []Request{cut, listed} {
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{})
	if err != nil || len(rows) != 1 || rows[0].RecordID != *listed.RecordID {
		t.Fatalf("PendingForApprover(%s) = %+v, %v; want %s alone, the shared key's responsible person %s seeing %s: the test is blind", fixtureOperator, rows, err, *listed.RecordID, outsider, *cut.RecordID)
	}
	capture := captureRecords(m)
	m.Clock = spentFallbackClock{clock.Real()}
	rows, err = m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{})
	if err != nil || len(rows) != 1 || rows[0].RecordID != *listed.RecordID {
		t.Fatalf("PendingForApprover(%s) once the fallback clock ran out = %+v, %v; want %s listed and %s, whose shared key the clock left unread, left off", fixtureOperator, rows, err, *listed.RecordID, *cut.RecordID)
	}
	lines := linesOf(capture, fallbackCutMessage)
	if len(lines) != 1 || lines[0]["rows"] != "1" || lines[0]["reader"] != record.CanonicalLogin(fixtureOperator) || lines[0]["level"] != slog.LevelWarn.String() {
		t.Fatalf("%q lines = %v; want one WARN for reader %s counting one row", fallbackCutMessage, lines, fixtureOperator)
	}
	wantNoLine(t, capture, rowUnansweredMessage, fallbackUnreadMessage)
}

// TestAPendingListReadsAnotherPersonsRowBesideAPerKeyRowWithNoRace: fixtureOperator's list holds
// a whole-request row for a shared human-tier secret that names outsider responsible, which the
// list reads on its goroutine for such rows (listedInStead), beside a per-key request of
// fixtureOperator's own, whose read fills its row's names and keys (scopedPendingSummary) on a
// goroutine of its own. The first goroutine reads only the rows it was handed, so under the race
// detector no read of it meets the per-key read's writes; a goroutine that copied every row of
// the list while the per-key read wrote to one of them is a data race, which `go test -race`
// reports and fails this test on. The test holds the first goroutine for a while once it has read
// the shared row (testRowRead, which sleeps and so orders nothing): a goroutine that ends at once
// releases the list's slot before the per-key read starts, which orders its reads before that
// read's writes and hides the race from the detector. The list holds the per-key row alone each
// time: outsider may see the shared row.
func TestAPendingListReadsAnotherPersonsRowBesideAPerKeyRowWithNoRace(t *testing.T) {
	t.Parallel()
	m, _, _ := newScopedFixture(t)
	retag(t, m, policytest.Secret("TEAM_SHARED_KEY", policy.OwnerShared, policy.TierHuman, "team-shared-v1"))
	otherEnr, otherKey := newEnrollment(t, m.Store, "session", "other-"+t.Name(), new(outsider), nil)
	whole, err := m.Create(t.Context(), otherEnr, signRequest(t, m, otherKey, "share the team key", "TEAM_SHARED_KEY"), "")
	if err != nil || whole.State != "pending" || whole.RecordID == nil {
		t.Fatalf("Create(TEAM_SHARED_KEY) = %+v, %v; want it pending", whole, err)
	}
	ownEnr, ownKey := newEnrollment(t, m.Store, "session", "own-"+t.Name(), new(outsider), nil)
	perKey := scopedPending(t, m, ownEnr, ownKey, "DEEL_API_KEY")
	if _, err := m.HandOverJudgeKeys(t.Context(), *perKey.RecordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	held := *whole.RecordID
	m.testRowRead = func(_, row string, _ bool, _ error) {
		if row == held {
			time.Sleep(200 * time.Millisecond)
		}
	}
	for range 3 {
		rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{})
		if err != nil || len(rows) != 1 || rows[0].RecordID != *perKey.RecordID || !slices.Equal(rows[0].Identifiers, []string{"DEEL_API_KEY"}) {
			t.Fatalf("PendingForApprover(%s) = %+v, %v; want %s alone, holding DEEL_API_KEY, and not %s, which its responsible person %s may see", fixtureOperator, rows, err, *perKey.RecordID, *whole.RecordID, outsider)
		}
	}
}
