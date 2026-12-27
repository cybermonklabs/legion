package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

type conversionStage func(ctx context.Context, c *upgradeConversion, stage string)

var conversionFailpoint atomic.Pointer[conversionStage]

func (c *upgradeConversion) reach(ctx context.Context, stage string) {
	if hook := conversionFailpoint.Load(); hook != nil {
		(*hook)(ctx, c, stage)
	}
}

const (
	conversionLockSlices    = 8
	conversionUnboundedLock = 30 * time.Second
)

const conversionKnownTables = `with home as (
		select c.relnamespace from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relname = 'schema_version' and n.nspname = any (current_schemas(true))
		order by array_position(current_schemas(true), n.nspname) limit 1)
	select n.nspname::text, c.relname::text from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where c.relnamespace = (select relnamespace from home) and c.relkind in ('r', 'p')
	order by c.relname collate "C"`

const conversionKnownSequences = `with home as (
		select c.relnamespace from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relname = 'schema_version' and n.nspname = any (current_schemas(true))
		order by array_position(current_schemas(true), n.nspname) limit 1)
	select n.nspname::text, c.relname::text, s.seqincrement
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	join pg_catalog.pg_sequence s on s.seqrelid = c.oid
	where c.relnamespace = (select relnamespace from home) and c.relkind = 'S'
	order by c.relname collate "C"`

const fenceLeaderEpochs = `with fenced as (
		update leader set epoch = epoch + 1, boot = null where $1::text = '' or project <> $1::text returning project, epoch)
	insert into writer_retirements (project, fenced_epoch, retired_at)
	select f.project, f.epoch, r.retired_at from fenced f
	join writer_retirements r on r.project = f.project and r.fenced_epoch = f.epoch - 1
	on conflict (project, fenced_epoch) do nothing`

var errConversionOvertaken = errors.New("store: the store's versions changed between the boot's read and the conversion's locks, so the boot stops and reads them again")

func (s *Store) convertForBoot(ctx context.Context, project string, all []migrations.Migration, steps conversionSteps) (int, error) {
	for {
		c := &upgradeConversion{project: project}
		var epoch int64
		err := s.pool.pg.MigrateInOneTransaction(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
			c.id, c.recorded, c.pending, epoch = uuid.NewString(), nil, nil, 0
			var err error
			epoch, err = convertOnce(ctx, tx, c, all, steps)
			return err
		})
		var unknown *pg.CommitUnknownError
		switch {
		case err == nil:
			s.pool.pg.PublishEpoch(epoch)
			return len(c.pending), nil
		case !errors.As(err, &unknown):
			return 0, err
		}
		committed, stored, err := s.conversionLanded(ctx, c)
		if err != nil {
			return 0, fmt.Errorf("read whether conversion %s committed after its COMMIT had no reply: %w", c.id, err)
		}
		if committed {
			if stored == epoch {
				s.pool.pg.PublishEpoch(epoch)
			}
			return len(c.pending), nil
		}
	}
}

func convertOnce(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, all []migrations.Migration, steps conversionSteps) (int64, error) {
	c.reach(ctx, "attempt")
	if err := lockForConversion(ctx, tx, c.project); err != nil {
		return 0, err
	}
	if err := restartSequences(ctx, tx); err != nil {
		return 0, err
	}
	if err := recheckUnderLocks(ctx, tx, c, all); err != nil {
		return 0, err
	}
	c.reach(ctx, "locked")
	repair := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == migrations.UpgradeRepair })
	if repair < 0 {
		return 0, fmt.Errorf("store: this build embeds no migration %d, whose tables the conversion writes", migrations.UpgradeRepair)
	}
	if _, err := tx.Exec(ctx, all[repair].SQL); err != nil {
		return 0, fmt.Errorf("create the conversion's records ahead of the pending migrations: %w", err)
	}
	if err := writeCutover(ctx, tx, c); err != nil {
		return 0, err
	}
	for _, migration := range c.pending {
		stage := strconv.Itoa(migration.Version)
		if steps.before != nil {
			if err := steps.before(ctx, tx, c, migration.Version); err != nil {
				return 0, fmt.Errorf("capture what migration %d removes: %w", migration.Version, err)
			}
		}
		c.reach(ctx, "before:"+stage)
		if err := tx.Apply(ctx, migration); err != nil {
			return 0, fmt.Errorf("apply migration %s: %w", migration.Name, err)
		}
		if steps.after != nil {
			if err := steps.after(ctx, tx, c, migration.Version); err != nil {
				return 0, fmt.Errorf("record what migration %d wrote: %w", migration.Version, err)
			}
		}
		c.reach(ctx, "after:"+stage)
	}
	for _, step := range []struct {
		name string
		run  func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error
	}{{"restore what the conversion captured", steps.repair}, {"verify the converted store", steps.verify}} {
		if step.run == nil {
			continue
		}
		if err := step.run(ctx, tx, c); err != nil {
			return 0, fmt.Errorf("%s: %w", step.name, err)
		}
	}
	c.reach(ctx, "repaired")
	if err := markCutoverCaptured(ctx, tx, c); err != nil {
		return 0, err
	}
	epoch, err := pg.TakeEpochTx(ctx, tx, c.project)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, fenceLeaderEpochs, c.project); err != nil {
		return 0, fmt.Errorf("fence every other project's leader epoch: %w", err)
	}
	c.reach(ctx, "fenced")
	c.reach(ctx, "commit")
	return epoch, nil
}

