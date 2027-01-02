package projectaccess_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keptAda   = "ada@example.com"
	keptBob   = "bob@example.com"
	keptCarol = "carol@example.com"
	keptDave  = "dave@example.com"
)

const keepFailedLine = "broker: Dispatch's answer for a person could not be kept"

func keptKinds() map[string]string {
	return map[string]string{keptAda: projectaccess.MemberFull, keptBob: projectaccess.MemberRestricted, keptCarol: projectaccess.MemberFull}
}

type keptRig struct {
	client   *projectaccess.Client
	clock    *fakeClock
	logs     *logtest.Recorder
	registry *metrics.Registry
}

func newKeptRig(url string, account projectaccesstest.StaticAccount, keeper projectaccess.Keeper) *keptRig {
	r := &keptRig{
		client:   projectaccess.New(url, account, nil),
		clock:    &fakeClock{now: time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)},
		logs:     &logtest.Recorder{},
		registry: metrics.New(),
	}
	r.client.UseClock(r.clock.read)
	r.client.Keep(keeper, slog.New(r.logs), r.registry)
	return r
}

func keepingClientOf(server *projectaccesstest.Server, keeper projectaccess.Keeper) *keptRig {
	return newKeptRig(server.URL, server.Account, keeper)
}

func (r *keptRig) unchecked(t *testing.T, kept string) int {
	t.Helper()
	return r.sample(t, "broker_member_kind_unchecked_total", kept)
}

func (r *keptRig) sample(t *testing.T, metric, kept string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := metric + `{kept="` + kept + `"} `
	for sample := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(sample), series); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("the sample %q holds no count", sample)
			}
			return n
		}
	}
	return 0
}

func (r *keptRig) warned(message, person string) []map[string]string {
	var found []map[string]string
	for _, record := range r.logs.Records() {
		attrs := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if record.Level == slog.LevelWarn && strings.HasPrefix(record.Message, message) && attrs["person"] == person {
			found = append(found, attrs)
		}
	}
	return found
}

func (r *keptRig) kindOf(t *testing.T, person, kind, when string) {
	t.Helper()
	if got, err := r.client.MemberKind(t.Context(), person); err != nil || got != kind {
		t.Fatalf("MemberKind(%s) %s = %q, %v; want %s", person, when, got, err, kind)
	}
	r.awaitKept(t)
}

func (r *keptRig) refused(t *testing.T, person, when string) {
	t.Helper()
	if kind, err := r.client.MemberKind(t.Context(), person); err == nil || kind != "" || !projectaccess.Unanswered(err) {
		t.Fatalf("MemberKind(%s) %s = %q, %v; want the failure of a read Dispatch did not answer", person, when, kind, err)
	}
	_, err := projectaccess.Restricted(t.Context(), r.client, person)
	var uncheckable *projectaccess.MemberKindUncheckable
	if !errors.As(err, &uncheckable) || uncheckable.Person != person ||
		err.Error() != "whether Dispatch calls "+person+" a restricted member cannot be read: the broker could not ask Dispatch" {
		t.Fatalf("Restricted(%s) %s = %v; want the MemberKindUncheckable a read Dispatch did not answer is", person, when, err)
	}
}

func keptKind(t *testing.T, st *store.Store, person, kind, after string) time.Time {
	t.Helper()
	member, found, err := st.KeptMemberKind(t.Context(), person)
	if err != nil || !found || member.Kind != kind {
		t.Fatalf("KeptMemberKind(%s) after %s = %+v (found %t), %v; want kind %q", person, after, member, found, err, kind)
	}
	return member.AsOf
}

func openStore(t *testing.T, url string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// TestASecondClientKeepsAndCountsWhereTheFirstDoes: a broker whose two policies name two Dispatches has a
// client of each. The second keeps its answers in the same store, and both count in one series.
func TestASecondClientKeepsAndCountsWhereTheFirstDoes(t *testing.T) {
	st := openStore(t, storetest.URL(t))
	first := projectaccesstest.NewServer(t, nil, keptKinds())
	second := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(first, st)
	other := projectaccess.New(second.URL, second.Account, nil)
	other.UseClock(r.clock.read)
	other.KeepAs(r.client)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while both answer")
	if kind, err := other.MemberKind(t.Context(), keptBob); err != nil || kind != projectaccess.MemberRestricted {
		t.Fatalf("the second client's MemberKind(%s) = %q, %v; want %s", keptBob, kind, err, projectaccess.MemberRestricted)
	}
	keptKind(t, st, keptBob, projectaccess.MemberRestricted, "the second client's read of bob")
	first.SetDown(true)
	second.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while the first is down, kept full")
	if kind, err := other.MemberKind(t.Context(), keptAda); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("the second client's MemberKind(%s) while it is down = %q, %v; want the kept %s", keptAda, kind, err, projectaccess.MemberFull)
	}
	if got := r.unchecked(t, "full"); got != 2 {
		t.Errorf(`broker_member_kind_unchecked_total{kept="full"} after one such read by each client = %d; want 2`, got)
	}
}

