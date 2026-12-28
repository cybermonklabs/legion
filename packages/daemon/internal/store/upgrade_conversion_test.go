package store

import (
	"context"
	"errors"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const newestVersionThe6ca8f1c4DaemonEmbeds = 20261223125516

func sOldStore(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := emptyDatabase(t)
	seed, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store the 6ca8f1c4 daemon wrote: %v", err)
	}
	t.Cleanup(seed.Close)
	migrateThrough(t, seed, newestVersionThe6ca8f1c4DaemonEmbeds)
	pending, unrecognised := conversionRecognises(seedRecorded(t, seed), embedded(t))
	if len(unrecognised) != 0 || !slices.ContainsFunc(pending, func(m migrations.Migration) bool { return m.Version == migrations.LossyVersions[0] }) {
		t.Fatalf("the 6ca8f1c4 store has %d pending versions and %v unrecognised, want every lossy version pending and none unrecognised", len(pending), unrecognised)
	}
	return seed, dsn
}

func embedded(t *testing.T) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	return all
}

func seedRecorded(t *testing.T, st *Store) map[int]bool {
	t.Helper()
	recorded := map[int]bool{}
	for _, version := range schemaVersionRows(t, st) {
		number, err := strconv.Atoi(version)
		if err != nil {
			t.Fatalf("schema_version holds %q, which is no version", version)
		}
		recorded[number] = true
	}
	return recorded
}

func bootingStore(t *testing.T, dsn, project string) *Store {
	t.Helper()
	st, err := OpenGated(context.Background(), dsn, pg.Gate{Project: project}, nil)
	if err != nil {
		t.Fatalf("open the store as a daemon of %s: %v", project, err)
	}
	t.Cleanup(st.Close)
	return st
}

type stepLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *stepLog) add(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *stepLog) read() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

const captureStoppedClaims = `insert into upgrade_captured_rows (conversion_id, version, statement, relation, row_key, row_image)
	select $1::uuid, $2::bigint, 'stopped claims', 'claims', c.token, to_jsonb(c) from claims c where c.state = 'suspended'`

func capturingSteps(log *stepLog) conversionSteps {
	return conversionSteps{
		before: func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
			log.add("before:" + strconv.Itoa(version))
			first := slices.IndexFunc(c.pending, func(m migrations.Migration) bool { return slices.Contains(migrations.LossyVersions, m.Version) })
			if first < 0 || c.pending[first].Version != version {
				return nil
			}
			_, err := tx.Exec(ctx, captureStoppedClaims, c.id, version)
			return err
		},
		after: func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
			log.add("after:" + strconv.Itoa(version))
			return nil
		},
		repair: func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
			log.add("repair")
			return nil
		},
		verify: func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
			log.add("verify")
			return nil
		},
	}
}

var (
	stageHandlers sync.Map
	installStages sync.Once
)

func onConversionStage(t *testing.T, project string, handle func(ctx context.Context, c *upgradeConversion, stage string)) {
	t.Helper()
	installStages.Do(func() {
		hook := conversionStage(func(ctx context.Context, c *upgradeConversion, stage string) {
			if handler, ok := stageHandlers.Load(c.project); ok {
				handler.(func(context.Context, *upgradeConversion, string))(ctx, c, stage)
			}
		})
		conversionFailpoint.Store(&hook)
	})
	if _, taken := stageHandlers.LoadOrStore(project, handle); taken {
		t.Fatalf("another test watches the conversion stages of %s", project)
	}
	t.Cleanup(func() { stageHandlers.Delete(project) })
}

type conversionIDs struct {
	mu  sync.Mutex
	ids []string
}

func (w *conversionIDs) watch(t *testing.T, project string) {
	t.Helper()
	onConversionStage(t, project, func(_ context.Context, c *upgradeConversion, stage string) {
		if stage == "commit" {
			w.mu.Lock()
			w.ids = append(w.ids, c.id)
			w.mu.Unlock()
		}
	})
}

func (w *conversionIDs) read() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ids)
}

func conversionCutovers(t *testing.T, st *Store) []string {
	t.Helper()
	if !tableHeld(t, st, "upgrade_cutover") {
		return nil
	}
	return rowsAsText(t, st, `select conversion_id::text || ' ' || state from upgrade_cutover order by written_at`)
}

func tableHeld(t *testing.T, st *Store, name string) bool {
	t.Helper()
	var held bool
	if err := st.Pool().QueryRow(context.Background(), "select to_regclass($1) is not null", name).Scan(&held); err != nil {
		t.Fatalf("look for %s: %v", name, err)
	}
	return held
}

