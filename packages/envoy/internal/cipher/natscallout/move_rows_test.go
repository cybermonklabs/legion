//go:build unix

package natscallout

import (
	"maps"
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

// mirroredStreams are the streams that a mirror copies to the new hub, by the store account that
// takes each, written by hand apart from the declaration.
var mirroredStreams = map[string]string{"JETSTREAM": "ENVOY_NOTIFICATIONS", "STORE": "ENVOY_CI_EVENTS"}

// mirrorReaderAdditions are the reads of both mirrored streams' consumers that Operator(released)
// lacks, written by hand apart from natsgrant.MoveReaderRows.
var mirrorReaderAdditions = []string{
	"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS",
	"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS", "$JS.API.CONSUMER.NAMES.ENVOY_CI_EVENTS",
	"$JS.API.CONSUMER.LIST.ENVOY_CI_EVENTS", "$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.*",
}

// noTagOperatorGrant is the grant the operator's user service is answered with in phase from a
// server with no step tag: the phase's grant, and as its one addition, while released, the reads of
// the mirrored streams' consumers (mirrorReaderAdditions), and while held, the source rows of every
// declared step's moves out of the global account that Operator(held) lacks (globalSourceAdditions).
func noTagOperatorGrant(t testing.TB, phase natsgrant.OperatorPhase) natsgrant.Permissions {
	t.Helper()
	grant := natsgrant.Operator(phase)
	switch phase {
	case natsgrant.OperatorPhaseReleased:
		return with(grant, mirrorReaderAdditions, nil)
	case natsgrant.OperatorPhaseHeld:
		return with(grant, globalSourceAdditions(t), nil)
	}
	return grant
}

// globalSourceAdditions are the source rows of every declared step's moves out of the global
// account, each once, less the entries Operator(held) holds, read from the moves themselves.
func globalSourceAdditions(t testing.TB) []string {
	t.Helper()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
	var rows []string
	for _, step := range carriedSteps {
		for _, m := range declaredLayout(t, step).Moves {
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
// configured account the containment cut moves every store out of, holds Operator(held) whole and,
// after it, exactly the source rows of the moves out of the global account that Operator(held)
// lacks. Under a step tag, in CLIENTS, it is answered with the prepare phase's grant and none of
// them.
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
	}
}

// Before a hold, and while its row cannot be read, the operator's user service with no step tag, in
// the account that holds every store of the old hub, also holds the reads of the consumers of both
// streams that a mirror copies. It holds them there alone: neither the prepare phase nor the held
// phase, which lists every stream's consumers itself, gains one, and under a step tag no phase does.
func TestTheMirrorReaderRowsAreTheOldHubsAlone(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSOperator)
	granted := func(tags ...string) natsgrant.Permissions {
		decision, _, refused := r.placed(t, operatorService, tags...)
		require.Nil(t, refused, "the operator's service user from a server tagged %q", tags)
		return decision.Grant
	}
	r.hold.set(holdAnswer{})
	require.Equal(t, noTagOperatorGrant(t, natsgrant.OperatorPhaseReleased), granted(), "the grant while the hold row cannot be read")
	for _, phase := range operatorPhases {
		r.setPhase(t, phase)
		require.Equal(t, noTagOperatorGrant(t, phase), granted(), "the grant with no step tag under %s", phase)
		for step, tag := range stepTags {
			for _, row := range mirrorReaderAdditions {
				require.NotContains(t, granted(tag).Publish, row, "the grant at %s under %s", step, phase)
			}
		}
	}
}

// storeOperatorGrant is the grant the operator user of the store account declared is answered with
// under a hold at layout's step: the held operator's rows of the streams the account holds
// (natsgrant.OperatorHeldIn) and, after them, the destination rows (natsgrant.MoveDestinationRows)
// of each store a move of the step brings into the account, each once.
func storeOperatorGrant(layout natslayout.Layout, declared natslayout.Account) natsgrant.Permissions {
	grant := natsgrant.OperatorHeldIn(declared.JetStream.Streams)
	grant.Publish = slices.Clone(grant.Publish)
	for _, m := range layout.Moves {
		if m.To != declared.Name {
			continue
		}
		for _, row := range natsgrant.MoveDestinationRows(m.Store) {
			if !slices.Contains(grant.Publish, row) {
				grant.Publish = append(grant.Publish, row)
			}
		}
	}
	return grant
}

// closedStoreGrant is the grant the operator user of the store account declared is answered with on a
// closed hub at layout's step, written by hand apart from natsgrant.OperatorClosedIn: its grant under a
// hold (storeOperatorGrant), the create and the update of each stream the account holds, the snapshot of
// each store that a move brings into it and, for the account's mirrored stream (mirroredStreams), the
// stored-message get, the reads of its consumers and the create, the reset and the delete of every one,
// each once.
func closedStoreGrant(layout natslayout.Layout, declared natslayout.Account) natsgrant.Permissions {
	grant := storeOperatorGrant(layout, declared)
	var rows []string
	for _, stream := range declared.JetStream.Streams {
		rows = append(rows, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream)
	}
	for _, m := range layout.Moves {
		if m.To == declared.Name {
			rows = append(rows, "$JS.API.STREAM.SNAPSHOT."+m.Store, "$JS.SNAPSHOT.ACK."+m.Store+".>")
		}
	}
	if stream, ok := mirroredStreams[declared.Name]; ok {
		rows = append(rows, "$JS.API.STREAM.MSG.GET."+stream, "$JS.API.STREAM.INFO."+stream, "$JS.API.CONSUMER.NAMES."+stream, "$JS.API.CONSUMER.LIST."+stream,
			"$JS.API.CONSUMER.INFO."+stream+".*", "$JS.API.CONSUMER.CREATE."+stream+".>", "$JS.API.CONSUMER.RESET."+stream+".*",
			"$JS.API.CONSUMER.DELETE."+stream+".*")
	}
	for _, row := range rows {
		if !slices.Contains(grant.Publish, row) {
			grant.Publish = append(grant.Publish, row)
		}
	}
	return grant
}

// Each store account's operator user holds its storeOperatorGrant: JETSTREAM's user restores the
// notification stream, and ROLELEASES' user alone restores the role-lease bucket and puts its
// accounts.moved key.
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
		"containment/operator-notifications": {"$JS.API.STREAM.RESTORE.ENVOY_NOTIFICATIONS", "$JS.SNAPSHOT.RESTORE.ENVOY_NOTIFICATIONS.*", "$JS.API.STREAM.DELETE.ENVOY_NOTIFICATIONS"},
		"containment/operator-roleleases":    {"$JS.API.STREAM.RESTORE.KV_envoy_role_leases", "$JS.SNAPSHOT.RESTORE.KV_envoy_role_leases.*", "$KV.envoy_role_leases.accounts.moved"},
	} {
		for _, row := range rows {
			require.Contains(t, grants[name].Publish, row, name)
		}
	}
	for _, row := range []string{"$JS.API.STREAM.RESTORE.KV_envoy_role_leases", "$KV.envoy_role_leases.accounts.moved"} {
		require.NotContains(t, grants["containment/operator-notifications"].Publish, row)
	}
}