func TestAMemberKindReadDispatchDoesNotAnswerIsAnsweredFromTheKeptKind(t *testing.T) {
	url := storetest.URL(t)
	st := openStore(t, url)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	r.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
	keptKind(t, st, keptAda, projectaccess.MemberFull, "the read of ada")
	keptKind(t, st, keptBob, projectaccess.MemberRestricted, "the read of bob")
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)

	for range 3 {
		r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch is down, kept full")
	}
	if restricted, err := projectaccess.Restricted(t.Context(), r.client, keptAda); err != nil || restricted {
		t.Fatalf("Restricted(%s) while Dispatch is down, kept full = %t, %v; want false", keptAda, restricted, err)
	}
	if err := projectaccess.ListAllowed(t.Context(), r.client, keptAda, nil); err != nil {
		t.Fatalf("ListAllowed(%s, no projects) while Dispatch is down, kept full = %v; want nil, a full member's", keptAda, err)
	}
	if warned := r.warned(projectaccess.KeptFullMessage, keptAda); len(warned) != 1 || warned[0]["error"] == "" || warned[0]["as_of"] == "" {
		t.Fatalf("serving %s five times in a minute logged %v; want one WARN %q with as_of and the error", keptAda, warned, projectaccess.KeptFullMessage)
	}
	if got := r.unchecked(t, "full"); got != 1 {
		t.Fatalf(`broker_member_kind_unchecked_total{kept="full"} after five reads of %s in a minute = %d; want 1`, keptAda, got)
	}

	for _, refused := range []struct {
		person, kept string
		want         error
	}{{keptBob, "restricted", projectaccess.ErrKeptLimited}, {keptCarol, "none", projectaccess.ErrUnchecked}} {
		for range 2 {
			r.refused(t, refused.person, "while Dispatch is down, kept "+refused.kept)
		}
		if err := projectaccess.ListAllowed(t.Context(), r.client, refused.person, nil); !errors.Is(err, refused.want) || errors.Is(err, projectaccess.ErrUnchecked) != (refused.want == projectaccess.ErrUnchecked) {
			t.Fatalf("ListAllowed(%s, no projects) while Dispatch is down, kept %s = %v; want %v, and ErrUnchecked, which lets the list pass, only for a kept none", refused.person, refused.kept, err, refused.want)
		}
		if got := r.unchecked(t, refused.kept); got != 1 {
			t.Fatalf(`broker_member_kind_unchecked_total{kept=%q} after reading %s five times in a minute = %d; want 1`, refused.kept, refused.person, got)
		}
		if warned := r.warned(projectaccess.KeptFullMessage, refused.person); len(warned) != 0 {
			t.Fatalf("refusing %s logged %v; want no line saying they were served", refused.person, warned)
		}
	}

	r.clock.advance(time.Minute)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "a minute later")
	if warned, counted := len(r.warned(projectaccess.KeptFullMessage, keptAda)), r.unchecked(t, "full"); warned != 2 || counted != 2 {
		t.Fatalf("serving %s again a minute later left %d WARN lines and a count of %d; want 2 of each", keptAda, warned, counted)
	}

	gone := openStore(t, url)
	gone.Close()
	unreadable := keepingClientOf(dispatch, gone)
	unreadable.refused(t, keptDave, "while Dispatch is down and the store is closed")
	if got := unreadable.unchecked(t, "unreadable"); got != 1 {
		t.Fatalf(`broker_member_kind_unchecked_total{kept="unreadable"} with the store closed = %d; want 1`, got)
	}
}