func capturedClaims(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select row_key from upgrade_captured_rows where relation = 'claims' order by row_key`)
}

func recordABoot(t *testing.T, st *Store, project string) error {
	t.Helper()
	_, err := st.RecordBoot(context.Background(), project, time.Now().UTC())
	return err
}

func versionTexts(set []migrations.Migration) []string {
	texts := make([]string, len(set))
	for i, migration := range set {
		texts[i] = strconv.Itoa(migration.Version)
	}
	slices.Sort(texts)
	return texts
}

func sortedTexts(texts []string) []string {
	sorted := slices.Clone(texts)
	slices.Sort(sorted)
	return sorted
}

// A boot of a store the 6ca8f1c4 daemon wrote, holding a stopped claim that check 4 counts and that
// the read-only per-file path refuses, runs every pending migration in one transaction, where
// check 4 never refuses: each lossy file after its capture, the repair and the check after the last file, one cutover
// row converted with every lossy version captured, and a new epoch it publishes, so a write of
// the booting daemon lands and the 6ca8f1c4 daemon's next write is refused. The booting daemon's
// own hold, which the census ignores, is held all through.
func TestTheBootConvertsAStoreThe6ca8f1c4DaemonWroteInOneTransaction(t *testing.T) {
	t.Parallel()
	const project = "CONVERTS"
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	execAll(t, seed, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'A', 1, 1)`, stoppedClaimSeed("operator"))
	old := bootingStore(t, dsn, project)
	if _, err := old.PG().TakeEpoch(ctx); err != nil {
		t.Fatalf("take the 6ca8f1c4 daemon's epoch: %v", err)
	}
	if err := recordABoot(t, old, project); err != nil {
		t.Fatalf("the 6ca8f1c4 daemon's write before the conversion: %v", err)
	}
	before := seedRecorded(t, seed)
	all := embedded(t)
	pending := slices.DeleteFunc(slices.Clone(all), func(m migrations.Migration) bool { return before[m.Version] })
	var counted upgradeCheckOutcome
	if err := pg.TransactRaw(ctx, seed.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead},
		func(ctx context.Context, tx pgx.Tx) error {
			applied, _, err := appliedVersions(ctx, tx)
			if err != nil {
				return err
			}
			columns, err := readColumns(ctx, tx, precheckRelations)
			if err != nil {
				return err
			}
			counted = suspensionCheck(ctx, tx, applied, columns, pendingClasses(applied, true), false, slices.Max(suspensionVersions()), false)
			return nil
		}); err != nil {
		t.Fatalf("check 4 on the read-only path: %v", err)
	}
	if counted.check.Status != UpgradeRefused || len(counted.findings) == 0 {
		t.Fatalf("check 4 on the per-file path reads %+v, want it refusing the stopped claim", counted)
	}
	st := bootingStore(t, dsn, project)
	takeHeld(t, st, project, holderOptions())
	var ids conversionIDs
	ids.watch(t, project)
	log := &stepLog{}

	applied, err := st.migrateForBoot(ctx, project, capturingSteps(log))

	if err != nil {
		t.Fatalf("the boot's conversion: %v", err)
	}
	if applied != len(pending) {
		t.Errorf("the conversion applied %d migrations, want the %d the 6ca8f1c4 store had pending", applied, len(pending))
	}
	if got, want := schemaVersionRows(t, seed), versionTexts(all); !slices.Equal(sortedTexts(got), want) {
		t.Errorf("schema_version records %d versions after the conversion, want the %d embedded ones", len(got), len(want))
	}
	var wantCalls []string
	for _, migration := range pending {
		wantCalls = append(wantCalls, "before:"+strconv.Itoa(migration.Version), "after:"+strconv.Itoa(migration.Version))
	}
	if got := log.read(); !slices.Equal(got, append(wantCalls, "repair", "verify")) {
		t.Errorf("the conversion ran its steps as %v, want before and after each pending version in order, then repair and verify", got)
	}
	if got := capturedClaims(t, seed); !slices.Equal(got, []string{"legion-legion-legion-1-implementer"}) {
		t.Errorf("the capture holds the claims %v, want the stopped claim the lossy files rewrite", got)
	}
	converted := ids.read()
	if len(converted) != 1 {
		t.Fatalf("the conversion reached its commit %d times, want once", len(converted))
	}
	if got, want := conversionCutovers(t, seed), []string{converted[0] + " converted"}; !slices.Equal(got, want) {
		t.Errorf("upgrade_cutover holds %v, want %v", got, want)
	}
	var recorded []string
	for version := range before {
		recorded = append(recorded, strconv.Itoa(version))
	}
	if got := rowsAsText(t, seed, `select unnest(recorded_versions)::text from upgrade_cutover`); !slices.Equal(sortedTexts(got), sortedTexts(recorded)) {
		t.Errorf("the cutover row records %d source versions, want the %d the store recorded before", len(got), len(recorded))
	}
	var wantCapture []string
	for _, version := range migrations.LossyVersions {
		wantCapture = append(wantCapture, strconv.Itoa(version)+" captured")
	}
	if got := rowsAsText(t, seed, `select key || ' ' || value from upgrade_cutover, jsonb_each_text(capture)`); !slices.Equal(sortedTexts(got), sortedTexts(wantCapture)) {
		t.Errorf("the cutover row's capture reads %v, want every lossy version captured", got)
	}
	if got := rowsAsText(t, seed, `select epoch::text from leader where project = $1`, project); !slices.Equal(got, []string{"2"}) {
		t.Errorf("the leader epoch of %s is %v after the conversion, want 2: the 6ca8f1c4 daemon's 1 fenced once", project, got)
	}
	if err := recordABoot(t, st, project); err != nil {
		t.Errorf("the converting daemon's first write: %v; want it admitted on the epoch the conversion published", err)
	}
	if err := recordABoot(t, old, project); !errors.Is(err, pg.ErrDeposed) {
		t.Errorf("the 6ca8f1c4 daemon's write after the conversion = %v, want %v", err, pg.ErrDeposed)
	}
}