// placedGrant is one user the auth service places at a step under a held row: its CONNECT user,
// the account it is placed in and its grant.
type placedGrant struct {
	user, account string
	grant         natsgrant.Permissions
}

// heldPlacements are the operator entry's users the auth service places at step while the hold row
// reads held, each as decided: its user service under the step's tag, in CLIENTS, the census user
// in $SYS and each store account's operator user in its account; and, since the step's moves leave
// the global account, the user service with no step tag, in the configured account.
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
	place(natscred.ServiceUser)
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
// $JS.API.STREAM.DELETE.* and $JS.API.CONSUMER.DELETE.*.*, are not counted as a move's row. Each move
// leaves the global account, whose source rows the operator's user service with no step tag holds in
// the configured account, for a store account such as the mailbox stream's MAILBOXES, whose operator
// user holds its destination rows.
func TestEachMovedStoreRowSitsInItsTwoAccountsOnly(t *testing.T) {
	t.Parallel()
	shared := []string{"$JS.API.STREAM.DELETE.*", "$JS.API.CONSUMER.DELETE.*.*"}
	const step = natslayout.StepContainment
	layout := declaredLayout(t, step)
	require.Contains(t, layout.Moves, natslayout.Move{Store: "ENVOY_MAILBOXES", From: natslayout.SourceGlobal, To: natslayout.MailboxesAccount, Method: natslayout.MoveByBackupRestore})
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	placed := heldPlacements(t, r, string(step))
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
}