func TestAKeptKindThatCannotBeReadAllowsNoEmptyList(t *testing.T) {
	t.Parallel()
	guest := func(d *projectaccesstest.Server) { d.SetMemberKind(keptAda, "guest") }
	down := func(d *projectaccesstest.Server) { d.SetDown(true) }
	for name, c := range map[string]struct {
		keeps      string
		answers    func(*projectaccesstest.Server)
		unanswered bool
	}{
		"a kind that nobody knows while Dispatch is down": {`update person_member_kind set member_kind = 'guest'`, down, true},
		"no kind while Dispatch is down":                  {`update person_member_kind set member_kind = null`, down, true},
		"a failed read while Dispatch is down":            {`alter table person_member_kind rename member_kind to other_kind`, down, true},
		"a failed read once Dispatch answers a page": {`alter table person_member_kind rename member_kind to other_kind`,
			func(d *projectaccesstest.Server) { d.SetAnswer(http.StatusOK, "<html>") }, false},
		"a kind that nobody knows once Dispatch answers it": {`select`, guest, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
			r := keepingClientOf(dispatch, st)
			r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
			if _, err := st.Pool.Exec(t.Context(), c.keeps); err != nil {
				t.Fatal(err)
			}
			c.answers(dispatch)
			r.clock.advance(projectaccess.CacheTTL)
			err := projectaccess.ListAllowed(t.Context(), r.client, keptAda, nil)
			if !errors.Is(err, projectaccess.ErrKeptUnread) || errors.Is(err, projectaccess.ErrUnchecked) || projectaccess.Unanswered(err) != c.unanswered {
				t.Errorf("ListAllowed(%s, no projects) = %v; want ErrKeptUnread, as a read that Dispatch did not answer: %t, and not ErrUnchecked, which lets the list pass", keptAda, err, c.unanswered)
			}
			if got := r.unchecked(t, "unreadable"); (got == 1) != c.unanswered {
				t.Errorf(`broker_member_kind_unchecked_total{kept="unreadable"} = %d, want 1 only where Dispatch did not answer (%t)`, got, c.unanswered)
			}
		})
	}
}

func TestAKeptFullServesTwoHoursIntoADispatchOutage(t *testing.T) {
	url := storetest.URL(t)
	st := openStore(t, url)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	first := keepingClientOf(dispatch, st)
	first.kindOf(t, keptAda, projectaccess.MemberFull, "before the outage")
	first.kindOf(t, keptBob, projectaccess.MemberRestricted, "before the outage")
	asOf := keptKind(t, st, keptAda, projectaccess.MemberFull, "the last full answer")
	keptKind(t, st, keptBob, projectaccess.MemberRestricted, "the last restricted answer")
	if err := st.KeepPersonAnswer(t.Context(), keptCarol, projectaccess.MemberFull, nil, time.Time{}, nil, 0); err != nil {
		t.Fatalf("seed a saved full kind with no date: %v", err)
	}
	if date := keptKind(t, st, keptCarol, projectaccess.MemberFull, "seeding the undated row"); !date.IsZero() {
		t.Fatalf("the undated row has as_of %v, want the zero time", date)
	}
	dispatch.SetDown(true)

	second := keepingClientOf(dispatch, openStore(t, url))
	second.clock.advance(asOf.Sub(second.clock.read()) + 2*time.Hour)
	second.kindOf(t, keptAda, projectaccess.MemberFull, "two hours into the outage at a fresh client")
	second.refused(t, keptBob, "two hours into the outage with a saved restricted answer")
	second.refused(t, keptDave, "two hours into the outage with no saved answer")
	t.Run("undated-full", func(t *testing.T) {
		second.refused(t, keptCarol, "two hours into the outage with a saved full answer with no date")
		if got := second.unchecked(t, "unreadable"); got != 1 {
			t.Errorf(`broker_member_kind_unchecked_total{kept="unreadable"} for an undated full answer = %d; want 1`, got)
		}
		if got := second.warned(projectaccess.KeptFullMessage, keptCarol); len(got) != 0 {
			t.Errorf("refusing the undated full answer logged %v; want no warning that it served", got)
		}
	})

	dispatch.SetDown(false)
	dispatch.SetMemberKind(keptAda, projectaccess.MemberRestricted)
	second.clock.advance(projectaccess.CacheTTL)
	second.kindOf(t, keptAda, projectaccess.MemberRestricted, "after Dispatch answers again")
	demotedAsOf := keptKind(t, st, keptAda, projectaccess.MemberRestricted, "the live demotion")
	if !demotedAsOf.After(asOf) {
		t.Fatalf("the saved demotion rests on %v, want later than the former full answer at %v", demotedAsOf, asOf)
	}
	dispatch.SetDown(true)
	keepingClientOf(dispatch, openStore(t, url)).refused(t, keptAda, "at a fresh client during the next outage, after the stored demotion")
}

