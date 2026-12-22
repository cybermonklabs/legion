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
	// excerptLeaseNamespace is the first key every leased loop takes its session advisory lock
	// under (duty.leaseNamespace, the four bytes of "LOOP"); the second key is hashtext(name).
	excerptLeaseNamespace int32 = 0x4C4F4F50
	// previousRefsFormsLease is the lease the release before runs its forms duty under. That duty
	// drains refs_forms_owed, the Decisions page's queues and refs_store_forms_owed. Older builds
	// run under decisionsRefsFormsLease or legacyRefsFormsLease. This build's forms drain runs
	// under docs.RefsFormsLease, which none of them takes. A row that holds the forms drain of a
	// database an earlier build serves holds all four names (formsLeases).
	previousRefsFormsLease  = "refs-forms-store"
	decisionsRefsFormsLease = "refs-forms-decisions"
	legacyRefsFormsLease    = "refs-forms"
)

// processOutputs is the output of each of its processes, a nil one skipped, read when it is
// printed: a wait that returns it in its reading (readWith) prints it when it gives up, and no
// attempt of the wait copies it.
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

// unlockExcerptWorkerLeases gives back, in one statement, the session-level advisory locks of the
// leases $2 names under the namespace $1, and answers true only where the session held every one
// of them: duty.FreeSessionLock scans the one boolean pg_advisory_unlock answers.
const unlockExcerptWorkerLeases = `select bool_and(pg_advisory_unlock($1, hashtext(n))) from unnest($2::text[]) n`

// formsLeases holds each name a build of the pair can take the forms drain's lease by: this
// build's docs.RefsFormsLease and all three earlier names.
var formsLeases = []string{docs.RefsFormsLease, previousRefsFormsLease, decisionsRefsFormsLease, legacyRefsFormsLease}

// holdWorkerLeases takes, on one dedicated session of database, the session-level two-key advisory
// lock of each lease leases names, in order, keyed exactly as duty.takeLease keys them, waiting
// (testwait.Until) for a pass in flight to give each back. While held, any server serving database
// skips those passes ("leased pass skipped"). The returned release function frees every one of
// them once, requiring the session held each, and is also registered with t.Cleanup.
func holdWorkerLeases(t *testing.T, label string, database *store.Store, leases []string, processes ...*dispatchProcess) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("%s: acquire a connection to hold worker leases: %v", label, err)
	}
	// taken is the leases the session holds so far. A failure before it holds every one, a read's
	// or the wait's give-up, ends this goroutine through t.Fatalf, which runs the deferred call
	// below: it gives back the leases taken, or the connection as it is where none was taken.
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
