package intake

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The rule of who approved reads Dispatch's record of the review, never its reason: a review is
// Dispatch's carry of an earlier approval where its `carries_version` is set, whatever its reason
// says, so the words of a carry's reason with the key present and null, or with no key at all (a
// review stored before Dispatch recorded carries), are no carry, and a carry whose reason says
// anything else is one. An approval opens a gate where its actor is a
// `user` that names an id and its kind is `person` or absent, the default of Dispatch's column;
// any other kind, the empty one a null or no string reads as among them, opens nothing, and so does
// a `user` with no id, which names no person. A person's own approval (PersonApproval), the one
// that can queue a root in backlog or icebox, is one that opens and is no carry.
func TestTheRuleOfWhoApprovedReadsDispatchsRecordNotTheReason(t *testing.T) {
	t.Parallel()
	smoke := dispatch.Actor{Kind: "user", ID: "smoke"}
	const carryWords = "Carried forward from the approval of version 1: the server-owned attributes of its ask blocks, which hold no answer, were the whole change since it."
	for _, tc := range []struct {
		name                    string
		review                  DispatchArtifact
		opens, carry, ownAndNew bool
	}{
		{name: "the words of a carry with carries_version present and null are no carry",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, Reason: carryWords, ReviewKind: new("person"), CarryKnown: true},
			opens:  true, ownAndNew: true},
		{name: "the words of a carry with no carries_version key are no carry",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, Reason: carryWords, ReviewKind: new("person")},
			opens:  true, ownAndNew: true},
		{name: "other words with carries_version set are a carry",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, Reason: "Approved", ReviewKind: new("person"), CarriesVersion: new(1), CarryKnown: true},
			opens:  true, carry: true},
		{name: "a user's approval with no kind key opens",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, CarryKnown: true},
			opens:  true, ownAndNew: true},
		{name: "a user's approval of kind person opens",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new("person"), CarryKnown: true},
			opens:  true, ownAndNew: true},
		{name: "a user's approval of a kind present and empty opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new(""), CarryKnown: true}},
		{name: "a user's approval of kind plan_review opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new("plan_review"), CarryKnown: true}},
		{name: "a user's approval of another kind opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new("reviewer"), CarryKnown: true}},
		{name: "an approval by a user with an empty id opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: dispatch.Actor{Kind: "user"}, ReviewKind: new("person"), CarryKnown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.review.OpensGate(); got != tc.opens {
				t.Errorf("OpensGate() = %t, want %t", got, tc.opens)
			}
			if got := tc.review.Carry(); got != tc.carry {
				t.Errorf("Carry() = %t, want %t", got, tc.carry)
			}
			if got := tc.review.PersonApproval(); got != tc.ownAndNew {
				t.Errorf("PersonApproval() = %t, want %t: a person's own approval is one that opens and is no carry", got, tc.ownAndNew)
			}
		})
	}
}

func TestApplyHandlersCarriesTheStartedRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		roles [][]claim.Role
		want  []claim.Role
	}{
		{name: "no start", roles: [][]claim.Role{nil, nil}},
		{name: "the first start survives later handlers", roles: [][]claim.Role{nil, {claim.RoleImplementer}, nil, {claim.RoleTester}},
			want: []claim.Role{claim.RoleImplementer}},
		{name: "the roles of a join stay one list", roles: [][]claim.Role{{claim.RoleTester, claim.RoleReviewer}, {claim.RoleImplementer}},
			want: []claim.Role{claim.RoleTester, claim.RoleReviewer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handlers := make([]Handler, len(tc.roles))
			for i, roles := range tc.roles {
				handlers[i] = handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{Started: roles}, nil })
			}
			got, err := ApplyHandlers(t.Context(), nil, HandoffComplete{}, handlers)
			if err != nil || !slices.Equal(got.Started, tc.want) {
				t.Fatalf("ApplyHandlers = started %v, error %v; want %v and no error", got.Started, err, tc.want)
			}
		})
	}
}