// On a closed hub the operator user of each move's destination account, and of no other, holds the
// store's create, update, restore with its chunks and delete, and for a mirrored stream the create, the
// reset and the delete of every consumer. Each is admitted by the answered user's allow and refused by
// no deny of it, judged by nats-server's matcher. The deletes that an account's user holds for its
// whole account, and the one consumer create that the operator's user in CLIENTS holds in the prepare
// phase, are not counted as another account's row.
func TestEachClosedHubRowSitsInItsStoreAccountOnly(t *testing.T) {
	t.Parallel()
	shared := []string{"$JS.API.STREAM.DELETE.*", "$JS.API.CONSUMER.DELETE.*.*", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*"}
	layout := declaredLayout(t, natslayout.StepContainment)
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	users := []string{natscred.ServiceUser, natscred.HoldCensusUser}
	for user := range storeOperatorUsers["containment"] {
		users = append(users, user)
	}
	var placed []placedGrant
	for _, user := range users {
		_, answered, refused := r.placed(t, natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, containmentTag, closedTag)
		require.Nil(t, refused, "%s on the closed hub", user)
		placed = append(placed, placedGrant{user: user, account: answered.Audience, grant: natsgrant.Permissions{Publish: answered.Pub.Allow, PublishDeny: answered.Pub.Deny}})
	}
	require.NotEmpty(t, layout.Moves)
	for _, m := range layout.Moves {
		rows := []string{"$JS.API.STREAM.CREATE." + m.Store, "$JS.API.STREAM.UPDATE." + m.Store, "$JS.API.STREAM.RESTORE." + m.Store,
			"$JS.SNAPSHOT.RESTORE." + m.Store + ".x", "$JS.API.STREAM.DELETE." + m.Store}
		if mirroredStreams[m.To] == m.Store {
			for _, name := range []string{"clickhouse-notifications", "listener-example-hub", "s-ses_a"} {
				consumer := m.Store + "." + name
				rows = append(rows, "$JS.API.CONSUMER.CREATE."+consumer, "$JS.API.CONSUMER.CREATE."+consumer+".notifications.x",
					"$JS.API.CONSUMER.RESET."+consumer, "$JS.API.CONSUMER.DELETE."+consumer)
			}
		}
		holders := 0
		for _, p := range placed {
			if p.account == m.To {
				holders++
				for _, row := range rows {
					require.True(t, admits(p.grant, row), "%s in %s is refused %s", p.user, p.account, row)
				}
				continue
			}
			others := p.grant
			others.Publish = slices.DeleteFunc(slices.Clone(others.Publish), func(entry string) bool { return slices.Contains(shared, entry) })
			for _, row := range rows {
				require.False(t, admits(others, row), "%s in %s holds %s, a row of %s", p.user, p.account, row, m.To)
			}
		}
		require.Equal(t, 1, holders, "the operator's users in %s", m.To)
	}
}

// holdBarrierOf is the subject of the hold's barrier on stream, and "" where stream has none, written by
// hand apart from natsgrant.HoldBarrier.
func holdBarrierOf(stream string) string {
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		return "$KV." + bucket + ".hold.barrier"
	}
	return map[string]string{
		"ENVOY_NOTIFICATIONS": "notifications.envoy.hold.barrier",
		"ENVOY_MAILBOXES":     "notifications.envoy.mailbox.hold.barrier",
	}[stream]
}

