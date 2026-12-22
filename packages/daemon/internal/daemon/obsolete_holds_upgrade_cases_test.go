package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A held run whose entry a later entry of the same step superseded: an open step obligation of
// the release before owes the step's role a later entry than the held run holds. The migration
// resends no start of the stale entry and raises no obligation for it; the later obligation, its
// table entry, its detail, its points and the subject's counter stay as they were. The controls
// hold the same fixture with the other obligation at an earlier entry of the same step, or at a
// later entry of another step. Neither supersedes the run's entry, so the migration resends it.
func TestAHeldEntryALaterEntrySupersededIsNotResentThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		other  obsoleteHoldOwe
		resend bool
	}{
		{name: "later_entry_of_the_step",
			other: obsoleteHoldOwe{place: 2, role: claim.RoleTester, phase: phase.Testing, entry: 8}},
		{name: "earlier_entry_of_the_step",
			other: obsoleteHoldOwe{place: 2, role: claim.RoleTester, phase: phase.Testing, entry: 6}, resend: true},
		{name: "later_entry_of_another_step",
			other: obsoleteHoldOwe{place: 1, role: claim.RoleImplementer, phase: phase.Implementing, entry: 8}, resend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			supersededHeldEntry(t, tc.other, tc.resend)
		})
	}
}

// supersededHeldEntry seeds the failed-claim hold seedHeldEntryForUpgrade leaves (task verify,
// tester at step 2, open run at entry 7), beside one open step obligation of other at episode 17
// under the same claim, then migrates once and reads the rows before any daemon boots.
func supersededHeldEntry(t *testing.T, other obsoleteHoldOwe, resend bool) {
	t.Helper()
	const episode = 17
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	held := seedHeldEntryForUpgrade(t, st)
	key, generation, task, entry := held.Ref.Issue(), held.Ref.Generation(), held.Ref.Task().String(), held.Entry.Entry
	other.task, other.claim = task, held.Claim
	stale := obsoleteHoldOwe{task: task, place: int(held.Ref.Position()), role: held.Role, phase: phase.Testing,
		entry: entry, claim: held.Claim}.subject(key)
	seedObsoleteHoldDebt(t, pool, key, generation, other, episode, held.StartedAt)
	assertHeldUpgradeEpisode(t, pool, key, generation, other.subject(key), episode)
	if got := obsoleteHoldLiveSubjects(t, pool, key); !slices.Equal(got, []string{other.subject(key)}) {
		t.Fatalf("the predecessor's open step obligations of %s are %v; want only %s", key, got, other.subject(key))
	}
	debt, runs := obsoleteHoldDebt(t, pool), obsoleteHoldRuns(t, pool, key)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var taskState string
	if err := pool.QueryRow(ctx, `select state from plan_tasks where issue=$1 and generation=$2 and task=$3`,
		key, int64(generation), task).Scan(&taskState); err != nil {
		t.Fatalf("read task %s after the migration: %v", task, err)
	}
	if issue := readIssue(t, pool, key); taskState != "running" || issue == nil || issue.Phase != phase.Testing {
		t.Fatalf("after the migration, task %s is %s and the issue is %+v; want the task running and the issue testing", task, taskState, issue)
	}
	if got := obsoleteHoldRuns(t, pool, key); got != runs {
		t.Fatalf("the migration changed the runs of %s: before %s; after %s", key, runs, got)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, other.subject(key), episode)
	starts := entryStartRows(t, pool, key)
	if !resend {
		if len(starts) != 0 {
			t.Fatalf("after the migration, %s has %d ordinary queued starts, the first %+v; want none: entry %d of step %d stands superseded by entry %d",
				key, len(starts), starts[0].request, entry, other.place, other.entry)
		}
		if got := obsoleteHoldLiveSubjects(t, pool, key); !slices.Equal(got, []string{other.subject(key)}) {
			t.Fatalf("after the migration, the open step obligations of %s are %v; want only the later %s, none of stale %s",
				key, got, other.subject(key), stale)
		}
		if got := obsoleteHoldDebt(t, pool); got != debt {
			t.Fatalf("the migration changed the obligations, their details, counters or points: before %s; after %s", debt, got)
		}
		return
	}
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want one resend of entry %d (other obligation %s)",
			key, len(starts), entry, other.subject(key))
	}
	start := starts[0].request
	if start.Tree != key || start.Generation != generation || start.PlanTask != task || start.Role != held.Role ||
		start.Entry != entry || start.Claim != held.Claim || start.Phase != phase.Testing ||
		start.Task != held.Entry.Task || !start.ResendEntry || start.ResumeTask {
		t.Fatalf("after the migration, queued start = %+v; want a resend of testing work for task %s, generation %d, role %s, entry %d, claim %s",
			start, task, generation, held.Role, entry, held.Claim)
	}
	if start.OwedEffect <= 0 || start.OwedEffect == episode || start.ObligationGeneration != generation || start.Obligation == nil ||
		*start.Obligation != (record.ObligationRef{Kind: "step", Subject: stale, Episode: start.OwedEffect}) {
		t.Fatalf("after the migration, queued start has obligation %+v, generation %d, effect %d; want %s at a new episode, not %d",
			start.Obligation, start.ObligationGeneration, start.OwedEffect, stale, episode)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, stale, start.OwedEffect)
}

