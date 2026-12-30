package projectaccess_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/hold"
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

	for _, refused := range []struct{ person, kept string }{{keptBob, "restricted"}, {keptCarol, "none"}} {
		for range 2 {
			r.refused(t, refused.person, "while Dispatch is down, kept "+refused.kept)
		}
		if err := projectaccess.ListAllowed(t.Context(), r.client, refused.person, nil); !errors.Is(err, projectaccess.ErrUnchecked) {
			t.Fatalf("ListAllowed(%s, no projects) while Dispatch is down, kept %s = %v; want ErrUnchecked, as with no keeper", refused.person, refused.kept, err)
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

func TestAFullKeptAnswerExpiresWhileDispatchIsDown(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	asOf := keptKind(t, st, keptAda, projectaccess.MemberFull, "the full answer")
	dispatch.SetDown(true)

	r.clock.advance(asOf.Sub(r.clock.read()) + projectaccess.KeptAnswerTTL - time.Nanosecond)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "a nanosecond before the kept-answer bound")
	if got := r.unchecked(t, projectaccess.MemberFull); got != 1 {
		t.Fatalf(`broker_member_kind_unchecked_total{kept="full"} before the bound = %d, want 1`, got)
	}

	r.clock.advance(time.Nanosecond)
	r.refused(t, keptAda, "at the kept-answer bound")
	if got := r.unchecked(t, "stale"); got != 1 {
		t.Fatalf(`broker_member_kind_unchecked_total{kept="stale"} at the bound = %d, want 1: the expired read is counted stale`, got)
	}
	if warned := r.warned(projectaccess.KeptStaleMessage, keptAda); len(warned) != 1 || warned[0]["as_of"] == "" || warned[0]["error"] == "" {
		t.Fatalf("the expired read logged %v; want one WARN %q with as_of and the error", warned, projectaccess.KeptStaleMessage)
	}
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
func TestOnlyAReadDispatchDidNotAnswerReadsTheKeptKind(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	answered := keepingClientOf(dispatch, st)
	answered.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	answered.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
	stalled, stalledCalls := stalledDispatch(t)
	nothingCounted := func(r *keptRig, when string) {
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
		nothingCounted(r, "after a read whose caller hung up")
	})

	t.Run("Dispatch refusing the broker's own account is refused, and nothing is counted", func(t *testing.T) {
		r := newKeptRig(dispatch.URL, "not-the-broker", st)
		if kind, err := r.client.MemberKind(t.Context(), keptAda); !errors.Is(err, dispatchread.ErrBrokerRefused) {
			t.Fatalf("MemberKind(%s) with Dispatch refusing the broker's account = %q, %v; want ErrBrokerRefused", keptAda, kind, err)
		}
		nothingCounted(r, "with Dispatch refusing the broker's account")
	})

	t.Run("a kind this broker does not know is an answer, kept and refused", func(t *testing.T) {
		r := keepingClientOf(dispatch, st)
		dispatch.SetMemberKind(keptAda, "guest-of-honour")
		if kind, err := r.client.MemberKind(t.Context(), keptAda); !errors.Is(err, projectaccess.ErrUnknownMemberKind) {
			t.Fatalf("MemberKind(%s) answered an unknown kind = %q, %v; want ErrUnknownMemberKind", keptAda, kind, err)
		}
		nothingCounted(r, "after Dispatch answered a kind this broker does not know")
		keptKind(t, st, keptAda, "guest-of-honour", "an answer naming a kind this broker does not know")
		dispatch.SetDown(true)
		r.clock.advance(projectaccess.CacheTTL)
		r.refused(t, keptAda, "while Dispatch is down, kept a kind this broker does not know")
		if got := r.unchecked(t, "unreadable"); got != 1 {
			t.Fatalf(`broker_member_kind_unchecked_total{kept="unreadable"} kept a kind this broker does not know = %d; want 1`, got)
		}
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
	} {
		t.Run(strconv.Itoa(outage.status), func(t *testing.T) {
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

func awayDispatches(t *testing.T) map[string]string {
	t.Helper()
	refusing := httptest.NewServer(http.NotFoundHandler())
	refusing.Close()
	return map[string]string{"refuses connections": refusing.URL, "never answers": projectaccesstest.NewSilent(t)}
}

// toldDeadline names a deadline and never ends at it, so a slow database gives its answer all the same.
type toldDeadline struct {
	context.Context
	at time.Time
}

func (c toldDeadline) Deadline() (time.Time, bool) { return c.at, true }

func (r *keptRig) atTheHub(t *testing.T, person string) (string, error) {
	t.Helper()
	kind, err := r.client.MemberKindOrKept(toldDeadline{t.Context(), time.Now().Add(300 * time.Millisecond)}, person)
	r.awaitKept(t)
	return kind, err
}

type unansweringTransport struct{ over <-chan struct{} }

func (u unansweringTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-u.over:
		return nil, context.Canceled
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

type unansweringKeeper struct {
	projectaccess.Keeper
	asked func()
}

func (k unansweringKeeper) KeptMemberKind(ctx context.Context, _ string) (store.MemberKind, bool, error) {
	k.asked()
	<-ctx.Done()
	return store.MemberKind{}, false, ctx.Err()
}

func TestTheKeptKindIsReadInTheTimeOfItsCaller(t *testing.T) {
	t.Parallel()
	orKept, fullAlone := (*projectaccess.Client).MemberKindOrKept, (*projectaccess.Client).MemberKind
	for name, row := range map[string]struct {
		ask                func(*projectaccess.Client, context.Context, string) (string, error)
		has, keptAt, ended time.Duration
	}{
		"at-the-hub":                       {orKept, 200 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond},
		"at-the-hub-with-hardly-any-time":  {orKept, 60 * time.Millisecond, 0, 60 * time.Millisecond},
		"for-a-listener":                   {orKept, time.Second, 900 * time.Millisecond, time.Second},
		"for-a-caller-without-a-deadline":  {orKept, 0, 10 * time.Second, 11 * time.Second},
		"where-a-kept-full-alone-is-taken": {fullAlone, 200 * time.Millisecond, 200 * time.Millisecond, 1200 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var keptAt []time.Duration
				client := projectaccess.New("http://dispatch.example", projectaccesstest.StaticAccount("token"), &http.Client{Transport: unansweringTransport{t.Context().Done()}})
				client.Keep(unansweringKeeper{asked: func() { keptAt = append(keptAt, time.Since(start)) }}, slog.New(slog.DiscardHandler), nil)
				ctx := t.Context()
				if row.has > 0 {
					timed, cancel := context.WithTimeout(ctx, row.has)
					defer cancel()
					ctx = timed
				}
				kind, err := row.ask(client, ctx, keptAda)
				if ended := time.Since(start); len(keptAt) != 1 || keptAt[0] != row.keptAt || ended != row.ended {
					t.Errorf("with %s to answer, the kept kind was read at %v and the answer came after %s; want %s and %s", row.has, keptAt, ended, row.keptAt, row.ended)
				}
				if kind != "" || !projectaccess.Unanswered(err) {
					t.Errorf("the kind is %q, %v, want none and the failure of a read Dispatch did not answer", kind, err)
				}
			})
		})
	}
}

func TestASignInAtTheHubIsAnsweredFromTheKeptKindWhicheverItIs(t *testing.T) {
	t.Parallel()
	const unknown, unnamed = "guest-of-honour", "erin@example.com"
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{
		keptAda: projectaccess.MemberFull, keptBob: projectaccess.MemberRestricted, keptDave: unknown, unnamed: "",
	})
	answered := keepingClientOf(dispatch, st)
	var last time.Time
	for person, kind := range map[string]string{
		keptAda: projectaccess.MemberFull, keptBob: projectaccess.MemberRestricted, keptCarol: projectaccess.MemberNone,
	} {
		if got, err := answered.atTheHub(t, person); err != nil || got != kind {
			t.Fatalf("MemberKindOrKept(%s) while Dispatch answers = %q, %v; want %q", person, got, err, kind)
		}
		if asOf := keptKind(t, st, person, kind, "the hub's read"); asOf.After(last) {
			last = asOf
		}
	}
	for person, kind := range map[string]string{keptDave: unknown, unnamed: ""} {
		if got, err := answered.atTheHub(t, person); got != "" || !errors.Is(err, projectaccess.ErrUnknownMemberKind) {
			t.Fatalf("MemberKindOrKept(%s) while Dispatch answers the kind %q = %q, %v; want ErrUnknownMemberKind", person, kind, got, err)
		}
		keptKind(t, st, person, kind, "the hub's read")
	}
	const neverAsked = "nobody@example.com"
	everybody := []string{keptAda, keptBob, keptCarol, keptDave, unnamed, neverAsked}
	served := map[string]string{keptAda: projectaccess.MemberFull, keptBob: projectaccess.MemberRestricted, keptCarol: projectaccess.MemberNone}

	for how, url := range awayDispatches(t) {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r := newKeptRig(url, "token", st)
			requireServed := func(when string, want map[string]string) {
				t.Helper()
				for _, person := range everybody {
					kind, err := r.atTheHub(t, person)
					switch want, ok := want[person]; {
					case ok && (err != nil || kind != want):
						t.Errorf("MemberKindOrKept(%s) %s = %q, %v; want the kept %q", person, when, kind, err, want)
					case !ok && (kind != "" || !projectaccess.Unanswered(err)):
						t.Errorf("MemberKindOrKept(%s) %s = %q, %v; want no kind and the failure of a read Dispatch did not answer", person, when, kind, err)
					}
				}
			}
			requireServed("while Dispatch is away", served)
			for person, kind := range served {
				if warned := r.warned(projectaccess.KeptKindMessage, person); len(warned) != 1 || warned[0]["member_kind"] != kind || warned[0]["as_of"] == "" || warned[0]["error"] == "" {
					t.Errorf("judging %s at the hub by a kept kind logged %v; want one WARN %q with the kind %q, as_of and the error", person, warned, projectaccess.KeptKindMessage, kind)
				}
			}
			for _, kept := range []string{"full", "restricted", "none", "unreadable", "stale"} {
				if got := r.unchecked(t, kept); got != 0 {
					t.Errorf(`broker_member_kind_unchecked_total{kept=%q} after the hub's reads = %d; want 0: it counts the reads that serve a kept full alone`, kept, got)
				}
			}
			r.clock.advance(projectaccess.FailureTTL)
			r.kindOf(t, keptAda, projectaccess.MemberFull, "beside the hub's reads")
			for _, person := range everybody[1:] {
				r.refused(t, person, "beside the hub's reads")
			}
			if full, none := r.unchecked(t, "full"), r.unchecked(t, "none"); full != 1 || none != 3 {
				t.Errorf("Cipher's own reads beside the hub's counted %d full and %d none; want 1 and 3", full, none)
			}

			r.clock.advance(last.Sub(r.clock.read()) + projectaccess.KeptAnswerTTL)
			requireServed("an hour after Dispatch's last answer", nil)
		})
	}
}

func TestASignInAtTheHubReusesTheYoungAnswerThatTheHoldGateRead(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, storetest.Open(t))
	if verdict := hold.New(hold.Config{Access: r.client, Now: r.clock.read}).Decide(t.Context(), keptBob); verdict.Kind != hold.Served {
		t.Fatalf("the hold gate = %+v, want served", verdict)
	}
	dispatch.SetMemberKind(keptBob, projectaccess.MemberFull)
	requireKind := func(when, want string, asked int) {
		t.Helper()
		if kind, err := r.client.MemberKindOrKept(t.Context(), keptBob); err != nil || kind != want || dispatch.Calls() != asked {
			t.Fatalf("MemberKindOrKept(%s) %s = %q, %v, with Dispatch asked %d times in all; want %q and %d", keptBob, when, kind, err, dispatch.Calls(), want, asked)
		}
	}
	requireKind("beside the gate", projectaccess.MemberRestricted, 1)
	r.clock.advance(projectaccess.CacheTTL - time.Nanosecond)
	requireKind("a nanosecond before the gate's answer is old", projectaccess.MemberRestricted, 1)
	r.clock.advance(time.Nanosecond)
	requireKind("once the gate's answer is old", projectaccess.MemberFull, 2)
}

