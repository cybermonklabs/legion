package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const deliveryEnvoyEventVersion = 20261221162418

// The way back of 20261221162418_delivery_envoy_event (migrations.WayBack) goes up, back and up
// again: on a database migrated to just below it, the migration, its way back and the migration
// again leave the schema, the versions recorded, the triggers and every row as they stood before
// the first application and after it. Each control leaves a column standing; the comparison must
// say which column a rollback missed.
func TestTheDeliveryEnvoyEventMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	t.Run(strconv.Itoa(deliveryEnvoyEventVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(deliveryEnvoyEventVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, deliveryEnvoyEventVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, deliveryEnvoyEventVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryEnvoyEventVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryEnvoyEventVersion, againExtra, againMissing)
		}
	})
	for _, column := range []string{"event_id", "earlier_carried_news"} {
		t.Run("control: a way back that leaves "+column+" standing", func(t *testing.T) {
			t.Parallel()
			extra, _ := brokenWayBack(t, deliveryEnvoyEventVersion, "the release that publishes each task over Envoy",
				"drop column if exists "+column+",")
			if !slices.ContainsFunc(extra, func(line string) bool {
				return strings.HasPrefix(line, "column pending_task_deliveries."+column+" ")
			}) {
				t.Fatalf("the broken way back left %q beside the database before it, want the %s column reported", extra, column)
			}
		})
	}
}

func TestTheDeliveryEnvoyEventMigrationKeepsThePromptTheReleaseBeforeAcknowledged(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, deliveryEnvoyEventVersion-1)
	const token = "legion-legion-legion-213-reviewer"
	execAll(t, store, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('`+token+`', 'legion', 'LEGION-213', 'LEGION-213', 'reviewer', 3, 'ses_r', '/session.jsonl', 'idle', 0, 0, 0, 0)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at, delivered_at, marked_by, prompted, shim_record)
		values ('`+token+`', 'outbox:43', 'Review it.', 'reviewing', 1, now(), now(), 'outbox:43.R4Q2TBFZ6XKJ3NWM', true,
		'{"delivery":"outbox:43","generation":3,"known":true}')`)
	if _, err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the store the release before wrote: %v", err)
	}
	const kept = `select marked_by || ' ' || coalesce(shim_record->>'generation', 'none') from pending_task_deliveries`
	read := onlyClaim(t, store).Pending
	if read == nil || read.ID != "outbox:43" || read.AckedPromptGeneration != 3 || !read.ConfirmedAt.IsZero() {
		t.Fatalf("delivery read back = %+v, want outbox:43 unconfirmed holding the prompt launch 3 acknowledged", read)
	}
	if err := store.PutDelivery(t.Context(), claim.Token(token), *read); err != nil {
		t.Fatalf("write the delivery back unchanged: %v", err)
	}
	if got := rowsAsText(t, store, kept); !slices.Equal(got, []string{"outbox:43.R4Q2TBFZ6XKJ3NWM 3"}) {
		t.Fatalf("after a write that keeps the acknowledged prompt the row holds %v, want its mark and launch as the release before wrote them", got)
	}
	confirmed := *read
	confirmed.ConfirmedAt, confirmed.AckedPromptGeneration = time.Now().UTC(), 0
	if err := store.PutDelivery(t.Context(), claim.Token(token), confirmed); err != nil {
		t.Fatalf("write the delivery confirmed: %v", err)
	}
	if got := rowsAsText(t, store, kept); !slices.Equal(got, []string{" none"}) {
		t.Fatalf("after the confirming write the row holds %v, want no mark and no shim record", got)
	}
	if read := onlyClaim(t, store).Pending; read == nil || read.AckedPromptGeneration != 0 {
		t.Fatalf("delivery read back after the confirming write = %+v, want no acknowledged prompt", read)
	}
}
