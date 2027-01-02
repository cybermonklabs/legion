import re
E='packages/envoy/'; D=E+'internal/dispatch/'; L=D+'legion/legionbench/'
def one(*ab):
    def f(t):
        for a,b in ab:
            assert t.count(a)==1,(a,t.count(a)); t=t.replace(a,b)
        return t
    return f
def noline(rx):
    def f(t):
        out=[l for l in t.splitlines(True) if not re.search(rx,l)]; assert len(out)==len(t.splitlines())-1,rx
        return ''.join(out)
    return f
def guard(t):
    for a in ('            - "!**/internal/dispatch/legion/legionbench/*.go"\n','            - "!**/internal/dispatch/legion/legionbench/cmd/*.go"\n'):
        assert t.count(a)==1; t=t.replace(a,'')
    assert t.count('|legion/legionbench|')==2; return t.replace('|legion/legionbench|','|')
def log(t):
    a="""  The tests of the HNSW freeze and the driver of `legionbench` read the log of Dispatch's server through
  the public `dispatchlog`, in each form a line takes: slog's text, slog's JSON and the JSON that Cloud
  Logging reads.
"""
    b="""  The tests of the HNSW freeze read the log of Dispatch's server through the public `dispatchlog`, in
  each form a line takes: slog's text, slog's JSON and the JSON that Cloud Logging reads.
"""
    assert t.count(a)==1; return t.replace(a,b)
gone=lambda t:None
EDIT={L+f:gone for f in ('BUILD.bazel','cmd/BUILD.bazel','cmd/main.go','delivery.go','infra.go','legionbench.go','load_test.go')}
EDIT['bazel/casecap/fragments/'+L+'legionbench_test.tsv']=gone
EDIT['bazel/test-case-exceptions.tsv']=noline('legion/legionbench:legionbench_test')
EDIT['bazel/test-size-exceptions.tsv']=noline('legion/legionbench:legionbench_test')
EDIT[E+'checks/subject-order/depguard.yml']=guard
EDIT[D+'store/BUILD.bazel']=noline('legion/legionbench:__pkg__')
EDIT[E+'.changes/unreleased/infra-7396-alarms-freeze-Changed-20261228-224000.yaml']=log
EDIT[D+'api/tests/sight/live_visibility_test.go']=one(('// drop the refusals of seenBy and holdSubsLocked and he is sent the Legion view.','// drop the refusal of holdSubsLocked and he is sent the Legion view.'))
EDIT[E+'ARCHITECTURE.md']=one(
("  For a reader who does not see every row, the build of a view reads its cards, titles and waits on the request pool, as that reader (`contentPool`).\n","  For a reader who does not see every row, the build of a view runs `ReadLegionIssue` on the request pool, as that reader (`contentPool`).\n"),
("  Which issue keys a view may name, what places a card, how many facts an issue's runs have and the priority of an issue, which can come from a hidden one, are read as the tables' owner, because","  Which issue keys a view may name and how many facts an issue's runs have are read as the tables' owner, because"))
NEW='''// TestAnIssuesViewWhoseReadFailedIsReadAgainFiveSecondsLater: an issue changes, and the read that the open view
// then owes loses its connection. The page is sent nothing, and the hub hears of no other change. It reads the view
// again five seconds after the failure, and the page is sent the change. Control: leave the view unmarked after the
// failed read and the hub arms no second read.
func TestAnIssuesViewWhoseReadFailedIsReadAgainFiveSecondsLater(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	clock := testserver.NewStillHubClock()
	apitest.SeedLegionStates(t, handler, database, clock.Now(), "HUB")
	gate := storetest.NewStatementGate()
	rig := testserver.HubOnStore(t, handler, database, deps, storetest.TracedStore(t, database, gate), clock, nil)
	conn, snapshot := openIssue(t, rig)
	rig.SettlePastQuiet(t)

	lost := make(chan struct{})
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "where whole.project = $1 and whole.kind = 'read'")
	}, func(ctx context.Context, read *pgx.Conn) {
		_ = read.Close(ctx)
		close(lost)
	})
	changed := changeHub(t, rig, "What the failed read did not show")
	rig.PassQuiet(t)
	testwait.Receive(t, "the view's read to lose its connection", lost)
	rig.RequireNothingSent(t, conn, "a read of the view that failed")

	failed := rig.Mark()
	clock.AwaitArmedAt(t, "the view's next read, five seconds after the one that failed", clock.Now().Add(5*time.Second))
	clock.Advance(5 * time.Second)
	delta := conn.Delta(t, "b")
	if heard, through := rig.Count(failed, testserver.NoteIs("notified")), rig.EventsThrough(); heard != 0 || through != changed {
		t.Fatalf("after the failed read the hub heard %d notices and its events go through %d, want none and %d, the change before it", heard, through, changed)
	}
	requireReadFailure(t, "the issue after the second read", landsOnIssue(t, rig, snapshot.Body, delta), "What the failed read did not show")
}

'''
EDIT[D+'api/tests/delivery/delivery_live_hub_events_test.go']=one(("// TestASlowViewDelaysNoOther holds one view's read open",NEW+"// TestASlowViewDelaysNoOther holds one view's read open"))
