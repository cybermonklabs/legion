//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const rankLaneWaitBound = 20 * time.Second

var boardRankStatement = regexp.MustCompile(`pg_advisory_xact_lock\(hashtext\(`)

// rankLaneOwnerFirst measures the running build's order, independently of its commit.
// A PATCH stopped at the rank lock already holds the moved issue's owner lock only
// when it takes owners first. The probe commits before the paired-move fixture starts.
func rankLaneOwnerFirst(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess, application, project, moved, after string) bool {
	t.Helper()
	holder := rankLaneHolder(t, ctx, database)
	if _, err := rankorder.Lock(ctx, holder, rankorder.Board(project)); err != nil {
		t.Fatal(err)
	}
	answer := crossBuildWrite{process, http.MethodPatch, "/api/v1/issues/" + moved, fmt.Sprintf(`{"rank":{"after":%q}}`, after)}.send()
	pid, _ := queuedBackend(t, database, holder, application, boardRankStatement, rankLaneWaitBound)
	if !rankLaneHasBoardLock(t, ctx, database, pid, project, false) {
		t.Fatal("rank-order probe is not waiting on the board rank lock")
	}
	ownerFirst := rankLaneHasOwner(t, ctx, database, pid, store.IssueOwner(moved), true)
	t.Logf("%s PATCH holds its issue owner lock before the board rank lock: %t", application, ownerFirst)
	releaseRankLaneHolder(t, ctx, holder)
	if got := answerWithin(t, answer, answerBound, "rank-order probe"); got.status != http.StatusOK {
		t.Fatalf("rank-order probe answered %s, want 200", got)
	}
	return ownerFirst
}

func rankLaneHolder(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	return holder
}

func releaseRankLaneHolder(t *testing.T, ctx context.Context, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// rankLaneWaiter finds a named process's advisory waiter behind a known backend.
// Unlike queuedBackend, its blockers can be other requests rather than test transactions.
func rankLaneWaiter(t *testing.T, ctx context.Context, database *store.Store, application, what string, answer <-chan httpAnswer, holders ...uint32) uint32 {
	t.Helper()
	return rankLaneWaiterWhere(t, ctx, database, application, what, answer, func(pid uint32) bool {
		blockers, err := storetest.BackendLockBlockers(ctx, database.Pool, []uint32{pid})
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(holders, func(holder uint32) bool { return slices.Contains(blockers[pid], holder) })
	})
}

// rankLaneWaiterWhere waits for a backend of application to queue on an advisory lock while waits
// answers true of it, and answers its pid. A write whose answer comes first fails the test: it
// never waited where the schedule needs it to.
func rankLaneWaiterWhere(t *testing.T, ctx context.Context, database *store.Store, application, what string, answer <-chan httpAnswer, waits func(pid uint32) bool) uint32 {
	t.Helper()
	var waiter uint32
	testwait.Eventually(t, what, func() bool {
		select {
		case early := <-answer:
			t.Fatalf("%s: the write answered before it waited there: %s", what, early)
		default:
		}
		rows, err := database.Pool.Query(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = $1 and `+lockwaittest.WaitingOn("advisory"), application)
		if err != nil {
			t.Fatal(err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatal(err)
		}
		for _, pid := range pids {
			if waits(pid) {
				waiter = pid
				return true
			}
		}
		return false
	})
	return waiter
}

// requireNoDeadlockLogged fails the test for each process whose log names SQLSTATE 40P01, a
// deadlock Postgres broke by ending one of its transactions.
func requireNoDeadlockLogged(t *testing.T, builds *twoBuilds, served ...*dispatchProcess) {
	t.Helper()
	for _, p := range served {
		if output := p.Output.String(); strings.Contains(output, "40P01") {
			t.Errorf("the %s logged a deadlock:\n%s", builds.buildName(p), output)
		}
	}
}

func rankLaneHasOwner(t *testing.T, ctx context.Context, database *store.Store, pid uint32, owner store.Owner, granted bool) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select exists (
		select 1 from pg_locks where pid = $1 and granted = $2
		and locktype = 'advisory' and mode = 'ExclusiveLock' and objsubid = 2
		and classid::bigint = $3 and objid = (hashtext($4)::bigint & 4294967295)::oid
	)`, pid, granted, store.OwnerLockNamespace, owner.LockKey()).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func rankLaneHasBoardLock(t *testing.T, ctx context.Context, database *store.Store, pid uint32, project string, granted bool) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select exists (
		select 1 from pg_locks where pid = $1 and granted = $2
		and locktype = 'advisory' and mode = 'ExclusiveLock' and objsubid = 1
		and ((classid::bigint << 32) | objid::bigint) = hashtext($3)::bigint
	)`, pid, granted, "issue-rank:"+project).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

type rankLaneCard struct{ Key, Rank, Parent string }

func rankLaneBoard(t *testing.T, ctx context.Context, database *store.Store, project string) []rankLaneCard {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select key, rank, coalesce(parent_key, '') from issues where project_key = $1 order by rank`, project)
	if err != nil {
		t.Fatal(err)
	}
	cards, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rankLaneCard])
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(cards); i++ {
		if cards[i-1].Rank >= cards[i].Rank {
			t.Errorf("board ranks are not strictly increasing: %+v then %+v", cards[i-1], cards[i])
		}
	}
	return cards
}