func TestAnAnswerNoWriteKeptStandsOverTheKeptOneAtTheHub(t *testing.T) {
	t.Parallel()
	const unknown = "guest-of-honour"
	for name, row := range map[string]struct{ kept, unkept, want string }{
		"a full member who became limited": {projectaccess.MemberFull, projectaccess.MemberRestricted, projectaccess.MemberRestricted},
		"a limited member who became full": {projectaccess.MemberRestricted, projectaccess.MemberFull, projectaccess.MemberFull},
		"a person whose row was removed":   {projectaccess.MemberFull, projectaccess.MemberNone, projectaccess.MemberNone},
		"a kind this broker does not know": {projectaccess.MemberFull, unknown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{keptAda: row.kept})
			r := keepingClientOf(dispatch, st)
			r.kindOf(t, keptAda, row.kept, "before the change")
			requireKind := func(when, want string) {
				t.Helper()
				if kind, err := r.atTheHub(t, keptAda); kind != want || (err == nil) != (want != "") {
					t.Fatalf("MemberKindOrKept(%s) %s = %q, %v; want %q", keptAda, when, kind, err, want)
				}
			}
			allow := refuseKeeps(t, st)
			dispatch.SetMemberKind(keptAda, row.unkept)
			r.clock.advance(projectaccess.CacheTTL)
			requireKind("once Dispatch answers the change that the database refuses", row.want)
			keptKind(t, st, keptAda, row.kept, "the refused write")
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			requireKind("while Dispatch is down after a change no write kept", row.want)
			if row.unkept == projectaccess.MemberFull {
				r.refused(t, keptAda, "while Dispatch is down after a promotion no write kept")
			}

			allow()
			dispatch.SetDown(false)
			dispatch.SetMemberKind(keptAda, row.kept)
			r.clock.advance(projectaccess.CacheTTL)
			requireKind("once Dispatch answers the first kind again and the write is kept", row.kept)
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			requireKind("while Dispatch is down after the kept write", row.kept)
		})
	}
}
