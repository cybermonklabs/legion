package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func seedArchitectClaims(t *testing.T, pool *pgxpool.Pool, root string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		token, err := claim.NewToken("acme", key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'acme', $2, $3, 'architect', 1, $4, '', $5, 0, 0, 0, 0)`,
			token, root, key, "session-"+key, supervise.StateWorking); err != nil {
			t.Fatalf("seed the architect of %s: %v", key, err)
		}
	}
}
