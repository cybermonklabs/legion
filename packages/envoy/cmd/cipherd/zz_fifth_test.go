//go:build unix

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type linkFault struct {
	name    string
	every   bool
	forward bool
	answer  func(w http.ResponseWriter)
}

func losesIt(http.ResponseWriter) { panic(http.ErrAbortHandler) }

type linkService struct {
	url         string
	mu          sync.Mutex
	asked, took int
	fault       *linkFault
	reached     chan struct{}
}

func (l *linkService) counts() (asked, took int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked, l.took
}

func (l *linkService) fails(fault *linkFault) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked, l.took, l.fault, l.reached = 0, 0, fault, make(chan struct{})
}

func newLinkService(t *testing.T, signIn string) *linkService {
	t.Helper()
	target, err := url.Parse(signIn)
	if err != nil {
		t.Fatal(err)
	}
	l := &linkService{reached: make(chan struct{})}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPut {
			proxy.ServeHTTP(w, request)
			return
		}
		body, _ := io.ReadAll(request.Body)
		sends := func() *httptest.ResponseRecorder {
			again, answer := request.Clone(context.WithoutCancel(request.Context())), httptest.NewRecorder()
			again.Body = io.NopCloser(bytes.NewReader(body))
			proxy.ServeHTTP(answer, again)
			return answer
		}
		if !bytes.Contains(body, []byte(`"from":"any"`)) {
			request.Body = io.NopCloser(bytes.NewReader(body))
			proxy.ServeHTTP(w, request)
			return
		}
		l.mu.Lock()
		l.asked++
		fault, first, reached := l.fault, l.asked == 1, l.reached
		l.mu.Unlock()
		hits := fault != nil && (first || fault.every)
		if hits && !fault.forward {
			fault.answer(w)
			return
		}
		if hits && fault.name == "another request first" {
			t.Logf("the other request got %d", sends().Code)
		}
		answer := sends()
		if answer.Code == http.StatusOK {
			l.mu.Lock()
			l.took++
			l.mu.Unlock()
		}
		t.Logf("%s: a request for a new link: the service answered %d; the fault %v hits %v", time.Now().UTC().Format(time.TimeOnly), answer.Code, fault != nil, hits)
		if hits && fault.name == "the run is killed" {
			close(reached)
			<-t.Context().Done()
			panic(http.ErrAbortHandler)
		}
		if hits && fault.answer != nil {
			fault.answer(w)
			return
		}
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(service.Close)
	l.url = service.URL
	return l
}

var namesALink = regexp.MustCompile(`[0-9a-f]{64}`)

type linkRun struct {
	code        int
	out, errout string
}

func (s *restoreStand) asksForLinks(t *testing.T, name, hub, signIn string, killed <-chan struct{}, args ...string) linkRun {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Minute)
	defer stop()
	var out, errout bytes.Buffer
	c := exec.CommandContext(ctx, cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"}),
		slices.Concat([]string{"session", "repair"}, args, []string{"--servers", hub, "--sign-in-url", signIn, "--token-file", s.token, "--operator-token-file", s.operator})...)
	c.Stdout, c.Stderr = &out, &errout
	began := time.Now()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	if killed != nil {
		go func() {
			select {
			case <-killed:
				_ = c.Process.Kill()
			case <-ended:
			}
		}()
	}
	_ = c.Wait()
	close(ended)
	t.Logf("RESULT %s: repair %s: exit %d after %s: %s", name, strings.Join(args, " "), c.ProcessState.ExitCode(), time.Since(began).Round(time.Millisecond), oneLine(out.String()))
	t.Logf("%s: progress: %.1500s", name, oneLine(errout.String()))
	for _, names := range namesALink.FindAllString(out.String()+errout.String(), -1) {
		if !slices.Contains(args, names) {
			t.Errorf("%s: the output names a link, %.8s…", name, names)
		}
	}
	return linkRun{c.ProcessState.ExitCode(), out.String(), errout.String()}
}

func (s *restoreStand) linkOf(t *testing.T, id string) string {
	t.Helper()
	link, _ := s.readPath(t, s.brokers[0], id)["link"].(string)
	if link == "" {
		t.Errorf("%s has no link", id)
	}
	return link
}