// A COMMIT whose reply is lost is settled by reading the cutover row and the epoch: when the
// server committed, the boot publishes that epoch and converts nothing again; when it did not, the
// boot runs the conversion again from its first lock and commits it once.
func TestALostConversionCommitReplyConvertsOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		cut           testdb.Cut
		attempts      int
	}{
		{name: "the server committed", project: "LOSTAFTER", cut: testdb.CutAfterCommit, attempts: 1},
		{name: "the server did not commit", project: "LOSTBEFORE", cut: testdb.CutBeforeCommit, attempts: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			seed, dsn := sOldStore(t)
			proxied, fault := testdb.CommitFaults(t, dsn)
			st := bootingStore(t, proxied, row.project)
			var ids conversionIDs
			ids.watch(t, row.project)
			log := &stepLog{}
			fired := fault.Cut("insert into upgrade_cutover", row.cut)

			_, err := st.migrateForBoot(ctx, row.project, capturingSteps(log))

			testdb.Met(t, fired)
			if err != nil {
				t.Fatalf("the boot's conversion over a lost COMMIT reply: %v", err)
			}
			converted := ids.read()
			if len(converted) != row.attempts {
				t.Fatalf("the conversion reached its commit %d times, want %d", len(converted), row.attempts)
			}
			if got := strings.Count(strings.Join(log.read(), " "), "repair"); got != row.attempts {
				t.Errorf("the conversion's repair step ran %d times, want %d", got, row.attempts)
			}
			if got, want := conversionCutovers(t, seed), []string{converted[len(converted)-1] + " converted"}; !slices.Equal(got, want) {
				t.Errorf("upgrade_cutover holds %v, want the one conversion that committed %v", got, want)
			}
			if err := recordABoot(t, st, row.project); err != nil {
				t.Errorf("the converting daemon's first write: %v; want it admitted on the epoch it published", err)
			}
		})
	}
}

var leaderNamespace = strconv.FormatInt(int64(pg.NamespaceLeader), 10)

func holdLeaderKey(t *testing.T, st *Store, project string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	conn := sessionOn(t, st.Pool().Config().ConnConfig, "an open gated write of "+project)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gated write of %s: %v", project, err)
	}
	t.Cleanup(func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = tx.Rollback(done)
	})
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock_shared("+leaderNamespace+", hashtext($1))", project); err != nil {
		t.Fatalf("take the leader key of %s shared: %v", project, err)
	}
	return tx
}

func countAttempts(t *testing.T, project string) *atomic.Int32 {
	t.Helper()
	var attempts atomic.Int32
	onConversionStage(t, project, func(_ context.Context, _ *upgradeConversion, stage string) {
		if stage == "attempt" {
			attempts.Add(1)
		}
	})
	return &attempts
}

func conversionInBackground(ctx context.Context, st *Store, project string, steps conversionSteps) <-chan bootOutcome {
	done := make(chan bootOutcome, 1)
	go func() {
		applied, err := st.migrateForBoot(ctx, project, steps)
		done <- bootOutcome{applied: applied, err: err}
	}()
	return done
}

// An old gated write that holds the project's leader key when the conversion starts makes it run
// again from its first lock until the write ends; it then commits, and the old daemon's next
// gated write fails on the epoch the conversion fenced.
func TestAnOpenGatedWriteOfTheProjectHoldsTheConversionBackUntilItEnds(t *testing.T) {
	t.Parallel()
	const project = "OPENWRITE"
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	old := bootingStore(t, dsn, project)
	if _, err := old.PG().TakeEpoch(ctx); err != nil {
		t.Fatalf("take the old daemon's epoch: %v", err)
	}
	if err := recordABoot(t, old, project); err != nil {
		t.Fatalf("the old daemon's write before the conversion: %v", err)
	}
	barrier := holdLeaderKey(t, seed, project)
	attempts := countAttempts(t, project)
	st := bootingStore(t, dsn, project)

	done := conversionInBackground(ctx, st, project, capturingSteps(&stepLog{}))
	testwait.Eventually(t, "the conversion to run again while the gated write holds the leader key", func() bool { return attempts.Load() >= 2 })
	if tableHeld(t, seed, "upgrade_cutover") {
		t.Fatal("upgrade_cutover is in the store while the gated write holds the leader key, want nothing committed")
	}
	if err := barrier.Rollback(ctx); err != nil {
		t.Fatalf("end the gated write: %v", err)
	}

	if ended := testwait.Receive(t, "the conversion to commit after the gated write ended", done); ended.err != nil {
		t.Fatalf("the conversion after the gated write ended: %v", ended.err)
	}
	if err := recordABoot(t, old, project); !errors.Is(err, pg.ErrDeposed) {
		t.Errorf("the old daemon's write after the conversion = %v, want %v", err, pg.ErrDeposed)
	}
	if err := recordABoot(t, st, project); err != nil {
		t.Errorf("the converting daemon's first write: %v", err)
	}
}

