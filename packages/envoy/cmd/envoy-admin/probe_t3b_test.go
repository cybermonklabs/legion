package main

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// readsUnknown answers each read of the path with unknown while on, after `after` reads that are answered well.
type readsUnknown struct {
	sync.Mutex
	on           bool
	after, heard int
}

func (u *readsUnknown) set(on bool, after int) {
	u.Lock()
	defer u.Unlock()
	u.on, u.after, u.heard = on, after, 0
}

func (u *readsUnknown) count() int {
	u.Lock()
	defer u.Unlock()
	return u.heard
}

func (u *readsUnknown) before(t *testing.T, s *moveStand) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.Lock()
		unknown := u.on && r.Method == http.MethodGet
		if unknown && u.after > 0 {
			u.after--
			unknown = false
		}
		if unknown {
			u.heard++
		}
		u.Unlock()
		if !unknown {
			s.signIn.ServeHTTP(w, r)
			return
		}
		s.signIn.Lock()
		path := s.signIn.Path
		s.signIn.Path = sessionmove.PathUnknown
		s.signIn.Unlock()
		s.signIn.ServeHTTP(w, r)
		s.signIn.Lock()
		s.signIn.Path = path
		s.signIn.Unlock()
	}))
	t.Cleanup(server.Close)
	s.address = server.URL
}

func TestProbeTheReadOfThePathSaysUnknownInAnOpenMove(t *testing.T) {
	t.Parallel()
	staysOpen := func(t *testing.T, s *moveStand, u *readsUnknown) {
		t.Helper()
		testwait.Until(t, "two reads of the path that say unknown", func() (int, bool) { n := u.count(); return n, n >= 2 || s.stored(t).State != native.TransferOpen })
		if record := s.stored(t); record.State != native.TransferOpen {
			t.Errorf("WRONG after %d reads that say unknown the record is %+v", u.count(), record)
		} else {
			t.Logf("after %d reads that say unknown the record is open at the step %s", u.count(), record.Step)
		}
		u.set(false, 0)
	}
	t.Run("forward, after the delete", func(t *testing.T) {
		t.Parallel()
		s, u := newMoveStand(t, ""), &readsUnknown{}
		u.before(t, s)
		name := livetest.FixedName(t)
		s.Consumer(t, name, 1, 1)
		run := s.start(t)
		testwait.Until(t, "the delete to be permitted", func() (native.Transfer, bool) {
			if s.numbers(t)[1] == 0 {
				return native.Transfer{}, false
			}
			record := s.stored(t)
			return record, record.Delete
		})
		u.set(true, 0)
		if err := s.JS.DeleteConsumer(bus.Stream, name); err != nil {
			t.Fatal(err)
		}
		staysOpen(t, s, u)
		result, progress, code := run.end(t)
		t.Logf("exit %d\n%s%s", code, progress, result)
		if record := s.stored(t); code != 0 || record.State != native.TransferClosed || record.Change == nil || record.Change.Side != native.SideNative {
			t.Errorf("WRONG at the end the record is %+v", record)
		}
	})
	for name, after := range map[string]int{"given up, at the first read": 0, "given up, at the second read": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, u := newMoveStand(t, ""), &readsUnknown{}
			u.before(t, s)
			s.Consumer(t, livetest.FixedName(t), 1, 1)
			s.signIn.Answers = func(request *sessionmove.Request) error {
				if request == nil {
					return nil
				}
				u.set(true, after)
				return &sessionmove.Refused{Code: "not_offered"}
			}
			run := s.start(t)
			testwait.Until(t, "the record", func() (uint64, bool) { n := s.numbers(t)[1]; return n, n > 0 })
			staysOpen(t, s, u)
			result, progress, code := run.end(t)
			t.Logf("exit %d\n%s%s", code, progress, result)
			if record := s.stored(t); code != 1 || record.State != native.TransferClosed || !record.Kept {
				t.Errorf("WRONG at the end the record is %+v", record)
			}
		})
	}
}

func TestProbeAWrongCallWritesNothing(t *testing.T) {
	t.Parallel()
	s := newMoveStand(t, "")
	base := []string{"session", "move", livetest.Session, "--to", "native", "--servers", s.servers, "--sign-in-url", s.address, "--token-file", s.token}
	for name, args := range map[string][]string{
		"a side that is none": slices.Replace(slices.Clone(base), 4, 5, "elsewhere"),
		"to legacy":           slices.Replace(slices.Clone(base), 4, 5, "legacy"),
		"no side":             slices.Delete(slices.Clone(base), 3, 5),
		"no session":          slices.Delete(slices.Clone(base), 2, 3),
	} {
		before, sent := s.numbers(t), s.sent()
		out, err := exec.Command(cmdtest.Build(t, "envoy-admin"), args...).CombinedOutput()
		exited, is := err.(*exec.ExitError)
		code := 0
		if is {
			code = exited.ExitCode()
		}
		t.Logf("%s: exit %d, numbers %v to %v, %d requests\n%s", name, code, before, s.numbers(t), s.sent()-sent, strings.SplitN(string(out), "\n", 2)[0])
		if s.numbers(t) != before || s.sent() != sent || code != sessionmove.ExitUsage && name != "to legacy" {
			t.Errorf("WRONG %s: exit %d, numbers %v to %v, %d requests", name, code, before, s.numbers(t), s.sent()-sent)
		}
	}
}
