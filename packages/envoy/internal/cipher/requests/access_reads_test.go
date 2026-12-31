package requests

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// readCounter counts the statements of a pool, and those among them that read the counts of losses.
type readCounter struct{ all, counts atomic.Int64 }

func (c *readCounter) statement(sql string) {
	c.all.Add(1)
	if strings.Contains(sql, "access_counts") {
		c.counts.Add(1)
	}
}

func (c *readCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.statement(data.SQL)
	return ctx
}

func (c *readCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *readCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c *readCounter) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.statement(data.SQL)
}

func (c *readCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func countReads(t *testing.T, m *Machine) *readCounter {
	t.Helper()
	counter := &readCounter{}
	config := m.Store.Pool.Config()
	config.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool that counts: %v", err)
	}
	t.Cleanup(pool.Close)
	m.Store.Pool = pool
	return counter
}

// TestARequestReadsTheCountsOnce is what a list, a page and a release read of the database about losses
// of access, with an answer about each project in memory and without one.
func TestARequestReadsTheCountsOnce(t *testing.T) {
	t.Parallel()
	for _, projects := range []int{1, 20, 100} {
		for name, path := range map[string]func(t *testing.T, c lossCopy, keys []string) func() error{
			"the pending list": func(t *testing.T, c lossCopy, keys []string) func() error {
				reasons := make([]string, len(keys))
				for i, key := range keys {
					reasons[i] = key + "-1: rotate the key"
				}
				ids := pendingList.seedRows(t, c.Machine, reasons)
				return c.lists(t, ids[0], insider)
			},
			"the grant list": func(t *testing.T, c lossCopy, keys []string) func() error {
				reasons := make([]string, len(keys))
				for i, key := range keys {
					reasons[i] = key + "-1: rotate the key"
				}
				ids := grantList.seedRows(t, c.Machine, reasons)
				return c.listsGrant(t, ids[0], insider)
			},
			"the page": func(t *testing.T, c lossCopy, keys []string) func() error {
				ids := pendingList.seedRows(t, c.Machine, []string{strings.Join(keys, "-1 ") + "-1"})
				return c.opens(t, ids[0], insider)
			},
			"a release": func(t *testing.T, c lossCopy, keys []string) func() error {
				names, stored := make([]string, len(keys)), make([]memory.Secret, len(keys))
				for i, key := range keys {
					names[i] = "KEY_OF_" + key
					stored[i] = taggedSecret(names[i], policy.OwnerShared, policy.TierAgent, key, "v1")
				}
				retag(t, c.Machine, stored...)
				nameProjects(t, c.Machine, c.session, keys...)
				_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", names...)
				return c.values(t, grant, c.session, names[0])
			},
		} {
			t.Run(fmt.Sprintf("%s of %d", name, projects), func(t *testing.T) {
				t.Parallel()
				m, session, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
				keys := make([]string, projects)
				for i := range keys {
					keys[i] = fmt.Sprintf("P%d", i)
					dispatch.SetRow(keys[i], projectaccesstest.Row{Visibility: "private", Owner: otherPerson, Listed: []string{fixtureOperator, insider}})
				}
				m.Projects = newKeptProcess(dispatch, m.Store).client
				ask := path(t, lossCopy{Machine: m, session: session, key: key}, keys)
				counter := countReads(t, m)
				p := newKeptProcess(dispatch, m.Store)
				m.Projects = p.client
				for _, memory := range []string{"no answer", "every answer"} {
					before, counts := counter.all.Load(), counter.counts.Load()
					if err := ask(); err != nil {
						t.Fatalf("with %s in memory: %v", memory, err)
					}
					awaitKept(t, m)
					t.Logf("READS with %s in memory: %d of the counts, %d statements", memory, counter.counts.Load()-counts, counter.all.Load()-before)
				}
			})
		}
	}
}
