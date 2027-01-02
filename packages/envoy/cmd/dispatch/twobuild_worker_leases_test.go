package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	previousRefsFormsLease  = "refs-forms-result"
	storeRefsFormsLease     = "refs-forms-store"
	decisionsRefsFormsLease = "refs-forms-decisions"
	legacyRefsFormsLease    = "refs-forms"
)

type processOutputs []*dispatchProcess

func (o processOutputs) String() string {
	var out strings.Builder
	for i, p := range o {
		if p == nil {
			continue
		}
		if i > 0 {
			out.WriteString("\n---\n")
		}
		out.WriteString(p.Output.String())
	}
	return out.String()
}

var formsLeases = []string{docs.RefsFormsLease, previousRefsFormsLease, storeRefsFormsLease, decisionsRefsFormsLease, legacyRefsFormsLease}

func holdWorkerLeases(t *testing.T, label string, database *store.Store, leases []string, processes ...*dispatchProcess) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("%s: acquire a connection to hold worker leases: %v", label, err)
	}
	var taken []string
	defer func() {
		if len(taken) == len(leases) {
			return
		}
		if len(taken) == 0 {
			conn.Release()
			return
		}
		_ = freeDutyLeases(conn, taken)
	}()
	for _, name := range leases {
		testwait.Until(t, fmt.Sprintf("%s: the %q lease to come free", label, name), func() (withOutput[string], bool) {
			held, err := advisorystore.LockDutyLease(name).Try(ctx, conn)
			if err != nil {
				t.Fatalf("%s: take the %q lease: %v", label, name, err)
			}
			return readWith("pg_try_advisory_lock answered false: another session holds it", processOutputs(processes)), held
		})
		taken = append(taken, name)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			if err := freeDutyLeases(conn, leases); err != nil {
				t.Errorf("%s: free held worker leases: %v", label, err)
			}
		})
	}
	t.Cleanup(release)
	return release
}
