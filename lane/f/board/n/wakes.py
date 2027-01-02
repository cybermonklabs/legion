D='packages/envoy/cmd/dispatch/'
def one(t,a,b,n=1):
    assert t.count(a)==n,(a[:90],t.count(a)); return t.replace(a,b)
def between(t,a,b,new):
    assert t.count(a)==1,(a[:90],t.count(a)); i=t.index(a); j=t.index(b,i); return t[:i]+new+t[j:]
def wakes(t):
    t=one(t,'	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"\n','')
    t=one(t,'	legion                           []legiontest.Fixture\n','')
    t=one(t,'func newWakesRig(t *testing.T, boards int) *wakesRig {','func newWakesRig(t *testing.T) *wakesRig {')
    t=one(t,'return newWakesRigOf(t, boards, "all", "all")','return newWakesRigOf(t, "all", "all")')
    t=one(t,'func newWakesRigOf(t *testing.T, boards int, rolesOfA, rolesOfB string) *wakesRig {','func newWakesRigOf(t *testing.T, rolesOfA, rolesOfB string) *wakesRig {')
    t=between(t,'	for n := range boards {\n','	dispatchSlots.reserve(t, 2)\n','')
    t=between(t,'func (r *wakesRig) openBoards(','func (r *wakesRig) count(','')
    t=one(t,'newWakesRig(t, 1)','newWakesRig(t)',4)
    t=one(t,'newWakesRigOf(t, 1, "api,rooms", "worker")','newWakesRigOf(t, "api,rooms", "worker")')
    t=between(t,'// TestAHundredEventsReachEachActingReaderWithinASecond commits','//\n// Where /dev/shm has room','''// TestAHundredEventsReachEachActingReaderWithinASecond commits a hundred events, spaced so that the
// timer of the processes' reads is met at every phase. Each moves the live feed and the outbox within a
// second of its commit at the 99th percentile. Both times start at the end of the transaction's work,
// right before the commit is sent, so neither is too short and neither counts that work: the feed's by
// this test's clock, and the outbox's, which its own record gives, by the database's. Twenty untimed
// writes go before the hundred, so that no timed one is the first on a connection.
''')
    t=between(t,'	const perView, spacing = 5, 105 * time.Millisecond\n','	for reader, all := range took {\n','''	const untimed, timed, spacing = 20, 100, 105 * time.Millisecond
	rig := newWakesRig(t)
	live := rig.b.openLiveFrames(t)
	live.subscribe(t, "events", map[string]any{"kind": "events"})
	live.await(t, "the start of the feed", func(frame liveFrame) bool { return frame.sub == "events" })
	waitForEveryEventPublished(t, rig.database)

	type written struct {
		id         int64
		at, stored time.Time
	}
	next := time.NewTicker(spacing)
	defer next.Stop()
	var took map[string][]time.Duration
	for _, count := range []int{untimed, timed} {
		writes := make([]written, 0, count)
		for n := range count {
			<-next.C
			var write written
			if err := rig.commit(t.Context(), func(tx pgx.Tx) (err error) {
				if write.id, err = appendTitleEvent(t.Context(), tx, rig.issue, fmt.Sprintf("Title %d of %d", n, count)); err != nil {
					return err
				}
				write.at = time.Now()
				return tx.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&write.stored)
			}); err != nil {
				t.Fatalf("write %d of %d: %v", n, count, err)
			}
			writes = append(writes, write)
		}
		took = map[string][]time.Duration{}
		for _, write := range writes {
			feed := live.await(t, fmt.Sprintf("event %d on the feed", write.id), func(frame liveFrame) bool { return frame.event.ID == write.id })
			took["the live relay"] = append(took["the live relay"], feed.at.Sub(write.at))
			took["the outbox"] = append(took["the outbox"], rig.published(t, write.id).Sub(write.stored))
		}
	}
''')
    t=between(t,'// TestARolledBackWriteGivesNoReaderWork has','func TestARolledBackWriteGivesNoReaderWork(','''// TestARolledBackWriteGivesNoReaderWork has Postgres refuse each write's commit, and then commits a
// comment on another issue. The other process's feed and the notification stream show nothing but that
// comment. Each process also publishes its GitHub rate report at every full minute, whatever is
// written, so the stream may show that too.
''')
    t=one(t,'	titled := rig.legion[0].Open[0]\n','')
    t=one(t,'''wakesWrite{name: "a Legion session's title change", try''','''wakesWrite{name: "a session's title change", try''')
    t=one(t,'appendLegionTitle(t.Context(), tx, titled, "Never committed")','appendTitleEvent(t.Context(), tx, rig.issue, "Never committed")')
    t=one(t,'	rig.openBoards(t, live)\n','')
    t=one(t,'if len(frame.titles) > 0 || frame.event.ID != 0 && (','if frame.event.ID != 0 && (')
    t=one(t,'the other process sent %s %+v %v", write.name, frame.kind, frame.event, frame.titles)','the other process sent %s %+v", write.name, frame.kind, frame.event)')
    return between(t,'func appendLegionTitle(','func appendTitleEvent(','')
def helpers(t):
    t=one(t,'	titles map[string]string\n','')
    t=between(t,'		Set   struct {\n','	}\n	frame := liveFrame{','')
    t=one(t,'frame.kind, frame.sub, frame.titles = read.Type, read.Sub, map[string]string{}','frame.kind, frame.sub = read.Type, read.Sub')
    return between(t,'		for _, column := range read.Set.Columns {\n','		if read.Type == "event" {\n','')
def shutdown(t):
    t=one(t,'create the project whose board the page asks for: %v','create the project of the issue that the page asks for: %v')
    t=one(t,'"sub": "board", "view": map[string]string{"kind": "legion", "project": "HUB"}','"sub": "issue", "view": map[string]string{"kind": "legion_issue", "issue": "HUB-1"}')
    t=one(t,'refusal.Sub != "board" || refusal.Code != "LEGION_NOT_CONFIGURED"','refusal.Sub != "issue" || refusal.Code != "NOT_FOUND"')
    return one(t,'want LEGION_NOT_CONFIGURED for board','want NOT_FOUND for the issue that no project has')
EDIT={D+'event_wakes_test.go':wakes,D+'live_view_helpers_test.go':helpers,D+'shutdown_test.go':shutdown}