func TestTheKeptKindSurvivesARestart(t *testing.T) {
	url := storetest.URL(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	first := keepingClientOf(dispatch, openStore(t, url))
	first.kindOf(t, keptAda, projectaccess.MemberFull, "at the first process")
	first.kindOf(t, keptBob, projectaccess.MemberRestricted, "at the first process")
	dispatch.SetDown(true)

	bare := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	if kind, err := bare.MemberKind(t.Context(), keptAda); err == nil {
		t.Fatalf("MemberKind(%s) at a client with no keeper while Dispatch is down = %q; want a failure: the outage is not real", keptAda, kind)
	}
	second := keepingClientOf(dispatch, openStore(t, url))
	second.kindOf(t, keptAda, projectaccess.MemberFull, "at a second process, Dispatch down from its start")
	second.refused(t, keptBob, "at a second process, Dispatch down from its start")
	if full, restricted := second.unchecked(t, "full"), second.unchecked(t, "restricted"); full != 1 || restricted != 1 {
		t.Fatalf("the second process counted %d full and %d restricted; want 1 of each", full, restricted)
	}
}

func TestADemotionDispatchAnswersIsKeptAndRefusedOnceItIsDown(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "before the demotion")
	fullAsOf := keptKind(t, st, keptAda, projectaccess.MemberFull, "the read before the demotion")

	dispatch.SetMemberKind(keptAda, projectaccess.MemberRestricted)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberRestricted, "once Dispatch answers the demotion")
	if demotedAsOf := keptKind(t, st, keptAda, projectaccess.MemberRestricted, "the demotion's read"); !demotedAsOf.After(fullAsOf) {
		t.Fatalf("the demotion is kept as of %v; want later than the full answer's %v", demotedAsOf, fullAsOf)
	}

	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.refused(t, keptAda, "once Dispatch is down after the demotion")
	if full, restricted := r.unchecked(t, "full"), r.unchecked(t, "restricted"); full != 0 || restricted != 1 {
		t.Fatalf("the reads after the demotion counted %d full and %d restricted; want 0 and 1", full, restricted)
	}
}

func personDispatch(t *testing.T, kind string, asOf time.Time) string {
	t.Helper()
	body := `{"person":"` + keptAda + `","member_kind":"` + kind + `","held":false,"as_of":"` + asOf.Format(time.RFC3339Nano) + `"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestAnOlderAnswerDoesNotReplaceTheKeptKind(t *testing.T) {
	url := storetest.URL(t)
	t1 := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Second)
	newer := newKeptRig(personDispatch(t, projectaccess.MemberRestricted, t2), "token", openStore(t, url))
	newer.kindOf(t, keptAda, projectaccess.MemberRestricted, "from the answer as of t2")
	older := newKeptRig(personDispatch(t, projectaccess.MemberFull, t1), "token", openStore(t, url))
	older.kindOf(t, keptAda, projectaccess.MemberFull, "from the answer as of t1, read after it")
	st := openStore(t, url)
	if asOf := keptKind(t, st, keptAda, projectaccess.MemberRestricted, "the older answer's write"); !asOf.Equal(t2) {
		t.Fatalf("the kept answer rests on %v; want t2 %v", asOf, t2)
	}
	down := projectaccesstest.NewServer(t, nil, nil)
	down.SetDown(true)
	keepingClientOf(down, st).refused(t, keptAda, "at a process whose Dispatch is down")
}

func refuseKeeps(t *testing.T, st *store.Store) (allow func()) {
	t.Helper()
	for _, statement := range []string{
		`create or replace function refuse_person_member_kind_writes() returns trigger language plpgsql as $$
			begin raise exception 'this test refuses every write to person_member_kind'; end $$`,
		`create trigger person_member_kind_refused before insert or update on person_member_kind
			for each row execute function refuse_person_member_kind_writes()`,
	} {
		if _, err := st.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		if _, err := st.Pool.Exec(context.Background(), `drop trigger person_member_kind_refused on person_member_kind`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestADemotionNoWriteKeptStandsOverTheKeptFull(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "before the demotion")
	allow := refuseKeeps(t, st)
	dispatch.SetMemberKind(keptAda, projectaccess.MemberRestricted)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberRestricted, "once Dispatch answers the demotion the database refuses")
	if lines := r.warned(keepFailedLine, keptAda); len(lines) != 1 || lines[0]["member_kind"] != projectaccess.MemberRestricted || lines[0]["error"] == "" {
		t.Fatalf("the demotion's refused write logged %v; want one WARN %q naming the kind and the error", lines, keepFailedLine)
	}
	keptKind(t, st, keptAda, projectaccess.MemberFull, "the refused write of the demotion")

	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.refused(t, keptAda, "while Dispatch is down after a demotion no write kept")
	if full, restricted := r.unchecked(t, "full"), r.unchecked(t, "restricted"); full != 0 || restricted != 1 {
		t.Fatalf("the reads after the unkept demotion counted %d full and %d restricted; want 0 and 1", full, restricted)
	}

	allow()
	dispatch.SetDown(false)
	dispatch.SetMemberKind(keptAda, projectaccess.MemberFull)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "once Dispatch answers her full again and the write is kept")
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch is down after the kept promotion")
}

func TestADemotionAnsweredWithHeldLeftOutIsKeptAndRefusedOnceItIsDown(t *testing.T) {
	url := storetest.URL(t)
	st := openStore(t, url)
	t1 := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	var phase atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch phase.Load() {
		case 0:
			_, _ = w.Write([]byte(`{"person":"` + keptAda + `","member_kind":"full","held":false,"as_of":"` + t1.Format(time.RFC3339Nano) + `"}`))
		case 1:
			_, _ = w.Write([]byte(`{"person":"` + keptAda + `","member_kind":"restricted","as_of":"` + t2.Format(time.RFC3339Nano) + `"}`))
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"down"}`))
		}
	}))
	t.Cleanup(server.Close)
	r := newKeptRig(server.URL, "token", st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "before the demotion")
	keptKind(t, st, keptAda, projectaccess.MemberFull, "the full answer")
	phase.Store(1)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberRestricted, "once Dispatch answers the demotion with held left out")
	phase.Store(2)
	r.clock.advance(projectaccess.CacheTTL)
	r.refused(t, keptAda, "while Dispatch is down after a demotion it answered with held left out")
	newKeptRig(server.URL, "token", openStore(t, url)).refused(t, keptAda,
		"at a second process while Dispatch is down after a demotion the first answered with held left out")
}

