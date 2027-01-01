package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/pgplan"
)

const launchReplaySource = "supervise"

const launchSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('OTHER-2', 'OTHER-2', 'other', 'an issue of project other that left the workflow done', 'done', 1, 'done', 'other-000002', 0);
update claims set state = 'queued' where token = 'legion-other-other-2-implementer';
insert into claim_launches (claim, generation, role_profile) select token, 1, 'default' from claims;
insert into processed_events (source, event_id) select 'supervise', 'launch-started:' || token || ':1' from claims;
insert into claim_launches (claim, generation, role_profile) values
	('legion-legion-legion-7-implementer', 2, 'next'),
	('legion-legion-legion-1000-architect', 2, 'next'),
	('legion-legion-legion-1001-tester', 2, 'next'),
	('legion-other-other-1-implementer', 2, 'next'),
	('legion-other-other-2-implementer', 2, 'next');
insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, started_at, run, record, entry, branch, role)
	select issue, 1, 'a', 'step', 1, 1, claim, timestamptz '2026-12-09T10:00:00Z', run,
		jsonb_build_object('task', 'a', 'kind', 'step', 'step', 1, 'generation', 1), 0, 'legion/' || issue, role
	from (values
		('LEGION-1000', 'legion-legion-legion-1000-architect', 'uncounted', 'architect'),
		('LEGION-1001', 'legion-legion-legion-1001-tester', 'open', 'tester'),
		('OTHER-1', 'legion-other-other-1-implementer', 'open', 'implementer'),
		('OTHER-2', 'legion-other-other-2-implementer', 'open', 'implementer')
	) as row (issue, claim, run, role);
analyze claim_launches;
analyze processed_events;
analyze step_starts`

const planRunning = 3

func launchReplayRows() []planRow {
	return []planRow{
		one("internal/store UnappliedLaunchesTx 1", scans(
			pgplan.Scan{Index: "claims_live", Key: []string{"project"}, Rows: planLive},
			pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: planRunning}),
			func(ctx context.Context, f *planFixture) error {
				return f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
					_, err := UnappliedLaunchesTx(ctx, tx, "legion", launchReplaySource)
					return err
				})
			}),
	}
}

func TestTheBootReplaysTheUnappliedLaunchesOfLiveAndRunningClaimsOnly(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t, pgplan.ClaimsFixture, planSeed, launchSeed)
	var got []UnappliedLaunch
	if err := f.inTx(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = UnappliedLaunchesTx(ctx, tx, "legion", launchReplaySource)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []UnappliedLaunch{
		{Issue: "LEGION-1001", Claim: "legion-legion-legion-1001-tester", Generation: 2, Profile: "next"},
		{Issue: "LEGION-7", Claim: "legion-legion-legion-7-implementer", Generation: 2, Profile: "next"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the replay read %+v, want %+v", got, want)
	}
}
