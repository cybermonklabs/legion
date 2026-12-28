package access

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func PersonDirectlyListedSQL(personParam string) string {
	return fragment("PersonDirectlyListedSQL", fmt.Sprintf(`(exists (select 1 from projects where owner = %[1]s offset 0)
		or exists (select 1 from project_access where principal_kind = 'person' and principal = %[1]s offset 0))`, personParam))
}

func Listed(ctx context.Context, q store.Queryer, email string) (bool, error) {
	var listed bool
	login := model.CanonicalLogin(email)
	if err := q.QueryRow(ctx, `select `+PersonDirectlyListedSQL("$1"), login).Scan(&listed); err != nil {
		return false, fmt.Errorf("read whether any project names a person directly: %w", err)
	}
	return listed, nil
}