func TestOneAnswerIsKeptInBothRowsOrNeither(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	asOf := keptKind(t, st, keptAda, projectaccess.MemberFull, "the first read")
	if standing, found, err := st.PersonStanding(t.Context(), keptAda); err != nil || !found || standing.Held || !standing.AsOf.Equal(asOf) {
		t.Fatalf("person_standing for %s after a member-kind read = %+v (found %t, %v); want not held as of the kind's as_of %v", keptAda, standing, found, err, asOf)
	}

	refuseStandingKeeps(t, st)
	dispatch.SetMemberKind(keptAda, projectaccess.MemberRestricted)
	dispatch.SetHeld(keptAda, true)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptAda, projectaccess.MemberRestricted, "once Dispatch answers her restricted and held")
	if again := keptKind(t, st, keptAda, projectaccess.MemberFull, "the demotion whose hold the database refused"); !again.Equal(asOf) {
		t.Fatalf("the kind kept for %s after the demotion whose hold the database refused rests on %v; want the earlier answer's %v", keptAda, again, asOf)
	}

	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.refused(t, keptAda, "while Dispatch is down after the demotion no write kept")
	if kept, found, err := r.client.KeptHold(t.Context(), keptAda); err != nil || !found || !kept.Held || kept.Unkept == nil {
		t.Fatalf("KeptHold(%s) while Dispatch is down after the held answer no write kept = %+v (found %t, %v); want held and not kept", keptAda, kept, found, err)
	}
}

