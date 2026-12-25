package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestControllerNoticePendingScopesEveryFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const token = claim.Token("legion-legion-1-implementer")
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', 'LEGION-1', jsonb_build_object('kind', $1::text, 'role', $2::text, 'claim', $3::text), 0, now(), '')`,
			string(TodoNotice), string(claim.RoleImplementer), string(token))
		must(t, err)
	})
	for _, tc := range []struct {
		name, project, issue string
		kind                 NoticeKind
		role                 claim.Role
		token                claim.Token
		want                 bool
	}{
		{"all filters", "LEGION", "LEGION-1", TodoNotice, claim.RoleImplementer, token, true},
		{"project wide", "LEGION", "", TodoNotice, "", "", true},
		{"other project", "OTHER", "LEGION-1", TodoNotice, claim.RoleImplementer, token, false},
		{"other kind", "LEGION", "LEGION-1", TickNotice, claim.RoleImplementer, token, false},
		{"other issue", "LEGION", "LEGION-2", TodoNotice, claim.RoleImplementer, token, false},
		{"other role", "LEGION", "LEGION-1", TodoNotice, claim.RoleArchitect, token, false},
		{"other claim", "LEGION", "LEGION-1", TodoNotice, claim.RoleImplementer, "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				got, err := records.ControllerNoticePending(ctx, tx, tc.project, tc.kind, tc.issue, tc.role, tc.token)
				must(t, err)
				if got != tc.want {
					t.Errorf("pending = %t, want %t", got, tc.want)
				}
			})
		})
	}
}
