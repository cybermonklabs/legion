package projectaccess_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oneWrite     = time.Second
	writesAtOnce = 2
)

type personScript struct {
	mu     sync.Mutex
	status int
	body   string
}

func (s *personScript) answer(kind string, asOf time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = http.StatusOK
	s.body = fmt.Sprintf(`{"member_kind":%q,"as_of":%q}`, kind, asOf.Format(time.RFC3339Nano))
}

func (s *personScript) down() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.body = http.StatusServiceUnavailable, `{"error":"down"}`
}

func (s *personScript) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &http.Response{StatusCode: s.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(s.body)), Request: r}, nil
}

func (s *personScript) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.WriteHeader(s.status)
	_, _ = w.Write([]byte(s.body))
}

type hangingKeeper struct {
	projectaccess.Keeper
	kind store.MemberKind

	mu                   sync.Mutex
	began, running, most int
}

func (k *hangingKeeper) KeepMemberKind(ctx context.Context, _, _ string, _ time.Time, _ int64) error {
	k.mu.Lock()
	k.began++
	k.running++
	k.most = max(k.most, k.running)
	k.mu.Unlock()
	<-ctx.Done()
	k.mu.Lock()
	k.running--
	k.mu.Unlock()
	return ctx.Err()
}

func (*hangingKeeper) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
	return accesscount.Counts{}, nil
}

func (k *hangingKeeper) KeptMemberKind(context.Context, string) (store.MemberKind, bool, error) {
	return k.kind, true, nil
}

func (k *hangingKeeper) writes() (began, most int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.began, k.most
}

func scriptedRig(dispatch *personScript, keeper projectaccess.Keeper) *keptRig {
	r := &keptRig{
		client: projectaccess.New("http://dispatch.test", projectaccesstest.StaticAccount("token"), &http.Client{Transport: dispatch}),
		logs:   &logtest.Recorder{},
	}
	r.client.Keep(keeper, slog.New(r.logs), nil)
	return r
}

func (r *keptRig) answeredAfter(t *testing.T, person, kind string) time.Duration {
	t.Helper()
	asked := time.Now()
	if got, err := r.client.MemberKind(t.Context(), person); err != nil || got != kind {
		t.Fatalf("MemberKind(%s) = %q, %v; want %s", person, got, err, kind)
	}
	return time.Since(asked)
}

func (r *keptRig) awaitKept(t *testing.T) {
	t.Helper()
	if err := r.client.AwaitKept(t.Context()); err != nil {
		t.Fatalf("AwaitKept = %v; want each answer handed out first to be stored, or its write to have failed", err)
	}
}

func TestOnlyAnAnswerThatTakesNothingAwayIsHandedOutBeforeItIsStored(t *testing.T) {
	for _, row := range []struct {
		name, kind string
		waits      time.Duration
	}{
		{name: "a full member", kind: "full"},
		{name: "a restricted member", kind: "restricted", waits: oneWrite},
		{name: "no member", kind: "none", waits: oneWrite},
		{name: "a kind the broker does not know", kind: "guest", waits: oneWrite},
	} {
		for _, asked := range []struct {
			name   string
			under  func(context.Context) context.Context
			shared bool
		}{
			{"shared", func(ctx context.Context) context.Context { return ctx }, true},
			{"asked now", projectaccess.AskedNow, false},
			{"fresh", projectaccess.Fresh, false},
		} {
			t.Run(row.name+"/"+asked.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					dispatch, keeper := &personScript{}, &hangingKeeper{}
					dispatch.answer(row.kind, start.Add(-time.Minute))
					r := scriptedRig(dispatch, keeper)

					memberKind := func() error {
						kind, err := r.client.MemberKind(asked.under(t.Context()), keptAda)
						if row.kind == "guest" && errors.Is(err, projectaccess.ErrUnknownMemberKind) {
							return nil
						}
						if err != nil || kind != row.kind {
							return fmt.Errorf("MemberKind = %q, %w; want %s", kind, err, row.kind)
						}
						return nil
					}
					asks := []func() error{memberKind}
					if asked.shared {
						asks = append(asks, memberKind)
					}
					type result struct {
						err  error
						took time.Duration
					}
					results := make(chan result, len(asks))
					for _, ask := range asks {
						go func() {
							err := ask()
							results <- result{err, time.Since(start)}
						}()
					}
					for range asks {
						got := <-results
						if got.err != nil {
							t.Error(got.err)
						}
						if got.took != row.waits {
							t.Errorf("the answer came %s after its question while the store hangs; want %s", got.took, row.waits)
						}
					}
					r.awaitKept(t)
					if over := time.Since(start); over != oneWrite {
						t.Errorf("the write was over %s after the question; want %s", over, oneWrite)
					}
					if began, _ := keeper.writes(); began != 1 {
						t.Errorf("the answer was written %d times; want once", began)
					}
				})
			})
		}
	}
}

