package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const shortestCompressedRepeat = 4

func incompressibleIssueKey(t *testing.T, length int) string {
	t.Helper()
	key, used := []byte("LEGION-999"), map[string]bool{}
	for len(key) < length {
		key = append(key, '0')
		for used[string(key[len(key)-shortestCompressedRepeat:])] {
			key[len(key)-1]++
		}
		used[string(key[len(key)-shortestCompressedRepeat:])] = true
	}
	if !claim.IsIssueKey(string(key)) || !claim.KeyOfProject("LEGION", string(key)) {
		t.Fatalf("the %d bytes %.40s... are no issue key of LEGION", len(key), key)
	}
	return string(key)
}

type rootInItsTransaction struct {
	bytes              int
	project            string
	compression        string
	claims, outboxRows int
}

func TestARootWithTheLongestKeyItsSourceStoresReachesItsBaseline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		bytes             int
		published         bool
		issues, baselines int
	}{
		{"the source alone stores the longest key", 2692, false, 1, 0},
		{"the publisher stores a key eight bytes shorter", 2684, true, 1, 1},
		{"the publisher stores the longest key", 2692, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newShownWorkerRig(t, taskImplementer)
			r.publish(t)
			if !tc.published {
				source, err := testpg.OpenStore(context.Background(), r.pool.Config().ConnString())
				if err != nil {
					t.Fatalf("open a store with no publisher: %v", err)
				}
				t.Cleanup(source.Close)
				r.workflow.pool = source.Pool()
			}

			key := incompressibleIssueKey(t, tc.bytes)
			var root rootInItsTransaction
			err := r.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if err := recordtest.WriteIssue(ctx, tx, records, observedIssue(key, key, "", "in_progress", phase.Admitted)); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `select octet_length(key), project, coalesce(pg_column_compression(key), ''),
					(select count(*) from claims where issue = $1), (select count(*) from outbox where issue = $1)
					from issues where key = $1`, key).Scan(&root.bytes, &root.project, &root.compression, &root.claims, &root.outboxRows)
			})(t.Context())
			t.Logf("a root key of %d bytes, published %t, ended with: %v", len(key), tc.published, err)
			var refused *pgconn.PgError
			if errors.As(err, &refused) {
				t.Logf("the server's refusal: %+v", *refused)
			}

			if want := (rootInItsTransaction{bytes: tc.bytes, project: "LEGION"}); root != want {
				t.Fatalf("before any publication the transaction held the root %+v, want %+v: this case says nothing of the baseline", root, want)
			}
			if err != nil {
				t.Fatalf("a root key of %d bytes was refused: %v", tc.bytes, err)
			}

			var issues, baselines int
			if err := r.pool.QueryRow(t.Context(), `select (select count(*) from issues where key = $1),
				(select count(*) from selected_claim_states where project = 'LEGION' and issue = $1)`, key).Scan(&issues, &baselines); err != nil {
				t.Fatalf("read the root and its baseline: %v", err)
			}
			if issues != tc.issues || baselines != tc.baselines {
				t.Errorf("a root key of %d bytes left %d issues and %d baselines, want %d and %d", tc.bytes, issues, baselines, tc.issues, tc.baselines)
			}
		})
	}
}
