package follow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type pipeListener struct {
	conns chan net.Conn
	over  chan struct{}
	once  sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.over:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.over) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "the program", Net: "pipe"} }

type posted struct {
	at   time.Duration
	body string
}

type rig struct {
	t      *testing.T
	begin  time.Time
	h      *handover
	stop   context.CancelFunc
	ended  chan error
	answer func(w http.ResponseWriter, r *http.Request, n int)

	mu      sync.Mutex
	isDown  bool
	got     []posted
	open    int
	mostOne bool
	handled []string
	putOff  []string
	lines   []string
	taken   uint64
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, begin: time.Now(), ended: make(chan error, 1), mostOne: true, answer: func(http.ResponseWriter, *http.Request, int) {}}
	listener := &pipeListener{conns: make(chan net.Conn), over: make(chan struct{})}
	server := &http.Server{Handler: http.HandlerFunc(r.serve)}
	go func() { _ = server.Serve(listener) }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		r.mu.Lock()
		isDown := r.isDown
		r.mu.Unlock()
		if isDown {
			return nil, errors.New("connection refused")
		}
		ours, theirs := net.Pipe()
		select {
		case listener.conns <- theirs:
			return ours, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	r.h = newHandover("http://localhost:8080/push", transport, clock.Real(), func(line string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, line)
	})
	ctx, stop := context.WithCancel(t.Context())
	r.stop = stop
	go func() { r.ended <- r.h.run(ctx) }()
	t.Cleanup(func() {
		stop()
		transport.CloseIdleConnections()
		_ = server.Close()
	})
	return r
}

func (r *rig) serve(w http.ResponseWriter, q *http.Request) {
	body, err := io.ReadAll(q.Body)
	if err != nil || q.Method != http.MethodPost || q.Header.Get("Content-Type") != "application/json" || q.URL.Path != "/push" {
		r.t.Errorf("the program got %s %s of the type %q (%v)", q.Method, q.URL, q.Header.Get("Content-Type"), err)
	}
	r.mu.Lock()
	r.got = append(r.got, posted{time.Since(r.begin), string(body)})
	r.open++
	r.mostOne = r.mostOne && r.open == 1
	n := len(r.got)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.open--
	}()
	r.answer(w, q, n)
}

func (r *rig) item(name string) *item {
	note := func(all *[]string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		*all = append(*all, name)
	}
	i := &item{topic: "notifications.acme." + name, eventID: "id-" + name, project: "ACME", body: []byte(name), putOffs: r.taken}
	i.handled = func() { note(&r.handled) }
	i.putOff = func() uint64 {
		note(&r.putOff)
		if !i.isAlone {
			r.taken++
		}
		return r.taken
	}
	return i
}

func (r *rig) adds(names ...string) {
	for _, name := range names {
		r.h.add(r.item(name))
	}
}

func (r *rig) bodies() (all []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.got {
		all = append(all, p.body)
	}
	return all
}

func (r *rig) wants(what string, got, want []string) {
	r.t.Helper()
	if !slices.Equal(got, want) {
		r.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func (r *rig) ends() (handled, putOff []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.handled), slices.Clone(r.putOff)
}

func TestHandover_PostsOneAfterTheOtherInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		release := make(chan int)
		r.answer = func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(<-release) }
		r.adds("one", "two", "three")
		for i, status := range []int{http.StatusOK, http.StatusNoContent, 299} {
			synctest.Wait()
			names := []string{"one", "two", "three"}
			r.wants("posted while the program has not answered", r.bodies(), names[:i+1])
			handled, _ := r.ends()
			r.wants("handled while the program has not answered", handled, names[:i])
			release <- status
		}
		synctest.Wait()
		handled, putOff := r.ends()
		r.wants("handled", handled, []string{"one", "two", "three"})
		r.wants("put off", putOff, nil)
		if !r.mostOne {
			t.Error("two POSTs were open at one time")
		}
	})
}

