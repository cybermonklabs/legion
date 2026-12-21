package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func treeRoleToken(t *testing.T, issue string, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("role token of %s's %s: %v", issue, role, err)
	}
	return string(token)
}

func seedTold(t *testing.T, pool *pgxpool.Pool, issue string, audience record.DesignAudience, versions map[record.DesignStep]int) {
	t.Helper()
	seedAgentTold(t, pool, issue, audience, "", versions)
}

func seedAgentTold(t *testing.T, pool *pgxpool.Pool, issue string, audience record.DesignAudience, agent claim.Agent,
	versions map[record.DesignStep]int) {
	t.Helper()
	items := make([]record.NewsItem, 0, len(versions))
	for step, version := range versions {
		items = append(items, record.NewsItem{Step: step, To: version})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().RaiseTold(t.Context(), tx, issue, audience, agent, items, time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC))
	})
}