// Another project's leader key held when the conversion takes the keys refuses it as the census
// refuses a writer of another project, with nothing written, and before it waits on any other
// table: a table another session holds does not turn the refusal into a lock wait. Its control is
// the same store with the key free, which the census still stops, as unknown, for a project with
// no live writer.
func TestAnotherProjectsHeldLeaderKeyRefusesTheConversion(t *testing.T) {
	t.Parallel()
	const project, other = "KEYOWNER", "KEYOTHER"
	for _, row := range []struct {
		name            string
		held, tableHeld bool
	}{
		{name: "held", held: true},
		{name: "held beside a held table", held: true, tableHeld: true},
		{name: "free"},
	} {
		held := row.held
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(testwait.Context(t), 40*time.Second)
			defer cancel()
			seed, dsn := sOldStore(t)
			execAll(t, seed, `insert into leader (project, epoch) values ('`+project+`', 1), ('`+other+`', 1)`)
			if held {
				holdLeaderKey(t, seed, other)
			}
			if row.tableHeld {
				holdTable(t, seed)
			}
			recorded, leaders := schemaVersionRows(t, seed), rowsAsText(t, seed, "select project || ' ' || epoch from leader order by project")
			st := bootingStore(t, dsn, project)

			_, err := st.convertForBoot(ctx, project, embedded(t), capturingSteps(&stepLog{}))

			var refused *UpgradeRefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("the conversion beside %s = %v, want an *UpgradeRefusedError", other, err)
			}
			writerGate := slices.ContainsFunc(refused.Result.Findings, func(finding UpgradeFinding) bool {
				return finding.Condition == censusWriterCondition && slices.Equal(finding.Projects, []string{other})
			})
			if writerGate != held {
				t.Errorf("the refusal %q names %s's writer gate %t, want %t", refused.Error(), other, writerGate, held)
			}
			if !held && refused.Result.Status != UpgradeUnknown {
				t.Errorf("the refusal with the key free reads %q, want the census unknown about %s", refused.Error(), other)
			}
			if got := schemaVersionRows(t, seed); !slices.Equal(got, recorded) {
				t.Errorf("schema_version records %d versions after the refusal, want the %d it held", len(got), len(recorded))
			}
			if got := rowsAsText(t, seed, "select project || ' ' || epoch from leader order by project"); !slices.Equal(got, leaders) {
				t.Errorf("the leader rows read %v after the refusal, want %v", got, leaders)
			}
			if tableHeld(t, seed, "upgrade_cutover") {
				t.Error("upgrade_cutover is in the store after the refusal, want nothing written")
			}
		})
	}
}

func TestARefusalUnderTheConversionsLocksNamesTheNewestVersionTheStoreRecords(t *testing.T) {
	t.Parallel()
	const project, other = "LASTOWNER", "LASTOTHER"
	ctx, cancel := context.WithTimeout(testwait.Context(t), 40*time.Second)
	defer cancel()
	seed, dsn := sOldStore(t)
	execAll(t, seed, `insert into leader (project, epoch) values ('`+project+`', 1), ('`+other+`', 1)`)
	if retired := retirementOf(t, seed, other); retired.Status != WriterRetired {
		t.Fatalf("retire %s before the boot: %+v", other, retired)
	}
	recorded := schemaVersionRows(t, seed)
	var once sync.Once
	onConversionStage(t, project, func(_ context.Context, _ *upgradeConversion, stage string) {
		if stage == "attempt" {
			once.Do(func() { holdLeaderKey(t, seed, other) })
		}
	})

	_, err := bootingStore(t, dsn, project).migrateForBoot(ctx, project, capturingSteps(&stepLog{}))

	var refused *UpgradeRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("the boot beside %s's writer gate taken under the conversion's locks = %v, want an *UpgradeRefusedError", other, err)
	}
	if refused.Applied != 0 || refused.LastApplied != 0 || len(refused.AppliedVersions) != 0 {
		t.Errorf("the refusal under the conversion's locks names %d applied versions %v, the last %d; want none, as the conversion commits all of it or none of it",
			refused.Applied, refused.AppliedVersions, refused.LastApplied)
	}
	newest := recorded[len(recorded)-1]
	if len(refused.RecordedVersions) != len(recorded) || strconv.FormatInt(refused.RecordedVersions[0], 10) != newest {
		t.Errorf("the refusal under the conversion's locks names %d recorded versions, newest first %v; want the %d the store records, the newest %s first",
			len(refused.RecordedVersions), refused.RecordedVersions[:min(3, len(refused.RecordedVersions))], len(recorded), newest)
	}
	if got := schemaVersionRows(t, seed); !slices.Equal(got, recorded) {
		t.Errorf("schema_version records %d versions after the refusal, want the %d it held", len(got), len(recorded))
	}
}

const lockedTable = "claims"

func holdTable(t *testing.T, st *Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	conn := sessionOn(t, st.Pool().Config().ConnConfig, "a reader of "+lockedTable)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reader's transaction: %v", err)
	}
	t.Cleanup(func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = tx.Rollback(done)
	})
	if _, err := tx.Exec(ctx, "lock table "+lockedTable+" in access share mode"); err != nil {
		t.Fatalf("hold %s: %v", lockedTable, err)
	}
	return tx
}

