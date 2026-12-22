package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A phase worker's start that another role's start takes out (Store.EnqueueStart) may be the one
// start of a claim the project release stopped: the daemon's boot writes none for a claim a queued
// start already covers (workflow's startReleaseStopped), and the outbox's phase fence would start
// that claim with no task rather than finish the row (the daemon's releaseStoppedStart). So the
// statement that takes the row out leaves that role the start the fence makes, due at once, at
// the generation a start of the role serves now. A row of an earlier generation is such a start
// too: a next change raises the issue's generation and deletes no queued row, and the outbox's
// generation fence starts that claim (the daemon's releaseStoppedInRun). The statement leaves none
// where no such start is owed: for a row of the caller's own role, whose later start starts the
// claim itself, and for a row whose role's claim the daemon suspended, which the phase fence
// finishes.
func TestEnqueueStartLeavesTheReleaseStoppedRoleOfTheRowItTakesOutAStart(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, tc := range []struct {
		name string
		key  string
		// role, stands and generation are the role, phase and generation of the start the issue
		// owes before the call, a start the release held, and by is who suspended that role's
		// claim.
		role       claim.Role
		stands     phase.Phase
		generation uint64
		by         supervise.SuspendSource
		// started is whether the call leaves that role a start of its own.
		started bool
		why     string
	}{
		{name: "a tester's start an implementer's takes out", key: "LEGION-301", role: claim.RoleTester, stands: phase.Testing,
			generation: 3, by: supervise.SuspendedByProjectRelease, started: true,
			why: "the tester's start was its claim's one start, which the outbox's phase fence would have run as a start with no task"},
		{name: "an implementer's start a later one of its own takes out", key: "LEGION-302", role: claim.RoleImplementer,
			stands: phase.Implementing, generation: 3, by: supervise.SuspendedByProjectRelease,
			why: "the later start of the same role starts that claim itself"},
		{name: "a tester's start whose claim the daemon suspended", key: "LEGION-303", role: claim.RoleTester, stands: phase.Testing,
			generation: 3, by: supervise.SuspendedByDaemon,
			why: "the outbox's phase fence finishes the start of a claim no project release stopped"},
		{name: "a tester's start of an earlier generation", key: "LEGION-304", role: claim.RoleTester, stands: phase.Testing,
			generation: 2, by: supervise.SuspendedByProjectRelease, started: true,
			why: "a next change left the tester's start of generation 2 its claim's one start, which the outbox's generation fence would have run as a start with no task at generation 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The issue stands in implementing at generation 3 (issueFixture), where a head that
			// started conflicting moved it, and this is the implementer's start of that move.
			later := SuperviseRequest{Op: "start", Tree: tc.key, Role: claim.RoleImplementer, Generation: 3, Phase: phase.Implementing,
				Task: "Merge main into the branch and resolve the conflict.", Entry: 2, NeedsSlot: true}
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, issueFixture(tc.key), phase.Implementing)
				putSuspendedClaim(t, tx, tc.key, tc.role, tc.by)
				held, err := NewOutboxRow(tc.key, SuperviseRequest{Op: "start", Tree: tc.key, Role: tc.role, Generation: tc.generation,
					Phase: tc.stands, Task: "Carry the phase on.", Entry: 1, NeedsSlot: true}, at)
				must(t, err)
				must(t, records.Enqueue(ctx, tx, held))
				row, err := NewOutboxRow(tc.key, later, at)
				must(t, err)
				id, err := records.EnqueueStart(ctx, tx, row)
				must(t, err)

				var others []startRow
				var replacementID int64
				for _, start := range startRows(t, tx, tc.key) {
					if reflect.DeepEqual(start.request, later) {
						replacementID = start.id
					} else {
						others = append(others, start)
					}
				}
				if replacementID == 0 || id != replacementID {
					t.Fatalf("EnqueueStart returned row %d, want the replacement role's row %d", id, replacementID)
				}
				if !tc.started {
					if len(others) != 0 {
						t.Fatalf("the starts of %s beside the implementer's = %+v, want none: %s", tc.key, others, tc.why)
					}
					return
				}
				want := ReleaseStoppedStart(tc.key, tc.role, "", 3)
				if len(others) != 1 || !reflect.DeepEqual(others[0].request, want) {
					t.Fatalf("the starts of %s beside the implementer's = %+v, want the one start %+v, resumed by rule and naming no phase, task, entry or slot mark: %s",
						tc.key, others, want, tc.why)
				}
				due, err := records.DueRows(ctx, tx, "LEGION", tc.key, LaneOf(OutboxKindSupervise), nil, at)
				must(t, err)
				if len(due) != 1 || due[0].ID != others[0].id {
					t.Fatalf("the starts of %s a lane may run at %s = %+v, want the %s's start alone: it waits for no slot, while the implementer's waits for the issue's",
						tc.key, at, due, tc.role)
				}
			})
		})
	}
}