func TestHandover_AnyOtherAnswerOrNoneBringsTheSameMessageAgain(t *testing.T) {
	status := func(code int) func(*rig) {
		return func(r *rig) {
			r.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
				w.Header().Set("Location", "/elsewhere")
				if n == 1 {
					w.WriteHeader(code)
				}
			}
		}
	}
	for name, run := range map[string]struct {
		fails func(*rig)
		again time.Duration
		posts []string
	}{
		"500":                        {fails: status(http.StatusInternalServerError), again: time.Second},
		"404":                        {fails: status(http.StatusNotFound), again: time.Second},
		"302, which is not followed": {fails: status(http.StatusFound), again: time.Second},
		"307, which is not followed": {fails: status(http.StatusTemporaryRedirect), again: time.Second},
		"the connection breaks": {fails: func(r *rig) {
			r.answer = func(_ http.ResponseWriter, _ *http.Request, n int) {
				if n == 1 {
					panic(http.ErrAbortHandler)
				}
			}
		}, again: time.Second},
		"no answer": {fails: func(r *rig) {
			r.answer = func(_ http.ResponseWriter, q *http.Request, n int) {
				if n == 1 {
					<-q.Context().Done()
				}
			}
		}, again: answerWithin + time.Second},
		"the program is not there": {fails: func(r *rig) {
			r.isDown = true
			time.AfterFunc(500*time.Millisecond, func() {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.isDown = false
			})
		}, again: time.Second, posts: []string{"one", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				run.fails(r)
				r.adds("one", "two")
				time.Sleep(run.again - time.Millisecond)
				synctest.Wait()
				if handled, _ := r.ends(); len(handled) != 0 {
					t.Errorf("%q is handled before any 2xx", handled)
				}
				time.Sleep(2 * time.Millisecond)
				synctest.Wait()
				want := run.posts
				if want == nil {
					want = []string{"one", "one", "two"}
				}
				r.wants("posted", r.bodies(), want)
				handled, putOff := r.ends()
				r.wants("handled", handled, []string{"one", "two"})
				r.wants("put off", putOff, nil)
			})
		})
	}
}

func TestHandover_ThePausesGrowUpToAMinuteAndBeginAnewForTheNextMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
			if n != 9 {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}
		r.adds("one", "two")
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		var pauses []time.Duration
		for i := 1; i < len(r.got) && i < 12; i++ {
			pauses = append(pauses, (r.got[i].at - r.got[i-1].at).Round(time.Millisecond))
		}
		want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute, 0, time.Second, 2 * time.Second}
		if !slices.Equal(pauses, want) {
			t.Errorf("the pauses between the POSTs are %v, want %v", pauses, want)
		}
	})
}

func TestHandover_NamesAMessageThatTheProgramKeepsRefusing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		refuses := true
		r.answer = func(w http.ResponseWriter, _ *http.Request, _ int) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if refuses {
				w.WriteHeader(http.StatusTeapot)
			}
		}
		lines := func() string {
			r.mu.Lock()
			defer r.mu.Unlock()
			return strings.Join(r.lines, "\n")
		}
		r.adds("one", "two", "three")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := lines(); got != "" {
			t.Errorf("after two refusals the command says %q, want nothing yet", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		for _, part := range []string{"id-one", "notifications.acme.one", "418", "3 times", "2 behind it"} {
			if got := lines(); !strings.Contains(got, part) {
				t.Errorf("after three refusals the command says %q, want %q in it", got, part)
			}
		}
		said := len(r.lines)
		time.Sleep(9 * time.Minute)
		synctest.Wait()
		if got := lines(); len(r.lines) != said {
			t.Errorf("within ten minutes the command says more: %q", got)
		}
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		if got := lines(); len(r.lines) != said+1 {
			t.Errorf("after ten minutes the command does not name the message once more: %q", got)
		}
		r.mu.Lock()
		refuses = false
		r.mu.Unlock()
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := r.lines[len(r.lines)-1]; !strings.Contains(got, "id-one") || !strings.Contains(got, "taken") {
			t.Errorf("once the program takes the message the command says %q", got)
		}
	})
}

func TestHandover_AGapOfAListGoesBeforeEachMessageThatWasNotPostedYet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}
		r.adds("one", "two")
		time.Sleep(time.Millisecond)
		synctest.Wait()
		r.h.addNext(r.item("gap"))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		r.wants("posted", r.bodies(), []string{"one", "one", "gap", "two"})
	})
}

func TestHandover_AsksBeforeEachPostWhetherTheMessageMayGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		replaced := errors.New("a newer copy runs")
		var asked []string
		may := make(chan error)
		r.h.mayGo = func(ctx context.Context, topic string) error {
			r.mu.Lock()
			asked = append(asked, topic)
			r.mu.Unlock()
			select {
			case err := <-may:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		r.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}
		r.adds("one", "two")
		synctest.Wait()
		r.wants("posted before the answer", r.bodies(), nil)
		may <- nil
		time.Sleep(time.Second)
		may <- nil
		synctest.Wait()
		r.wants("posted", r.bodies(), []string{"one", "one"})
		may <- replaced
		synctest.Wait()
		if err := <-r.ended; !errors.Is(err, replaced) {
			t.Errorf("the hand-over ends with %v, want %v", err, replaced)
		}
		r.wants("asked for", asked, []string{"notifications.acme.one", "notifications.acme.one", "notifications.acme.two"})
		handled, putOff := r.ends()
		r.wants("handled", handled, []string{"one"})
		r.wants("put off", putOff, []string{"two"})
	})
}

