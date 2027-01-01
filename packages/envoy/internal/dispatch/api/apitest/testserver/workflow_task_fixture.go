//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var taskWorkflowTemplate *taskWorkflowFixture

// UseTaskWorkflowFixtureCopies lets a package's TestMain select a fresh template for each test binary under its initial block schema.
func UseTaskWorkflowFixtureCopies() {
	taskWorkflowTemplate = &taskWorkflowFixture{schema: pmdoc.ServedSchema()}
}

type taskWorkflowFixture struct {
	schema pmdoc.Schema
	issue  apitest.TourIssue
	keys   int32
}

func (f *taskWorkflowFixture) open(t *testing.T) (*RouteTour, apitest.TourIssue) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "route tour's initial task workflow issue",
		Fill: func(_ context.Context, database *store.Store) error {
			handler, _, _, stop := NewStoppableTestServer(t, TestServerOptions{
				Store:     database,
				TestHooks: apitest.RouteTourTestHooks,
				Admins:    []string{"alice"},
				Files:     filestest.NewMemory(),
			})
			defer stop()
			tour := &RouteTour{Handler: handler, Database: database}
			f.issue = tour.Issue(t)
			f.keys = tour.Keys.Load()
			stop()
			if t.Failed() {
				return fmt.Errorf("the test that built the task workflow fixture failed")
			}
			if pmdoc.ServedSchema() != f.schema {
				return fmt.Errorf("the block schema changed while filing the template issue")
			}
			return nil
		},
	})
	tour := newRouteTourOnStore(t, nil, nil, database)
	tour.Keys.Store(f.keys)
	return tour, f.issue
}
