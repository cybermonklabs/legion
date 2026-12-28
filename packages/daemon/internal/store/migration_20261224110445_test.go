package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const deliveryAnsweredFailuresVersion = 20261224110445

const answeredFailuresSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-209', 'LEGION-209', 'LEGION', 'answered sends', 'implementing', 1, 'in_progress', 'a', 0);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
	values ('legion-legion-legion-209-implementer', 'legion', 'LEGION-209', 'LEGION-209', 'implementer', 1, '', '', 'ready', 0, 0, 0, 0);
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, send_failures)
	values ('legion-legion-legion-209-implementer', 'outbox:7', 'Implement LEGION-209.', now(), 1, 'implementing', 3);`

func TestTheAnsweredFailuresMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	block, err := migrations.WayBack(deliveryAnsweredFailuresVersion)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("up, back and up again", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateThrough(t, st, deliveryAnsweredFailuresVersion-1)
		execAll(t, st, answeredFailuresSeed)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, deliveryAnsweredFailuresVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryAnsweredFailuresVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryAnsweredFailuresVersion, againExtra, againMissing)
		}
		if got := rowsAsText(t, st, `select row(delivery_id, send_failures, answered_failures is null)::text from pending_task_deliveries`); !slices.Equal(got, []string{"(outbox:7,3,t)"}) {
			t.Fatalf("the delivery after the migration reads %v, want its failed sends kept and no answered failure counted", got)
		}
	})
	t.Run("control: a way back that leaves answered_failures standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, deliveryAnsweredFailuresVersion, "the release that counts a delivery's answered failures",
			"alter table pending_task_deliveries drop column if exists answered_failures;")
		if !slices.ContainsFunc(extra, func(line string) bool {
			return strings.HasPrefix(line, "column pending_task_deliveries.answered_failures ")
		}) {
			t.Fatalf("the broken way back left %q beside the database before it, want the answered_failures column reported", extra)
		}
	})
}
