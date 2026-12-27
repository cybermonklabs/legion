package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func retirementStore(t *testing.T) *Store {
	t.Helper()
	st := migratedStore(t)
	recordBoot(t, st, precheckProject)
	return st
}

func takeEpochOf(t *testing.T, st *Store, project string) int64 {
	t.Helper()
	pool, err := pg.Open(t.Context(), st.Pool().Config().ConnConfig.ConnString(), pg.WithGate(pg.Gate{Project: project}))
	if err != nil {
		t.Fatalf("open a gated pool of %s: %v", project, err)
	}
	defer pool.Close()
	epoch, err := pool.TakeEpoch(t.Context())
	if err != nil {
		t.Fatalf("take the leader epoch of %s: %v", project, err)
	}
	return epoch.Epoch
}

func retirementOf(t *testing.T, st *Store, project string) UpgradeRetirement {
	t.Helper()
	conn := sessionOn(t, st.Pool().Config().ConnConfig, "legion store retire-writer")
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the retirement transaction of %s: %v", project, err)
	}
	retirement := RetireWriter(t.Context(), tx, project)
	done, cancel := testwait.TeardownContext(t)
	defer cancel()
	_ = tx.Rollback(done)
	return retirement
}

func retirementRows(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select project || ' ' || fenced_epoch from writer_retirements order by project, fenced_epoch`)
}

func leaderEpochs(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select project || ' ' || epoch from leader order by project`)
}

func TestRetiringAWriterRefusesWhileTheProjectIsLive(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		hold      func(t *testing.T, st *Store) func()
		condition string
	}{
		"its daemon holds the project's key": {
			hold: func(t *testing.T, st *Store) func() {
				held := holdOf(t, st, censusOther, 31, "other.example")
				return func() {
					done, cancel := testwait.TeardownContext(t)
					defer cancel()
					if err := held.Release(done); err != nil {
						t.Fatalf("release the hold of %s: %v", censusOther, err)
					}
				}
			},
			condition: retireHoldCondition,
		},
		"an open write holds the project's writer gate": {
			hold:      func(t *testing.T, st *Store) func() { return takeWriterGate(t, st, censusOther) },
			condition: retireWriterCondition,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := retirementStore(t)
			epoch := takeEpochOf(t, st, censusOther)
			release := tc.hold(t, st)

			refused := retirementOf(t, st, censusOther)
			if refused.Status != UpgradeRefused || refused.Condition != tc.condition ||
				refused.FencedEpoch != 0 || refused.Error != nil || refused.Project != censusOther {
				t.Fatalf("while %s the retirement of %s is %+v; want refused on %q with no epoch",
					name, censusOther, refused, tc.condition)
			}
			if rows := retirementRows(t, st); len(rows) != 0 {
				t.Fatalf("the refused retirement wrote %q", rows)
			}
			if got, want := leaderEpochs(t, st), []string{fmt.Sprintf("%s %d", censusOther, epoch)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("after the refusal the epochs are %q; want %q", got, want)
			}

			release()
			retired := retirementOf(t, st, censusOther)
			if retired.Status != WriterRetired || retired.FencedEpoch != epoch+1 {
				t.Fatalf("control: once nothing of %s is held its retirement is %+v; want retired at epoch %d",
					censusOther, retired, epoch+1)
			}
			want := []string{fmt.Sprintf("%s %d", censusOther, epoch+1)}
			if got := retirementRows(t, st); !reflect.DeepEqual(got, want) {
				t.Fatalf("control: the retirement wrote %q; want %q", got, want)
			}
		})
	}
}

func TestRetiringAWriterDeposesThePoolThatOutlivedItsDaemon(t *testing.T) {
	t.Parallel()
	st := retirementStore(t)
	ctx := t.Context()
	outlived, err := pg.Open(ctx, st.Pool().Config().ConnConfig.ConnString(), pg.WithGate(pg.Gate{Project: censusOther}))
	if err != nil {
		t.Fatalf("open a gated pool of %s: %v", censusOther, err)
	}
	t.Cleanup(outlived.Close)
	epoch, err := outlived.TakeEpoch(ctx)
	if err != nil {
		t.Fatalf("take the leader epoch of %s: %v", censusOther, err)
	}
	write := func() error {
		return outlived.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(`insert into daemon_boot (project, started_at) values ($1, now())`, censusOther))
			return err
		})
	}
	if err := write(); err != nil {
		t.Fatalf("control: the pool of %s could not write under its own epoch %d: %v", censusOther, epoch.Epoch, err)
	}

	retired := retirementOf(t, st, censusOther)
	if retired.Status != WriterRetired || retired.FencedEpoch != epoch.Epoch+1 || retired.Error != nil {
		t.Fatalf("the retirement of %s is %+v; want retired at epoch %d", censusOther, retired, epoch.Epoch+1)
	}
	if err := write(); !errors.Is(err, pg.ErrDeposed) {
		t.Fatalf("the write of the pool that outlived %s's daemon = %v; want %v", censusOther, err, pg.ErrDeposed)
	}
}

func TestRetiringAWriterThatTookNoEpochFencesItAtItsFirstEpoch(t *testing.T) {
	t.Parallel()
	st := retirementStore(t)
	execAll(t, st, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
	assertCensus(t, precheckRead(t, st, precheckProject), "while a boot of another project stands with no epoch",
		UpgradeUnknown, PrecheckErrorWriterUnknown, nil)

	retired := retirementOf(t, st, censusOther)
	if retired.Status != WriterRetired || retired.FencedEpoch != 1 {
		t.Fatalf("the retirement of a project with no leader row is %+v; want retired at epoch 1", retired)
	}
	if got, want := leaderEpochs(t, st), []string{censusOther + " 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the retirement left the epochs %q; want %q", got, want)
	}
	assertCensus(t, precheckRead(t, st, precheckProject), "once that project's writer is retired", UpgradeClean, "", nil)
}

