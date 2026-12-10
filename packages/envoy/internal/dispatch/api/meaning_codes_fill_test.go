package api

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// currentMeaningCodes is the current vector set's meaning codes (store migration 20261210033016).
var currentMeaningCodes = store.MeaningCodeSet{Store: store.MeaningCodeStoreEmbeddings, Dimension: 1536}

// unpacedMeaningCodes is a pacing whose sleeps are all zero on a clock no batch moves: a duty of 1
// and a log rate no batch reaches, so a test of the loop's lease and pause waits on nothing but
// the waits between tries.
var unpacedMeaningCodes = MeaningCodesPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64}

// seedUncodedMeaningWindows stores, in project, an issue with comments comment windows and a
// document with documents windows, each with a vector, then empties the current set's tables and
// puts its row back at the start of the fill, so the windows stand as windows stored before the
// triggers. paused sets the row paused, as a deployment's first fill starts.
func seedUncodedMeaningWindows(t *testing.T, database *store.Store, project string, comments, documents int, paused bool) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ($1 || '-1', $1, 1, 'Windows', '{"kind":"user","id":"alice"}', 'A')`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ($1 || '-1', $1, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"dora"}')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, project); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		with made as (
			insert into comments (issue_key, author, body)
			select $1 || '-1', '{"kind":"user","id":"carl"}', 'A remark ' || n from generate_series(1, $2::int) n
			returning id
		), windows as (
			select 'comment_block' as kind, 'comment/' || id || '#b1' as id from made
			union all
			select 'document_block', a.id || '#b-' || d from artifacts a, generate_series(1, $3::int) d where a.project_key = $1
		)
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select w.kind, w.id, 'the text of ' || w.id, md5(w.id), md5(w.id), 'seed-embed',
		       (select array_agg(sin(length(w.id) * 0.731 + ascii(right(w.id, 1)) + i * 1.3)::real order by i) from generate_series(1, 1536) i)::vector,
		       now(), array['b1']
		  from windows w`, project, comments, documents); err != nil {
		t.Fatalf("seed the windows: %v", err)
	}
	for _, statement := range []string{
		`truncate meaning_codes_comment, meaning_codes_document, meaning_halfvecs`,
		`update meaning_codes_sets set phase = 'fill', kind = 'comment_block', id = '', sweeps = 0, backup_ref = null,
		        paused = $1, requires_backup = $1 where suffix = ''`,
	} {
		args := []any{}
		if statement[0] == 'u' {
			args = append(args, paused)
		}
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func countMeaningCodeRows(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return countRows(t, database, `select (select count(*) from meaning_codes_comment) + (select count(*) from meaning_codes_document)
		+ (select count(*) from meaning_halfvecs)`)
}

func newMeaningCodesFillLoop(database *store.Store, c *clocktest.Fake, pacing MeaningCodesPacing) *meaningCodesFill {
	return &meaningCodesFill{
		clock:  c,
		pacing: pacing,
		sets:   database.MeaningCodeSetsToFill,
		batch:  database.FillMeaningCodes,
		done:   database.MeaningCodesFillDone,
	}
}

// A wait too long for a time.Duration is the longest one, not a wrapped one: a duty of 1e-12 after
// a batch of 1 s asks for about 31,700 years, which pause holds to the longest time.Duration, as it
// does a log of 1 EB at 1 B/s. cmd/dispatch refuses a duty below MeaningCodesMinDuty at boot, so
// this is the bound under that refusal.
//
// Negative control: the conversion pause made before the review of c49b480eedf7, the product
// turned straight into a time.Duration, is logged: on amd64 it wraps the same duty's wait to a
// negative one, which max then dropped to no sleep. Go leaves an out-of-range conversion to the
// machine, and arm64 saturates instead, so the line is logged rather than asserted.
func TestAPauseTooLongToRepresentIsTheLongest(t *testing.T) {
	t.Parallel()
	tiny := MeaningCodesPacing{Duty: 1e-12, WALBytesPerSecond: math.MaxInt64}
	if got := tiny.pause(time.Second, 0); got != math.MaxInt64 {
		t.Errorf("a duty of 1e-12 after a batch of 1 s pauses %s; want the longest time.Duration", got)
	}
	slow := MeaningCodesPacing{Duty: 1, WALBytesPerSecond: 1}
	if got := slow.pause(time.Second, 1<<60); got != math.MaxInt64 {
		t.Errorf("1 EB of log at 1 B/s pauses %s; want the longest time.Duration", got)
	}
	if got := DefaultMeaningCodesPacing.pause(2*time.Second, 0); got != 6*time.Second {
		t.Errorf("the default pacing after a batch of 2 s pauses %s; want 6 s", got)
	}
	product := float64(time.Second) * (1/tiny.Duty - 1)
	t.Logf("control: the straight conversion of %g ns reads %s", product, time.Duration(product))
}

// The fill sleeps after each batch for the longer of what its two bounds ask: e × (1/duty − 1)
// after a batch of elapsed e, so its batches take duty of its time, and w / rate − e after a
// batch the cluster wrote w bytes of log in, so it keeps the log to rate. Each batch below takes
// its time on the fill's own clock and answers the log the test gives it, and the wait the loop
// then arms is read off that clock: a batch of 2 s under a duty of 0.25 is followed by 6 s, where
// its log asks for less; a batch of 1 s that wrote 10 MiB under 2 MiB/s is followed by 4 s, which
// is the log's bound, above the 3 s the duty asks for.
//
// Negative control: each batch's wait is also computed by the other bound alone - the log's for
// the first, the duty's for the second - and the loop's wait differs from it, so the waits read
// here tell the two bounds apart.
func TestTheFillKeepsItsDutyAndWalRate(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	fake := clocktest.New(time.Date(2026, time.December, 10, 4, 0, 0, 0, time.UTC))
	pacing := DefaultMeaningCodesPacing
	type paced struct {
		elapsed     time.Duration
		wal         int64
		want, other time.Duration // the wait, and what the other bound alone would ask for
	}
	batches := []paced{
		{2 * time.Second, 1 << 20, 6 * time.Second, 0},
		{time.Second, 10 << 20, 4 * time.Second, 3 * time.Second},
		{500 * time.Millisecond, 0, 1500 * time.Millisecond, 0},
	}
	calls := 0
	fill := &meaningCodesFill{
		clock:  fake,
		pacing: pacing,
		sets: func(context.Context) ([]store.MeaningCodeSetFill, error) {
			return []store.MeaningCodeSetFill{{Set: currentMeaningCodes, Phase: store.MeaningCodesPhaseFill, Kind: store.MeaningCodeComment}}, nil
		},
		// Each of the three batches takes its time on the fill's clock and answers its log; the
		// fourth answers the set done.
		batch: func(context.Context, store.MeaningCodeSet) (store.MeaningFillProgress, error) {
			defer func() { calls++ }()
			if calls == len(batches) {
				return store.MeaningFillProgress{Phase: store.MeaningCodesPhaseDone}, nil
			}
			fake.Advance(batches[calls].elapsed)
			return store.MeaningFillProgress{Phase: store.MeaningCodesPhaseFill, Coded: 1, WALBytes: batches[calls].wal}, nil
		},
	}
	if want := time.Duration(float64(10<<20)/float64(pacing.WALBytesPerSecond)*float64(time.Second)) - time.Second; want != batches[1].want {
		t.Fatalf("the log's bound after the second batch is %s; the fixture expects %s", want, batches[1].want)
	}
	batches[0].other = max(time.Duration(float64(1<<20)/float64(pacing.WALBytesPerSecond)*float64(time.Second))-2*time.Second, 0)
	returned := make(chan error, 1)
	go func() { _, err := fill.pass(ctx); returned <- err }()
	for i, batch := range batches {
		armed := fake.AwaitArmed(t, "the fill's sleep after a batch", 1)
		slept := armed[0].Sub(fake.Now())
		if slept != batch.want {
			t.Errorf("after batch %d (%s, %d bytes of log) the fill sleeps %s; want %s", i+1, batch.elapsed, batch.wal, slept, batch.want)
		}
		if i < 2 {
			if slept == batch.other {
				t.Errorf("control: after batch %d the fill sleeps what the other bound alone asks for, %s", i+1, batch.other)
			} else {
				t.Logf("control: after batch %d the other bound alone asks for %s; the fill sleeps %s", i+1, batch.other, slept)
			}
		}
		fake.Set(armed[0])
	}
	if err := testwait.Receive(t, "the pass to end once the set reads done", returned); err != nil {
		t.Fatal(err)
	}
}

// T37 at the loop. A set an operator paused - here as a deployment's first fill starts, paused
// until a backup is recorded - writes nothing however many times the loop tries it: each try takes
// the lease, reads the row, stops at the set and leaves its cursor where it stands, and the loop
// says once, not at every try, that the set is paused. Unpaused with a backup recorded, the next
// try codes every window and the loop returns for good.
//
// Negative control: the same loop, at its next try after the unpause, writes every code, so the
// counts read here can see a write.
func TestThePausedFillWritesNothing(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to count the lines the loop says.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	database := storetest.Open(t)
	seedUncodedMeaningWindows(t, database, "PAUS", 30, 20, true)
	fake := clocktest.New(time.Date(2026, time.December, 10, 4, 0, 0, 0, time.UTC))
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runMeaningCodesFillOn(fillCtx, fake, sweepLeases(t, database), newMeaningCodesFillLoop(database, fake, unpacedMeaningCodes))
	}()
	for range 5 {
		armed := fake.AwaitArmed(t, "the fill's wait before its next try", 1)
		fake.Set(armed[0])
	}
	afterPaused := fake.AwaitArmed(t, "the fill's wait after the last paused try", 1)
	if written := countMeaningCodeRows(t, database); written != 0 {
		t.Errorf("the fill wrote %d code rows while the set was paused; want none", written)
	}
	var kind, id string
	if err := database.Pool.QueryRow(ctx, `select kind, id from meaning_codes_sets where suffix = ''`).Scan(&kind, &id); err != nil || kind != store.MeaningCodeComment || id != "" {
		t.Errorf("the paused set's cursor stands at (%q, %q) (%v); want where it started", kind, id, err)
	}
	paused := 0
	for _, record := range records.Records() {
		if record.Message == "dispatch: the meaning codes fill of a set is paused; it starts once the set's row is unpaused" {
			paused++
		}
		if record.Level >= slog.LevelError {
			t.Errorf("the paused fill logged an error: %s", record.Message)
		}
	}
	if paused != 1 {
		t.Errorf("the fill said the set is paused %d times over six tries; want once", paused)
	}
	select {
	case <-returned:
		t.Fatal("the fill returned while a set was paused; it must keep trying until the set is unpaused")
	default:
	}

	// The control: the unpause, with the backup recorded, and the next try.
	if _, err := database.Pool.Exec(ctx, `update meaning_codes_sets set backup_ref = 'backup 2026-12-10T04:30Z', paused = false where suffix = ''`); err != nil {
		t.Fatal(err)
	}
	fake.Set(afterPaused[0])
	testwait.Receive(t, "the fill to code every window once unpaused and return", returned)
	if written := countMeaningCodeRows(t, database); written != 2*50 {
		t.Errorf("control: the unpaused fill wrote %d code and half-precision rows; want 100", written)
	} else {
		t.Logf("control: the unpaused fill wrote %d code and half-precision rows", written)
	}
	if differences, err := database.MeaningCodesDifferences(ctx, currentMeaningCodes); err != nil || len(differences) != 0 {
		t.Errorf("after the fill the codes differ from their source: %v (%v)", differences, err)
	}
}

