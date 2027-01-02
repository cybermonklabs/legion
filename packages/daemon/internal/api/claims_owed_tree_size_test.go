package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const largeTree = 1024

type statementCount struct{ sent atomic.Int64 }

func (c *statementCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.sent.Add(1)
	return ctx
}

func (*statementCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*statementCount) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c *statementCount) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
	c.sent.Add(1)
}

func (*statementCount) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func serveOwedOver(h *harness, pool *store.Pool, records record.Store) {
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Pool: pool, Record: records,
	}).Handler
}

type owedChain struct {
	size      int
	architect liveClaim
	planner   liveClaim
}

func seedOwedChain(t *testing.T, h *harness, first, size int) owedChain {
	t.Helper()
	ctx := context.Background()
	root, bottom := fmt.Sprintf("LEGION-%d", first), fmt.Sprintf("LEGION-%d", first+size-1)
	var failed []supervise.Claim
	err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		failed = failed[:0]
		var parent *string
		for n := first; n < first+size; n++ {
			key := fmt.Sprintf("LEGION-%d", n)
			if _, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{
				Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: key, Parent: parent,
				Status: "in_progress", Generation: 1,
			}, phase.Planning); err != nil {
				return err
			}
			if parent != nil {
				token, err := claim.NewToken(testProject, key, claim.RoleArchitect)
				if err != nil {
					return err
				}
				failed = append(failed, supervise.Claim{
					Token: token, Project: testProject, Tree: root, Issue: key, Role: claim.RoleArchitect, State: supervise.StateFailed,
				})
			}
			parent = &key
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed a chain of %d issues from %s: %v", size, root, err)
	}
	for _, c := range failed {
		if _, err := h.store.PutClaim(ctx, c); err != nil {
			t.Fatalf("write the failed architect of %s: %v", c.Issue, err)
		}
	}
	return owedChain{
		size:      size,
		architect: newLiveClaim(t, h, root, claim.RoleArchitect),
		planner:   newLiveClaimIn(t, h, root, bottom, claim.RolePlanner),
	}
}

func (c owedChain) ask(t *testing.T) time.Duration {
	t.Helper()
	start := time.Now()
	got := c.planner.owed(t)
	elapsed := time.Since(start)
	if want := (OwedResponse{Owes: true, Work: "the planning phase of " + c.planner.issue, Architect: c.architect.token}); withoutWorkID(t, got) != want {
		t.Fatalf("the planner at the bottom of a chain of %d issues is told %+v, want %+v", c.size, got, want)
	}
	return elapsed
}

func milliseconds(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

func TestClaimOwedSendsAsManyStatementsOnATreeOf1024IssuesAsOn16(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	counted := &statementCount{}
	config := h.store.Pool().Config()
	config.ConnConfig.Tracer = counted
	traced, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the counted pool: %v", err)
	}
	t.Cleanup(traced.Close)
	serveOwedOver(h, testpg.ForProject(traced).(*store.Pool), record.NewStore())

	chains := []owedChain{seedOwedChain(t, h, 100, 16), seedOwedChain(t, h, 1000, largeTree)}
	sent := make([]int64, len(chains))
	for i, chain := range chains {
		counted.sent.Store(0)
		elapsed := chain.ask(t)
		sent[i] = counted.sent.Load()
		t.Logf("owed on a chain of %d issues: %d statements, answered in %.1f ms", chain.size, sent[i], milliseconds(elapsed))
	}
	if sent[0] != sent[1] {
		t.Fatalf("an ask on a chain of %d issues sent %d statements and one on a chain of %d sent %d, want as many: "+
			"the owed route's reads grow with the tree", chains[0].size, sent[0], chains[1].size, sent[1])
	}
}