func TestHandover_AStopLetsTheOpenPostEndAndPutsTheRestOffFromTheEnd(t *testing.T) {
	for name, run := range map[string]struct {
		answersAfter time.Duration
		ends         time.Duration
		handled      []string
		putOff       []string
	}{
		"the program answers in time":  {answersAfter: time.Second, ends: time.Second, handled: []string{"one"}, putOff: []string{"three", "two"}},
		"the program answers too late": {answersAfter: time.Minute, ends: lastAnswerWithin, putOff: []string{"three", "two", "one"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.answer = func(_ http.ResponseWriter, q *http.Request, _ int) {
					select {
					case <-time.After(run.answersAfter):
					case <-q.Context().Done():
					}
				}
				r.adds("one", "two", "three")
				synctest.Wait()
				r.stop()
				stopped := time.Now()
				if err := <-r.ended; err != nil {
					t.Errorf("the hand-over ends with %v, want no error at a stop", err)
				}
				if took := time.Since(stopped); took != run.ends {
					t.Errorf("the stop took %v, want %v", took, run.ends)
				}
				r.adds("late")
				handled, putOff := r.ends()
				r.wants("handled", handled, run.handled)
				r.wants("put off", putOff, append(run.putOff, "late"))
				r.wants("posted", r.bodies(), []string{"one"})
			})
		})
	}
}

func TestHandover_AStopDuringAPauseEndsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.answer = func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusBadGateway) }
		r.adds("one")
		time.Sleep(10 * time.Second)
		stopped := time.Now()
		r.stop()
		if err := <-r.ended; err != nil || time.Since(stopped) != 0 {
			t.Errorf("the hand-over ends with %v after %v, want at once and without an error", err, time.Since(stopped))
		}
		_, putOff := r.ends()
		r.wants("put off", putOff, []string{"one"})
	})
}

func TestHandover_TakesBackTheMessagesOfAProjectAndAllBehindThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.answer = func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusInternalServerError) }
		of := func(project, name string, isAlone bool) *item {
			i := r.item(name)
			i.project, i.isAlone = project, isAlone
			return i
		}
		r.h.add(of("ACME", "one", false))
		r.h.add(of("ACME", "two", false))
		r.h.add(of("OPS", "three", false))
		r.h.add(of("ACME", "given again", true))
		r.h.add(of("ACME", "four", false))
		given := of("ACME", "given before the put-offs", false)
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()

		r.h.takeBack("OPS")
		_, putOff := r.ends()
		r.wants("put off for OPS", putOff, []string{"four", "three"})
		r.h.add(given)
		_, putOff = r.ends()
		r.wants("put off with what was given before", putOff, []string{"four", "three", "given before the put-offs"})

		r.answer = func(http.ResponseWriter, *http.Request, int) {}
		r.h.takeBack("ACME")
		_, putOff = r.ends()
		r.wants("put off for ACME", putOff[3:], []string{"given again", "two", "one"})
		r.h.add(of("OPS", "five", false))
		synctest.Wait()
		r.wants("posted, the pause of a message that was taken back not waited out", r.bodies(), []string{"one", "five"})
		handled, _ := r.ends()
		r.wants("handled", handled, []string{"five"})
	})
}

func TestHandover_AMessageThatWasTakenBackDuringItsPostIsNotHandled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.answer = func(http.ResponseWriter, *http.Request, int) { time.Sleep(time.Second) }
		r.adds("one", "two")
		synctest.Wait()
		r.h.takeBack("ACME")
		r.adds("one", "two")
		time.Sleep(time.Minute)
		synctest.Wait()
		r.wants("posted", r.bodies(), []string{"one", "one", "two"})
		handled, putOff := r.ends()
		r.wants("handled", handled, []string{"one", "two"})
		r.wants("put off", putOff, []string{"two", "one"})
		if !r.mostOne {
			t.Error("two POSTs were open at one time")
		}
	})
}

func (p posted) String() string { return fmt.Sprintf("%v %s", p.at, cmp.Or(p.body, "nothing")) }
