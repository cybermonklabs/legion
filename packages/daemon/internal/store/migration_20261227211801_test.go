package store

import "testing"

const outboxSendFaultVersion = 20261227211801

func TestTheSendFaultMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, outboxSendFaultVersion-1)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('role_message', 'LEGION-208', '{"role":"legion-legion-legion-208-implementer","body":"the check finished"}', 1, now(), 'refused')`)
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, outboxSendFaultVersion,
		wayBackOf(t, outboxSendFaultVersion, "the release before a message keeps the setup fault that it waits for"))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
}
