package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// launchReplaySource is the source the daemon records a launch's process-start fact under
// (internal/daemon's terminalSource).
const launchReplaySource = "supervise"

// launchSeed is the launch rows the boot's replay reads beside pgplan.ClaimsFixture and planSeed:
// a first launch of every claim stored, each with its process-start fact applied, as a project
// whose claims all launched once has them; and four second launches whose fact never applied, as a
// stop between a launch row's insert and its fact leaves them: the live implementer of LEGION-7's;
// a retired claim's of the 10,000 retired claims of other issues (legion-legion-legion-1000-architect),
// which no run names; a retired tester's (legion-legion-legion-1001-tester) that an open run of
// LEGION-1001 names, as an operator's stop leaves a worker; and a live claim's of project other.
const launchSeed = `insert into claim_launches (claim, generation, role_profile) select token, 1, 'default' from claims;
insert into processed_events (source, event_id) select 'supervise', 'launch-started:' || token || ':1' from claims;
insert into claim_launches (claim, generation, role_profile) values
	('legion-legion-legion-7-implementer', 2, 'next'),
	('legion-legion-legion-1000-architect', 2, 'next'),
	('legion-legion-legion-1001-tester', 2, 'next'),
	('legion-other-other-1-implementer', 2, 'next');
insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role)
	values ('LEGION-1001', 1, 'a', 'step', 1, 1, 'legion-legion-legion-1001-tester', timestamptz '2026-12-09T10:00:00Z', 'open',
		jsonb_build_object('task', 'a', 'kind', 'step', 'step', 1, 'generation', 1), 0, 'legion/LEGION-1001', 'tester');
analyze claim_launches;
analyze processed_events;
analyze step_starts`

// planRunning is the claims an open run of the launch fixture names: LEGION-41's two live
// implementers (planSeed) and the retired tester of LEGION-1001 (launchSeed).
const planRunning = 3

// launchReplayRows is the plan row of the boot's replay of unapplied launches, on the launch fixture.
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

// The boot replays the launches whose process-start fact never applied and can still act: the
// fact splits only an open run of its claim (workflow's splitAtProfile). So it reads a live
// claim's, and a retired claim's that an open run names, and no retired claim's that no run names,
// another project's, or one whose fact applied. The fixture holds 10,000 retired claims of other
// issues, each with a launch row.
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
