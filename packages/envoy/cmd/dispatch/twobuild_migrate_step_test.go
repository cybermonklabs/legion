//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

//nolint:paralleltest // it starts a second process of the earlier build while its first runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestAFailedMigrateStepLeavesTheEarlierBuildServingEveryRequest(t *testing.T) {
	b := unmigratedPair(t, openPreviousBuild(t))
	binary := candidateWithLaneMigration(t, "blocked", `alter table projects add column twobuild_pending int;`)
	var old [2]*dispatchProcess
	var pids [len(old)]int
	var instances [len(old)]string
	for i := range old {
		old[i] = b.startPrevious(t, nil)
		pids[i] = old[i].Cmd.Process.Pid
		registered := testwait.Until(t, fmt.Sprintf("PID %d to join the registry", pids[i]), func() ([]string, bool) {
			instances := laneRegistry(t, b.database)
			return instances, len(instances) == i+1
		})
		for _, instance := range registered {
			if !slices.Contains(instances[:i], instance) {
				instances[i] = instance
				break
			}
		}
	}
	ctx := testwait.Context(t)
	// Apply the candidate's own migrations first, beside the earlier processes, as a migrate step
	// does while they serve. A real migration of the candidate that also takes projects would
	// otherwise fail on the lock below before migrate reached the planted one, so only
	// twobuild_blocked is left pending when the lock is taken.
	if err := b.database.Migrate(ctx); err != nil {
		t.Fatalf("apply the candidate's migrations before the planted one: %v", err)
	}
	holder, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table projects in access share mode`); err != nil {
		t.Fatal(err)
	}

	reads := make([]*laneReadStream, 0, len(old))
	for _, p := range old {
		stream := startLaneReadStream(t, p, laneReadProjects, 20*time.Millisecond)
		stream.waitForAnswer(t)
		reads = append(reads, stream)
	}
	step := startLaneMigrate(t, binary, b.databaseURL(t), lanePage(t))
	testwait.Eventually(t, "the planted migration waiting for ACCESS EXCLUSIVE on projects", func() bool {
		select {
		case <-step.Exited:
			t.Fatalf("migrate did not reach the planted lock:\n%s", step.Output)
		default:
		}
		return migrateRead[bool](t, b.database, `select exists (
			select from pg_locks where relation = 'public.projects'::regclass
			and database = (select oid from pg_database where datname = current_database())
			and mode = 'AccessExclusiveLock' and not granted
		)`)
	})
	finishLaneMigrate(t, step, 1)
	output := step.Output.String()
	if !strings.Contains(output, "twobuild_blocked.up.sql") ||
		(!strings.Contains(output, "lock timeout") && !strings.Contains(output, "lock_timeout")) {
		t.Fatalf("migrate did not fail on the planted migration's lock wait:\n%s", output)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for i, stream := range reads {
		stream.finish(t, 0)
		select {
		case <-old[i].Exited:
			t.Fatalf("earlier process %d exited: %s", pids[i], old[i].Output)
		default:
		}
		if err := syscall.Kill(pids[i], 0); err != nil {
			t.Errorf("original PID %d (registry instance %s) is not running: %v", pids[i], instances[i], err)
		}
		getJSON(t, old[i], laneReadProjects, nil)
	}
	registered := laneRegistry(t, b.database)
	if len(registered) != len(instances) {
		t.Errorf("registry after failed migrate = %v, want exactly %v", registered, instances)
	}
	for i, instance := range instances {
		if !slices.Contains(registered, instance) {
			t.Errorf("registry no longer names instance %s of PID %d: %v", instance, pids[i], registered)
		}
	}
}

func TestAnOlderBuildGivenTheStepSettingBootsAsItDidBefore(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	if hasLaneMigrate(t, build.path("envoy-dispatch")) {
		// CI also pairs the candidate with itself; use the pinned historical binary if present.
		build = openRollbackFloorBuild(t)
	}
	for _, mode := range []string{"unset", "on"} {
		t.Run(mode, func(t *testing.T) {
			b := unmigratedPair(t, build)
			var env map[string]string
			if mode == "on" {
				env = map[string]string{"DISPATCH_MIGRATE_STEP": "on"}
			}
			old := b.startPrevious(t, env)
			old.createProject(t, "OLD", "The earlier build wrote this")
			if got := getJSON(t, old, laneReadProjects, nil); !strings.Contains(string(got), "The earlier build wrote this") {
				t.Fatalf("the earlier build did not read its project: %s", got)
			}
			if count := migrateRead[int](t, b.database, `select count(*) from schema_migrations`); count == 0 {
				t.Fatal("the earlier build did not migrate the empty database")
			}
		})
	}
}

const candidateTickApplication = "twobuild-candidate-tick"

// A process of the rollback floor 91be99d7ce57 (protocol 1) writes an ask whose asks row names no
// node after the step-on candidate's first /readyz 200. Every /readyz read answers 200 meanwhile,
// and the first candidate DecisionStep.Run tick that reads the asks owed after the write marks that
// row and states the ask's facts, in its asks pass since the floor wrote the ask's node, within one
// tick interval of the write. requireAskTick joins per-ask SQL witnesses to that source path.
//
//nolint:paralleltest // it starts the candidate while the earlier build's process runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone; and it holds the stating tick's start to one docs.BlockIndexReconcileInterval after the earlier build's 201 (requireStatedWithinInterval), a wall-clock bound load could break.
func TestAnAskAnOlderBuildWritesAfterTheFirstReadyIsStatedByTheCandidatesTick(t *testing.T) {
	b, old, issue := mixedDecisionPair(t)
	b.b = b.launchCurrent(t, releaseDSN(t, b.databaseURL(t), "application_name", candidateTickApplication), nil)
	waitTwoBuildReady(t, b.b)
	ready := startLaneReadStream(t, b.b, "/readyz", 25*time.Millisecond)
	ready.waitForAnswer(t)
	ask, answered := openEarlierAsk(t, old, issue)
	requireStatedWithinInterval(t, ask, requireAskTick(t, b, ask, answered), answered)
	ready.finish(t, 0)
	requireReadyz(t, b.b.url(""), time.Second)
}

// A process of the rollback floor 91be99d7ce57 (protocol 1) writes an ask whose asks row names no
// node after the candidate's migrate step ends and before the candidate starts, so before its
// first readiness read, while the held registry keeps the candidate from registering and so from
// starting its decisions tick. The candidate answers its first /readyz 200 with no second migrate
// run, its tick then marks the row and states the ask's facts (requireAskTick), and the floor
// answers every read throughout. The registry hold leaves the tick's start unbounded, so this test
// sets no tick-start bound. It passes the floor's 201, so a read after the 201, by a tick before
// the stating one, that missed the ask in a pass that can find it fails the test
// (requireFirstAskTick).
//
//nolint:paralleltest // it starts the candidate while the earlier build's process runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestTheFirstCandidateIsReadyThoughAnOlderBuildWroteAnAskAfterTheStep(t *testing.T) {
	b, old, issue := mixedDecisionPair(t)
	reads := startLaneReadStream(t, old, laneReadProjects, 25*time.Millisecond)
	reads.waitForAnswer(t)
	unlock := holdServingRegistry(t, b.database)
	ask, answered := openEarlierAsk(t, old, issue)
	b.b = b.launchCurrent(t, releaseDSN(t, b.databaseURL(t), "application_name", candidateTickApplication), nil)
	testwait.Eventually(t, "the candidate's registration waiting on the held registry", func() bool {
		return migrateRead[bool](t, b.database, `select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1
			and query like '%pg_advisory_xact_lock($1)%' and `+lockwaittest.WaitingOn("advisory")+`)`, candidateTickApplication)
	})
	waitReadyz(t, b.b, "registry")
	if migrateRead[bool](t, b.database, `select node_kind is not null or node_address is not null
		from asks a where a.id = $1::uuid`, ask) {
		t.Fatalf("ask %s's row names a node while the candidate is still waiting to register", ask)
	}
	unlock()
	waitTwoBuildReady(t, b.b)
	requireAskTick(t, b, ask, answered)
	reads.finish(t, 0)
}

func mixedDecisionPair(t *testing.T) (*twoBuilds, *dispatchProcess, string) {
	t.Helper()
	b := unmigratedPair(t, openRollbackFloorBuild(t))
	old := b.startPrevious(t, nil)
	b.migrateLane(t, b.executable)
	old.createProject(t, "TICK", "The earlier build writes asks")
	issue, _ := old.createIssueIn(t, "TICK", "The decisions step", "# Decisions\n")
	// These rows commit with the writes they witness. An ask counts as marked once its asks row
	// names its node, whoever wrote the node; the node insert and each ask fact have witnesses of
	// their own.
	migrateSQL(t, b.database, `
		create schema twobuild_harness;
		create table twobuild_harness.ask_writes (
			ask_id uuid not null, action text not null, marked boolean not null, writer text not null,
			written_at timestamptz not null, backend_pid integer not null, transaction_id text not null,
			primary key (ask_id, action)
		);
		create table twobuild_harness.ask_facts (
			ask_id uuid not null, tuple_seq bigint primary key, kind text not null,
			to_kind text not null, to_id text not null, asserted boolean not null, source_event bigint not null,
			writer text not null, written_at timestamptz not null, backend_pid integer not null, transaction_id text not null
		);
		create function twobuild_harness.witness_ask() returns trigger language plpgsql as $$
		begin
			insert into twobuild_harness.ask_writes
			values (new.id, tg_op, new.node_kind is not null or new.node_address is not null,
				current_setting('application_name'), clock_timestamp(), pg_backend_pid(), pg_current_xact_id()::text);
			return new;
		end $$;
		create function twobuild_harness.witness_ask_node() returns trigger language plpgsql as $$
		begin
			insert into twobuild_harness.ask_writes
			values (new.id::uuid, 'NODE',
				exists (select from asks a where a.id = new.id::uuid and a.node_kind is not null),
				current_setting('application_name'), clock_timestamp(), pg_backend_pid(), pg_current_xact_id()::text);
			return new;
		end $$;
		create function twobuild_harness.witness_ask_fact() returns trigger language plpgsql as $$
		begin
			insert into twobuild_harness.ask_facts
			values (new.from_id::uuid, new.seq, new.kind, new.to_kind, new.to_id, new.asserted, new.source_event,
				current_setting('application_name'), clock_timestamp(), pg_backend_pid(), pg_current_xact_id()::text);
			return new;
		end $$;
		create trigger lane_open_ask after insert on asks for each row execute function twobuild_harness.witness_ask();
		create trigger lane_mark_ask after update on asks for each row
			when (old.node_kind is null and new.node_kind is not null) execute function twobuild_harness.witness_ask();
		create trigger lane_ask_node after insert on graph_nodes for each row
			when (new.kind = 'ask') execute function twobuild_harness.witness_ask_node();
		create trigger lane_ask_fact after insert on graph_tuples for each row
			when (new.from_kind = 'ask' and new.kind in ('authored_by', 'answer_state', 'anchored_to', 'owned_by', 'part_of'))
			execute function twobuild_harness.witness_ask_fact();`)
	return b, old, issue
}

func openEarlierAsk(t *testing.T, old *dispatchProcess, issue string) (string, time.Time) {
	t.Helper()
	body := old.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"When should this be stated?"}`, http.StatusCreated)
	answered := time.Now()
	var ask struct{ ID string }
	if err := json.Unmarshal(body, &ask); err != nil || ask.ID == "" {
		t.Fatalf("earlier build's create ask: %v: %s", err, body)
	}
	return ask.ID, answered
}