// A table another session holds makes each attempt time out on its lock and run again: released,
// the conversion commits; held past the boot's time, the boot fails naming the lock, with nothing
// written.
func TestATableHeldByAnotherSessionHoldsTheConversionBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		budget        time.Duration
		released      bool
	}{
		{name: "released", project: "TABLEFREED", budget: 40 * time.Second, released: true},
		{name: "held past the budget", project: "TABLEHELD", budget: 4 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, dsn := sOldStore(t)
			recorded := schemaVersionRows(t, seed)
			blocker := holdTable(t, seed)
			attempts := countAttempts(t, row.project)
			st := bootingStore(t, dsn, row.project)
			ctx, cancel := context.WithTimeout(testwait.Context(t), row.budget)
			defer cancel()

			done := conversionInBackground(ctx, st, row.project, capturingSteps(&stepLog{}))
			if row.released {
				testwait.Eventually(t, "the conversion to time out on the held table and run again", func() bool { return attempts.Load() >= 2 })
				if err := blocker.Rollback(context.Background()); err != nil {
					t.Fatalf("release %s: %v", lockedTable, err)
				}
			}
			ended := testwait.Receive(t, "the boot's conversion to end", done)

			if row.released {
				if ended.err != nil {
					t.Fatalf("the conversion after %s was released: %v", lockedTable, ended.err)
				}
				if got := len(conversionCutovers(t, seed)); got != 1 {
					t.Errorf("upgrade_cutover holds %d rows, want the one conversion", got)
				}
				return
			}
			var answer *pgconn.PgError
			if !errors.Is(ended.err, pg.ErrMigrationLockBudget) || !errors.As(ended.err, &answer) || answer.Code != "55P03" ||
				!strings.Contains(ended.err.Error(), "lock table "+lockedTable) {
				t.Fatalf("the conversion past its budget = %v, want %v naming the lock timeout on %s", ended.err, pg.ErrMigrationLockBudget, lockedTable)
			}
			if attempts.Load() < 2 {
				t.Errorf("the conversion ran %d times, want it run again after each lock timeout", attempts.Load())
			}
			if got := schemaVersionRows(t, seed); !slices.Equal(got, recorded) {
				t.Errorf("schema_version records %d versions after the failure, want the %d it held", len(got), len(recorded))
			}
			if tableHeld(t, seed, "upgrade_cutover") {
				t.Error("upgrade_cutover is in the store after the failure, want nothing written")
			}
		})
	}
}

var oldEpochLock = `select pg_advisory_xact_lock(` + leaderNamespace + `, hashtext($1::text))`

const oldNextEpoch = `insert into leader (project, epoch) values ($1, 1) on conflict (project) do update set epoch = leader.epoch + 1, boot = null returning epoch`

func oldBootEpoch(t *testing.T, st *Store, project string) error {
	t.Helper()
	ctx := context.Background()
	conn := sessionOn(t, st.Pool().Config().ConnConfig, "a 6ca8f1c4 daemon of "+project)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the 6ca8f1c4 daemon's epoch transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, oldEpochLock, project); err != nil {
		return err
	}
	var epoch int64
	if err := tx.QueryRow(ctx, oldNextEpoch, project).Scan(&epoch); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// After the conversion a 6ca8f1c4 daemon's epoch transaction fails at leader_admission, for its
// own project's update and for a new project's first insert, while the compatibility image's
// TakeEpoch takes both. Before it, the 6ca8f1c4 transaction takes both.
func TestOnlyADaemonThatKeepsTheRepairsRecordsTakesAnEpochAfterTheConversion(t *testing.T) {
	t.Parallel()
	const project, newcomer = "ADMITS", "NEWCOMER"
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	if err := oldBootEpoch(t, seed, project); err != nil {
		t.Fatalf("the 6ca8f1c4 daemon's epoch before the conversion: %v", err)
	}
	if err := oldBootEpoch(t, seed, newcomer+"0"); err != nil {
		t.Fatalf("a new project's first 6ca8f1c4 epoch before the conversion: %v", err)
	}
	execAll(t, seed, "delete from leader where project = '"+newcomer+"0'")
	st := bootingStore(t, dsn, project)
	if _, err := st.migrateForBoot(ctx, project, capturingSteps(&stepLog{})); err != nil {
		t.Fatalf("the boot's conversion: %v", err)
	}

	for _, refused := range []string{project, newcomer} {
		var answer *pgconn.PgError
		if err := oldBootEpoch(t, seed, refused); !errors.As(err, &answer) || answer.Code != "LGA01" {
			t.Errorf("the 6ca8f1c4 epoch of %s after the conversion = %v, want leader_admission's refusal", refused, err)
		}
	}
	for _, admitted := range []string{project, newcomer} {
		if _, err := bootingStore(t, dsn, admitted).PG().TakeEpoch(ctx); err != nil {
			t.Errorf("the compatibility image's TakeEpoch of %s after the conversion: %v", admitted, err)
		}
	}
}

func logicalDump(t *testing.T, dsn, part string) string {
	t.Helper()
	tool, err := exec.LookPath("pg_dump")
	if err != nil {
		t.Fatalf("no pg_dump on PATH to dump the store with: %v", err)
	}
	config, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgx refuses the store's connection: %v", err)
	}
	plain, err := testdb.DatabaseURL(dsn, config.Database)
	if err != nil {
		t.Fatalf("name the store's database without pool settings: %v", err)
	}
	output, err := exec.CommandContext(t.Context(), tool, "--no-owner", "--no-acl", part, "--dbname", plain).Output()
	if err != nil {
		t.Fatalf("pg_dump %s: %v", part, err)
	}
	var kept []string
	for line := range strings.Lines(string(output)) {
		if !strings.HasPrefix(line, `\restrict `) && !strings.HasPrefix(line, `\unrestrict `) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "")
}

const migrationLockHolder = `select pid from pg_locks where locktype = 'advisory' and granted and classid = 0 and objid = 1208001 and objsubid = 1
	and database = (select oid from pg_database where datname = current_database())`