func refuseStandingKeeps(t *testing.T, st *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create or replace function refuse_person_standing_writes() returns trigger language plpgsql as $$
			begin raise exception 'this test refuses every write to person_standing'; end $$`,
		`create trigger person_standing_refused before insert or update on person_standing
			for each row execute function refuse_person_standing_writes()`,
	} {
		if _, err := st.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func stalledDispatch(t *testing.T) (url string, calls func() int) {
	t.Helper()
	var asked atomic.Int64
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	return server.URL, func() int { return int(asked.Load()) }
}

// If this test fails because it is brittle, delete it.
func TestAKeptFullIsServedOnlyWhereDispatchDidNotAnswer(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	answered := keepingClientOf(dispatch, st)
	answered.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	answered.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
	stalled, stalledCalls := stalledDispatch(t)
	nothingCounted := func(t *testing.T, r *keptRig, when string) {
		t.Helper()
		for _, kept := range []string{"full", "restricted", "none", "unreadable"} {
			if got := r.unchecked(t, kept); got != 0 {
				t.Fatalf(`broker_member_kind_unchecked_total{kept=%q} %s = %d; want nothing counted`, kept, when, got)
			}
		}
	}

	t.Run("a read its caller's own bound cut short is answered from the kept kind", func(t *testing.T) {
		r := newKeptRig(stalled, "token", st)
		for _, row := range []struct {
			person string
			served bool
		}{{keptAda, true}, {keptBob, false}} {
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			kind, err := r.client.MemberKind(ctx, row.person)
			cancel()
			switch {
			case row.served && (err != nil || kind != projectaccess.MemberFull):
				t.Fatalf("MemberKind(%s) cut short by its caller's bound = %q, %v; want full, kept", row.person, kind, err)
			case !row.served && (err == nil || !errors.Is(err, context.DeadlineExceeded)):
				t.Fatalf("MemberKind(%s) cut short by its caller's bound = %q, %v; want the deadline's failure, kept restricted", row.person, kind, err)
			}
		}
		if full, restricted := r.unchecked(t, "full"), r.unchecked(t, "restricted"); full != 1 || restricted != 1 {
			t.Fatalf("the two bounded reads counted %d full and %d restricted; want 1 of each", full, restricted)
		}
	})

	t.Run("a caller that hung up is refused, and nothing is counted", func(t *testing.T) {
		r := newKeptRig(stalled, "token", st)
		ctx, cancel := context.WithCancel(t.Context())
		asked := stalledCalls()
		done := make(chan error, 1)
		go func() {
			_, err := r.client.MemberKind(ctx, keptAda)
			done <- err
		}()
		if !testwait.Holds(time.Minute, 5*time.Millisecond, func() bool { return stalledCalls() > asked }) {
			t.Fatal("the read never reached Dispatch")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("MemberKind(%s) whose caller hung up = %v; want context.Canceled", keptAda, err)
		}
		nothingCounted(t, r, "after a read whose caller hung up")
	})

	t.Run("caller-canceled-the-direct-read", func(t *testing.T) {
		r := newKeptRig(stalled, "token", st)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		asked := stalledCalls()
		done := make(chan error, 1)
		go func() {
			_, err := r.client.MemberKind(projectaccess.AskedNow(ctx), keptAda)
			done <- err
		}()
		if !testwait.Holds(time.Minute, 5*time.Millisecond, func() bool { return stalledCalls() > asked }) {
			t.Fatal("the direct read never reached Dispatch")
		}
		cancel()
		err := testwait.Receive(t, "the canceled caller's answer", done)
		if !errors.Is(err, context.Canceled) || !errors.Is(err, dispatchread.ErrNoAnswer) {
			t.Errorf("the canceled direct read returned %v; want cancellation wrapped in Dispatch's no-answer error", err)
		}
		nothingCounted(t, r, "after canceling a direct read")
	})

	t.Run("Dispatch refusing the broker's own account is refused, and nothing is counted", func(t *testing.T) {
		r := newKeptRig(dispatch.URL, "not-the-broker", st)
		if kind, err := r.client.MemberKind(t.Context(), keptAda); !errors.Is(err, dispatchread.ErrBrokerRefused) {
			t.Fatalf("MemberKind(%s) with Dispatch refusing the broker's account = %q, %v; want ErrBrokerRefused", keptAda, kind, err)
		}
		nothingCounted(t, r, "with Dispatch refusing the broker's account")
	})

	t.Run("a kind this broker does not know is an answer, kept and refused", func(t *testing.T) {
		r := keepingClientOf(dispatch, st)
		dispatch.SetMemberKind(keptAda, "guest-of-honour")
		if kind, err := r.client.MemberKind(t.Context(), keptAda); !errors.Is(err, projectaccess.ErrUnknownMemberKind) {
			t.Fatalf("MemberKind(%s) answered an unknown kind = %q, %v; want ErrUnknownMemberKind", keptAda, kind, err)
		}
		nothingCounted(t, r, "after Dispatch answered a kind this broker does not know")
		keptKind(t, st, keptAda, "guest-of-honour", "an answer naming a kind this broker does not know")
		dispatch.SetDown(true)
		r.clock.advance(projectaccess.CacheTTL)
		r.refused(t, keptAda, "while Dispatch is down, kept a kind this broker does not know")
		if got := r.unchecked(t, "unreadable"); got != 1 {
			t.Fatalf(`broker_member_kind_unchecked_total{kept="unreadable"} kept a kind this broker does not know = %d; want 1`, got)
		}
	})
}

type waitingKeeper struct {
	projectaccess.Keeper
	reading chan<- context.Context
}

func (k waitingKeeper) KeptMemberKind(ctx context.Context, _ string) (store.MemberKind, bool, error) {
	k.reading <- ctx
	<-ctx.Done()
	return store.MemberKind{}, false, ctx.Err()
}

func (k waitingKeeper) KeptProjectStanding(ctx context.Context, _, _ string) (store.ProjectStanding, bool, error) {
	k.reading <- ctx
	<-ctx.Done()
	return store.ProjectStanding{}, false, ctx.Err()
}

func TestTheReadOfTheKeptKindEndsWithTheWholeTimeOfItsCaller(t *testing.T) {
	t.Parallel()
	stalled, _ := stalledDispatch(t)
	reading := make(chan context.Context, 1)
	r := newKeptRig(stalled, "token", waitingKeeper{Keeper: storetest.Open(t), reading: reading})
	whole, end := context.WithCancel(t.Context())
	defer end()
	asking, cancel := context.WithTimeout(whole, 0)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.client.MemberKind(projectaccess.KeptWithin(clocktest.New(time.Now()), asking, whole), keptAda)
		done <- err
	}()
	read := testwait.Receive(t, "the kept kind to be read once the question is over", reading)
	if err := read.Err(); err != nil {
		t.Fatalf("the read of the kept kind begins with %v, want the rest of its caller's time", err)
	}
	end()
	if err := read.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("the read of the kept kind ends with %v once the whole time of its caller has ended; want context.Canceled, that end", err)
	}
	if err := testwait.Receive(t, "the caller's answer", done); !projectaccess.Unanswered(err) {
		t.Errorf("MemberKind(%s) whose kept kind could not be read in time = %v, want the failure of a read Dispatch did not answer", keptAda, err)
	}
}

// TestTheReadOfOneKeptProjectTakesASecondOfAListsTime: the read of one kept project answer ends a second
// into the clock that KeptWithin names, the list's, and not before, or sooner where the list's time ends.
func TestTheReadOfOneKeptProjectTakesASecondOfAListsTime(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, list *clocktest.Fake, whole context.Context) (context.Context, <-chan error) {
		t.Helper()
		dispatch := projectaccesstest.NewServer(t, keptProjects(), nil)
		dispatch.SetDown(true)
		reading := make(chan context.Context, 1)
		r := keepingClientOf(dispatch, waitingKeeper{Keeper: storetest.Open(t), reading: reading})
		done := make(chan error, 1)
		go func() {
			_, err := r.client.Access(projectaccess.OrKept(projectaccess.KeptWithin(list, t.Context(), whole)), "PRIV", keptAda)
			done <- err
		}()
		return testwait.Receive(t, "the kept answer for PRIV to be read", reading), done
	}
	unanswered := func(t *testing.T, done <-chan error) {
		t.Helper()
		if err := testwait.Receive(t, "the caller's answer once the read has ended", done); !projectaccess.Unanswered(err) {
			t.Errorf("Access(PRIV, %s) whose kept answer could not be read in time = %v, want the failure of a read Dispatch did not answer", keptAda, err)
		}
	}
	t.Run("a second of the list's clock", func(t *testing.T) {
		t.Parallel()
		list := clocktest.New(time.Now())
		second := list.Now().Add(time.Second)
		reading, done := read(t, list, t.Context())
		if armed := list.Armed(); !slices.ContainsFunc(armed, second.Equal) {
			t.Errorf("the read of one kept answer leaves %v armed on the list's clock; want a timer a second in, at %v", armed, second)
		}
		list.Advance(time.Second - time.Nanosecond)
		if err := reading.Err(); err != nil {
			t.Fatalf("the read of one kept answer ended with %v before a second of the list's clock; want it to go on until then", err)
		}
		list.Advance(time.Nanosecond)
		if err := reading.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the read of one kept answer ends with %v after a second of the list's clock; want context.DeadlineExceeded: a second at most of the list's time", err)
		}
		unanswered(t, done)
	})
	t.Run("the end of the list's time", func(t *testing.T) {
		t.Parallel()
		whole, end := context.WithCancel(t.Context())
		defer end()
		reading, done := read(t, clocktest.New(time.Now()), whole)
		end()
		if err := reading.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("the read of one kept answer ends with %v once the list's time has ended; want context.Canceled, that end", err)
		}
		unanswered(t, done)
	})
}

func TestEveryOutageStatusIsAnsweredFromTheKeptKind(t *testing.T) {
	for _, outage := range []struct {
		status int
		body   string
	}{
		{http.StatusRequestTimeout, `{"code":"REQUEST_TIMEOUT","error":"not taken in time"}`},
		{http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"later"}`},
		{http.StatusServiceUnavailable, `{"error":"a gateway's page"}`},
		{http.StatusServiceUnavailable, `{"code":"DATABASE_BUSY","error":"later"}`},
	} {
		t.Run(strconv.Itoa(outage.status)+" "+outage.body, func(t *testing.T) {
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
			r := keepingClientOf(dispatch, st)
			r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
			keptKind(t, st, keptAda, projectaccess.MemberFull, "the read of ada")
			dispatch.SetAnswer(outage.status, outage.body)
			r.clock.advance(projectaccess.CacheTTL)
			r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers "+strconv.Itoa(outage.status))
		})
	}
}