func TestAnswersHandedOutFirstAreWrittenTwoAtATimeAndWaitInABoundedNumber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		dispatch, keeper := &personScript{}, &hangingKeeper{}
		dispatch.answer("full", start)
		r := scriptedRig(dispatch, keeper)
		ask := func(n int) time.Duration {
			return r.answeredAfter(t, fmt.Sprintf("person-%d@example.com", n), projectaccess.MemberFull)
		}
		for n := range projectaccess.MaxCached {
			if took := ask(n); took != 0 {
				t.Fatalf("person %d was answered after %s; want at once", n, took)
			}
		}
		synctest.Wait()
		if began, most := keeper.writes(); began != writesAtOnce || most != writesAtOnce {
			t.Fatalf("%d writes began and %d ran at once behind %d answers; want %d", began, most, projectaccess.MaxCached, writesAtOnce)
		}
		if took := ask(projectaccess.MaxCached); took != oneWrite {
			t.Fatalf("the answer after %d unstored ones came after %s; want it stored first, for %s", projectaccess.MaxCached, took, oneWrite)
		}
		r.awaitKept(t)
		if over := time.Since(start); over != oneWrite {
			t.Fatalf("the last write was over after %s; want %s", over, oneWrite)
		}
		if lines := len(r.logs.Records()); lines != projectaccess.MaxCached+1 {
			t.Fatalf("%d lines tell of answers that were not stored; want one for each of %d", lines, projectaccess.MaxCached+1)
		}
	})
}

func TestAWriteThatFailsAfterTheHandOutLeavesTheMarksOfAFailedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stored := time.Now()
		dispatch := &personScript{}
		r := scriptedRig(dispatch, &hangingKeeper{
			kind: store.MemberKind{Kind: projectaccess.MemberFull, AsOf: stored},
		})
		dispatch.answer("restricted", stored.Add(time.Second))
		if took := r.answeredAfter(t, keptAda, projectaccess.MemberRestricted); took != oneWrite {
			t.Fatalf("the answer that takes her rights came after %s; want it stored first, for %s", took, oneWrite)
		}

		time.Sleep(projectaccess.CacheTTL)
		given := time.Now()
		dispatch.answer("full", given)
		if took := r.answeredAfter(t, keptAda, projectaccess.MemberFull); took != 0 {
			t.Fatalf("the answer that gives them back came after %s; want at once", took)
		}
		r.awaitKept(t)
		lines := r.warned(keepFailedLine, keptAda)
		if len(lines) != 2 {
			t.Fatalf("the failed writes logged %v; want one entry for each of the two writes", lines)
		}
		last := lines[len(lines)-1]
		if last["member_kind"] != projectaccess.MemberFull || last["as_of"] != given.UTC().Format(time.RFC3339Nano) || last["error"] != context.DeadlineExceeded.Error() {
			t.Fatalf("the late failure logged %v; want the kind, the time and the error of the answer handed out", last)
		}
		dispatch.down()
		time.Sleep(projectaccess.CacheTTL)
		r.refused(t, keptAda, "while Dispatch is down, with neither answer stored")
	})
}

