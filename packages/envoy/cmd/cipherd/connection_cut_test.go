package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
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
	schema, err := migratedSchema(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	r := &looksRig{registry: metrics.New(), states: map[string]closer.State{}}
	r.cutLooks = &cutLooks{
		rights: oauthstore.New(st.Pool), ends: ends.Store{Pool: st.Pool, Schema: schema}, lists: sessionlist.Store{Pool: st.Pool, Schema: schema, Looks: true},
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
		`looks_late_total{part="hub"}`:         "0", "unlabelled_total": "0",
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
	if last, _, err := r.ends.LastLook(t.Context(), hubPart); err != nil || last.IsZero() {
		t.Errorf("the last look is told as %s (%v), want its time", last, err)
	}
}

func (r *looksRig) lose(t *testing.T, tokens ...string) {
	t.Helper()
	r.exec(t, `insert into access_losses (id, recorded_at, tokens) values (gen_random_uuid(), now(), $1)`, tokens)
	for _, token := range tokens {
		r.states["label-of-token-"+token] = closer.Finished
	}
}

func (r *looksRig) revoke(t *testing.T, kind, record, cause string) {
	t.Helper()
	r.exec(t, `insert into ended_rights (kind, record, cause) values ($1, $2, $3)`, kind, record, cause)
	r.states["label-of-"+kind+"-"+record] = closer.Finished
}

func (r *looksRig) unwritten(t *testing.T) (records []string) {
	t.Helper()
	losses, err := r.rights.UnwrittenEnds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, loss := range losses {
		records = append(records, loss.Tokens...)
	}
	for _, right := range storetest.EndedRights(t, r.ends.Pool) {
		records = append(records, strings.Fields(right)[1])
	}
	slices.Sort(records)
	return records
}

func TestALookWritesTheRowsOfAnEndedToken(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	names := []string{"five", "four", "one", "six", "three", "two"}
	r.lose(t, "one", "two")
	r.lose(t, "three")
	r.revoke(t, "token", "four", "token_revoked")
	r.revoke(t, "credential", "five", "credential_revoked")
	r.revoke(t, "binding", "six", "binding_ended")
	ended := []string{
		"label-of-binding-six binding_ended", "label-of-credential-five credential_revoked", "label-of-token-four token_revoked",
		"label-of-token-one access_lost", "label-of-token-three access_lost", "label-of-token-two access_lost",
	}
	r.exec(t, `create function refuse() returns trigger language plpgsql as 'begin raise exception ''no write now''; end'`)
	for _, step := range []struct {
		when, change string
		asked        []string
		left         []string
	}{
		{"while no row can be written", `create trigger refuse before insert on nats_cuts for each row execute function refuse()`, nil, names},
		{"while the names cannot be forgotten", `drop trigger refuse on nats_cuts;
			create trigger refuse before update on access_losses for each row execute function refuse();
			create trigger refuse before delete on ended_rights for each row execute function refuse()`, ended, names},
		{"once both can be done", `drop trigger refuse on access_losses; drop trigger refuse on ended_rights`, ended, nil},
		{"after that", `select`, nil, nil},
	} {
		r.exec(t, step.change)
		r.asked = nil
		r.looks(t, 1)
		var asked []string
		for _, row := range slices.Concat(r.asked...) {
			asked = append(asked, row.Label+" "+row.Cause)
		}
		slices.Sort(asked)
		if !slices.Equal(asked, step.asked) {
			t.Errorf("%s the hub was asked about %q, want %q", step.when, asked, step.asked)
		}
		if left := r.unwritten(t); !slices.Equal(left, step.left) {
			t.Errorf("%s the names %q are left for the next look, want %q", step.when, left, step.left)
		}
	}
}

func TestABacklogOfRevokedRightsHoldsUpNoEnd(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	const backlog = 5 * rightsAtOnce / 2
	r.exec(t, `insert into ended_rights (kind, record, cause) select 'token', 'waits-' || place, 'token_revoked' from generate_series(1, $1) as place`, backlog)
	r.writeKind(t, "pod", "ended", 0, closer.Finished)
	r.exec(t, `update nats_cuts set found_at = null`)
	r.revoke(t, "token", "newest", "token_revoked")
	r.looks(t, 1)
	asked := map[string]bool{}
	for _, row := range slices.Concat(r.asked...) {
		asked[row.Label] = true
	}
	for _, end := range []string{"label-of-pod-ended", "label-of-token-newest"} {
		if !asked[end] {
			t.Errorf("behind %d revoked rights the first look asked about %d ends and not about %s", backlog, len(asked), end)
		}
	}
	r.looks(t, 2)
	var rows, rights int
	if err := r.ends.Pool.QueryRow(t.Context(), `select count(*), count(distinct record) from nats_cuts where kind = 'token' and found_at is not null`).Scan(&rows, &rights); err != nil {
		t.Fatal(err)
	}
	if left := storetest.EndedRights(t, r.ends.Pool); rows != backlog+1 || rights != rows || len(left) != 0 {
		t.Errorf("three looks wrote %d rows of %d rights and left %d, want one row for each of %d", rows, rights, len(left), backlog+1)
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestALookGoesOnWithoutTheNames(t *testing.T) {
	for _, table := range []string{"access_losses", "ended_rights"} {
		t.Run(table, func(t *testing.T) {
			r := newLooksRig(t)
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			r.lose(t, "one")
			hanging, err := r.ends.Pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hanging.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := hanging.Exec(t.Context(), `lock table `+table+` in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			look := func() {
				t.Helper()
				ctx, cancel := r.clock.WithTimeout(t.Context(), lookLate)
				defer cancel()
				if err := r.look(ctx); err != nil {
					t.Fatalf("a look without the names of the ended tokens: %v", err)
				}
			}
			r.write(t, "gone", 0, closer.Finished)
			look()
			look()
			if len(r.asked) != 1 || len(r.asked[0]) != 1 || r.asked[0][0].Label != "label-of-path-gone" {
				t.Errorf("two looks asked the hub about %v, want one time about the row that stood", r.asked)
			}
			if last, _, err := r.ends.LastLook(t.Context(), hubPart); err != nil || !last.IsZero() {
				t.Errorf("the last whole look is told as %s (%v), want none", last, err)
			}
			if err := hanging.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			look()
			look()
			if last, _, err := r.ends.LastLook(t.Context(), hubPart); err != nil || last.IsZero() || len(r.asked) != 2 {
				t.Errorf("once the names can be read the last look is told as %s (%v) and the hub was asked %d times, want its time and one more question", last, err, len(r.asked))
			}
			if failed, again := strings.Count(logged.String(), "could not be read or written down"), strings.Count(logged.String(), "are cut again"); failed != 1 || again != 1 {
				t.Errorf("the log says %d times that the names cannot be read and %d times that they can again, want one time each:\n%s", failed, again, logged.String())
			}
		})
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestALookSaysHowManyEndsNoneHasFound(t *testing.T) {
	r := newLooksRig(t)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	r.exec(t, `insert into nats_cuts (kind, record, cause) select 'path', place::text, 'a test' from generate_series(1, 45000) as place`)
	r.looks(t, 3)
	var left []any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if message, _ := line["msg"].(string); strings.HasPrefix(message, "broker: more ends wait than one look can find") {
			left = append(left, line["ends"])
		}
	}
	if want := []any{25_000.0, 5_000.0}; !slices.Equal(left, want) {
		t.Errorf("three looks at 45000 ends say that %v are not found yet, want %v", left, want)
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
		rows, _, err := r.ends.Open(t.Context())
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
	open, _, err := r.ends.Open(t.Context())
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
	ctx, cancel := r.clock.WithTimeout(t.Context(), lookLate)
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
	open, _, err := r.ends.Open(t.Context())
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
	ago := func(span time.Duration) {
		r.exec(t, `update nats_cut_looks set done_at = clock_timestamp() - $1::interval`, span)
	}
	last := func() time.Time {
		at, _, err := r.ends.LastLook(t.Context(), hubPart)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	r.looks(t, 1)
	r.requireSeries(t, "after the very first look", cutSeries(nil))
	ago(3 * time.Second)
	r.looks(t, 1)
	r.requireSeries(t, "3 seconds after the last look", cutSeries(nil))
	ago(5 * time.Second)
	r.looks(t, 1)
	late := cutSeries(map[string]string{`looks_late_total{part="hub"}`: "1"})
	r.requireSeries(t, "5 seconds after the last look", late)
	r.looks(t, 1)
	r.requireSeries(t, "right after it", late)

	done := last()
	r.failed = errors.New("the look was given up")
	r.write(t, "stays", time.Second, closer.ConnectionStays)
	if err := r.look(t.Context()); !errors.Is(err, r.failed) {
		t.Fatalf("a look that is given up ends with %v, want %v", err, r.failed)
	}
	if at := last(); !at.Equal(done) {
		t.Errorf("a look that was given up counts as done at %s, and the last whole one was at %s", at, done)
	}
	r.failed = nil
	r.exec(t, `alter table nats_cuts rename to away_nats_cuts`)
	if err := r.look(t.Context()); err == nil {
		t.Error("a look that cannot read its rows ends without an error")
	}
	if at := last(); !at.Equal(done) {
		t.Errorf("a look without its rows counts as done at %s, and the last whole one was at %s", at, done)
	}
	r.exec(t, `alter table away_nats_cuts rename to nats_cuts`)
	r.looks(t, 2)
	if gauge := string(r.registry.Text("broker_nats_cut_last_look_timestamp_seconds")); !strings.Contains(gauge, `{part="hub"} 1`) {
		t.Errorf("the gauge of the last look is %q, want its time", gauge)
	}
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
		newSessionPaths(r.ends.Pool, r.ends.Schema, config.NATSSessionPaths{}, false, nil).sweep(ctx, time.Hour)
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

func TestTheOperatorEndsAnAWSRoleOnlyWhereTheHubTakesOne(t *testing.T) {
	const role = "arn:aws:iam::111122223333:role/envoy/example-fanout"
	settings, err := identityboot.Load(func(name string) string {
		return map[string]string{
			"BROKER_AWS_OIDC_ISSUER":   "https://0a1b2c3d-1111-4222-8333-444455556666.tokens.sts.global.api.aws",
			"BROKER_NATS_AWS_AUDIENCE": "envoy-nats",
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	login := &loginDatabase{Database: &logindb.Database{}}
	account, pods, err := endRoutes(config.NATSCallout{}, settings, login).Account(role)
	if want := (identity.Account{Kind: "aws", Address: role}); err != nil || account != want || pods {
		t.Errorf("Account(%s) = %v, %v, %v; want %v, whose tokens can end", role, account, pods, err, want)
	}
	if account, _, err := endRoutes(config.NATSCallout{}, identityboot.Settings{}, login).Account(role); err == nil {
		t.Errorf("Account(%s) = %v at a broker that takes no role, want a refusal", role, account)
	}
}
