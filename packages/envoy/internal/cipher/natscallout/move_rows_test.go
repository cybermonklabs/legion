//go:build unix

package natscallout

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// declaredLayout is step's declaration with no inputs, as the auth service builds it.
func declaredLayout(t testing.TB, step natslayout.Step) natslayout.Layout {
	t.Helper()
	layout, err := natslayout.Declared(step, natslayout.Inputs{})
	require.NoError(t, err)
	return layout
}

// noTagOperatorGrant is the grant the operator's user service is answered with in phase from a
// server with no step tag: the phase's grant, and while held, as its one addition, the source rows
// of the first hold's moves out of the global account that Operator(held) lacks.
func noTagOperatorGrant(t testing.TB, phase natsgrant.OperatorPhase) natsgrant.Permissions {
	t.Helper()
	grant := natsgrant.Operator(phase)
	if phase != natsgrant.OperatorPhaseHeld {
		return grant
	}
	return with(grant, natsgrant.GlobalSourceMoveRows(declaredLayout(t, natslayout.StepFirstHold).GlobalSourceStores()), nil)
}

// globalSourceAdditions are the source rows of every declared step's moves out of the global
// account, each once, less the entries Operator(held) holds, read from the moves themselves.
func globalSourceAdditions(t *testing.T) []string {
	t.Helper()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
	var rows []string
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		for _, m := range declaredLayout(t, step).Moves {
			if m.From != natslayout.SourceGlobal {
				continue
			}
			for _, row := range natsgrant.MoveSourceRows(m.Store) {
				if !slices.Contains(held, row) && !slices.Contains(rows, row) {
					rows = append(rows, row)
				}
			}
		}
	}
	require.NotEmpty(t, rows, "Operator(held) already holds every source row of the moves out of the global account")
	return rows
}

// While the hold row reads held, the operator's user service with no step tag, placed in the
// configured account the first hold moves every store out of, holds Operator(held) whole and,
// after it, exactly the source rows of the moves out of the global account that Operator(held)
// lacks. Under a step tag, in CLIENTS, it is answered with the prepare phase's grant and none of
// them, and with no tag under the released and prepare rows it is answered with that phase's grant
// alone.
func TestTheGlobalSourceRowsAreOnlyTheAdditions(t *testing.T) {
	t.Parallel()
	additions := globalSourceAdditions(t)
	require.Contains(t, additions, "$JS.API.STREAM.SNAPSHOT.ENVOY_MAILBOXES", "the mailbox stream's snapshot, which Operator(held) does not hold")
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	decision, user, refused := r.placed(t, operatorService)
	require.Nil(t, refused)
	require.Equal(t, placementAccount, user.Audience)
	require.Greater(t, len(decision.Grant.Publish), len(held.Publish), "the held operator with no step tag holds no source row of a move")
	require.Equal(t, held.Publish, decision.Grant.Publish[:len(held.Publish)], "Operator(held) is not kept whole and first")
	require.ElementsMatch(t, additions, decision.Grant.Publish[len(held.Publish):], "the held operator's additions with no step tag")
	require.Equal(t, held.Subscribe, decision.Grant.Subscribe)
	require.Equal(t, held.PublishDeny, decision.Grant.PublishDeny)
	for step, tag := range stepTags {
		decision, user, refused := r.placed(t, operatorService, tag)
		require.Nil(t, refused, "the operator's service user at %s", step)
		require.Equal(t, natslayout.ClientsAccount, user.Audience, "the operator's service user at %s", step)
		require.Equal(t, natsgrant.Operator(natsgrant.OperatorPhasePrepare), decision.Grant, "the operator's service user's held grant at %s", step)
		for _, row := range additions {
			require.NotContains(t, decision.Grant.Publish, row, "the operator's service user at %s", step)
		}
	}
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
		r.setPhase(t, phase)
		decision, _, refused := r.placed(t, operatorService)
		require.Nil(t, refused, "the operator under %s", phase)
		require.Equal(t, natsgrant.Operator(phase), decision.Grant, "the operator's grant under %s", phase)
	}
}