func seedRankLane(t *testing.T, server *dispatchProcess, database *store.Store, project string) [4]string {
	t.Helper()
	server.createProject(t, project, "Rank order")
	var keys [4]string
	for i := range keys {
		var spec string
		keys[i], spec = server.createIssueIn(t, project, fmt.Sprintf("Board card %d", i+1), "A spec.\n")
		waitForCreatedSpecIndexed(t, database, spec)
		if want := fmt.Sprintf("%s-%d", project, i+1); keys[i] != want {
			t.Fatalf("seeded issue %s, want %s", keys[i], want)
		}
	}
	return keys
}

func TestTwoRankMovesOfOneIssueOnEachBuildEndWholeWithNoDuplicateRank(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	database := builds.database
	ctx := testwait.Context(t)
	probeProject := uniqueProjectKey(t, "ORDER")
	probe := seedRankLane(t, current, database, probeProject)
	if !rankLaneOwnerFirst(t, ctx, database, current, currentApplication, probeProject, probe[0], probe[1]) {
		t.Fatal("current PATCH takes the rank lock before its issue owner lock")
	}
	ownerFirst := rankLaneOwnerFirst(t, ctx, database, previous, previousApplication, probeProject, probe[1], probe[0])
	project := uniqueProjectKey(t, "RANK")
	keys := seedRankLane(t, current, database, project)
	a, b, c, d := keys[0], keys[1], keys[2], keys[3]
	before := rankLaneBoard(t, ctx, database, project)
	if len(before) != len(keys) {
		t.Fatalf("seeded board = %+v, want %d cards", before, len(keys))
	}

	holder := rankLaneHolder(t, ctx, database)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(b)); err != nil {
		t.Fatal(err)
	}
	first := crossBuildWrite{previous, http.MethodPatch, "/api/v1/issues/" + a, fmt.Sprintf(`{"rank":{"after":%q}}`, b)}.send()
	oldPID, _ := queuedBackend(t, database, holder, previousApplication, ownerLockStatement, rankLaneWaitBound)
	if !rankLaneHasOwner(t, ctx, database, oldPID, store.IssueOwner(b), false) {
		t.Fatalf("previous PATCH is not waiting on %s's owner lock", b)
	}
	if held := rankLaneHasBoardLock(t, ctx, database, oldPID, project, true); held != !ownerFirst {
		t.Errorf("previous PATCH holds the board rank lock while waiting on %s: %t, want %t from its lock-order probe", b, held, !ownerFirst)
	}
	second := crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + b, fmt.Sprintf(`{"rank":{"after":%q}}`, d)}.send()
	currentPID := rankLaneWaiter(t, ctx, database, currentApplication, "current PATCH to wait behind the previous PATCH or the test holder", second, oldPID, holder.Conn().PgConn().PID())
	if ownerFirst && !rankLaneHasOwner(t, ctx, database, currentPID, store.IssueOwner(b), false) {
		t.Errorf("current PATCH did not queue on %s's owner lock", b)
	}
	releaseRankLaneHolder(t, ctx, holder)

	firstAnswer := answerWithin(t, first, answerBound, "previous PATCH")
	secondAnswer := answerWithin(t, second, answerBound, "current PATCH")
	after := rankLaneBoard(t, ctx, database, project)
	if len(after) != len(keys) {
		t.Fatalf("board after both moves = %+v, want %d cards", after, len(keys))
	}
	firstMoved := requireRankLaneMove(t, ctx, database, previous, ownerFirst, before[0], after, firstAnswer)
	secondMoved := requireRankLaneMove(t, ctx, database, current, ownerFirst, before[1], after, secondAnswer)
	for _, card := range before[2:] {
		if !slices.Contains(after, card) {
			t.Errorf("unmoved card changed: before %+v, board after %+v", card, after)
		}
	}
	order := make([]string, 0, len(after))
	for _, card := range after {
		order = append(order, card.Key)
	}
	switch {
	case firstMoved && secondMoved:
		if !slices.Equal(order, []string{a, c, d, b}) && !slices.Equal(order, []string{c, d, b, a}) {
			t.Errorf("order %v does not match either serial order of the two committed moves", order)
		}
	case firstMoved:
		if want := []string{b, a, c, d}; !slices.Equal(order, want) {
			t.Errorf("order %v, want %v after only the previous PATCH committed", order, want)
		}
	case secondMoved:
		if want := []string{a, c, d, b}; !slices.Equal(order, want) {
			t.Errorf("order %v, want %v after only the current PATCH committed", order, want)
		}
	default:
		t.Errorf("neither PATCH committed: previous %s; current %s", firstAnswer, secondAnswer)
	}
}