// obsoleteHoldOwe is the entry an open step obligation owes (core_effects' owe_entry detail).
type obsoleteHoldOwe struct {
	task  string
	place int
	role  claim.Role
	phase phase.Phase
	entry int64
	claim claim.Token
}

// subject is the obligation subject of the owed entry of issue key, as the workflow names it.
func (o obsoleteHoldOwe) subject(key string) string {
	return fmt.Sprintf("%s/%s/%d/%s/%d", key, o.task, o.place, o.role, o.entry)
}

// seedObsoleteHoldDebt loads the open step obligation of owe at episode, as the workflow saves one:
// the project's table with its entry and highest episode, the subject's counter, the owe_entry
// detail, the live projection and the three points, with no start row (seedHeldUpgradeDebt's shape
// for any owed entry).
func seedObsoleteHoldDebt(t *testing.T, pool *store.Pool, key string, generation uint64, owe obsoleteHoldOwe, episode int64, startedAt time.Time) {
	t.Helper()
	subject, at := owe.subject(key), startedAt.UnixMilli()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core,project,now,state)
			select 'workflow','LEGION',$3,jsonb_build_object('Issues',null,'Table',jsonb_build_object(
				'Entries',jsonb_build_array(jsonb_build_object('ID',ref,'Created',$3::bigint,'WorkPoint',$3+120000,
					'AlertPoint',$3+2000000,'OutagePoint',$3+2010000,'Deadline',$3+2020000)),
				'Highest',jsonb_build_array(ref),'LastEffect',3))
			from (select jsonb_build_object('Kind','step','Subject',$1::text,'Episode',$2::bigint) as ref) id`,
			subject, episode, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_subjects(core,subject,now,minted) values ('workflow',$1,$2,$3)`,
			key, at, episode+1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_effects(core,subject,id,kind,effect)
			values ('workflow',$1,$2,'owe_entry',jsonb_build_object('Part','workflow','Issue',$1::text,
				'Workflow',jsonb_build_object('ID',$2::bigint,'Kind','owe_entry','Owe',jsonb_build_object(
					'Task',$3::text,'Claim',$4::text,'Place',$5::integer,'Role',$6::text,'Phase',$7::text,'Entry',$8::bigint))))`,
			key, episode, owe.task, string(owe.claim), owe.place, string(owe.role), string(owe.phase), owe.entry); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations(core,project,issue,generation,kind,subject,episode)
			values ('workflow','LEGION',$1,$2,'step',$3,$4)`, key, int64(generation), subject, episode); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into outbox(kind,issue,payload,attempts,next_at,last_error)
			select 'core_point',$1,jsonb_build_object('core','workflow','project','LEGION','id',p.id,
				'due',$4::bigint+p.delay,'point',p.name,
				'obligation',jsonb_build_object('kind','step','subject',$2::text,'episode',$3::bigint)),
				0,to_timestamp(($4+p.delay)/1000.0),''
			from (values (1,120000,'work'),(2,2000000,'alert'),(3,2010000,'outage')) p(id,delay,name)`,
			key, subject, episode, at)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's open step obligation %s/%d: %v", subject, episode, err)
	}
}

// obsoleteHoldLiveSubjects is the subject of each live workflow obligation of key, in order.
func obsoleteHoldLiveSubjects(t *testing.T, pool *store.Pool, key string) []string {
	t.Helper()
	var subjects []string
	if err := pool.QueryRow(t.Context(), `select coalesce(array_agg(subject order by subject, episode), '{}'::text[])
		from core_live_obligations where core='workflow' and issue=$1`, key).Scan(&subjects); err != nil {
		t.Fatalf("read the live obligations of %s: %v", key, err)
	}
	return subjects
}

// obsoleteHoldDebt is every workflow obligation row as text: the tables, the live projections, the
// details, the subjects' counters and the points.
// Before the upgrade, the future outbox column close_undo_refused has the meaning of its false default.
func obsoleteHoldDebt(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var debt string
	if err := pool.QueryRow(t.Context(), `select jsonb_build_object(
		'tables', (select coalesce(jsonb_agg(to_jsonb(x) order by x.project), '[]'::jsonb) from core_obligation_tables x where x.core='workflow'),
		'live', (select coalesce(jsonb_agg(to_jsonb(x) order by x.subject, x.episode), '[]'::jsonb) from core_live_obligations x where x.core='workflow'),
		'effects', (select coalesce(jsonb_agg(to_jsonb(x) order by x.subject, x.id), '[]'::jsonb) from core_effects x where x.core='workflow'),
		'subjects', (select coalesce(jsonb_agg(to_jsonb(x) order by x.subject), '[]'::jsonb) from core_subjects x where x.core='workflow'),
		'points', (select coalesce(jsonb_agg('{"close_undo_refused":false}'::jsonb || to_jsonb(x) order by x.id), '[]'::jsonb)
			from outbox x where x.kind='core_point'))::text`).Scan(&debt); err != nil {
		t.Fatalf("read the workflow obligations: %v", err)
	}
	return debt
}

// obsoleteHoldRuns is every run of key as text, in place and start order.
func obsoleteHoldRuns(t *testing.T, pool *store.Pool, key string) string {
	t.Helper()
	var runs string
	if err := pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(s) order by s.generation, s.task, s.kind, s.place, s.starts), '[]'::jsonb)::text
		from step_starts s where s.issue=$1`, key).Scan(&runs); err != nil {
		t.Fatalf("read the runs of %s: %v", key, err)
	}
	return runs
}
