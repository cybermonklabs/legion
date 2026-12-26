package intake

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestApplyHandlersCarriesTheStartedRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		roles [][]claim.Role
		want  []claim.Role
	}{
		{name: "no start", roles: [][]claim.Role{nil, nil}},
		{name: "the first start survives later handlers", roles: [][]claim.Role{nil, {claim.RoleImplementer}, nil, {claim.RoleTester}},
			want: []claim.Role{claim.RoleImplementer}},
		{name: "the roles of a join stay one list", roles: [][]claim.Role{{claim.RoleTester, claim.RoleReviewer}, {claim.RoleImplementer}},
			want: []claim.Role{claim.RoleTester, claim.RoleReviewer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handlers := make([]Handler, len(tc.roles))
			for i, roles := range tc.roles {
				handlers[i] = handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{Started: roles}, nil })
			}
			got, err := ApplyHandlers(t.Context(), nil, HandoffComplete{}, handlers)
			if err != nil || !slices.Equal(got.Started, tc.want) {
				t.Fatalf("ApplyHandlers = started %v, error %v; want %v and no error", got.Started, err, tc.want)
			}
		})
	}
}
