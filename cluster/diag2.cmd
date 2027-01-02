T=TestBlockedIssuesAreNotStartedAgainstScratchDispatch
cat >/work/out/patch.py <<'P'
p='packages/daemon/internal/daemon/blockers_scratch_dispatch_test.go'; t=open(p).read()
a='\t\tt.Fatalf("Legion did not %s; its state is %s", what, body)\n'
assert t.count(a)==1
t=t.replace(a,'\t\tdiagnose(what)\n'+a)
b='\tpool := testpg.ForProject(raw).(*store.Pool)\n'
assert t.count(b)==1
t=t.replace(b,b+'\tdiagPool = pool\n')
open(p,'w').write(t)
open('packages/daemon/internal/daemon/diag_test.go','w').write('''package daemon

import (
	"context"
	"fmt"
	"os"
	"runtime/pprof"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
)

var diagPool *store.Pool

func diagnose(what string) {
	f, err := os.Create(fmt.Sprintf("/work/out/diag-%s-%d.txt", os.Getenv("DIAG"), time.Now().Unix()))
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, "did not", what, time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, q := range []string{
		"select to_jsonb(o)::text from outbox o where kind in ('linger_close','supervise','issue_release','claim_release','close_read') order by id",
		"select to_jsonb(i)::text from issues i order by key",
		"select to_jsonb(p)::text from processed_events p where event_id like '%linger%' or event_id like '%handover%'",
		"select to_jsonb(a)::text from pg_stat_activity a where datname = current_database() and state <> 'idle'",
	} {
		fmt.Fprintln(f, "##", q)
		rows, err := diagPool.Query(ctx, q)
		if err != nil {
			fmt.Fprintln(f, "error", err)
			continue
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err == nil {
				fmt.Fprintln(f, s)
			}
		}
		if err := rows.Err(); err != nil {
			fmt.Fprintln(f, "error", err)
		}
		rows.Close()
	}
	_ = pprof.Lookup("goroutine").WriteTo(f, 2)
}
''')
P
run() { python3 /work/out/patch.py || exit 70; gofmt -l packages/daemon/internal/daemon
  DIAG=$1 go -C packages/daemon test ./internal/daemon -vet=off -count=$2 -timeout 50m -run "^$T\$" -v > /work/out/full-$1.log 2>&1
  echo "== $1"; grep -aE "^--- |^ok|^FAIL|^internal.*:[0-9]+:|_test.go:[0-9]+: Legion did not" /work/out/full-$1.log | cut -c1-240 | sort | uniq -c | sort -rn | head -30; git checkout -q .; rm -f packages/daemon/internal/daemon/diag_test.go; }
git fetch -q origin 0ee247d02530ed1451bf01505536115a34993cb5 && git checkout -q 0ee247d02530ed1451bf01505536115a34993cb5
git log --oneline -1
run base ${N:-25}
ls -la /work/out/diag-* | cut -c1-200
exit 0
