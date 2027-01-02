import sys
p=sys.argv[1]; s=open(p).read()
def one(a,b):
    global s
    assert s.count(a)==1,(a[:90],s.count(a)); s=s.replace(a,b)
one("""	before := os.Getenv("DISPATCH_PROOF_BEFORE")
	if before == "" {
		t.Skip("DISPATCH_PROOF_BEFORE names no envoy-dispatch of the schema just before")
	}
""","")
one('	"os"\n','')
one("""			middle := startLaneMigrate(t, twoBuildExecutable{path: before}, b.databaseURL(t), lanePage(t), nil)
			finishLaneMigrate(t, middle, 0)
""","""			if err := storetest.MigrateThrough(ctx, b.database, storetest.MigrationBefore(t, proofMigration)); err != nil {
				t.Fatal(err)
			}
""")
one('	"github.com/sjawhar/envoy/internal/testwait"\n','	"github.com/sjawhar/envoy/internal/dispatch/store"\n	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"\n	"github.com/sjawhar/envoy/internal/testwait"\n')
one('const (\n	proofStep ','const (\n	proofMigration = 20270102034000\n	proofStep ')
one("""			load := world.startLoad(t, older)
""","""			waits := startProofWaits(t, b.database)
			load := world.startLoad(t, older)
""")
one("""			load.report(t, "the previous build through the migration")
			saves.report(t, "through the migration")
""","""			waits.report(t, "up to the end of the migration")
			load.report(t, "the previous build through the migration")
			saves.report(t, "through the migration")
""")
one("""			load.runs(t, "the previous build after the migration")
			if _, err""","""			load.runs(t, "the previous build after the migration")
			waits.report(t, "after the migration")
			if _, err""")
one("""			testwait.Until(t, "the key fill of the "+b.previousName()+" to end every step but""","""			load.runs(t, "the previous build while its fill goes on")
			load.finish(t)
			saves.finish(t)
			waits.report(t, "while the fill goes on")
			waits.stop()
			world.requireLinks(t, "after the load")
			testwait.Until(t, "the key fill of the "+b.previousName()+" to end every step but""")
one("""			load.runs(t, "the previous build after its fill")
			load.finish(t)
			saves.finish(t)
			world.requireLinks(t, "after the load")
""","")
s+='''
type proofWaits struct {
	mu      sync.Mutex
	seen    map[string]time.Duration
	samples int
	longest time.Duration
	stop    func()
}

func startProofWaits(t *testing.T, database *store.Store) *proofWaits {
	t.Helper()
	waits := &proofWaits{seen: map[string]time.Duration{}}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	waits.stop = func() { cancel(); running.Wait() }
	running.Go(func() {
		last := testwait.Now()
		for ctx.Err() == nil {
			rows, err := database.Pool.Query(ctx, `select s.pid, extract(epoch from clock_timestamp() - s.query_start)::float8,
				format('%s/%s blocked by [%s] %s', coalesce(s.wait_event_type, 'no wait'), coalesce(s.wait_event, '-'),
					(select coalesce(string_agg(b.pid || ' ' || b.state || ': ' || left(regexp_replace(b.query, '\\s+', ' ', 'g'), 160), '; '), '')
						from pg_stat_activity b where b.pid = any(pg_blocking_pids(s.pid))), left(regexp_replace(s.query, '\\s+', ' ', 'g'), 200))
				from pg_stat_activity s where s.datname = current_database() and s.state = 'active' and s.pid <> pg_backend_pid()
					and s.query_start < clock_timestamp() - interval '500 milliseconds'`)
			if err != nil {
				return
			}
			type wait struct {
				PID     int32
				Seconds float64
				What    string
			}
			found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[wait])
			if err != nil {
				return
			}
			now := testwait.Now()
			waits.mu.Lock()
			waits.samples++
			waits.longest = max(waits.longest, now.Sub(last))
			for _, w := range found {
				key := fmt.Sprintf("pid %d %s", w.PID, w.What)
				waits.seen[key] = max(waits.seen[key], time.Duration(w.Seconds*float64(time.Second)))
			}
			waits.mu.Unlock()
			last = now
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
		}
	})
	t.Cleanup(waits.stop)
	return waits
}

func (w *proofWaits) report(t *testing.T, on string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	t.Logf("%s: %d samples of pg_stat_activity, at most %s apart; statements over 500 ms: %d", on, w.samples, w.longest, len(w.seen))
	for key, longest := range w.seen {
		t.Logf("  %s for %s", longest.Round(time.Millisecond), key)
	}
	w.seen, w.samples, w.longest = map[string]time.Duration{}, 0, 0
}
'''
open(p,"w").write(s)
