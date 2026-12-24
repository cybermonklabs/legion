package store

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const controllerProviderNoticesReroutedVersion = 20261224114335

func TestTheUpgradeReroutesEachQueuedControllerProviderNoticeToItsIssuesArchitect(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, controllerProviderNoticesReroutedVersion-1)
	implementer, err := claim.NewToken("legion", "LEGION-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken("legion", "LEGION-1", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'm', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'n', 1)`)
	execAll(t, st, fmt.Sprintf(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(1, 'controller_notice', 'LEGION-2', '{"kind":"provider-errors","role":"implementer","claim":"%s","reason":"five provider errors in a row"}', 2, now(), 'no live holder'),
		(2, 'controller_notice', 'LEGION-1', '{"kind":"provider-errors","role":"architect","claim":"%s","reason":"five provider errors in a row"}', 0, now(), ''),
		(3, 'controller_notice', 'LEGION', '{"kind":"memory-guard-kill","role":"controller","reason":"the pod ran out of memory"}', 0, now(), ''),
		(4, 'notice', 'LEGION-2', '{"kind":"provider-errors","role":"implementer","reason":"five provider errors in a row"}', 0, now(), '')`, implementer, architect))

	migrateThrough(t, st, controllerProviderNoticesReroutedVersion)

	if got, want := rowsAsText(t, st, `select id::text || ' ' || kind from outbox order by id`), []string{
		"1 notice", "3 controller_notice", "4 notice",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the upgrade holds %q, want %q: the child's provider notice rerouted to its architect, "+
			"the tree architect's own gone, the other controller notice and the architect's notice as they were", got, want)
	}
	if got, want := rowsAsText(t, st, `select (payload->>'claim') || ' ' || (payload->>'reason') from outbox where id = 1`), []string{
		string(implementer) + " five provider errors in a row",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the rerouted notice reads %q, want %q: its payload as it was", got, want)
	}
	rows, err := st.Pool().Query(t.Context(), `select id, kind, issue, payload from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatal(err)
		}
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			t.Errorf("row %d left by the upgrade does not decode: %v", row.ID, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