func markedAsk(t *testing.T, db *store.Store, ask string) bool {
	t.Helper()
	return migrateRead[bool](t, db, `select coalesce(a.node_kind = 'ask' and a.node_address = a.id::text, false)
		and exists (select from graph_nodes n where n.kind = 'ask' and n.id = a.id::text)
		from asks a where a.id = $1::uuid`, ask)
}

// askStated is the ask's INSERT and UPDATE witness times and its stating tick's start.
type askStated struct {
	opened, marked, started time.Time
}

// requireAskTick joins the ask's committed marker and fact witnesses to the candidate's source-side
// batch log (requireAskWriteSource) by ask ID, backend and transaction. The floor writes the ask's
// node in the transaction that inserts its asks row, so the node witness must be that
// transaction's, and the candidate's asks pass, not its object pass, is the one that states the
// row. It then requires the first tick whose actual batch membership includes ask to be its facts
// writer.
// The answered argument is the test's time after the floor's 201: the insert trigger and the 201
// bracket that commit, which commits the ask's node too, and no tick before the stating one may
// have read the asks owed after the 201, in a pass that can find the ask, without it
// (requireFirstAskTick). It answers the stating tick's times: when the ask was opened, when it was
// marked and when that tick started.
func requireAskTick(t *testing.T, b *twoBuilds, ask string, answered time.Time) askStated {
	t.Helper()
	opened := readAskWrite(t, b.database, ask, "INSERT")
	if opened.Marked {
		t.Fatalf("the floor opened ask %s with its row already naming a node", ask)
	}
	node := readAskWrite(t, b.database, ask, "NODE")
	if node.Backend != opened.Backend || node.Transaction != opened.Transaction {
		t.Fatalf("ask %s's node was not written in the floor's open of the ask: node=%+v opened=%+v", ask, node, opened)
	}
	const backfill = `msg="dispatch: decisions step stated rows written before this release on the store" kind=asks rows=1 `
	testwait.WithinPolling(t, 2*docs.BlockIndexReconcileInterval, 25*time.Millisecond, "the candidate's decisions tick to state ask "+ask, func() bool {
		output := b.b.Output.String()
		return len(completeLines(output, backfill)) > 0 &&
			len(askBatchWriteLines(output, ask, "writeAskBatch")) > 0 && markedAsk(t, b.database, ask)
	})
	marked := readAskWrite(t, b.database, ask, "UPDATE")
	if marked.Writer != candidateTickApplication {
		t.Fatalf("ask %s's marker writer is %q, want candidate %q", ask, marked.Writer, candidateTickApplication)
	}
	output := b.b.Output.String()
	factsSource := requireAskWriteSource(t, output, ask, "writeAskBatch", marked)
	started := decisionStepLogTime(t, factsSource, "tick_started")
	if aggregate := requireStatingTick(t, output, backfill, ask); !aggregate.Equal(started) {
		t.Errorf("ask %s's facts were written by tick %s, but the asks report names tick %s", ask, started, aggregate)
	}
	output = waitForAskTickFinished(t, b.b, started)
	requireAskFactWitnesses(t, b.database, ask, marked)
	t.Logf("ask %s committed SQL writes: %s", ask, migrateRead[string](t, b.database,
		`select jsonb_agg(to_jsonb(w) order by written_at)::text from twobuild_harness.ask_writes w where ask_id = $1`, ask))
	t.Logf("ask %s committed SQL facts: %s", ask, migrateRead[string](t, b.database,
		`select jsonb_agg(to_jsonb(f) order by tuple_seq)::text from twobuild_harness.ask_facts f where ask_id = $1`, ask))
	t.Logf("ask %s facts and marking source: %s", ask, factsSource)

	firstTick := requireFirstAskTick(t, output, ask, opened.At, answered, started)
	if !firstTick.Equal(started) {
		t.Errorf("the first eligible tick did not state ask %s: first read it on tick %s, facts and marking were written by tick %s", ask, firstTick, started)
	}
	for line := range strings.Lines(output) {
		if strings.Contains(line, "decisions step backfill; the next tick tries again") ||
			strings.Contains(line, "decisions step tick; the next tick tries again") {
			t.Errorf("the candidate had a decisions step failure while ask %s was owed: %s", ask, line)
		}
	}
	t.Logf("the candidate's decisions tick stated ask %s", ask)
	return askStated{opened: opened.At, marked: marked.At, started: started}
}