func TestAnAnswerThatIsNoneRefusesTheKeptRestrictedAndServesNobody(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answers func(*projectaccesstest.Server)
		is      error
	}{
		"a redirect":                 {func(d *projectaccesstest.Server) { d.SetAnswer(http.StatusTemporaryRedirect, "") }, nil},
		"a 404 of no project":        {func(d *projectaccesstest.Server) { d.SetAnswer(http.StatusNotFound, `{"code":"NOT_FOUND"}`) }, nil},
		"a page":                     {func(d *projectaccesstest.Server) { d.SetAnswer(http.StatusOK, "<html>") }, nil},
		"an answer that is too long": {func(d *projectaccesstest.Server) { d.SetAnswer(http.StatusOK, strings.Repeat(" ", 1<<17)) }, nil},
		"a refusal of the broker":    {func(d *projectaccesstest.Server) { d.SetAnswer(http.StatusForbidden, `{}`) }, dispatchread.ErrBrokerRefused},
		"a kind that is not known": {func(d *projectaccesstest.Server) {
			d.SetMemberKind(keptAda, "guest")
			d.SetMemberKind(keptBob, "guest")
		}, projectaccess.ErrUnknownMemberKind},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
			r := keepingClientOf(dispatch, storetest.Open(t))
			r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
			r.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
			c.answers(dispatch)
			r.clock.advance(projectaccess.CacheTTL)
			if err := projectaccess.ListAllowed(t.Context(), r.client, keptBob, nil); !errors.Is(err, projectaccess.ErrKeptLimited) || errors.Is(err, projectaccess.ErrUnchecked) || c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("ListAllowed(%s, no projects), kept restricted = %v; want ErrKeptLimited that is %v too, and not ErrUnchecked, which lets the list pass", keptBob, err, c.is)
			}
			if kind, err := r.client.MemberKind(t.Context(), keptAda); err == nil || errors.Is(err, projectaccess.ErrKeptLimited) || c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("MemberKind(%s), kept full = %q, %v; want the failed read itself, since only silence is answered from a kept full", keptAda, kind, err)
			}
			if got := r.unchecked(t, "full"); got != 0 {
				t.Errorf(`broker_member_kind_unchecked_total{kept="full"} = %d, want 0`, got)
			}
		})
	}
}