func TestRetiringAWriterPassesTheLeaderAdmissionFence(t *testing.T) {
	t.Parallel()
	st := retirementStore(t)
	_, err := st.Pool().Exec(t.Context(), `insert into leader (project, epoch) values ('`+censusOther+`', 1)`)
	if !leaderAdmissionRefused(err) {
		t.Fatalf("control: the admission fence took an epoch of %s from a writer that set no contract: %v", censusOther, err)
	}

	retired := retirementOf(t, st, censusOther)
	if retired.Status != WriterRetired || retired.FencedEpoch != 1 {
		t.Fatalf("under the admission fence the retirement of %s is %+v; want retired at epoch 1", censusOther, retired)
	}
}

func relationShape(t *testing.T, st *Store, relation string) []string {
	t.Helper()
	return rowsAsText(t, st, `select shape from (
		select 'column ' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
				|| ' notnull=' || a.attnotnull || ' default=' || coalesce(pg_get_expr(d.adbin, d.adrelid), '-') as shape
			from pg_catalog.pg_attribute a
			left join pg_catalog.pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = $1::regclass and a.attnum > 0 and not a.attisdropped
		union all
		select 'constraint ' || c.conname || ' ' || pg_get_constraintdef(c.oid)
			from pg_catalog.pg_constraint c where c.conrelid = $1::regclass
		union all
		select 'index ' || pg_get_indexdef(x.indexrelid)
			from pg_catalog.pg_index x where x.indrelid = $1::regclass
		union all
		select 'trigger ' || t.tgname || ' ' || pg_get_triggerdef(t.oid)
			from pg_catalog.pg_trigger t where t.tgrelid = $1::regclass and not t.tgisinternal) shapes
		order by shape collate "C"`, relation)
}

func convertStore(t *testing.T, dsn, project string) {
	t.Helper()
	st := bootingStore(t, dsn, project)
	if _, err := st.migrateForBoot(testwait.Context(t), project, capturingSteps(&stepLog{})); err != nil {
		t.Fatalf("convert the store of %s: %v", project, err)
	}
}

func TestRetiringAWriterBeforeTheConversionCreatesOnlyItsOwnTable(t *testing.T) {
	t.Parallel()
	seed, dsn := sOldStore(t)
	recordBoot(t, seed, precheckProject)
	execAll(t, seed, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
	if err := oldBootEpoch(t, seed, censusOther); err != nil {
		t.Fatalf("the 6ca8f1c4 daemon of %s took no epoch: %v", censusOther, err)
	}
	assertCensus(t, precheckRead(t, seed, precheckProject), "while a historical writer of another project stands",
		UpgradeUnknown, PrecheckErrorWriterUnknown, nil)

	retired := retirementOf(t, seed, censusOther)
	if retired.Status != WriterRetired || retired.FencedEpoch != 2 || retired.Error != nil {
		t.Fatalf("on a store before its conversion the retirement of %s is %+v; want retired at epoch 2", censusOther, retired)
	}
	assertCensus(t, precheckRead(t, seed, precheckProject), "once that historical writer is retired", UpgradeClean, "", nil)

	arrived := rowsAsText(t, seed, `select relname::text from pg_catalog.pg_class
		where relname in ('writer_retirements', 'upgrade_cutover', 'claim_holds', 'release_obligations')
		order by relname collate "C"`)
	if !slices.Equal(arrived, []string{"writer_retirements"}) {
		t.Fatalf("the retirement left the repair's tables %q; want writer_retirements alone", arrived)
	}
	if fences := rowsAsText(t, seed, `select tgname::text from pg_catalog.pg_trigger
		where tgrelid = 'leader'::regclass and not tgisinternal`); len(fences) != 0 {
		t.Fatalf("the retirement left the triggers %q on leader; want none", fences)
	}
	if err := oldBootEpoch(t, seed, precheckProject); err != nil {
		t.Fatalf("control: the 6ca8f1c4 daemon of %s took no epoch after the retirement: %v", precheckProject, err)
	}

	convertStore(t, dsn, precheckProject)
	if got := rowsAsText(t, seed, `select state::text from upgrade_cutover`); !slices.Equal(got, []string{"converted"}) {
		t.Fatalf("after the conversion the cutover rows are %q; want one converted row", got)
	}
}

func TestTheRetirementsTableIsTheOneTheRepairMigrationWrites(t *testing.T) {
	t.Parallel()
	seed, dsn := sOldStore(t)
	recordBoot(t, seed, precheckProject)
	if retired := retirementOf(t, seed, censusOther); retired.Status != WriterRetired {
		t.Fatalf("the retirement before the conversion is %+v; want retired", retired)
	}
	convertStore(t, dsn, precheckProject)

	early := relationShape(t, seed, "writer_retirements")
	native := relationShape(t, migratedStore(t), "writer_retirements")
	if !slices.Equal(early, native) {
		t.Fatalf("writer_retirements after an early creation reads\n%q\nand after the migration alone\n%q", early, native)
	}
	if len(early) == 0 {
		t.Fatal("the shape of writer_retirements is empty, so this test compares nothing")
	}

	execAll(t, seed, `create table retirements_probe (like writer_retirements including all)`,
		`alter table retirements_probe add column extra integer`)
	if probe := relationShape(t, seed, "retirements_probe"); len(probe) == len(early) {
		t.Fatalf("control: the shape read of a table with one column more holds the same %d lines", len(probe))
	}
}
