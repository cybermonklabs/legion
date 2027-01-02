package workflow

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const olderPluginFloor = 41

func olderPluginTaskEngine(floor int) *Engine {
	engine := testEngine(config.DesignGateRootIssues, nil)
	return engine
}

func applyOlderPluginTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.OlderPluginTask) {
	t.Helper()
	applyOwned(t, pool, engine, fmt.Sprintf("older-plugin-task:%s:%d:%d", fact.Claim, fact.Run, engine.cfg.TaskPluginFloor), fact)
}

func olderPluginRows(t *testing.T, pool *pgxpool.Pool, key string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = 'supervise' and issue = $1 order by id`, key)
	if err != nil {
		t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	defer rows.Close()
	var read []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a supervise row of %s: %v", key, err)
		}
		var request record.SuperviseRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			t.Fatalf("decode a supervise row of %s: %v", key, err)
		}
		read = append(read, request)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	return read
}