// keeperOfNoPerson fails to keep each answer about a person.
type keeperOfNoPerson struct{ projectaccess.Keeper }

func (keeperOfNoPerson) KeepPersonAnswer(context.Context, string, string, *bool, time.Time, *time.Time, int64) error {
	return errors.New("the store takes no answer now")
}

func TestAnUnknownKindLeavesTheRestrictedBeforeIt(t *testing.T) {
	t.Parallel()
	for name, keeper := range map[string]func(*store.Store) projectaccess.Keeper{
		"in the store":                    func(st *store.Store) projectaccess.Keeper { return st },
		"in memory while the store fails": func(st *store.Store) projectaccess.Keeper { return keeperOfNoPerson{st} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
			r := keepingClientOf(dispatch, keeper(storetest.Open(t)))
			r.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
			for _, kind := range []string{"guest", ""} {
				dispatch.SetMemberKind(keptBob, kind)
				r.clock.advance(projectaccess.CacheTTL)
				if got, err := r.client.MemberKind(t.Context(), keptBob); !errors.Is(err, projectaccess.ErrUnknownMemberKind) {
					t.Fatalf("MemberKind(%s) answered %q = %q, %v; want ErrUnknownMemberKind", keptBob, kind, got, err)
				}
			}
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			if err := projectaccess.ListAllowed(t.Context(), r.client, keptBob, nil); !errors.Is(err, projectaccess.ErrKeptLimited) {
				t.Errorf("ListAllowed(%s, no projects) while Dispatch is down, answered restricted and then two unknown kinds = %v; want ErrKeptLimited", keptBob, err)
			}
		})
	}
}