// storeOperatorGrant is the grant the operator user of the store account declared is answered with
// under a hold at layout's step: the held operator's rows of the streams the account holds
// (natsgrant.OperatorHeldIn) and, after them, the source rows (natsgrant.MoveSourceRows) of each
// store a move of the step takes out of the account and the destination rows
// (natsgrant.MoveDestinationRows) of each store a move brings into it, each once.
func storeOperatorGrant(layout natslayout.Layout, declared natslayout.Account) natsgrant.Permissions {
	grant := natsgrant.OperatorHeldIn(declared.JetStream.Streams)
	grant.Publish = slices.Clone(grant.Publish)
	for _, m := range layout.Moves {
		var rows []string
		switch declared.Name {
		case m.From:
			rows = natsgrant.MoveSourceRows(m.Store)
		case m.To:
			rows = natsgrant.MoveDestinationRows(m.Store)
		}
		for _, row := range rows {
			if !slices.Contains(grant.Publish, row) {
				grant.Publish = append(grant.Publish, row)
			}
		}
	}
	return grant
}

// Each store account's operator user holds its storeOperatorGrant: at the first hold JETSTREAM's
// user restores the role-lease bucket and puts its accounts.moved key; at the containment cut it
// snapshots that bucket and deletes it, and ROLELEASES' user restores it and puts the key.
func TestTheStoreOperatorUserHoldsItsMovesRows(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	grants := map[string]natsgrant.Permissions{}
	for step, users := range storeOperatorUsers {
		layout := declaredLayout(t, natslayout.Step(step))
		for user, account := range users {
			decision, answered, refused := r.placed(t, natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, stepTags[step])
			require.Nil(t, refused, "%s at %s", user, step)
			require.Equal(t, account, answered.Audience, "%s at %s", user, step)
			declared, ok := layout.Account(account)
			require.True(t, ok, "%s declares no %s", step, account)
			require.Equal(t, storeOperatorGrant(layout, declared), decision.Grant, "%s's grant at %s", user, step)
			grants[step+"/"+user] = decision.Grant
		}
	}
	for name, rows := range map[string][]string{
		"first-hold/operator-notifications":  {"$JS.API.STREAM.RESTORE.KV_envoy_role_leases", "$JS.SNAPSHOT.RESTORE.KV_envoy_role_leases.*", "$KV.envoy_role_leases.accounts.moved"},
		"containment/operator-notifications": {"$JS.API.STREAM.SNAPSHOT.KV_envoy_role_leases", "$JS.SNAPSHOT.ACK.KV_envoy_role_leases.>", "$JS.API.STREAM.DELETE.KV_envoy_role_leases"},
		"containment/operator-roleleases":    {"$JS.API.STREAM.RESTORE.KV_envoy_role_leases", "$JS.SNAPSHOT.RESTORE.KV_envoy_role_leases.*", "$KV.envoy_role_leases.accounts.moved"},
	} {
		for _, row := range rows {
			require.Contains(t, grants[name].Publish, row, name)
		}
	}
	require.NotContains(t, grants["containment/operator-notifications"].Publish, "$KV.envoy_role_leases.accounts.moved")
}

// placedGrant is one user the auth service places at a step under a held row: its CONNECT user,
// the account it is placed in and its grant.
type placedGrant struct {
	user, account string
	grant         natsgrant.Permissions
}

// heldPlacements are the operator entry's users the auth service places at step while the hold row
// reads held, each as decided: its user service under the step's tag, in CLIENTS, the census user
// in $SYS and each store account's operator user in its account; and at the first hold, whose moves
// leave the global account, the user service with no step tag, in the configured account.
func heldPlacements(t *testing.T, r *placementRig, step string) []placedGrant {
	t.Helper()
	tagged := []string{natscred.ServiceUser, natscred.HoldCensusUser}
	for user := range storeOperatorUsers[step] {
		tagged = append(tagged, user)
	}
	var placed []placedGrant
	place := func(user string, tags ...string) {
		decision, answered, refused := r.placed(t, natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, tags...)
		require.Nil(t, refused, "%s tagged %q", user, tags)
		placed = append(placed, placedGrant{user: user, account: answered.Audience, grant: decision.Grant})
	}
	for _, user := range tagged {
		place(user, stepTags[step])
	}
	if step == string(natslayout.StepFirstHold) {
		place(natscred.ServiceUser)
	}
	return placed
}

