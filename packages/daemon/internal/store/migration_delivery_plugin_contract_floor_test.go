package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// floorSeed is a database just below the floor migration as the release before leaves it: an
// issue, an architect's claim holding a pending delivery, a supervise start of the issue and an
// owner-step notice of its acceptance, whose payload already names its run (ownerStep).
const floorSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-209', 'LEGION-209', 'LEGION', 'a floor', 'accepting', 1, 'in_progress', 'a', 0);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
	values ('legion-legion-legion-209-architect', 'legion', 'LEGION-209', 'LEGION-209', 'architect', 1, '', '', 'idle', 0, 0, 0, 0);
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
	values ('legion-legion-legion-209-architect', 'outbox:7', 'Accept LEGION-209.', now(), 1, 'accepting');
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
	('supervise', 'LEGION-209', '{"op":"start","tree":"LEGION-209","role":"architect","generation":1,"phase":"accepting","task":"Accept LEGION-209."}', 0, now(), ''),
	('notice', 'LEGION-209', '{"kind":"owner-step","role":"architect","phase":"accepting","reason":"Accept LEGION-209.","ownerStep":{"task":"default","kind":"step","place":5,"starts":1}}', 0, now(), '');`

// The floor migration's way back (migrations.WayBack), which an operator runs with every daemon of
// the database stopped before the release before starts, goes up, back and up again over a
// database the release before left: the schema, the versions recorded and every row stand after
// the way back as they stood before the migration, and after the second application as after the
// first. Over rows this release wrote, the way back drops both delivery columns and strips
// minPluginContract and ownerStep from supervise rows alone, since the release before decodes
// those strictly; an owner-step notice keeps its ownerStep, which the release before reads.
//
// The controls are the way back without its drop of owner_step, which the comparison must report,
// and without its strip of the supervise payloads, under which a supervise row keeps both keys.
func TestTheFloorMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	block, err := migrations.WayBack(deliveryPluginContractFloorVersion)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("up, back and up again", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateThrough(t, st, deliveryPluginContractFloorVersion-1)
		execAll(t, st, floorSeed)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, deliveryPluginContractFloorVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryPluginContractFloorVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryPluginContractFloorVersion, againExtra, againMissing)
		}
	})
	// back runs way, a way back of the migration, over rows this release wrote, and answers the
	// keys of the supervise row and of the owner-step notice afterwards, and whether the delivery
	// columns still stand.
	back := func(t *testing.T, way string) (supervise, notice map[string]json.RawMessage, columns int) {
		t.Helper()
		st := emptyStore(t)
		migrateThrough(t, st, deliveryPluginContractFloorVersion-1)
		execAll(t, st, floorSeed)
		migrateThrough(t, st, deliveryPluginContractFloorVersion)
		execAll(t, st, `update pending_task_deliveries set
				plugin_contract_floor = '{"delivery":"outbox:7","minimum":41}',
				owner_step = '{"delivery":"outbox:7","step":{"task":"default","kind":"step","place":5,"starts":1}}'`,
			`update outbox set payload = payload || '{"minPluginContract":41,"ownerStep":{"task":"default","kind":"step","place":5,"starts":1}}'
				where kind = 'supervise'`)
		if err := runWayBack(t, st, way); err != nil {
			t.Fatalf("run the way back of %d: %v", deliveryPluginContractFloorVersion, err)
		}
		read := func(kind string) map[string]json.RawMessage {
			var payload []byte
			if err := st.Pool().QueryRow(t.Context(), `select payload from outbox where kind = $1`, kind).Scan(&payload); err != nil {
				t.Fatalf("read the %s row: %v", kind, err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(payload, &keys); err != nil {
				t.Fatalf("decode the %s row: %v", kind, err)
			}
			return keys
		}
		if err := st.Pool().QueryRow(t.Context(), `select count(*) from information_schema.columns
			where table_name = 'pending_task_deliveries' and column_name in ('plugin_contract_floor', 'owner_step')`).Scan(&columns); err != nil {
			t.Fatal(err)
		}
		return read("supervise"), read("notice"), columns
	}
	t.Run("the way back over this release's rows", func(t *testing.T) {
		t.Parallel()
		supervise, notice, columns := back(t, block)
		_, floor := supervise["minPluginContract"]
		_, step := supervise["ownerStep"]
		if floor || step || string(supervise["task"]) != `"Accept LEGION-209."` {
			t.Errorf("the supervise row after the way back is %v, want its task kept and neither minPluginContract nor ownerStep", supervise)
		}
		if _, kept := notice["ownerStep"]; !kept {
			t.Errorf("the owner-step notice after the way back is %v, want its ownerStep kept", notice)
		}
		if columns != 0 {
			t.Errorf("after the way back %d of the delivery's two columns stand, want none", columns)
		}
	})
	t.Run("control: a way back that leaves owner_step standing", func(t *testing.T) {
		t.Parallel()
		_, _, columns := back(t, strings.Replace(block, "alter table pending_task_deliveries drop column if exists owner_step;", "", 1))
		if columns != 1 {
			t.Fatalf("after the broken way back %d of the delivery's two columns stand, want owner_step alone", columns)
		}
	})
	t.Run("control: a way back that strips no supervise payload", func(t *testing.T) {
		t.Parallel()
		cut := strings.Index(block, "update outbox set payload")
		end := strings.Index(block[cut:], ";")
		if cut < 0 || end < 0 {
			t.Fatalf("the way back of %d holds no strip of the supervise payloads: %s", deliveryPluginContractFloorVersion, block)
		}
		supervise, _, _ := back(t, block[:cut]+block[cut+end+1:])
		if _, floor := supervise["minPluginContract"]; !floor {
			t.Fatalf("the supervise row after the broken way back is %v, want minPluginContract still there", supervise)
		}
	})
}
