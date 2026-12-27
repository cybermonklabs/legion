package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const earlierReleaseUpdateAsksDroppedVersion = 20261227062732

func TestTheUpgradeDropsTheQueuedAsksOfPodRoundsAlone(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, earlierReleaseUpdateAsksDroppedVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, plugin_contract,
			update_round, update_reasons, update_opened_at, update_tasked_at, update_signalled_at, update_head, update_told_at) values
		('legion-LEGION-2-implementer', 'legion', 'LEGION-1', 'LEGION-2', 'implementer', 1, 'ses_i', '', 'ready', 0, 0, 0, 0, 46,
			'pod:a', 'image', '2026-12-27 06:00:00+00', null, null, '', null),
		('legion-LEGION-2-tester', 'legion', 'LEGION-1', 'LEGION-2', 'tester', 1, 'ses_t', '', 'ready', 0, 0, 0, 0, 46,
			'pod:a', 'image', '2026-12-27 06:00:00+00', '2026-12-27 06:01:00+00', '2026-12-27 06:02:00+00', 'a1b2c3d', '2026-12-27 06:31:00+00')`)
	execAll(t, st, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, created_at, first_publish) values
		(1, 'update_ask', 'LEGION-2', '{"role":"implementer","round":"pod:a","pod":"a","text":"Push."}', 0, now(), '', '2026-12-27 05:59:50+00', null),
		(2, 'update_ask', 'LEGION-2', '{"role":"tester","round":"pod:a","pod":"a","text":"Push."}', 3, now(), 'refused', '2026-12-27 06:00:10+00',
			'{"message":"Push.","payload":"{}","dedupe_key":"legion-update-ask:2"}'),
		(3, 'update_ask', 'LEGION-2', '{"role":"tester","round":"release:7","pod":"a","text":"Push."}', 0, now(), '', '2026-12-27 05:59:50+00', null),
		(4, 'notice', 'LEGION-2', '{"kind":"provider-errors","role":"implementer","reason":"five provider errors in a row"}', 0, now(), '', now(), null)`)
	claims := func() []string {
		return rowsAsText(t, st, `select to_jsonb(claims)::text from claims order by token`)
	}
	before := claims()

	migrateThrough(t, st, earlierReleaseUpdateAsksDroppedVersion)

	left := []string{"3 update_ask release:7", "4 notice"}
	rows := func() []string {
		return rowsAsText(t, st, `select concat_ws(' ', id, kind, payload->>'round') from outbox order by id`)
	}
	if got := rows(); !reflect.DeepEqual(got, left) {
		t.Fatalf("the outbox after the upgrade holds %q, want %q: the asks of the pod round gone, the project release's ask and the notice kept", got, left)
	}
	if got := claims(); !reflect.DeepEqual(got, before) {
		t.Errorf("the claims after the upgrade are %q, want them as they were, %q", got, before)
	}

	back, err := migrations.WayBack(earlierReleaseUpdateAsksDroppedVersion)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, st, back)
	if got := rows(); !reflect.DeepEqual(got, left) {
		t.Errorf("the outbox after the way back holds %q, want %q", got, left)
	}
	migrateThrough(t, st, earlierReleaseUpdateAsksDroppedVersion)
}