type startRow struct {
	id      int64
	request SuperviseRequest
}

// startRows is every supervise row of issue, oldest first by id, each payload decoded as the
// outbox decodes it (DecodeOutboxPayload), so a row this reads is one a lane can run.
func startRows(t *testing.T, tx pgx.Tx, issue string) []startRow {
	t.Helper()
	rows, err := tx.Query(context.Background(), "select "+outboxColumns+" from outbox where issue = $1 and kind = $2 order by id",
		issue, string(OutboxKindSupervise))
	if err != nil {
		t.Fatalf("list the supervise rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []startRow
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			t.Fatalf("read a supervise row of %s: %v", issue, err)
		}
		payload, unreadable := DecodeOutboxPayload(row)
		if unreadable != nil {
			t.Fatalf("decode supervise row %d of %s: %v", row.ID, issue, unreadable)
		}
		request, ok := payload.(SuperviseRequest)
		if !ok {
			t.Fatalf("supervise row %d of %s decodes to %T", row.ID, issue, payload)
		}
		starts = append(starts, startRow{id: row.ID, request: request})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the supervise rows of %s: %v", issue, err)
	}
	return starts
}

func putSuspendedClaim(t *testing.T, tx pgx.Tx, key string, role claim.Role, by supervise.SuspendSource) {
	t.Helper()
	project, err := claim.ProjectToken("legion")
	must(t, err)
	token, err := claim.NewToken(project, key, role)
	must(t, err)
	putSuspendedClaimToken(t, tx, key, token, role, by)
}