// requireStatedWithinInterval requires the tick that stated ask to start within one tick
// interval (docs.BlockIndexReconcileInterval) after the earlier build's 201, answered.
// requireAskTick's wait still allows two intervals so that a late writer's evidence is present
// when this tighter bound fails.
func requireStatedWithinInterval(t *testing.T, ask string, stated askStated, answered time.Time) {
	t.Helper()
	t.Logf("ask %s was stated %.1f ms after the earlier build opened it", ask, float64(stated.marked.Sub(stated.opened).Microseconds())/1000)
	t.Logf("the tick that stated ask %s started %.1f ms after the earlier build opened it", ask, float64(stated.started.Sub(stated.opened).Microseconds())/1000)
	t.Logf("the tick that stated ask %s started %s after the earlier build's 201; the 201 was %s after its insert trigger", ask, stated.started.Sub(answered), answered.Sub(stated.opened))
	if stated.started.Sub(answered) > docs.BlockIndexReconcileInterval {
		t.Errorf("the tick that stated ask %s started %s after the earlier build's 201, want at most one %s tick interval", ask, stated.started.Sub(answered), docs.BlockIndexReconcileInterval)
	}
}

type askWriteWitness struct {
	Marked      bool
	Writer      string
	At          time.Time
	Backend     string
	Transaction string
}

