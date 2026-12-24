package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (rig *noReaderRig) earlierControllerCopy(t *testing.T) int64 {
	t.Helper()
	copied := mustOutboxRow(t, "LEGION-1", record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: rig.notice.Reason}, rig.clock)
	var id int64
	if err := rig.pool.QueryRow(context.Background(), `with copied as (
			insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-1', $2, 0, $3, '', '') returning id)
		update workspace_no_reader_observations set controller_outbox_id = (select id from copied)
		where issue = 'LEGION-1' and pod_uid = 'pod-a' returning controller_outbox_id`,
		string(copied.Kind), string(copied.Payload), rig.clock).Scan(&id); err != nil {
		t.Fatalf("queue the controller's copy as an earlier release did: %v", err)
	}
	return id
}