type lateKeeper struct {
	projectaccess.Keeper
	late           time.Time
	began, release chan struct{}
}

func (k *lateKeeper) KeepMemberKind(ctx context.Context, person, kind string, asOf time.Time, count int64) error {
	if asOf.Equal(k.late) {
		close(k.began)
		<-k.release
		ctx = context.WithoutCancel(ctx)
	}
	return k.Keeper.KeepMemberKind(ctx, person, kind, asOf, count)
}

func TestALateWriteDoesNotReplaceANewerAnswer(t *testing.T) {
	st := storetest.Open(t)
	t1 := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Second)
	dispatch := &personScript{}
	server := httptest.NewServer(dispatch)
	t.Cleanup(server.Close)
	keeper := &lateKeeper{Keeper: st, late: t1, began: make(chan struct{}), release: make(chan struct{})}
	free := sync.OnceFunc(func() { close(keeper.release) })
	t.Cleanup(free)
	r := newKeptRig(server.URL, "token", keeper)

	dispatch.answer(projectaccess.MemberFull, t1)
	first := make(chan error, 1)
	go func() {
		_, err := r.client.MemberKind(testwait.Context(t), keptAda)
		first <- err
	}()
	testwait.Receive(t, "the write of the older answer to begin", keeper.began)
	dispatch.answer(projectaccess.MemberRestricted, t2)
	r.clock.advance(time.Second)
	if kind, err := r.client.MemberKind(projectaccess.Fresh(t.Context()), keptAda); err != nil || kind != projectaccess.MemberRestricted {
		t.Fatalf("MemberKind asked afresh = %q, %v; want restricted", kind, err)
	}
	free()
	if err := testwait.Receive(t, "the older answer", first); err != nil {
		t.Fatal(err)
	}
	r.awaitKept(t)

	if asOf := keptKind(t, st, keptAda, projectaccess.MemberRestricted, "the older answer's late write"); !asOf.Equal(t2) {
		t.Fatalf("the kept kind rests on %v; want the newer answer's %v", asOf, t2)
	}
	dispatch.down()
	r.clock.advance(projectaccess.CacheTTL)
	r.refused(t, keptAda, "while Dispatch is down after the older answer's late write")
}

func TestAwaitKeptWaitsForTheAnswersHandedOutFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dispatch := &personScript{}
		dispatch.answer("full", time.Now())
		r := scriptedRig(dispatch, &hangingKeeper{})
		for _, person := range []string{keptAda, keptCarol} {
			asked := time.Now()
			if took := r.answeredAfter(t, person, projectaccess.MemberFull); took != 0 {
				t.Fatalf("%s was answered after %s; want at once, whether or not an earlier wait gave up", person, took)
			}
			short, cancel := context.WithTimeout(t.Context(), oneWrite/2)
			err := r.client.AwaitKept(short)
			cancel()
			if took := time.Since(asked); !errors.Is(err, context.DeadlineExceeded) || took != oneWrite/2 {
				t.Fatalf("AwaitKept with half a write's time = %v after %s; want its context's end after %s", err, took, oneWrite/2)
			}
			r.awaitKept(t)
			if took := time.Since(asked); took != oneWrite {
				t.Fatalf("AwaitKept returned %s after the hand-out; want %s, when the write is over", took, oneWrite)
			}
		}
	})
	for name, client := range map[string]*projectaccess.Client{
		"no client":               nil,
		"a client with no keeper": projectaccess.New("http://dispatch.test", projectaccesstest.StaticAccount("token"), nil),
	} {
		if err := client.AwaitKept(t.Context()); err != nil {
			t.Errorf("AwaitKept of %s = %v; want nil", name, err)
		}
	}
}