func lockForConversion(ctx context.Context, tx *pg.MigrationTx, project string) error {
	slice := conversionUnboundedLock
	if deadline, bounded := ctx.Deadline(); bounded {
		slice = max(time.Until(deadline)/conversionLockSlices, time.Millisecond)
	}
	if _, err := tx.Exec(ctx, "select set_config('lock_timeout', $1, true)", strconv.FormatInt(slice.Milliseconds(), 10)+"ms"); err != nil {
		return fmt.Errorf("bound the conversion's lock waits: %w", err)
	}
	rows, err := tx.Query(ctx, conversionKnownTables)
	if err != nil {
		return fmt.Errorf("read the tables of the daemon's schema: %w", err)
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
		var schema, name string
		err := row.Scan(&schema, &name)
		return pgx.Identifier{schema, name}, err
	})
	if err != nil {
		return fmt.Errorf("read the tables of the daemon's schema: %w", err)
	}
	if leader := slices.IndexFunc(tables, func(table pgx.Identifier) bool { return table[1] == "leader" }); leader >= 0 {
		if err := lockTable(ctx, tx, tables[leader]); err != nil {
			return err
		}
		if err := takeProjectKeys(ctx, tx, tables[leader], project); err != nil {
			return err
		}
		tables = slices.Delete(tables, leader, leader+1)
	}
	for _, table := range tables {
		if err := lockTable(ctx, tx, table); err != nil {
			return err
		}
	}
	return nil
}

type conversionSequence struct {
	name      pgx.Identifier
	increment int64
}

func restartSequences(ctx context.Context, tx *pg.MigrationTx) error {
	rows, err := tx.Query(ctx, conversionKnownSequences)
	if err != nil {
		return fmt.Errorf("read the sequences of the daemon's schema: %w", err)
	}
	sequences, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (conversionSequence, error) {
		var schema, name string
		var sequence conversionSequence
		err := row.Scan(&schema, &name, &sequence.increment)
		sequence.name = pgx.Identifier{schema, name}
		return sequence, err
	})
	if err != nil {
		return fmt.Errorf("read the sequences of the daemon's schema: %w", err)
	}
	for _, sequence := range sequences {
		name := sequence.name.Sanitize()
		if _, err := tx.Exec(ctx, "alter sequence "+name+" increment by "+strconv.FormatInt(sequence.increment, 10)); err != nil {
			return fmt.Errorf("lock sequence %s against nextval: %w", sequence.name[1], err)
		}
		var last int64
		var called bool
		if err := tx.QueryRow(ctx, "select last_value, is_called from "+name).Scan(&last, &called); err != nil {
			return fmt.Errorf("read sequence %s: %w", sequence.name[1], err)
		}
		if _, err := tx.Exec(ctx, "alter sequence "+name+" restart with "+strconv.FormatInt(last, 10)); err != nil {
			return fmt.Errorf("restart sequence %s: %w", sequence.name[1], err)
		}
		if _, err := tx.Exec(ctx, "select setval($1::regclass, $2, $3)", name, last, called); err != nil {
			return fmt.Errorf("set sequence %s back to %d: %w", sequence.name[1], last, err)
		}
	}
	return nil
}

func lockTable(ctx context.Context, tx *pg.MigrationTx, table pgx.Identifier) error {
	if _, err := tx.Exec(ctx, "lock table "+table.Sanitize()+" in access exclusive mode"); err != nil {
		return fmt.Errorf("lock table %s in access exclusive mode: %w", table[1], err)
	}
	return nil
}

func takeProjectKeys(ctx context.Context, tx *pg.MigrationTx, leader pgx.Identifier, project string) error {
	rows, err := tx.Query(ctx, `select project::text from `+leader.Sanitize()+` order by project collate "C"`)
	if err != nil {
		return fmt.Errorf("read the projects of the leader table: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the projects of the leader table: %w", err)
	}
	var writing []string
	ownHeld := false
	for _, named := range projects {
		var taken bool
		if err := tx.QueryRow(ctx, "select pg_try_advisory_xact_lock(1208002, hashtext($1::text))", named).Scan(&taken); err != nil {
			return fmt.Errorf("take the leader key of a project: %w", err)
		}
		switch {
		case taken:
		case named == project:
			ownHeld = true
		default:
			writing = append(writing, named)
		}
	}
	switch {
	case len(writing) > 0:
		return writerGateRefusal(writing)
	case ownHeld:
		return &pg.TryAgainError{Err: fmt.Errorf("an open gated write of %s holds its leader key", project)}
	}
	return nil
}