// barrierRemovalOf are the calls by which the hold's barrier leaves stream, written by hand apart from
// natsgrant: from a bucket by the purge of its key, and from the store of marks, which refuses a purge, by
// the read of its message and the delete of it. A stream that is no bucket keeps it until its age ends it.
func barrierRemovalOf(stream string) []string {
	switch {
	case stream == "KV_envoy_session_marks":
		return []string{"$JS.API.STREAM.MSG.GET." + stream, "$JS.API.STREAM.MSG.DELETE." + stream}
	case strings.HasPrefix(stream, "KV_"):
		return []string{"$JS.API.STREAM.PURGE." + stream}
	}
	return nil
}

// Of the operator's users, one alone may put the hold's barrier on a store and take it away again, and
// only while the row reads held or the hub is closed: the user of the account that holds the store, and
// on a hub with no step, whose one account holds every store, the user service. In every other phase, and
// while the row cannot be read, none may. No user may purge a store or delete a message of it where that
// is not how its barrier leaves, but for the held purge of the CI copies, which is no part of a barrier.
// Each is judged by nats-server's matcher on the user that is answered.
func TestEachHoldBarrierIsOneOperatorUsersAlone(t *testing.T) {
	t.Parallel()
	layout := declaredLayout(t, natslayout.StepContainment)
	r := newPlacementRig(t, config.NATSOperator)
	users := append(slices.Sorted(maps.Keys(storeOperatorUsers["containment"])), natscred.HoldCensusUser, natscred.ServiceUser)
	holders := func(subject string, grants map[string]natsgrant.Permissions) []string {
		var held []string
		for _, user := range users {
			if grant, admitted := grants[user]; admitted && admits(grant, subject) {
				held = append(held, user)
			}
		}
		return held
	}
	const unread = "unread"
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld, unread} {
		if phase == unread {
			r.hold.set(holdAnswer{})
		} else {
			r.setPhase(t, phase)
		}
		for _, tags := range [][]string{nil, {containmentTag}, {containmentTag, closedTag}} {
			grants := map[string]natsgrant.Permissions{}
			for _, user := range users {
				_, answered, refused := r.placed(t, natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, tags...)
				if refused == nil {
					grants[user] = natsgrant.Permissions{Publish: answered.Pub.Allow, PublishDeny: answered.Pub.Deny}
				}
			}
			require.Contains(t, grants, natscred.ServiceUser)
			for _, account := range layout.StoreAccounts() {
				for _, stream := range account.JetStream.Streams {
					rows := barrierRemovalOf(stream)
					if barrier := holdBarrierOf(stream); barrier != "" {
						rows = append(rows, barrier)
					}
					for _, call := range []string{"$JS.API.STREAM.PURGE.", "$JS.API.STREAM.MSG.DELETE."} {
						if !slices.Contains(rows, call+stream) && stream != "ENVOY_CI_COPIES" {
							require.Empty(t, holders(call+stream, grants), "who sends %s under %s from a server tagged %q", call+stream, phase, tags)
						}
					}
					var want []string
					switch {
					case slices.Contains(tags, closedTag), phase == natsgrant.OperatorPhaseHeld && len(tags) > 0:
						want = []string{natslayout.OperatorUser(account.Name)}
					case phase == natsgrant.OperatorPhaseHeld:
						want = []string{natscred.ServiceUser}
					}
					for _, row := range rows {
						require.Equal(t, want, holders(row, grants), "who sends %s under %s from a server tagged %q", row, phase, tags)
					}
				}
			}
		}
	}
}
