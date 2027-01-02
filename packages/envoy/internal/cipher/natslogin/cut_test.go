package natslogin

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type looksRig struct {
	*cutLooks
	registry *metrics.Registry
	asked    [][]closer.Row
	inquired [][]closer.Inquiry
	states   map[string]closer.State
	report   closer.Report
	failed   error
}

func newLooksRig(t *testing.T) *looksRig {
	t.Helper()
	st := storetest.Open(t)
	schema, err := MigratedSchema(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	r := &looksRig{registry: metrics.New(), states: map[string]closer.State{}}
	r.cutLooks = &cutLooks{
		ends: ends.Store{Pool: st.Pool, Schema: schema}, lists: sessionlist.Store{Pool: st.Pool, Schema: schema, Looks: true},
		clock: clock.Real(), metrics: newCutMetrics(r.registry), overdue: map[int64]bool{},
		label: func(kind, id string) string { return "label-of-" + kind + "-" + id },
		sets: []cutSet{{servers: []string{"n1", "n2"}, ask: func(_ context.Context, rows []closer.Row, inquiries ...closer.Inquiry) (closer.Report, error) {
			r.asked, r.inquired = append(r.asked, rows), append(r.inquired, inquiries)
			return reportWith(r.report, rows, r.states), r.failed
		}}},
	}
	return r
}

func reportWith(report closer.Report, rows []closer.Row, states map[string]closer.State) closer.Report {
	for _, row := range rows {
		report.States = append(report.States, states[row.Label])
	}
	return report
}

type secondSet struct {
	states map[string]closer.State
	report closer.Report
}

func (r *looksRig) addSecondSet() *secondSet {
	second := &secondSet{states: map[string]closer.State{}}
	r.sets = append(r.sets, cutSet{servers: []string{"m1", "m2"}, ask: func(_ context.Context, rows []closer.Row, _ ...closer.Inquiry) (closer.Report, error) {
		return reportWith(second.report, rows, second.states), nil
	}})
	return second
}

func (r *looksRig) write(t *testing.T, record string, found time.Duration, state closer.State) int64 {
	t.Helper()
	return r.writeKind(t, "path", record, found, state)
}

func (r *looksRig) writeKind(t *testing.T, kind, record string, found time.Duration, state closer.State) int64 {
	t.Helper()
	var number int64
	if err := logindb.InTx(t.Context(), r.ends.Pool, pgx.TxOptions{}, func(tx pgx.Tx) (bool, error) {
		var err error
		number, err = r.ends.Write(t.Context(), tx, kind, record, "a test")
		return true, err
	}); err != nil {
		t.Fatal(err)
	}
	r.states["label-of-"+kind+"-"+record] = state
	r.exec(t, `update nats_cuts set found_at = clock_timestamp() - $2::interval where number = $1`, number, found)
	return number
}

func (r *looksRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.ends.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (r *looksRig) looks(t *testing.T, times int) {
	t.Helper()
	for range times {
		if err := r.look(t.Context()); err != nil {
			t.Fatalf("look: %v", err)
		}
	}
}

func (r *looksRig) requireSeries(t *testing.T, when string, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for line := range strings.Lines(string(r.registry.Text("broker_nats_cut_overdue_total", "broker_nats_cut_looks_late_total", "broker_nats_cut_unlabelled_total"))) {
		if series, value, sample := strings.Cut(strings.TrimSpace(line), " "); sample && !strings.HasPrefix(line, "#") {
			got[strings.TrimPrefix(series, "broker_nats_cut_")] = value
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s the counters are %v, want %v", when, got, want)
	}
}

func cutSeries(more map[string]string) map[string]string {
	series := map[string]string{
		`overdue_total{reason="server_silent"}`: "0", `overdue_total{reason="server_unnamed"}`: "0", `overdue_total{reason="connection_stays"}`: "0",
		`overdue_total{reason="kind_unknown"}`: "0",
		`looks_late_total{part="hub"}`:         "0", `looks_late_total{part="copy"}`: "0", "unlabelled_total": "0",
	}
	maps.Copy(series, more)
	return series
}

func TestALookAsksAboutTheOpenRowsAndFinishesThoseThatHoldNoConnection(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	r.requireSeries(t, "before the first look", cutSeries(nil))
	r.looks(t, 1)
	if len(r.asked) != 0 {
		t.Fatalf("a look without an open row asked the hub about %v", r.asked)
	}
	gone, stays, waits := r.write(t, "gone", 6*time.Second, closer.Finished), r.write(t, "stays", 6*time.Second, closer.ConnectionStays), r.write(t, "waits", 0, closer.Waiting)
	r.looks(t, 2)
	if len(r.asked) != 2 || len(r.asked[0]) != 3 {
		t.Fatalf("two looks asked about %v, want the three open rows first", r.asked)
	}
	first := r.asked[0][0]
	if want := (closer.Row{Number: gone, Label: "label-of-path-gone", Cause: "a test", Age: first.Age}); !reflect.DeepEqual(first, want) || first.Age < 6*time.Second || first.Age > time.Minute {
		t.Errorf("the first row is asked about as %+v, want %+v with an age from 6 seconds on", first, want)
	}
	var again []int64
	for _, row := range r.asked[1] {
		again = append(again, row.Number)
	}
	if !slices.Equal(again, []int64{stays, waits}) {
		t.Errorf("the second look asked about the rows %v, want %v", again, []int64{stays, waits})
	}
	r.requireSeries(t, "within 8 seconds of the find", cutSeries(nil))
}

var (
	heldList  = sessionlist.List{Access: "projects", Projects: []string{"ACME"}, Identity: "person:ada"}
	askedList = sessionlist.List{Access: "projects", Projects: []string{"OTHER"}, Identity: "person:ada"}
)

func (r *looksRig) sign(t *testing.T, list sessionlist.List, in bool) {
	t.Helper()
	id, differs, err := r.lists.Hold(t.Context(), "ses_one", list, 10*time.Minute)
	if err != nil || (id != "") != in {
		t.Fatalf("the list %v is answered %q, %q and %v, want it in %t", list.Projects, id, differs, err, in)
	}
}

func (r *looksRig) inquiry(t *testing.T) (look string, first, second []string) {
	t.Helper()
	asked := r.inquired[len(r.inquired)-1]
	for i, each := range asked {
		if each.Look != asked[0].Look || each.Session != "ses_one" || each.Question != i+1 {
			t.Fatalf("a look for one session asked %+v, want its first question and then its second one", asked)
		}
	}
	switch len(asked) {
	case 1:
		return asked[0].Look, asked[0].Servers, nil
	case 2:
		if len(asked[1].Servers) == 0 {
			t.Fatalf("a look asked its second question of no server: %+v", asked)
		}
		return asked[0].Look, asked[0].Servers, asked[1].Servers
	}
	t.Fatalf("a look for one session asked %d questions, want one or two", len(asked))
	return "", nil, nil
}

func replies(look string, question sessionlist.Question, present bool, servers ...string) closer.Report {
	var report closer.Report
	for _, server := range servers {
		report.Replies = append(report.Replies, closer.Reply{Look: look, Question: int(question), Server: server, Present: present})
	}
	return report
}

func TestASessionThatAsksForAnotherListIsLookedForTwoTimes(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	r.sign(t, heldList, true)
	r.sign(t, askedList, false)
	r.looks(t, 1)
	look, first, second := r.inquiry(t)
	if !slices.Equal(first, r.servers()) || second != nil {
		t.Fatalf("the first look asked %q and %q, want the first question of each server alone", first, second)
	}
	r.report = replies(look, sessionlist.First, false, r.servers()...)
	r.looks(t, 1)
	r.exec(t, `update session_list_looks set found_at = found_at - interval '5 seconds'`)
	r.report = closer.Report{Unnamed: []string{"n3"}}
	r.report.Replies = replies(look, sessionlist.Second, false, r.servers()...).Replies
	r.looks(t, 1)
	if again, first, second := r.inquiry(t); again != look || first != nil || !slices.Equal(second, r.servers()) {
		t.Fatalf("five seconds later the look %s asked %q and %q of %s, want the second question of each server alone", look, first, second, again)
	}
	r.sign(t, askedList, false)
	r.report = closer.Report{Unheld: r.servers()}
	r.looks(t, 1)
	r.sign(t, askedList, false)
	r.report = closer.Report{}
	r.looks(t, 1)
	asked := len(r.asked)
	r.looks(t, 1)
	if len(r.asked) != asked {
		t.Error("the hub was asked for a look that is finished")
	}
	r.sign(t, askedList, true)
	r.requireSeries(t, "after a look for another list", cutSeries(nil))
	var ended int
	if err := r.ends.Pool.QueryRow(t.Context(), `select count(*) from nats_cuts`).Scan(&ended); err != nil || ended != 0 {
		t.Errorf("a look for another list wrote %d ends (%v), want none", ended, err)
	}
}

func TestALookForAnotherListNeedsEachServerOfBothSets(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	second := r.addSecondSet()
	r.sign(t, heldList, true)
	r.sign(t, askedList, false)
	r.looks(t, 1)
	look, first, _ := r.inquiry(t)
	if want := []string{"n1", "n2", "m1", "m2"}; !slices.Equal(first, want) {
		t.Fatalf("the first look asked %q, want %q", first, want)
	}
	r.report, second.report = replies(look, sessionlist.First, false, "n1", "n2"), replies(look, sessionlist.First, false, "m1", "m2")
	r.looks(t, 1)
	r.exec(t, `update session_list_looks set found_at = found_at - interval '5 seconds'`)
	r.report, second.report = replies(look, sessionlist.Second, false, "n1", "n2"), replies(look, sessionlist.Second, false, "m1")
	r.looks(t, 1)
	r.sign(t, askedList, false)
	r.report, second.report = closer.Report{}, replies(look, sessionlist.Second, false, "m2")
	second.report.Unheld = []string{"m1", "m2"}
	r.looks(t, 1)
	r.sign(t, askedList, false)
	second.report = closer.Report{Unheld: []string{"m1"}}
	r.looks(t, 1)
	r.sign(t, askedList, true)
}

func TestAShownConnectionEndsTheLookForAnotherList(t *testing.T) {
	t.Parallel()
	for _, question := range []sessionlist.Question{sessionlist.First, sessionlist.Second} {
		r := newLooksRig(t)
		r.sign(t, heldList, true)
		r.sign(t, askedList, false)
		r.looks(t, 1)
		look, _, _ := r.inquiry(t)
		for _, each := range []sessionlist.Question{sessionlist.First, sessionlist.Second} {
			absent := replies(look, each, false, r.servers()...)
			if each == question {
				absent.Replies = append(absent.Replies, closer.Reply{Look: look, Question: int(each), Server: "n1", Present: true})
			}
			r.report = absent
			r.exec(t, `update session_list_looks set found_at = found_at - interval '5 seconds'`)
			r.looks(t, 1)
		}
		r.sign(t, askedList, false)
		r.report = closer.Report{}
		r.looks(t, 1)
		if next, first, _ := r.inquiry(t); next == look || !slices.Equal(first, r.servers()) {
			t.Errorf("after a connection showed at question %d the next try asked %q for the look %s, want a new look from its start", question, first, next)
		}
	}
}

func TestACutGoesOnWhileTheLooksForAnotherListFail(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	r.exec(t, `alter table session_list_looks rename to away`)
	r.write(t, "gone", 6*time.Second, closer.Finished)
	r.looks(t, 2)
	if len(r.asked) != 1 {
		t.Errorf("two looks asked the hub %d times about a row that the first one finished, want one time", len(r.asked))
	}
	if r.lastDone(t, "hub").IsZero() {
		t.Error("two looks that cut are not told as done")
	}
}

func (r *looksRig) lastDone(t *testing.T, part string) time.Time {
	t.Helper()
	at, _, err := r.ends.LastLook(t.Context(), part)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func (r *looksRig) copied(t *testing.T, ago time.Duration) {
	t.Helper()
	r.exec(t, `insert into nats_cut_looks (part, done_at) values ('copy', clock_timestamp() - $1::interval) on conflict (part) do update set done_at = excluded.done_at`, ago)
}

func (r *looksRig) requireGauge(t *testing.T, when, part, begins string) {
	t.Helper()
	if gauge := string(r.registry.Text("broker_nats_cut_last_look_timestamp_seconds")); !strings.Contains(gauge, `{part="`+part+`"} `+begins) {
		t.Errorf("%s the gauge of the last look is %q, want a sample of %s that begins with %s", when, gauge, part, begins)
	}
}

// TestACopyingThatStandsStillIsSeen looks alone, as a second program does beside a broker that copies no more.
func TestACopyingThatStandsStillIsSeen(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	r.write(t, "before", 0, closer.Finished)
	r.looks(t, 2)
	r.requireSeries(t, "before any copying", cutSeries(nil))
	r.requireGauge(t, "before any copying", "copy", "0\n")
	r.requireGauge(t, "before any copying", "hub", "1")

	r.copied(t, 5*time.Second)
	stopped := r.lastDone(t, "copy")
	r.write(t, "after", 0, closer.Finished)
	r.looks(t, 2)
	r.requireSeries(t, "after two looks, 5 seconds after the last copying", cutSeries(map[string]string{`looks_late_total{part="copy"}`: "2"}))
	r.requireGauge(t, "5 seconds after the last copying", "copy", strconv.FormatInt(stopped.Unix(), 10)+"\n")
	if at := r.lastDone(t, "copy"); !at.Equal(stopped) {
		t.Errorf("after two looks the last copying is told as %s, want %s, when it was", at, stopped)
	}
	if len(r.asked) != 2 {
		t.Errorf("four looks without a copying asked the hub %d times about two rows that it finished at once, want one time each", len(r.asked))
	}
}

func TestARowThatIsStillOpenEightSecondsAfterItsFindCountsOnceByItsReason(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	for record, state := range map[string]closer.State{
		"silent": closer.ServerSilent, "silent-too": closer.ServerSilent, "unnamed": closer.ServerUnnamed, "stays": closer.ConnectionStays, "gone": closer.Finished,
	} {
		r.write(t, record, 9*time.Second, state)
	}
	r.write(t, "young", 7*time.Second, closer.ServerSilent)
	want := cutSeries(map[string]string{`overdue_total{reason="server_silent"}`: "2", `overdue_total{reason="server_unnamed"}`: "1", `overdue_total{reason="connection_stays"}`: "1"})
	r.looks(t, 1)
	r.requireSeries(t, "after the first look", want)
	r.looks(t, 1)
	r.requireSeries(t, "after a second look at the same rows", want)
	r.write(t, "later", 9*time.Second, closer.ServerSilent)
	r.looks(t, 1)
	want[`overdue_total{reason="server_silent"}`] = "3"
	r.requireSeries(t, "after another row", want)
}

// TestAnAnsweredEndIsAskedAboutAgainAndNeverCountsAsOverdue goes back from two sets of servers to one.
func TestAnAnsweredEndIsAskedAboutAgainAndNeverCountsAsOverdue(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	requireOpen := func(when string, want map[int64]bool) {
		t.Helper()
		rows, err := r.ends.Open(t.Context())
		got := map[int64]bool{}
		for _, row := range rows {
			got[row.Number] = row.Answered
		}
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("%s the open ends, each with whether it is answered, are %v (%v), want %v", when, got, err, want)
		}
	}
	r.ends.OtherServers = true
	answered := r.write(t, "answered", 9*time.Second, closer.Finished)
	r.looks(t, 1)
	r.ends.OtherServers = false
	r.states["label-of-path-answered"] = closer.ServerSilent
	r.looks(t, 2)
	r.requireSeries(t, "after two looks at an answered end that a server is silent about", cutSeries(nil))
	requireOpen("after two looks", map[int64]bool{answered: true})
	unanswered := r.write(t, "unanswered", 9*time.Second, closer.ServerSilent)
	r.looks(t, 1)
	want := cutSeries(map[string]string{`overdue_total{reason="server_silent"}`: "1"})
	r.requireSeries(t, "after a look at an end that nobody has answered too", want)
	requireOpen("with one that nobody has answered", map[int64]bool{answered: true, unanswered: false})
	r.states["label-of-path-answered"] = closer.Finished
	r.looks(t, 1)
	requireOpen("once each server has answered for the first one", map[int64]bool{unanswered: false})
	r.requireSeries(t, "once one is finished", want)
}

func TestAnEndIsFinishedOnlyWhereBothSetsSaySo(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	second := r.addSecondSet()
	states := []closer.State{closer.ServerSilent, closer.ServerUnnamed, closer.ConnectionStays, closer.Waiting, closer.Finished}
	stay := map[int64]string{}
	for _, todays := range states {
		for _, other := range states {
			record := string(todays) + "-and-" + string(other)
			number := r.write(t, record, 9*time.Second, todays)
			second.states["label-of-path-"+record] = other
			if todays != closer.Finished || other != closer.Finished {
				stay[number] = record
			}
		}
	}
	want := cutSeries(map[string]string{`overdue_total{reason="server_silent"}`: "9", `overdue_total{reason="server_unnamed"}`: "7", `overdue_total{reason="connection_stays"}`: "5"})
	for _, when := range []string{"after the first look at both sets", "after a second look at both sets"} {
		r.looks(t, 1)
		r.requireSeries(t, when, want)
	}
	open, err := r.ends.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	left := map[int64]string{}
	for _, row := range open {
		left[row.Number] = row.Record
	}
	if !maps.Equal(left, stay) {
		t.Errorf("the open ends are %v, want each but the one that both sets finished: %v", left, stay)
	}
}

func TestTheSetsAreAskedAtTheSameTime(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	r.write(t, "gone", 6*time.Second, closer.Finished)
	todays, others := make(chan struct{}), make(chan struct{})
	once := func(own, other chan struct{}) func(context.Context, []closer.Row, ...closer.Inquiry) (closer.Report, error) {
		return func(ctx context.Context, rows []closer.Row, _ ...closer.Inquiry) (closer.Report, error) {
			close(own)
			select {
			case <-other:
				return reportWith(closer.Report{}, rows, r.states), nil
			case <-ctx.Done():
				return closer.Report{}, ctx.Err()
			}
		}
	}
	r.sets = []cutSet{{servers: []string{"n1"}, ask: once(todays, others)}, {servers: []string{"m1"}, ask: once(others, todays)}}
	ctx, cancel := r.clock.WithTimeout(t.Context(), LookLate)
	defer cancel()
	if err := r.look(ctx); err != nil {
		t.Errorf("a look whose sets each answer once the other is asked ends with %v, want none", err)
	}
}

func TestAnEndOfAKindThatNoConnectionCarriesStaysOpen(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	unknown := r.writeKind(t, "of-a-newer-release", "one", 9*time.Second, closer.Finished)
	want := cutSeries(map[string]string{`overdue_total{reason="kind_unknown"}`: "1"})
	r.looks(t, 2)
	if len(r.asked) != 0 {
		t.Errorf("the hub was asked about %v, which it cannot know", r.asked)
	}
	r.requireSeries(t, "after two looks at an end of an unknown kind", want)
	known := r.write(t, "gone", 9*time.Second, closer.Finished)
	r.looks(t, 1)
	if len(r.asked) != 1 || len(r.asked[0]) != 1 || r.asked[0][0].Number != known {
		t.Errorf("the hub was asked about %v, want the row %d alone", r.asked, known)
	}
	open, err := r.ends.Open(t.Context())
	if err != nil || len(open) != 1 || open[0].Number != unknown {
		t.Errorf("the open ends are %+v (%v), want the row %d alone", open, err, unknown)
	}
	r.requireSeries(t, "after a look at both", want)
}

func TestLoginExpiryCannotFinishACutWithASilentServer(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	open := func() (rows int) {
		t.Helper()
		if err := r.ends.Pool.QueryRow(t.Context(), `select count(*) from nats_cuts where finished_at is null`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	r.write(t, "silent", natsgrant.CalloutUserLife+time.Minute, closer.ServerSilent)
	overdue := cutSeries(map[string]string{`overdue_total{reason="server_silent"}`: "1"})
	for look := range 3 {
		r.looks(t, 1)
		if rows := open(); rows != 1 {
			t.Fatalf("%d rows are open after look %d, past the end of every login and with a server that never answered, want the one", rows, look+1)
		}
		r.requireSeries(t, "past the end of every login", overdue)
	}
	r.states["label-of-path-silent"] = closer.Finished
	r.looks(t, 1)
	if rows := open(); rows != 0 {
		t.Errorf("%d rows are open once every server has answered, want none", rows)
	}
	r.requireSeries(t, "once every server has answered", overdue)
}

func TestALookThatComesLateIsCountedAndOnlyAWholeLookIsDone(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	r.looks(t, 1)
	want := cutSeries(nil)
	r.requireSeries(t, "after the very first look", want)
	r.copied(t, 0)
	for _, part := range []string{"hub", "copy"} {
		for _, step := range []struct {
			ago  time.Duration
			late string
		}{{3 * time.Second, "0"}, {5 * time.Second, "1"}, {0, "1"}} {
			r.exec(t, `update nats_cut_looks set done_at = clock_timestamp() - case when part = $1 then $2::interval else interval '0' end`, part, step.ago)
			r.looks(t, 1)
			want[`looks_late_total{part="`+part+`"}`] = step.late
			r.requireSeries(t, step.ago.String()+" after the last "+part, want)
		}
	}

	done := r.lastDone(t, "hub")
	r.failed = errors.New("the look was given up")
	r.write(t, "stays", time.Second, closer.ConnectionStays)
	if err := r.look(t.Context()); !errors.Is(err, r.failed) {
		t.Fatalf("a look that is given up ends with %v, want %v", err, r.failed)
	}
	if at := r.lastDone(t, "hub"); !at.Equal(done) {
		t.Errorf("a look that was given up counts as done at %s, and the last whole one was at %s", at, done)
	}
	r.failed = nil
	r.exec(t, `alter table nats_cuts rename to away_nats_cuts`)
	if err := r.look(t.Context()); err == nil {
		t.Error("a look that cannot read its rows ends without an error")
	}
	if at := r.lastDone(t, "hub"); !at.Equal(done) {
		t.Errorf("a look without its rows counts as done at %s, and the last whole one was at %s", at, done)
	}
	r.exec(t, `alter table away_nats_cuts rename to nats_cuts`)
	r.looks(t, 2)
	r.requireGauge(t, "after another look", "hub", "1")
}

func TestTheBrokersSweepDeletesThePathsThatWereCutADayAgo(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	finished := func(record, ago string) int64 {
		number := r.write(t, record, 0, closer.Finished)
		r.exec(t, `update nats_cuts set finished_at = clock_timestamp() - $2::interval where number = $1`, number, ago)
		return number
	}
	finished("old", "25 hours")
	kept := finished("new", "23 hours")
	ctx, stop := context.WithCancel(t.Context())
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		NewPaths(r.ends.Pool, r.ends.Schema, config.NATSSessionPaths{}, false, nil).Sweep(ctx, time.Hour)
	}()
	testwait.Until(t, "the sweep to leave the newer row alone", func() ([]int64, bool) {
		var left []int64
		if err := r.ends.Pool.QueryRow(t.Context(), `select array_agg(number order by number) from nats_cuts`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left, slices.Equal(left, []int64{kept})
	})
	stop()
	testwait.Receive(t, "the sweep to end", swept)
}

func TestEachConnectionWithoutALabelIsCounted(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	r.tell(closer.Cut{Server: "n1", Connection: 1, User: "session/one", Rows: []closer.Row{{Number: 1, Cause: "a test"}}})
	r.requireSeries(t, "after a connection with its labels", cutSeries(nil))
	r.tell(closer.Cut{Server: "n1", Connection: 2, User: "session/two", Unlabelled: true})
	r.tell(closer.Cut{Server: "n1", Connection: 3, User: "session/three", Unlabelled: true, Err: errors.New("no such client")})
	r.requireSeries(t, "after two without", cutSeries(map[string]string{"unlabelled_total": "2"}))
}