func readAskWrite(t *testing.T, db *store.Store, ask, action string) askWriteWitness {
	t.Helper()
	var witness askWriteWitness
	if err := db.Pool.QueryRow(testwait.Context(t), `
		select marked, writer, written_at, backend_pid::text, transaction_id
		from twobuild_harness.ask_writes where ask_id = $1 and action = $2
	`, ask, action).Scan(&witness.Marked, &witness.Writer, &witness.At, &witness.Backend, &witness.Transaction); err != nil {
		t.Fatalf("read ask %s's %s witness: %v", ask, action, err)
	}
	return witness
}

// The unanchored question created by openEarlierAsk owes its author and answer state.
// Both must be caused by its opening event and commit in the transaction that marks the ask.
func requireAskFactWitnesses(t *testing.T, db *store.Store, ask string, marked askWriteWitness) {
	t.Helper()
	var author model.Actor
	if err := json.Unmarshal(migrateRead[[]byte](t, db, `select author from asks where id = $1`, ask), &author); err != nil {
		t.Fatalf("read ask %s's author: %v", ask, err)
	}
	kind, id, named := graphstore.AuthorOf(author)
	if !named {
		t.Fatalf("the earlier build's ask %s names no author: %+v", ask, author)
	}
	if !migrateRead[bool](t, db, `
		select count(*) = 2
		  and bool_and(f.writer = $2 and f.backend_pid::text = $3 and f.transaction_id = $4
		               and f.written_at <= $5 and f.asserted and f.source_event = e.id)
		  and bool_or(f.kind = 'authored_by' and f.to_kind = $6 and f.to_id = $7)
		  and bool_or(f.kind = 'answer_state' and f.to_kind = 'value' and f.to_id = a.state)
		from twobuild_harness.ask_facts f
		join asks a on a.id = f.ask_id
		join events e on e.type = 'ask.opened' and e.payload->>'id' = a.id::text
		where f.ask_id = $1
	`, ask, marked.Writer, marked.Backend, marked.Transaction, marked.At, kind, id) {
		t.Errorf("ask %s's author and answer-state facts do not match its opening event and marking transaction %+v", ask, marked)
	}
}

