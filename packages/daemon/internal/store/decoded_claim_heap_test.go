package store

import (
	"context"
	"runtime"
	"testing"
)

func TestTheHeapOfADecodedClaimIsMeasured(t *testing.T) {
	// Not parallel: runtime.GC and runtime.ReadMemStats measure the process heap.
	dsn := migratedStoreTemplate.Clone(t, "decoded_claim_heap")
	seedDatabase(t, dsn, `
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('claim-%s', n), 'legion', 'LEGION-'||n, 'LEGION-'||n, 'implementer', 1,
 'session-'||n, '', 'idle', jsonb_build_object('runtime','tmux','claim',format('claim-%s', n),
 'incarnation','4242:1','tmux',jsonb_build_object('window','@1','pane','%1')), 0,0,0,0
from generate_series(1,1000) n;
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
select format('claim-%s', n), format('delivery-%s', n), repeat('x',4096), now()
from generate_series(1,1000) n;
analyze claims`)
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	claims, err := st.LiveClaims(context.Background(), "legion")
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1000 {
		t.Fatalf("decoded %d claims, want 1000", len(claims))
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if after.HeapAlloc <= before.HeapAlloc {
		t.Fatalf("heap did not grow: before %d, after %d", before.HeapAlloc, after.HeapAlloc)
	}
	perClaim := (after.HeapAlloc - before.HeapAlloc) / uint64(len(claims))
	t.Logf("heap per decoded claim: %d bytes", perClaim)
	if perClaim == 0 || perClaim >= 4<<20 {
		t.Fatalf("heap per decoded claim %d is outside (0, 4 MiB)", perClaim)
	}
	runtime.KeepAlive(claims)
}
