package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const writerRetirementsInterim = `create table if not exists writer_retirements (
	project text not null,
	fenced_epoch bigint not null,
	retired_at timestamptz not null,
	primary key (project, fenced_epoch))`

const upgradeCutoverInterim = `create table if not exists upgrade_cutover (
	conversion_id uuid primary key default gen_random_uuid(),
	state text not null check (state in ('native', 'converted', 'reversed')),
	recorded_versions bigint[] not null,
	admission_contract text not null check (admission_contract <> ''),
	boot bigint,
	capture jsonb not null default '{}'::jsonb check (jsonb_typeof(capture) = 'object'),
	written_at timestamptz not null default now(),
	state_at timestamptz not null default now())`

const leaderAdmissionInterim = `create or replace function legion_leader_admission() returns trigger language plpgsql as $admission$
declare
    contract text;
begin
    select admission_contract into contract from upgrade_cutover where state <> 'reversed';
    if contract is null
        or current_setting('legion.leader_admission', true) is distinct from contract
        or not exists (select 1 from pg_locks l
            where l.locktype = 'advisory' and l.pid = pg_backend_pid() and l.granted
              and l.database = (select d.oid from pg_database d where d.datname = current_database())
              and l.classid = 0 and l.objid = 1208001 and l.objsubid = 1) then
        raise exception using errcode = 'LGA01',
            message = format('leader_admission: project %s takes no epoch', new.project);
    end if;
    return new;
end $admission$`

const leaderAdmissionTriggerInterim = `create trigger leader_admission before insert or update of epoch, project on leader
	for each row execute function legion_leader_admission()`

func retirementStore(t *testing.T) *Store {
	t.Helper()
	st := censusStore(t)
	execAll(t, st, writerRetirementsInterim)
	return st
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
			execAll(t, st, `insert into leader (project, epoch) values ('`+censusOther+`', 4)`)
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
			if got, want := leaderEpochs(t, st), []string{censusOther + " 4"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("after the refusal the epochs are %q; want %q", got, want)
			}

			release()
			retired := retirementOf(t, st, censusOther)
			if retired.Status != WriterRetired || retired.FencedEpoch != 5 {
				t.Fatalf("control: once nothing of %s is held its retirement is %+v; want retired at epoch 5", censusOther, retired)
			}
			if got, want := retirementRows(t, st), []string{censusOther + " 5"}; !reflect.DeepEqual(got, want) {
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
	execAll(t, st, upgradeCutoverInterim,
		fmt.Sprintf(`insert into upgrade_cutover (state, recorded_versions, admission_contract)
			values ('converted', '{}'::bigint[], '%s')`, pg.LeaderAdmissionContract),
		leaderAdmissionInterim, leaderAdmissionTriggerInterim)
	if _, err := st.Pool().Exec(t.Context(),
		`insert into leader (project, epoch) values ('`+censusOther+`', 1)`); err == nil {
		t.Fatalf("control: the admission fence took an epoch of %s from a writer that set no contract", censusOther)
	}

	retired := retirementOf(t, st, censusOther)
	if retired.Status != WriterRetired || retired.FencedEpoch != 1 {
		t.Fatalf("under the admission fence the retirement of %s is %+v; want retired at epoch 1", censusOther, retired)
	}
}

func TestRetiringAWriterOnAStoreWithoutTheRepairSchemaWritesNothing(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	unknown := retirementOf(t, st, censusOther)
	if unknown.Status != UpgradeUnknown || unknown.Error == nil || *unknown.Error != PrecheckErrorSchema ||
		unknown.FencedEpoch != 0 {
		t.Fatalf("over a store with no retirement table the retirement is %+v; want unknown for %s", unknown, PrecheckErrorSchema)
	}
	if got := leaderEpochs(t, st); len(got) != 0 {
		t.Fatalf("the retirement that wrote no row left the epochs %q; want none", got)
	}

	execAll(t, st, writerRetirementsInterim)
	retired := retirementOf(t, st, censusOther)
	if retired.Status != WriterRetired || retired.FencedEpoch != 1 {
		t.Fatalf("control: once the table is there the retirement is %+v; want retired at epoch 1", retired)
	}
}