const askBatchReadLine = `msg="dispatch: ask backfill read a batch"`
const askBatchWriteLine = `msg="dispatch: ask backfill committed a batch"`
const finishedDecisionTickLine = `msg="dispatch: decisions step finished tick"`

func askIDsOf(line string) []string {
	parsed, _ := dispatchlog.TextLine(line)
	ids, _ := parsed.Field("ask_ids")
	if ids == "" {
		return nil
	}
	return strings.Split(ids, ",")
}

func askBatchWriteLines(output, ask, writer string) []string {
	var found []string
	for _, line := range completeLines(output, askBatchWriteLine, "writer="+writer+" ") {
		if slices.Contains(askIDsOf(line), ask) {
			found = append(found, line)
		}
	}
	return found
}

// requireAskWriteSource answers the one committed-write line of writer that holds ask and joins
// witness: its backend_pid is the witness's, and either its transaction_id is the witness's or,
// for a line that names no transaction (an object pass batch off a decisions tick), its
// committed_at is no earlier than the witness at the log's millisecond precision.
func requireAskWriteSource(t *testing.T, output, ask, writer string, witness askWriteWitness) string {
	t.Helper()
	// The log carries milliseconds and the witness microseconds, so a commit logged in the
	// millisecond of its write compares at the log's precision.
	written := witness.At.Truncate(time.Millisecond)
	var matches []string
	for _, line := range askBatchWriteLines(output, ask, writer) {
		if decisionStepLogAttr(t, line, "backend_pid") != witness.Backend {
			continue
		}
		parsed, _ := dispatchlog.TextLine(line)
		transaction, named := parsed.Field("transaction_id")
		if named && transaction == witness.Transaction ||
			!named && !decisionStepLogTime(t, line, "committed_at").Before(written) {
			matches = append(matches, line)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("ask %s's committed %s witness %+v matches %d source writes, want one:\n%s", ask, writer, witness, len(matches), output)
	}
	if committed := decisionStepLogTime(t, matches[0], "committed_at"); committed.Before(written) {
		t.Errorf("ask %s's source claims commit at %s before its SQL write at %s", ask, committed, witness.At)
	}
	return matches[0]
}

// requireFirstAskTick answers the first tick whose asks-pass read holds ask. It uses actual
// membership, not an aggregate count or the time of a different read: seeing ask proves its insert
// committed before that read's SQL snapshot, including a read that began while the floor's request
// was still committing. The floor writes the ask's node with its row, so no object-pass read may
// hold the ask.
//
// It also fails each asks-pass read of a tick before stating that could not have missed ask, and
// did (answered is the test's time after the floor's 201, which follows the commit of the ask's row
// and node):
//   - it succeeded;
//   - it started after the 201: read_at is logged truncated to the millisecond, so a read_at after
//     answered proves it;
//   - it began below the ask's id: its after, in the uuid text order the reads page in;
//   - and its ask_ids do not hold the ask.
func requireFirstAskTick(t *testing.T, output, ask string, opened, answered, stating time.Time) time.Time {
	t.Helper()
	type reads struct{ objects, asks int }
	byTick := map[time.Time]reads{}
	var first time.Time
	for _, line := range completeLines(output, askBatchReadLine) {
		parsed, _ := dispatchlog.TextLine(line)
		if _, fromTick := parsed.Field("tick_started"); !fromTick {
			continue
		}
		tick := decisionStepLogTime(t, line, "tick_started")
		if tick.After(stating) {
			continue
		}
		at, done := decisionStepLogTime(t, line, "read_at"), decisionStepLogTime(t, line, "read_done")
		if at.IsZero() || at.Before(tick) || done.Before(at) {
			t.Errorf("ask batch read has invalid times: %s", line)
		}
		succeeded := decisionStepLogAttr(t, line, "succeeded") == "true"
		if !succeeded {
			t.Errorf("the candidate failed to read an ask batch: %s", line)
		}
		read := byTick[tick]
		pass := decisionStepLogAttr(t, line, "pass")
		switch pass {
		case "objects":
			read.objects++
		case "asks":
			read.asks++
		default:
			t.Errorf("unknown ask read pass %q: %s", pass, line)
		}
		byTick[tick] = read
		decisionStepLogAttr(t, line, "ask_ids")
		members := askIDsOf(line)
		if rows, err := strconv.Atoi(decisionStepLogAttr(t, line, "rows")); err != nil || rows != len(members) {
			t.Errorf("ask batch read count does not match its own membership: %s", line)
		}
		if slices.Contains(members, ask) {
			if pass != "asks" {
				t.Errorf("a %s-pass read holds ask %s, whose node the floor wrote with its row: %s", pass, ask, line)
			} else {
				if done.Before(opened.Truncate(time.Millisecond)) {
					t.Errorf("ask %s was read before its insert trigger: %s", ask, line)
				}
				if first.IsZero() || tick.Before(first) {
					first = tick
				}
			}
		} else if pass == "asks" && tick.Before(stating) && succeeded && at.After(answered) &&
			decisionStepLogAttr(t, line, "after") < ask {
			t.Errorf("tick %s read the asks owed after ask %s was written and missed it: %s", tick, ask, line)
		}
		t.Logf("ask %s per-read evidence: %s", ask, line)
	}
	for _, line := range completeLines(output, finishedDecisionTickLine) {
		tick := decisionStepLogTime(t, line, "tick_started")
		if tick.After(stating) {
			continue
		}
		if decisionStepLogAttr(t, line, "succeeded") != "true" {
			t.Errorf("the candidate's decisions tick failed: %s", line)
		}
		read := byTick[tick]
		switch status := decisionStepLogAttr(t, line, "backfill_status"); status {
		case "complete":
			if read.objects == 0 || read.asks == 0 {
				t.Errorf("tick %s finished backfill without both ask read paths: objects=%d asks=%d", tick, read.objects, read.asks)
			}
		case "not_run":
			if read.objects != 0 || read.asks != 0 {
				t.Errorf("tick %s logged ask reads but says backfill did not run: %s", tick, line)
			}
		default:
			t.Errorf("tick %s did not complete its backfill: %s", tick, line)
		}
	}
	if first.IsZero() {
		t.Fatalf("no decisions tick recorded reading ask %s:\n%s", ask, output)
	}
	return first
}

// completeLines answers each line of output that ends in a newline and holds every one of parts,
// without its newline, so a line the candidate is still writing is never read.
func completeLines(output string, parts ...string) []string {
	var lines []string
	for line := range strings.Lines(output) {
		if body, ok := strings.CutSuffix(line, "\n"); ok && !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(body, part) }) {
			lines = append(lines, body)
		}
	}
	return lines
}