func TestZANewLinkIsAskedForOnce(t *testing.T) {
	s := newRestoreStand(t, newMoveStand(t))
	hub := s.moveStand.hub
	s.at("").KeepsLists(t)
	side := s.at("ses_any").NewSide(t, s.log)
	side.SessionRecords(t)
	side.Draws("", 0)
	first, moves := uint64(1), 0
	damaged := func(t *testing.T, name string) string {
		t.Helper()
		moves++
		l := s.loses(t, name, "native", 1, moveID(moves)).movedAtTheSignIn(t)
		side.Hub = l.hub
		m := s.moverOf(l.login)
		list := side.States(1, 0, listentry.List{Topics: []string{l.hub.Follows}, CameBy: &first, From: &listentry.Position{LogID: side.LogName(), LogSeq: 1}})
		side.ServesSince(list, m.mail(t, "finished on native"), m.mail(t, "waits on native"))
		s.damages(t, l.hub.ID)
		return l.hub.ID
	}
	service := newLinkService(t, s.signIn)
	repaired := func(t *testing.T, id string) {
		t.Helper()
		if record, err := s.recordOf(id); err != nil || record.State != native.TransferClosed || record.Change == nil || record.Change.Side != native.SideNative {
			t.Errorf("the record of %s is not in order at the end: %+v, %v", id, record, err)
		}
	}

	id := damaged(t, "nofault")
	before := s.linkOf(t, id)
	service.fails(nil)
	run := s.asksForLinks(t, "no fault", hub, service.url, nil, id)
	if asked, took := service.counts(); run.code != 0 || asked != 1 || took != 1 || s.linkOf(t, id) == before {
		t.Errorf("no fault: exit %d, %d requests, %d new links, want 0, 1, 1 and another link", run.code, asked, took)
	}
	repaired(t, id)

	faults := []linkFault{
		{name: "the answer is lost once", forward: true, answer: losesIt},
		{name: "every answer is lost", every: true, forward: true, answer: losesIt},
		{name: "503 after the write", forward: true, answer: func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }},
		{name: "429 after the write", forward: true, answer: func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}},
		{name: "an answer without a link", forward: true, answer: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"path":"native"}`)
		}},
		{name: "the request never arrives", answer: losesIt},
		{name: "another request first", forward: true},
		{name: "the run is killed", forward: true},
	}
	for i := range faults {
		fault := &faults[i]
		id := damaged(t, "fault"+string(rune('a'+i)))
		t.Run(fault.name, func(t *testing.T) {
			before := s.linkOf(t, id)
			service.fails(fault)
			var killed <-chan struct{}
			if fault.name == "the run is killed" {
				killed = service.reached
			}
			run := s.asksForLinks(t, fault.name, hub, service.url, killed, id)
			asked, took := service.counts()
			after := s.linkOf(t, id)
			wantsLinks := 1
			if !fault.forward || fault.name == "another request first" {
				wantsLinks = 0
			}
			t.Logf("RESULT %s: %d requests, %d new links by this run, the link changed: %v, the record: %.60s", fault.name, asked, took, after != before, s.rawRecord(t, id))
			if asked != 1 || took != wantsLinks {
				t.Errorf("%s: %d requests and %d new links, want 1 and %d", fault.name, asked, took, wantsLinks)
			}
			if run.code == 0 {
				t.Errorf("%s: the run ended with 0", fault.name)
			}
			if fault.name != "another request first" && strings.Contains(run.out, "Nothing was written") {
				t.Errorf("%s: it says that nothing was written:\n%s", fault.name, run.out)
			}
			if raw := s.rawRecord(t, id); raw != "{" {
				t.Errorf("%s: the run wrote the record: %s", fault.name, raw)
			}
			service.fails(nil)
			if check := s.asksForLinks(t, fault.name+", then the dry run", hub, service.url, nil, id, "--check"); check.code != 0 {
				t.Errorf("%s: the dry run ended with %d", fault.name, check.code)
			}
			if asked, _ := service.counts(); asked != 0 || s.linkOf(t, id) != after || s.rawRecord(t, id) != "{" {
				t.Errorf("%s: the dry run asked %d times for a link, or wrote", fault.name, asked)
			}
			if again := s.asksForLinks(t, fault.name+", then the command again", hub, service.url, nil, id); again.code != 0 {
				t.Errorf("%s: the command again ended with %d", fault.name, again.code)
			}
			if asked, took := service.counts(); asked != 1 || took != 1 {
				t.Errorf("%s: the command again made %d requests and %d new links, want 1 and 1", fault.name, asked, took)
			}
			repaired(t, id)
		})
	}

	t.Run("the record changes after the run closed it", func(t *testing.T) {
		id := damaged(t, "changesafter")
		writes := 0
		relay := testnats.StartPublishRewriteRelayOn(t, hub, movesRecords+id, func(data []byte) ([]byte, error) {
			if writes++; writes == 1 {
				return []byte("{"), nil
			}
			return data, nil
		})
		service.fails(nil)
		run := s.asksForLinks(t, "the record changes after the run closed it", relay.URL(), service.url, nil, id)
		asked, took := service.counts()
		t.Logf("RESULT the record changes after the run closed it: %d requests, %d new links, the record: %.60s", asked, took, s.rawRecord(t, id))
		if asked != 1 || took != 1 || run.code == 0 {
			t.Errorf("the record changes after the run closed it: exit %d, %d requests, %d new links, want an end that is not 0 after 1 and 1", run.code, asked, took)
		}
		service.fails(nil)
		if again := s.asksForLinks(t, "the record changed, then the command again", hub, service.url, nil, id); again.code != 0 {
			t.Errorf("after the record changed the command again ended with %d", again.code)
		}
		repaired(t, id)
	})

	t.Run("somebody opens a move after the run closed the record", func(t *testing.T) {
		id := damaged(t, "foreignmove")
		writes, foreign := 0, ""
		relay := testnats.StartPublishRewriteRelayOn(t, hub, movesRecords+id, func(data []byte) ([]byte, error) {
			if writes++; writes != 1 {
				return data, nil
			}
			closed, err := native.DecodeTransfer(data)
			if err != nil {
				t.Errorf("the first record the run wrote: %v", err)
				return data, nil
			}
			now, link := time.Now().UTC(), s.linkOf(t, id)
			opened, err := native.EncodeTransfer(native.Transfer{
				State: native.TransferOpen, SessionID: id, TransferID: moveID(9001), To: native.SideLegacy, OpenedAt: now, Run: moveID(9002), Log: closed.Log,
				Step: native.TransferStepAsk, StepSince: now, PathLink: link,
				Request: &native.TransferRequest{To: native.SideLegacy, After: link}, Change: closed.Change,
			})
			if err != nil {
				t.Errorf("the other writer's record: %v", err)
				return data, nil
			}
			foreign = string(opened)
			return opened, nil
		})
		service.fails(nil)
		run := s.asksForLinks(t, "somebody opens a move after the run closed the record", relay.URL(), service.url, nil, id)
		asked, took := service.counts()
		raw := s.rawRecord(t, id)
		if asked != 1 || took != 1 || run.code == 0 || foreign == "" || raw != foreign {
			t.Errorf("somebody opens a move: exit %d, %d requests, %d new links, and the record is\n%s\nwant an end that is not 0 after 1 and 1, and the other's record\n%s", run.code, asked, took, raw, foreign)
		}
		if path := s.readPath(t, s.brokers[0], id)["path"]; path != "native" {
			t.Errorf("somebody opens a move: the run went on with it: the path is %v", path)
		}
		s.damages(t, id)
		service.fails(nil)
		if again := s.asksForLinks(t, "once the other's move is gone", hub, service.url, nil, id); again.code != 0 {
			t.Errorf("once the other's move is gone the command ended with %d", again.code)
		}
		repaired(t, id)
	})

	t.Run("for all, the answer is lost once", func(t *testing.T) {
		id := damaged(t, "forall")
		beside := damaged(t, "forallbeside")
		service.fails(&faults[0])
		run := s.asksForLinks(t, "for all, the answer is lost once", hub, service.url, nil, "--all")
		asked, took := service.counts()
		if asked != 2 || took != 2 || run.code == 0 || strings.Count(run.out, "left ses_") != 1 {
			t.Errorf("for all, the answer is lost once: exit %d, %d requests, %d new links for two sessions, want an end that is not 0 after 2 and 2, and one session left:\n%s", run.code, asked, took, run.out)
		}
		t.Logf("RESULT for all, the answer is lost once: %d requests, %d new links", asked, took)
		service.fails(nil)
		if again := s.asksForLinks(t, "for all, again", hub, service.url, nil, "--all"); again.code != 0 {
			t.Errorf("for all, again ended with %d", again.code)
		}
		if asked, took := service.counts(); asked != 1 || took != 1 {
			t.Errorf("for all, again made %d requests and %d new links, want 1 and 1", asked, took)
		}
		repaired(t, beside)
		repaired(t, id)
	})
}