func writerGateRefusal(projects []string) *UpgradeRefusedError {
	return &UpgradeRefusedError{Result: UpgradePrecheck{
		Status: UpgradeRefused,
		Checks: []UpgradeCheck{{Name: CheckWriterCensus, Status: UpgradeRefused}},
		Findings: []UpgradeFinding{{
			Condition: censusWriterCondition,
			Rows:      int64(len(projects)),
			Issues:    []string{},
			Projects:  projects,
		}},
		SuspensionVersions: []SuspensionVersion{},
	}}
}

func recheckUnderLocks(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, all []migrations.Migration) error {
	applied, _, err := appliedVersions(ctx, tx)
	if err != nil {
		return err
	}
	c.recorded = make(map[int]bool, len(applied))
	for version := range applied {
		c.recorded[int(version)] = true
	}
	var unrecognised []int
	c.pending, unrecognised = conversionRecognises(c.recorded, all)
	standing, err := readStandingCutover(ctx, tx)
	if err != nil {
		return err
	}
	if standing == cutoverConverted || standing == cutoverNative || !survivalPending(c.pending) {
		return errConversionOvertaken
	}
	result := PrecheckUpgrade(ctx, tx, c.project)
	if refused := conversionRefusal(result, versionsOf(c.pending), unrecognised); refused != nil {
		return refused
	}
	return nil
}

func versionsOf(set []migrations.Migration) []int64 {
	versions := make([]int64, len(set))
	for i, migration := range set {
		versions[i] = int64(migration.Version)
	}
	return versions
}

func conversionRefusal(result UpgradePrecheck, pending []int64, unrecognised []int) *UpgradeRefusedError {
	switch {
	case len(unrecognised) > 0 && result.Status == UpgradeRefused:
		return &UpgradeRefusedError{Result: result, Unrecognised: unrecognised}
	case len(unrecognised) > 0:
		result.Status = UpgradeUnknown
		if result.Error == nil {
			code := PrecheckErrorSchema
			result.Error = &code
		}
		return &UpgradeRefusedError{Result: result, Unrecognised: unrecognised}
	case conversionStopsTheBoot(result, pending):
		return &UpgradeRefusedError{Result: result}
	}
	return nil
}

func conversionStopsTheBoot(result UpgradePrecheck, pending []int64) bool {
	for _, check := range result.Checks {
		if check.Name == CheckSuspensionPreservation {
			continue
		}
		switch check.Status {
		case UpgradeRefused:
			return true
		case UpgradeUnknown, CheckUninitialized:
			if !checkWaitsForItsOwnVersion(check, pending) {
				return true
			}
		}
	}
	return false
}

const cutoverTableHeld = `select exists (select 1 from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where c.relname = 'upgrade_cutover' and c.relkind in ('r', 'p') and n.nspname = any (current_schemas(true)))`

func readStandingCutover(ctx context.Context, q UpgradePrecheckReader) (string, error) {
	var held bool
	if err := q.QueryRow(ctx, cutoverTableHeld).Scan(&held); err != nil {
		return "", fmt.Errorf("look for upgrade_cutover: %w", err)
	}
	if !held {
		return "", nil
	}
	var state string
	err := q.QueryRow(ctx, "select state from upgrade_cutover where state <> 'reversed'").Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the standing upgrade_cutover row: %w", err)
	}
	return state, nil
}

func writeCutover(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	recorded := make([]int64, 0, len(c.recorded))
	for version := range c.recorded {
		recorded = append(recorded, int64(version))
	}
	slices.Sort(recorded)
	if _, err := tx.Exec(ctx, `insert into upgrade_cutover (conversion_id, state, recorded_versions, admission_contract)
		values ($1::uuid, 'converted', $2::bigint[], $3)`, c.id, recorded, pg.LeaderAdmissionContract); err != nil {
		return fmt.Errorf("write the cutover row of conversion %s: %w", c.id, err)
	}
	return nil
}

func markCutoverCaptured(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	capture := make(map[string]string, len(survivalVersions))
	for _, version := range survivalVersions {
		capture[strconv.Itoa(version)] = HistoryUnavailable
		if !c.recorded[version] {
			capture[strconv.Itoa(version)] = "captured"
		}
	}
	encoded, err := json.Marshal(capture)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "update upgrade_cutover set capture = $2::jsonb, state_at = now() where conversion_id = $1::uuid",
		c.id, string(encoded)); err != nil {
		return fmt.Errorf("record what conversion %s captured: %w", c.id, err)
	}
	return nil
}

func (s *Store) conversionLanded(ctx context.Context, c *upgradeConversion) (committed bool, epoch int64, err error) {
	err = pg.TransactRaw(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			if err := pg.TakeLock(ctx, tx, pg.KeyMigrate); err != nil {
				return err
			}
			var held bool
			if err := tx.QueryRow(ctx, cutoverTableHeld).Scan(&held); err != nil || !held {
				return err
			}
			if err := tx.QueryRow(ctx, "select exists (select 1 from upgrade_cutover where conversion_id = $1::uuid and state = 'converted')",
				c.id).Scan(&committed); err != nil || !committed {
				return err
			}
			return tx.QueryRow(ctx, "select coalesce((select epoch from leader where project = $1), 0)", c.project).Scan(&epoch)
		})
	return committed, epoch, err
}