// requireStatingTick checks the existing one-row asks report. The per-ask SQL witnesses and
// source write, rather than this aggregate, establish which tick stated the ask.
func requireStatingTick(t *testing.T, output, backfill, ask string) time.Time {
	t.Helper()
	lines := completeLines(output, backfill)
	if len(lines) != 1 {
		t.Fatalf("the candidate logged %d lines stating ask %s, want exactly one holding %q:\n%s", len(lines), ask, backfill, output)
	}
	return decisionStepLogTime(t, lines[0], "tick_started")
}

// waitForAskTickFinished waits for the stating tick to end. Every read of that tick and all earlier
// ticks is then present, even if a later phase failed.
func waitForAskTickFinished(t *testing.T, p *dispatchProcess, started time.Time) string {
	t.Helper()
	var output string
	testwait.WithinPolling(t, docs.BlockIndexReconcileInterval, 25*time.Millisecond, "the stating tick's complete evidence", func() bool {
		output = p.Output.String()
		for _, line := range completeLines(output, finishedDecisionTickLine) {
			if decisionStepLogTime(t, line, "tick_started").Equal(started) {
				return true
			}
		}
		return false
	})
	return output
}

func decisionStepLogTime(t *testing.T, line, key string) time.Time {
	t.Helper()
	value := decisionStepLogAttr(t, line, key)
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse the %s of the candidate's line %q: %v", key, line, err)
	}
	return parsed
}