// The meaning codes fill's lease keeps the two processes of a roll from both making it, and the
// process that skipped does not give up: while another process holds meaning-codes-fill, this
// one's tries write nothing; once that holder dies, this one's next try takes the lease, codes
// every window and returns for good.
//
// Negative control: the other process is seen to hold the lease through the tries, so their
// writing nothing is the lease's doing.
func TestTheMeaningCodesFillIsFinishedByTheProcessThatSkippedWhenTheHolderDies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedUncodedMeaningWindows(t, database, "LEAS", 30, 20, false)
	fake := clocktest.New(time.Date(2026, time.December, 10, 4, 0, 0, 0, time.UTC))

	dying := storetest.SecondProcess(t, database)
	dyingCallers, err := dying.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	dyingLeases, err := dyingCallers.For("meaning codes fill test hold")
	if err != nil {
		t.Fatal(err)
	}
	taken, release := make(chan struct{}), make(chan struct{})
	releaseHolder := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHolder)
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(ctx, nil, dyingLeases, meaningCodesFillLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other process's take of the meaning-codes-fill lease", taken)

	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runMeaningCodesFillOn(fillCtx, fake, sweepLeases(t, database), newMeaningCodesFillLoop(database, fake, unpacedMeaningCodes))
	}()
	for range 10 {
		armed := fake.AwaitArmed(t, "the fill's wait before its next try", 1)
		fake.Set(armed[0])
	}
	afterTheLastSkip := fake.AwaitArmed(t, "the fill's wait after the last try the held lease turned away", 1)
	if written := countMeaningCodeRows(t, database); written != 0 {
		t.Errorf("the fill wrote %d code rows under a lease held elsewhere; want none", written)
	}
	select {
	case <-returned:
		t.Fatal("the fill gave up while another process held the lease")
	default:
	}

	releaseHolder()
	if !testwait.Receive(t, "the dying holder's pass to return", held) {
		t.Fatal("control: the other process never held the lease, so the tries above were free to write and this test proves nothing")
	}
	t.Log("control: the other process held the lease through the eleven tries that wrote nothing")
	testwait.Returns(t, "every connection of the dying holder's pool to come back", dying.Pool.Close)
	fake.Set(afterTheLastSkip[0])
	testwait.Receive(t, "the process that skipped to take the lease, code every window and return", returned)
	if differences, err := database.MeaningCodesDifferences(ctx, currentMeaningCodes); err != nil || len(differences) != 0 {
		t.Errorf("after the fill the codes differ from their source: %v (%v)", differences, err)
	}
	if written := countMeaningCodeRows(t, database); written != 100 {
		t.Errorf("the fill wrote %d code and half-precision rows; want 100", written)
	}
}
