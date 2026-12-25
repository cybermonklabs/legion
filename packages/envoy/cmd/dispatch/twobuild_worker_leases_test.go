// The worker leases a two-build row holds from the test, so that only the build it lets run drains
// the block index and the forms queues. This file carries no tag, as twobuild_harness_test.go
// carries none: the twobuild rows and the twobuild_release_one rows both hold these leases, and
// each tag's inner is compiled with its own tag alone.

package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	excerptLeaseNamespace   int32 = 0x4C4F4F50
	previousRefsFormsLease        = "refs-forms-result"
	storeRefsFormsLease           = "refs-forms-store"
	decisionsRefsFormsLease       = "refs-forms-decisions"
	legacyRefsFormsLease          = "refs-forms"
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

const unlockExcerptWorkerLeases = `select bool_and(pg_advisory_unlock($1, hashtext(n))) from unnest($2::text[]) n`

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
		_ = duty.FreeSessionLock(conn, unlockExcerptWorkerLeases, excerptLeaseNamespace, taken)
	}()
	for _, name := range leases {
		testwait.Until(t, fmt.Sprintf("%s: the %q lease to come free", label, name), func() (withOutput[string], bool) {
			var held bool
			if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
				excerptLeaseNamespace, name).Scan(&held); err != nil {
				t.Fatalf("%s: take the %q lease: %v", label, name, err)
			}
			return readWith("pg_try_advisory_lock answered false: another session holds it", processOutputs(processes)), held
		})
		taken = append(taken, name)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			if err := duty.FreeSessionLock(conn, unlockExcerptWorkerLeases, excerptLeaseNamespace, leases); err != nil {
				t.Errorf("%s: free held worker leases: %v", label, err)
			}
		})
	}
	t.Cleanup(release)
	return release
}