func requireRankLaneMove(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess, sameOrder bool, before rankLaneCard, after []rankLaneCard, answer httpAnswer) bool {
	t.Helper()
	index := slices.IndexFunc(after, func(card rankLaneCard) bool { return card.Key == before.Key })
	if index < 0 {
		t.Fatalf("%s disappeared after PATCH answered %s", before.Key, answer)
	}
	card := after[index]
	var events []string
	if err := database.Pool.QueryRow(ctx, `select array(select payload->>'rank' from events
		where issue_key = $1 and type = 'issue.updated' and payload ? 'rank')`, before.Key).Scan(&events); err != nil {
		t.Fatal(err)
	}
	switch answer.status {
	case http.StatusOK:
		var moved rankLaneCard
		if err := json.Unmarshal(answer.body, &moved); err != nil || moved.Key != card.Key || moved.Rank != card.Rank || card.Rank == before.Rank || card.Parent != before.Parent || !slices.Equal(events, []string{card.Rank}) {
			t.Errorf("PATCH of %+v answered %s (decode %v), stored %+v and event ranks %v; want one committed move", before, answer, err, card, events)
		}
		if strings.Contains(process.Output.String(), "40P01") {
			t.Errorf("successful PATCH of %s logged a deadlock:\n%s", before.Key, process.Output.String())
		}
		return true
	case http.StatusInternalServerError:
		if sameOrder {
			t.Errorf("PATCH of %s with owner-first builds answered %s, want 200", before.Key, answer)
		}
		testwait.Eventually(t, "PATCH of "+before.Key+" to log SQLSTATE 40P01 for its 500", func() bool {
			return strings.Contains(process.Output.String(), "40P01")
		})
		if card != before || len(events) != 0 {
			t.Errorf("failed PATCH of %+v stored %+v and event ranks %v, want no changes", before, card, events)
		}
	default:
		t.Errorf("PATCH of %s answered %s, want 200 or a deadlock's 500", before.Key, answer)
	}
	return false
}

