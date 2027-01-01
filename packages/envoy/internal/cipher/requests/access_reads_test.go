package requests

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

// countedLossReads is a store that counts the reads of the counts of losses that requests make.
type countedLossReads struct {
	*store.Store
	counts atomic.Int64
}

func (c *countedLossReads) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	c.counts.Add(1)
	return c.Store.AccessCounts(ctx, names)
}

// TestProjectsCostNoReadOfTheCounts is that the number of projects costs no read of the counts of losses: a
// list reads them at its start, and a decision also at its verdict. Each path has up to as many projects as
// it can: the page has them by its reason, of at most 400 characters, and a release by its session, which
// names at most 16.
//
// If this test fails because it is brittle, delete it.
func TestProjectsCostNoReadOfTheCounts(t *testing.T) {
	t.Parallel()
	rowEach := func(list listUnderTest, asks func(c lossCopy, t *testing.T, id, person string) func() error) func(*testing.T, lossCopy, []string) func() error {
		return func(t *testing.T, c lossCopy, keys []string) func() error {
			reasons := make([]string, len(keys))
			for i, key := range keys {
				reasons[i] = key + "-1: rotate the key"
			}
			return asks(c, t, list.seedRows(t, c.Machine, reasons)[0], insider)
		}
	}
	for _, row := range []struct {
		name     string
		proxied  bool
		projects []int
		reads    int64
		path     func(t *testing.T, c lossCopy, keys []string) func() error
	}{
		{name: "the pending list", projects: []int{1, 20, 100}, reads: 1, path: rowEach(pendingList, lossCopy.lists)},
		{name: "the grant list", projects: []int{1, 20, 100}, reads: 1, path: rowEach(grantList, lossCopy.listsGrant)},
		{name: "the page", projects: []int{1, 20}, reads: 2, path: func(t *testing.T, c lossCopy, keys []string) func() error {
			return c.opens(t, pendingList.seedRows(t, c.Machine, []string{strings.Join(keys, "-1 ") + "-1"})[0], insider)
		}},
		{name: "a release", projects: []int{1, 16}, reads: 2, path: func(t *testing.T, c lossCopy, keys []string) func() error {
			names, stored := make([]string, len(keys)), make([]memory.Secret, len(keys))
			for i, key := range keys {
				names[i] = "KEY_OF_" + key
				stored[i] = taggedSecret(names[i], policy.OwnerShared, policy.TierAgent, key, "v1")
			}
			retag(t, c.Machine, stored...)
			nameProjects(t, c.Machine, c.session, keys...)
			_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", names...)
			return c.values(t, grant, c.session, names[0])
		}},
		{name: "an airlock connection", proxied: true, projects: []int{1}, reads: 2, path: func(t *testing.T, c lossCopy, _ []string) func() error {
			nameProjects(t, c.Machine, c.session, privProject)
			_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
			return c.connects(t, grant, c.session, "PRIV_KEY")
		}},
	} {
		for _, projects := range row.projects {
			t.Run(fmt.Sprintf("%s of %d", row.name, projects), func(t *testing.T) {
				t.Parallel()
				c := newLossCopy(t, row.proxied, publicTeam)
				keys := make([]string, projects)
				for i := range keys {
					keys[i] = fmt.Sprintf("P%d", i)
					c.dispatch.SetRow(keys[i], projectaccesstest.Row{Visibility: "private", Owner: otherPerson, Listed: []string{fixtureOperator, insider}})
				}
				ask := row.path(t, c, keys)
				kept := &countedLossReads{Store: c.Store}
				c.restart(kept)
				for _, memory := range []string{"no answer", "every answer"} {
					before := kept.counts.Load()
					if err := ask(); err != nil {
						t.Fatalf("with %s in memory: %v", memory, err)
					}
					if counts := kept.counts.Load() - before; counts != row.reads {
						t.Errorf("with %s in memory the request read the counts of losses %d times, want %d", memory, counts, row.reads)
					}
				}
			})
		}
	}
}