// From its recheck to its commit the conversion holds every table of the schema of schema_version
// in access exclusive mode, so no write and no read of another session lands between what it
// checked and what it captures.
func TestTheConversionHoldsEveryTableOfTheSchemaFromItsRecheck(t *testing.T) {
	t.Parallel()
	const project = "HOLDSALL"
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	locked, resume := make(chan struct{}), make(chan struct{})
	onConversionStage(t, project, func(ctx context.Context, _ *upgradeConversion, stage string) {
		if stage != "locked" {
			return
		}
		close(locked)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	st := bootingStore(t, dsn, project)

	done := conversionInBackground(ctx, st, project, capturingSteps(&stepLog{}))
	testwait.Receive(t, "the conversion to reach its recheck", locked)
	held := rowsAsText(t, seed, `select c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = (`+migrationLockHolder+`) and l.granted and l.mode = 'AccessExclusiveLock'
			and c.relkind in ('r', 'p') and c.relnamespace = 'public'::regnamespace order by 1`)
	every := rowsAsText(t, seed, `select relname::text from pg_class where relkind in ('r', 'p') and relnamespace = 'public'::regnamespace order by 1`)
	close(resume)

	if len(every) == 0 || !slices.Equal(held, every) {
		t.Errorf("at its recheck the conversion holds %d of the schema's %d tables in access exclusive mode, want every one; missing %v",
			len(held), len(every), slices.DeleteFunc(slices.Clone(every), func(name string) bool { return slices.Contains(held, name) }))
	}
	if ended := testwait.Receive(t, "the conversion to commit", done); ended.err != nil {
		t.Fatalf("the conversion: %v", ended.err)
	}
}

const conversionLastStatement = `select a.query from pg_stat_activity a where a.pid = (` + migrationLockHolder + `)`

// The conversion's commit stage, where an interruption test kills it just before COMMIT, comes
// after its last write: at the fenced stage the transaction has just fenced the epochs and carried
// each fenced project's retirement (the fence's last statement), and at the commit stage it has
// since written to the cutover row what it captured.
func TestTheConversionsCommitStageComesAfterItsLastWrite(t *testing.T) {
	t.Parallel()
	const project = "COMMITSTAGE"
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	last := map[string]string{}
	onConversionStage(t, project, func(_ context.Context, _ *upgradeConversion, stage string) {
		if stage == "fenced" || stage == "commit" {
			last[stage] = strings.Join(rowsAsText(t, seed, conversionLastStatement), "")
		}
	})
	st := bootingStore(t, dsn, project)

	if _, err := st.migrateForBoot(ctx, project, capturingSteps(&stepLog{})); err != nil {
		t.Fatalf("the boot's conversion: %v", err)
	}

	if last["fenced"] != carryRetirements {
		t.Errorf("at its fenced stage the conversion's last statement is %q, want the fence's retirement carry", last["fenced"])
	}
	if !strings.Contains(last["commit"], "update upgrade_cutover set capture") {
		t.Errorf("at its commit stage the conversion's last statement is %q, want the cutover row's record of what it captured", last["commit"])
	}
}

// The lossy versions are one list: a version added to migrations.LossyVersions makes the boot
// convert a store that has only that version pending, and the conversion records that version
// captured in the cutover row, which the downgrade and the compatibility image read by that list.
//
//nolint:paralleltest // it changes migrations.LossyVersions, which every conversion and downgrade reads
func TestOneListOfLossyVersionsDecidesTheConversionAndWhatItRecordsCaptured(t *testing.T) {
	ctx := testwait.Context(t)
	st := migratedStore(t)
	all := embedded(t)
	extra := newestEmbeddedVersion(t)
	if slices.Contains(migrations.LossyVersions, extra) {
		t.Fatalf("the newest embedded version %d is lossy already, so adding it changes nothing", extra)
	}
	recorded := map[int]bool{}
	for _, migration := range all {
		recorded[migration.Version] = migration.Version != extra
	}
	if conversionDecisionOf(recorded, all, "").attempts() {
		t.Fatalf("control: a store whose one pending version %d is not lossy converts", extra)
	}
	lossy := migrations.LossyVersions
	t.Cleanup(func() { migrations.LossyVersions = lossy })
	migrations.LossyVersions = append(slices.Clone(lossy), extra)

	if !conversionDecisionOf(recorded, all, "").attempts() {
		t.Errorf("a store whose one pending version %d is in migrations.LossyVersions does not convert", extra)
	}
	c := &upgradeConversion{id: oneRow(t, st, "select conversion_id::text from upgrade_cutover"), recorded: recorded}
	if err := st.PG().MigrateInOneTransaction(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		return markCutoverCaptured(ctx, tx, c)
	}); err != nil {
		t.Fatalf("record what the conversion captured: %v", err)
	}
	var want []string
	for _, version := range migrations.LossyVersions {
		history := HistoryUnavailable
		if version == extra {
			history = HistoryCaptured
		}
		want = append(want, strconv.Itoa(version)+" "+history)
	}
	if got := rowsAsText(t, st, `select key || ' ' || value from upgrade_cutover, jsonb_each_text(capture)`); !slices.Equal(sortedTexts(got), sortedTexts(want)) {
		t.Errorf("the cutover row's capture reads %v, want %v", sortedTexts(got), sortedTexts(want))
	}
}

// What changes between the boot's read and the conversion's locks is read again under them: another
// project's daemon that takes its hold refuses the conversion as the census does, and a version
// this build does not embed makes it unknown, each with nothing written. A store that another
// process converted, or whose lossy versions it applied, stops the boot as overtaken, with nothing
// written beside that change. With no change, the same boot converts.
func TestAChangeBeforeTheConversionsLocksIsReadAgainUnderThem(t *testing.T) {
	t.Parallel()
	var lossy []string
	for _, version := range migrations.LossyVersions {
		lossy = append(lossy, strconv.Itoa(version))
	}
	for _, row := range []struct {
		name, project string
		change        func(t *testing.T, seed *Store)
		status        string
		overtaken     bool
	}{
		{name: "another project's daemon takes its hold", project: "RECHECKHOLD", status: UpgradeRefused,
			change: func(t *testing.T, seed *Store) { takeHeld(t, seed, "RECHECKOTHER", holderOptions()) }},
		{name: "a version this build does not embed is recorded", project: "RECHECKVERSION", status: UpgradeUnknown,
			change: func(t *testing.T, seed *Store) {
				execAll(t, seed, "insert into schema_version (version) values ("+strconv.Itoa(unembeddedVersion)+")")
			}},
		{name: "another process converts the store", project: "RECHECKCONVERTED", overtaken: true,
			change: func(t *testing.T, seed *Store) {
				execAll(t, seed, repairMigration(t).SQL,
					`insert into upgrade_cutover (state, recorded_versions, admission_contract)
						values ('converted', (select coalesce(array_agg(v.version order by v.version), '{}') from schema_version v),
							'`+pg.LeaderAdmissionContract+`')`)
			}},
		{name: "another process applies every lossy version", project: "RECHECKAPPLIED", overtaken: true,
			change: func(t *testing.T, seed *Store) {
				execAll(t, seed, "insert into schema_version (version) select unnest('{"+strings.Join(lossy, ",")+"}'::bigint[])")
			}},
		{name: "nothing changes", project: "RECHECKNONE", change: func(*testing.T, *Store) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			seed, dsn := sOldStore(t)
			recorded := schemaVersionRows(t, seed)
			reached, resume := make(chan struct{}), make(chan struct{})
			var first sync.Once
			onConversionStage(t, row.project, func(ctx context.Context, _ *upgradeConversion, stage string) {
				if stage != "attempt" {
					return
				}
				first.Do(func() {
					close(reached)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				})
			})
			st := bootingStore(t, dsn, row.project)

			done := conversionInBackground(ctx, st, row.project, capturingSteps(&stepLog{}))
			testwait.Receive(t, "the conversion's first attempt to start", reached)
			row.change(t, seed)
			changed, cutovers := schemaVersionRows(t, seed), conversionCutovers(t, seed)
			close(resume)
			ended := testwait.Receive(t, "the boot's conversion to answer", done)

			if row.overtaken {
				if !errors.Is(ended.err, errConversionOvertaken) {
					t.Fatalf("the conversion after %s = %v, want %v", row.name, ended.err, errConversionOvertaken)
				}
				if got := schemaVersionRows(t, seed); !slices.Equal(got, changed) {
					t.Errorf("schema_version records %d versions after the overtaken conversion, want the %d the change left", len(got), len(changed))
				}
				if got := conversionCutovers(t, seed); !slices.Equal(got, cutovers) {
					t.Errorf("upgrade_cutover holds %v after the overtaken conversion, want the %v the change left", got, cutovers)
				}
				return
			}
			if row.status == "" {
				if ended.err != nil {
					t.Fatalf("the conversion with nothing changed: %v", ended.err)
				}
				return
			}
			var refused *UpgradeRefusedError
			if !errors.As(ended.err, &refused) || refused.Result.Status != row.status {
				t.Fatalf("the conversion after %s = %v, want an *UpgradeRefusedError of status %q", row.name, ended.err, row.status)
			}
			if got := schemaVersionRows(t, seed); len(got) != len(recorded)+len(refused.Unrecognised) {
				t.Errorf("schema_version records %d versions after the refusal, want the %d it held", len(got), len(recorded)+len(refused.Unrecognised))
			}
			if tableHeld(t, seed, "upgrade_cutover") {
				t.Error("upgrade_cutover is in the store after the refusal, want nothing written")
			}
		})
	}
}