const (
	rankLaneProject = "CORE"
	rankLaneMoved   = rankLaneProject + "-2"
	rankLaneLast    = rankLaneProject + "-4"
	rankLaneNew     = rankLaneProject + "-5"
)

func TestALastReleaseCreateAndARankMoveNamingItsKeyAndAReadMarkAllFinish(t *testing.T) {
	for _, row := range []struct {
		name, body, code, message string
		lateCreate                bool
	}{
		{"neighbour", fmt.Sprintf(`{"rank":{"after":%q}}`, rankLaneNew), "RANK_INPUT", "rank neighbor does not exist", false},
		{"parent", fmt.Sprintf(`{"parent":%q,"rank":{"after":%q}}`, rankLaneNew, rankLaneLast), "PARENT_INPUT", fmt.Sprintf("parent issue %s not found", rankLaneNew), false},
		{"first read then create", fmt.Sprintf(`{"rank":{"after":%q}}`, rankLaneNew), "RANK_INPUT", "rank neighbor does not exist", true},
		{"parent without rank", fmt.Sprintf(`{"parent":%q}`, rankLaneNew), "PARENT_INPUT", fmt.Sprintf("parent issue %s not found", rankLaneNew), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			builds := newTwoBuilds(t)
			previous := builds.startNamed(t, true, previousApplication)
			current := builds.startNamed(t, false, currentApplication)
			database, ctx := builds.database, testwait.Context(t)
			seedRankLane(t, current, database, rankLaneProject)
			before := rankLaneBoard(t, ctx, database, rankLaneProject)
			create := crossBuildWrite{previous, http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"New board card","force":true}`, rankLaneProject)}
			move := crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + rankLaneMoved, row.body}
			var created, moved httpAnswer
			if row.lateCreate {
				created, moved = rankLaneCreateAfterFirstRead(t, ctx, database, create, move)
			} else {
				created, moved = rankLaneCreateBesideMark(t, ctx, database, create, move)
			}
			var newIssue rankLaneCard
			if err := json.Unmarshal(created.body, &newIssue); err != nil || created.status != http.StatusCreated || newIssue.Key != rankLaneNew {
				t.Errorf("create answered %s (decode %v), want 201 %s", created, err, rankLaneNew)
			}
			var refusal struct{ Code, Error string }
			if err := json.Unmarshal(moved.body, &refusal); err != nil || moved.status != http.StatusBadRequest || refusal.Code != row.code || refusal.Error != row.message {
				t.Errorf("PATCH answered %s (decode %v), want 400 %s: %s", moved, err, row.code, row.message)
			}
			requireNoDeadlockLogged(t, builds, previous, current)
			after := rankLaneBoard(t, ctx, database, rankLaneProject)
			if len(before) != 4 || len(after) != 5 || after[4].Key != rankLaneNew || !slices.Equal(before, after[:4]) {
				t.Errorf("board before = %+v; after = %+v, want only %s appended", before, after, rankLaneNew)
			}
		})
	}
}

func rankLaneCreateBesideMark(t *testing.T, ctx context.Context, database *store.Store, create, move crossBuildWrite) (httpAnswer, httpAnswer) {
	t.Helper()
	mark, thread, cutoff := seedRankLaneMark(t, ctx, database, move.process)
	holder := rankLaneHolder(t, ctx, database)
	if _, err := rankorder.Lock(ctx, holder, rankorder.Board(rankLaneProject)); err != nil {
		t.Fatal(err)
	}
	created := create.send()
	createPID, _ := queuedBackend(t, database, holder, previousApplication, boardRankStatement, rankLaneWaitBound)
	if !rankLaneHasBoardLock(t, ctx, database, createPID, rankLaneProject, false) || !rankLaneHasOwner(t, ctx, database, createPID, store.ProjectOwner(rankLaneProject), true) {
		t.Fatal("create did not hold the project owner lock while waiting on the board rank lock")
	}
	marked := mark.send()
	markPID := rankLaneWaiter(t, ctx, database, currentApplication, "read mark to wait behind the create", marked, createPID)
	if !rankLaneHasOwner(t, ctx, database, markPID, store.ProjectOwner(rankLaneProject), false) || !rankLaneHasOwner(t, ctx, database, markPID, store.IssueOwner(rankLaneMoved), true) {
		t.Fatalf("read mark did not hold %s's owner lock while waiting on the project's", rankLaneMoved)
	}
	moved := move.send()
	patchPID := rankLaneWaiter(t, ctx, database, currentApplication, "PATCH to wait behind the read mark", moved, markPID)
	if !rankLaneHasOwner(t, ctx, database, patchPID, store.IssueOwner(rankLaneMoved), false) {
		t.Fatalf("PATCH is not waiting on %s's owner lock", rankLaneMoved)
	}
	if rankLaneHasOwner(t, ctx, database, patchPID, store.IssueOwner(rankLaneNew), true) {
		t.Errorf("PATCH holds %s before its row exists", rankLaneNew)
	}
	releaseRankLaneHolder(t, ctx, holder)
	createAnswer := answerWithin(t, created, answerBound, "create")
	moveAnswer := answerWithin(t, moved, answerBound, "PATCH naming the next issue")
	if answer := answerWithin(t, marked, answerBound, "read mark"); answer.status != http.StatusNoContent {
		t.Errorf("read mark answered %s, want 204", answer)
	} else {
		var got time.Time
		if err := database.Pool.QueryRow(ctx, `select read_through from user_threads where login = $1 and thread_id = $2`, dispatchTestLogin, thread).Scan(&got); err != nil || !got.Equal(cutoff) {
			t.Errorf("read through %s (error %v), want %s", got, err, cutoff)
		}
	}
	return createAnswer, moveAnswer
}

func seedRankLaneMark(t *testing.T, ctx context.Context, database *store.Store, current *dispatchProcess) (crossBuildWrite, string, time.Time) {
	t.Helper()
	path := "/api/v1/issues/" + rankLaneMoved + "/comments"
	body := current.call(t, http.MethodPost, path, `{"body":"Ready?"}`, http.StatusCreated)
	var root struct{ ID string }
	if err := json.Unmarshal(body, &root); err != nil || root.ID == "" {
		t.Fatalf("read thread root: %v: %s", err, body)
	}
	reply := current.send(t, http.MethodPost, path, fmt.Sprintf(`{"body":"Yes.","reply_to":%q}`, root.ID), asUser("bob"))
	if reply.status != http.StatusCreated {
		t.Fatalf("reply on the thread: %s", reply)
	}
	var cutoff time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	mark := crossBuildWrite{current, http.MethodPut, "/api/v1/me/threads/" + root.ID + "/read", fmt.Sprintf(`{"read_through":%q}`, cutoff.UTC().Format(time.RFC3339Nano))}
	return mark, root.ID, cutoff
}

func rankLaneCreateAfterFirstRead(t *testing.T, ctx context.Context, database *store.Store, create, move crossBuildWrite) (httpAnswer, httpAnswer) {
	t.Helper()
	// Use the owner lock as the test hook: the PATCH does its plain existence
	// read before it can queue here. A separate create can commit while it waits.
	holder := rankLaneHolder(t, ctx, database)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(rankLaneMoved)); err != nil {
		t.Fatal(err)
	}
	moved := move.send()
	patchPID, _ := queuedBackend(t, database, holder, currentApplication, ownerLockStatement, rankLaneWaitBound)
	if !rankLaneHasOwner(t, ctx, database, patchPID, store.IssueOwner(rankLaneMoved), false) || rankLaneHasOwner(t, ctx, database, patchPID, store.IssueOwner(rankLaneNew), true) {
		t.Fatalf("PATCH did not queue on %s without locking %s", rankLaneMoved, rankLaneNew)
	}
	created := answerWithin(t, create.send(), answerBound, "create while the PATCH waits after its first read")
	releaseRankLaneHolder(t, ctx, holder)
	return created, answerWithin(t, moved, answerBound, "PATCH after the named neighbour's create")
}