// moveRowSubject is a subject row matches, its wildcards written as tokens.
func moveRowSubject(row string) string {
	return strings.NewReplacer(".*", ".x", ".>", ".x.y").Replace(row)
}

// Every row a move adds sits in exactly the two accounts of its move: the store's source rows in
// the account the move takes it out of, its destination rows in the account it brings it into, and
// no other account's user holds an entry that admits either, judged by nats-server's matcher. The
// wildcard deletes every store account's operator user keeps for its own account,
// $JS.API.STREAM.DELETE.* and $JS.API.CONSUMER.DELETE.*.*, are not counted as a move's row. At the
// first hold each move leaves the global account, whose source rows the operator's user service
// with no step tag holds in the configured account, for JETSTREAM's operator user; at the
// containment cut a move such as the mailbox stream's leaves JETSTREAM, whose operator user holds
// its source rows, for MAILBOXES', which holds its destination rows.
func TestEachMovedStoreRowSitsInItsTwoAccountsOnly(t *testing.T) {
	t.Parallel()
	shared := []string{"$JS.API.STREAM.DELETE.*", "$JS.API.CONSUMER.DELETE.*.*"}
	for _, row := range []struct {
		step    natslayout.Step
		example natslayout.Move
	}{
		{natslayout.StepFirstHold, natslayout.Move{Store: "ENVOY_MAILBOXES", From: natslayout.SourceGlobal, To: natslayout.JetStreamAccount}},
		{natslayout.StepContainment, natslayout.Move{Store: "ENVOY_MAILBOXES", From: natslayout.JetStreamAccount, To: natslayout.MailboxesAccount}},
	} {
		t.Run(string(row.step), func(t *testing.T) {
			t.Parallel()
			layout := declaredLayout(t, row.step)
			require.Contains(t, layout.Moves, row.example)
			r := newPlacementRig(t, config.NATSOperator)
			r.setPhase(t, natsgrant.OperatorPhaseHeld)
			placed := heldPlacements(t, r, string(row.step))
			accountOf := func(account string) string {
				if account == natslayout.SourceGlobal {
					return placementAccount
				}
				return account
			}
			for _, m := range layout.Moves {
				sides := map[string][]string{accountOf(m.From): natsgrant.MoveSourceRows(m.Store), accountOf(m.To): natsgrant.MoveDestinationRows(m.Store)}
				every := slices.Concat(natsgrant.MoveSourceRows(m.Store), natsgrant.MoveDestinationRows(m.Store))
				held := map[string]bool{}
				for _, p := range placed {
					rows, side := sides[p.account]
					if side {
						held[p.account] = true
						for _, moveRow := range rows {
							require.Contains(t, p.grant.Publish, moveRow, "%s in %s lacks %s's move row", p.user, p.account, m.Store)
							require.False(t, matchesAny(p.grant.PublishDeny, moveRowSubject(moveRow), false), "%s in %s denies %s's move row %q", p.user, p.account, m.Store, moveRow)
						}
						continue
					}
					for _, moveRow := range every {
						subject := moveRowSubject(moveRow)
						for _, entry := range p.grant.Publish {
							require.False(t, !slices.Contains(shared, entry) && server.SubjectMatchesFilter(subject, entry),
								"%s in %s, a third account to %s's move from %s to %s, holds %q, which admits its row %q", p.user, p.account, m.Store, m.From, m.To, entry, moveRow)
						}
					}
				}
				require.Len(t, held, 2, "%s's move from %s to %s has a placed user in %v only", m.Store, m.From, m.To, held)
			}
		})
	}
}
