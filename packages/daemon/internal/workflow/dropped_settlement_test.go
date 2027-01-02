package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

const (
	standsForNoHeadLine = "workflow: a checks settlement stands for no head the record holds"
	headNotAppliedLine  = "workflow: a checks settlement of the head was not applied"
)

func droppedSettlementLines(logged string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, `msg="workflow: a checks settlement`) {
			lines = append(lines, line)
		}
	}
	return lines
}

func roleMessageCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'role_message'`).Scan(&count); err != nil {
		t.Fatalf("count the role messages: %v", err)
	}
	return count
}

type laterHandlerFails struct{}

func (laterHandlerFails) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, errors.New("a later handler fails")
}