func putSuspendedClaimToken(t *testing.T, tx pgx.Tx, key string, token claim.Token, role claim.Role, by supervise.SuspendSource) {
	t.Helper()
	project, err := claim.ProjectToken("legion")
	must(t, err)
	if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, $3, $3, $4, 1, 'ses', '/sessions/ses.jsonl', $5, 0, 0, 0, 0, $6)`,
		string(token), project, key, string(role), string(supervise.StateSuspended), string(by)); err != nil {
		t.Fatalf("record the claim %s (%s) on %s suspended by %s: %v", token, role, key, by, err)
	}
}

// EnqueueStart's release-stopped replacement compares both role and named claim, checks the stored
// token the replaced row stands for — its named claim when set, else its role's own token, so a
// keyed claim stopped on that role is not a row naming no claim's — and preserves `claim` only when
// the replaced row named one.
func TestEnqueueStartLeavesTheReleaseStoppedKeyedClaimOfTheRowItTakesOutAStart(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Now().UTC().Truncate(time.Microsecond)
	agent := func(key string, name claim.Agent) claim.Token {
		t.Helper()
		tok, err := claim.AgentToken("legion", key, name)
		must(t, err)
		return tok
	}

	for _, tc := range []struct {
		name       string
		key        string
		storedTok  claim.Token
		storedRole claim.Role
		owedRole   claim.Role
		owedClaim  claim.Token
		laterRole  claim.Role
		laterClaim claim.Token
		wantStart  bool
	}{
		{
			name:       "same-role keyed claim replaced by another keyed claim of that role",
			key:        "LEGION-311",
			storedTok:  agent("LEGION-311", "implementer-2"),
			storedRole: claim.RoleImplementer,
			owedRole:   claim.RoleImplementer,
			owedClaim:  agent("LEGION-311", "implementer-2"),
			laterRole:  claim.RoleImplementer,
			laterClaim: agent("LEGION-311", "implementer-1"),
			wantStart:  true,
		},
		{
			name:       "keyed claim working another role's step replaced by its stored role",
			key:        "LEGION-312",
			storedTok:  agent("LEGION-312", "worker-a"),
			storedRole: claim.RoleImplementer,
			owedRole:   claim.RoleTester,
			owedClaim:  agent("LEGION-312", "worker-a"),
			laterRole:  claim.RoleImplementer,
			wantStart:  true,
		},
		{
			name:       "keyed claim replaced by a later start of the same keyed claim leaves none",
			key:        "LEGION-313",
			storedTok:  agent("LEGION-313", "implementer-2"),
			storedRole: claim.RoleImplementer,
			owedRole:   claim.RoleImplementer,
			owedClaim:  agent("LEGION-313", "implementer-2"),
			laterRole:  claim.RoleImplementer,
			laterClaim: agent("LEGION-313", "implementer-2"),
			wantStart:  false,
		},
		{
			name:       "keyed claim not stopped does not match the role's own stopped claim",
			key:        "LEGION-314",
			storedTok:  agent("LEGION-314", "implementer"),
			storedRole: claim.RoleImplementer,
			owedRole:   claim.RoleImplementer,
			owedClaim:  agent("LEGION-314", "implementer-2"),
			laterRole:  claim.RoleTester,
			wantStart:  false,
		},
		{
			name:       "unkeyed row behaves as before and writes no claim key",
			key:        "LEGION-315",
			storedTok:  agent("LEGION-315", "tester"),
			storedRole: claim.RoleTester,
			owedRole:   claim.RoleTester,
			laterRole:  claim.RoleImplementer,
			wantStart:  true,
		},
		{
			name:       "a row naming no claim is the role's own token, not a keyed claim stopped on that role",
			key:        "LEGION-316",
			storedTok:  agent("LEGION-316", "implementer-2"),
			storedRole: claim.RoleImplementer,
			owedRole:   claim.RoleImplementer,
			laterRole:  claim.RoleImplementer,
			laterClaim: agent("LEGION-316", "implementer-2"),
			wantStart:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			later := SuperviseRequest{Op: "start", Tree: tc.key, Role: tc.laterRole, Claim: tc.laterClaim,
				Generation: 3, Phase: phase.Implementing, Task: "Carry on.", Entry: 2, NeedsSlot: true}
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, issueFixture(tc.key), phase.Implementing)
				putSuspendedClaimToken(t, tx, tc.key, tc.storedTok, tc.storedRole, supervise.SuspendedByProjectRelease)
				held, err := NewOutboxRow(tc.key, SuperviseRequest{Op: "start", Tree: tc.key, Role: tc.owedRole,
					Claim: tc.owedClaim, Generation: 3, Phase: phase.Testing, Task: "Carry the phase on.", Entry: 1, NeedsSlot: true}, at)
				must(t, err)
				must(t, records.Enqueue(ctx, tx, held))
				row, err := NewOutboxRow(tc.key, later, at)
				must(t, err)
				_, err = records.EnqueueStart(ctx, tx, row)
				must(t, err)

				var others []startRow
				for _, start := range startRows(t, tx, tc.key) {
					if !reflect.DeepEqual(start.request, later) {
						others = append(others, start)
					}
				}
				if !tc.wantStart {
					if len(others) != 0 {
						t.Fatalf("the starts of %s beside the replacement = %+v, want none", tc.key, others)
					}
					return
				}
				want := ReleaseStoppedStart(tc.key, tc.owedRole, tc.owedClaim, 3)
				if len(others) != 1 || !reflect.DeepEqual(others[0].request, want) {
					t.Fatalf("the starts of %s beside the replacement = %+v, want %+v", tc.key, others, want)
				}
				var hasClaimKey bool
				if err := tx.QueryRow(ctx, `select payload ? 'claim' from outbox where id = $1`, others[0].id).Scan(&hasClaimKey); err != nil {
					t.Fatalf("check claim key on row %d: %v", others[0].id, err)
				}
				if wantKey := tc.owedClaim != ""; hasClaimKey != wantKey {
					t.Fatalf("row %d payload has 'claim' key = %t, want %t", others[0].id, hasClaimKey, wantKey)
				}
			})
		})
	}
}

// On a tree root after its next change a start of the root's architect serves the tree's run and
// every other start of the root serves the root's own generation (Issue.GenerationOf). So the
// start EnqueueStart leaves a stopped claim in place of the row it takes out serves the generation
// a start of that claim's own role serves now, not the caller's and not the taken row's. The root
// here stands at generation 3 on its tree's run 2. The architect's start at the run and a
// tester's start at the root's own generation are each one a lane would run. The architect's start
// at an earlier run, and the tester's start at the run, behind the root's own generation, are
// starts a next change left behind, which the outbox's generation fence starts their claims in
// place of (the daemon's releaseStoppedInRun). Each, taken out by a start of the other role,
// leaves its stopped claim a start: the architect's at the tree's run 2, and the tester's at the
// root's generation 3.
func TestEnqueueStartLeavesTheStoppedClaimAStartAtItsRolesGenerationNowOnATreeRoot(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, tc := range []struct {
		name string
		key  string
		// owed, stands and generation are the role, phase and generation of the start the root
		// owes before the call, whose role's claim the project release stopped; later and laterAt
		// are the role and generation of the caller's start.
		owed       claim.Role
		stands     phase.Phase
		generation uint64
		later      claim.Role
		laterAt    uint64
		// want is the generation of the start the call leaves the owed role.
		want uint64
	}{
		{name: "the architect's start at the tree's run that an implementer's takes out", key: "LEGION-341",
			owed: claim.RoleArchitect, stands: phase.Accepting, generation: 2, later: claim.RoleImplementer, laterAt: 3, want: 2},
		{name: "a tester's start at the root's generation that the architect's takes out", key: "LEGION-342",
			owed: claim.RoleTester, stands: phase.Testing, generation: 3, later: claim.RoleArchitect, laterAt: 2, want: 3},
		{name: "the architect's start at an earlier run", key: "LEGION-343",
			owed: claim.RoleArchitect, stands: phase.Accepting, generation: 1, later: claim.RoleImplementer, laterAt: 3, want: 2},
		{name: "a tester's start at the tree's run, behind the root's generation", key: "LEGION-344",
			owed: claim.RoleTester, stands: phase.Testing, generation: 2, later: claim.RoleArchitect, laterAt: 2, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := issueFixture(tc.key)
			root.TreeGeneration = 2
			later := SuperviseRequest{Op: "start", Tree: tc.key, Role: tc.later, Generation: tc.laterAt, Phase: phase.Implementing,
				Task: "Carry on.", Entry: 2, NeedsSlot: true}
			inTx(t, st, func(tx pgx.Tx) {
				stored := seedAt(t, tx, root, phase.Implementing)
				if stored.GenerationOf("start", claim.RoleArchitect) != 2 || stored.GenerationOf("start", claim.RoleTester) != 3 {
					t.Fatalf("the root as stored = %+v, want its architect's start at the tree's run 2 and every other start at its generation 3: the case's premise", stored)
				}
				putSuspendedClaim(t, tx, tc.key, tc.owed, supervise.SuspendedByProjectRelease)
				held, err := NewOutboxRow(tc.key, SuperviseRequest{Op: "start", Tree: tc.key, Role: tc.owed, Generation: tc.generation,
					Phase: tc.stands, Task: "Carry the phase on.", Entry: 1, NeedsSlot: true}, at)
				must(t, err)
				must(t, records.Enqueue(ctx, tx, held))
				row, err := NewOutboxRow(tc.key, later, at)
				must(t, err)
				_, err = records.EnqueueStart(ctx, tx, row)
				must(t, err)

				var others []startRow
				for _, start := range startRows(t, tx, tc.key) {
					if !reflect.DeepEqual(start.request, later) {
						others = append(others, start)
					}
				}
				want := ReleaseStoppedStart(tc.key, tc.owed, "", tc.want)
				if len(others) != 1 || !reflect.DeepEqual(others[0].request, want) {
					t.Fatalf("the starts of %s beside the %s's = %+v, want the one start %+v: the %s's start at %d was its stopped claim's one start, and its start serves %d now",
						tc.key, tc.later, others, want, tc.owed, tc.generation, tc.want)
				}
			})
		})
	}
}