func decisionStepLogAttr(t *testing.T, line, key string) string {
	t.Helper()
	parsed, _ := dispatchlog.TextLine(line)
	value, ok := parsed.Field(key)
	if !ok {
		t.Fatalf("the candidate's line has no %s: %q", key, line)
	}
	return value
}

// laneRead gives requests a deadline above the runner's per-attempt lock wait. The caller can
// still judge a tighter latency bound against the measured request time.
func laneRead(ctx context.Context, p *dispatchProcess, path string) (time.Duration, error) {
	begin := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 2*pgmigrate.LockTimeout+5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url(path), nil)
	if err != nil {
		return 0, err
	}
	req.Header = asUser(dispatchTestLogin)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return time.Since(begin), err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
		return time.Since(begin), fmt.Errorf("status %d: %s (read error: %v)", res.StatusCode, body, err)
	}
	_, err = io.Copy(io.Discard, res.Body)
	return time.Since(begin), err
}

type laneReadStats struct {
	failed int
	first  error
}

type laneReadStream struct {
	p              *dispatchProcess
	path           string
	answers        atomic.Int64
	longest        atomic.Int64
	stats          laneReadStats
	stopSubmitting func()
	done           <-chan struct{}
}

// startLaneReadStream stops submitting, but does not cancel, requests when stop is called.
// Joining observes every answer, including any request blocked when the stream stopped.
func startLaneReadStream(t *testing.T, p *dispatchProcess, path string, pace time.Duration) *laneReadStream {
	t.Helper()
	stream := &laneReadStream{p: p, path: path}
	ctx := testwait.Context(t)
	stop, done := make(chan struct{}), make(chan struct{})
	stream.stopSubmitting = sync.OnceFunc(func() { close(stop) })
	stream.done = done
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			elapsed, err := laneRead(ctx, p, path)
			if ns := elapsed.Nanoseconds(); ns > stream.longest.Load() {
				stream.longest.Store(ns)
			}
			if err != nil {
				stream.stats.failed++
				if stream.stats.first == nil {
					stream.stats.first = err
				}
			}
			stream.answers.Add(1)
			if pace > 0 {
				select {
				case <-stop:
					return
				case <-time.After(pace):
				}
			}
		}
	}()
	t.Cleanup(func() { stream.stopSubmitting(); <-stream.done })
	return stream
}

func (s *laneReadStream) waitForAnswer(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "a response from "+s.p.url(s.path), func() bool { return s.answers.Load() > 0 })
}

func (s *laneReadStream) finish(t *testing.T, bound time.Duration) {
	t.Helper()
	s.stopSubmitting()
	<-s.done
	count := s.answers.Load()
	longest := time.Duration(s.longest.Load())
	t.Logf("%s: %d responses, %d failed, longest %s", s.p.url(s.path), count, s.stats.failed, longest)
	if count == 0 || s.stats.failed != 0 {
		t.Errorf("%s: %d requests, %d failed; first failure: %v", s.p.url(s.path), count, s.stats.failed, s.stats.first)
	}
	if bound > 0 && longest > bound {
		t.Errorf("%s: longest read %s exceeded %s", s.p.url(s.path), longest, bound)
	}
}