func schemaSequences(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select relname::text from pg_class where relkind = 'S' and relnamespace = 'public'::regnamespace order by 1`)
}

func sequenceStates(t *testing.T, st *Store) map[string]string {
	t.Helper()
	states := map[string]string{}
	for _, name := range schemaSequences(t, st) {
		read := rowsAsText(t, st, "select last_value::text || ' ' || is_called::text from "+pgx.Identifier{"public", name}.Sanitize())
		states[name] = strings.Join(read, "")
	}
	return states
}

const conversionOutboxRow = `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
	values ('controller_notice', 'LEGION-1', '{"kind":"tick","body":"y"}', 0, now(), '') returning id`

const seedTheIssue = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
	values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'A', 1, 1)`

// A conversion that rolls back leaves every sequence of the schema as it was, although its files
// and its repair step called nextval on each: the store's logical dump, setval lines included, is
// the dump it had before.
func TestARolledBackConversionLeavesEverySequenceAsItWas(t *testing.T) {
	t.Parallel()
	const project = "SEQROLLBACK"
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	execAll(t, seed, seedTheIssue, conversionOutboxRow, conversionOutboxRow)
	before := sequenceStates(t, seed)
	schema, data := logicalDump(t, dsn, "--schema-only"), logicalDump(t, dsn, "--data-only")
	refused := errors.New("the verify step refuses the converted store")
	steps := capturingSteps(&stepLog{})
	steps.repair = func(ctx context.Context, tx *pg.MigrationTx, _ *upgradeConversion) error {
		if _, err := tx.Exec(ctx, conversionOutboxRow); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select nextval(c.oid) from pg_class c
			where c.relkind = 'S' and c.relnamespace = 'public'::regnamespace and c.relname = any($1::text[])`, slices.Collect(maps.Keys(before)))
		return err
	}
	steps.verify = func(context.Context, *pg.MigrationTx, *upgradeConversion) error { return refused }
	st := bootingStore(t, dsn, project)

	_, err := st.migrateForBoot(ctx, project, steps)

	if !errors.Is(err, refused) {
		t.Fatalf("the conversion whose verify step refused = %v, want %v", err, refused)
	}
	if len(before) == 0 {
		t.Fatal("the store holds no sequence, so this test reads nothing")
	}
	after := sequenceStates(t, seed)
	for name, was := range before {
		if after[name] != was {
			t.Errorf("sequence %s reads %q after the rolled-back conversion, want %q", name, after[name], was)
		}
	}
	if logicalDump(t, dsn, "--schema-only") != schema {
		t.Error("the rolled-back conversion changed the schema dump")
	}
	if logicalDump(t, dsn, "--data-only") != data {
		t.Error("the rolled-back conversion changed the data dump")
	}
}

// After a committed conversion each sequence hands out the value it would have handed out anyway:
// the next outbox row takes the id after the largest the conversion assigned, and sequences the
// conversion never used, one handed out before and one never, keep the exact last_value and
// is_called they had, which a capture reads, and give the value they gave before it.
func TestACommittedConversionLeavesEverySequenceAtItsNextValue(t *testing.T) {
	t.Parallel()
	const project = "SEQCOMMIT"
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	execAll(t, seed, seedTheIssue, conversionOutboxRow,
		"create sequence conversion_probe_handed increment by 5", "select setval('conversion_probe_handed', 40)",
		"create sequence conversion_probe_fresh start with 7")
	var assigned []int64
	steps := capturingSteps(&stepLog{})
	steps.repair = func(ctx context.Context, tx *pg.MigrationTx, _ *upgradeConversion) error {
		assigned = assigned[:0]
		for range 2 {
			var id int64
			if err := tx.QueryRow(ctx, conversionOutboxRow).Scan(&id); err != nil {
				return err
			}
			assigned = append(assigned, id)
		}
		return nil
	}
	before := sequenceStates(t, seed)
	st := bootingStore(t, dsn, project)

	if _, err := st.migrateForBoot(ctx, project, steps); err != nil {
		t.Fatalf("the boot's conversion: %v", err)
	}

	if len(assigned) != 2 {
		t.Fatalf("the conversion assigned the outbox ids %v, want two", assigned)
	}
	if got, want := rowsAsText(t, seed, conversionOutboxRow), []string{strconv.FormatInt(slices.Max(assigned)+1, 10)}; !slices.Equal(got, want) {
		t.Errorf("the first outbox row after the conversion takes the id %v, want %v, the one after the conversion's %v", got, want, assigned)
	}
	after := sequenceStates(t, seed)
	for _, probe := range []string{"conversion_probe_handed", "conversion_probe_fresh"} {
		if after[probe] != before[probe] {
			t.Errorf("sequence %s reads %q after the conversion, want the %q it read before", probe, after[probe], before[probe])
		}
	}
	for _, probe := range []struct{ name, want string }{{"conversion_probe_handed", "45"}, {"conversion_probe_fresh", "7"}} {
		if got := rowsAsText(t, seed, "select nextval('"+probe.name+"')::text"); !slices.Equal(got, []string{probe.want}) {
			t.Errorf("sequence %s hands out %v after the conversion, want %s", probe.name, got, probe.want)
		}
	}
}

// A fence carries a retirement only for a project retired at the epoch it moves that project past:
// a foreign leader row with no retirement, and one whose retirement fenced an earlier epoch, gain
// none at the conversion's fence or at the downgrade's, so the census still reads them unknown and
// names both, while the row retired at its epoch is retired again at the new one.
func TestAFenceRecordsNoRetirementForAWriterNotRetiredAtItsEpoch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		except []string
	}{
		{name: "the conversion's fence", except: []string{precheckProject}},
		{name: "the downgrade's fence"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st := migratedStore(t)
			recordBoot(t, st, precheckProject)

			err := st.PG().MigrateInOneTransaction(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
				if err := pg.AdmitLeaderWrites(ctx, tx); err != nil {
					return err
				}
				for _, statement := range []string{
					`insert into leader (project, epoch) values ('FENCERETIRED', 2), ('FENCEUNRETIRED', 2), ('FENCELAPSED', 3)`,
					`insert into writer_retirements (project, fenced_epoch, retired_at) values ('FENCERETIRED', 2, now()), ('FENCELAPSED', 2, now())`,
				} {
					if _, err := tx.Exec(ctx, statement); err != nil {
						return err
					}
				}
				return fenceEpochs(ctx, tx, row.except...)
			})

			if err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			if got, want := retirementRows(t, st), []string{"FENCELAPSED 2", "FENCERETIRED 2", "FENCERETIRED 3"}; !slices.Equal(got, want) {
				t.Errorf("after %s the retirements read %v, want %v", row.name, got, want)
			}
			assertCensus(t, precheckRead(t, st, precheckProject), "after "+row.name, UpgradeUnknown, PrecheckErrorWriterUnknown,
				[]string{"FENCELAPSED", "FENCEUNRETIRED"})
		})
	}
}
