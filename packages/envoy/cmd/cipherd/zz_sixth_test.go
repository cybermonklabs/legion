//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	listedPath = "--at-path"
	listedLink = "--at-link-sha256"
)

func digestOf(link string) string {
	sum := sha256.Sum256([]byte(link))
	return hex.EncodeToString(sum[:])
}

type heldRequest struct {
	url               string
	arrived, released chan struct{}
	mu                sync.Mutex
	puts              int
}

func (h *heldRequest) all() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.puts
}

func holdsItsFirst(t *testing.T, target string, holds, after bool) *heldRequest {
	t.Helper()
	to, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(to)
	proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
	h := &heldRequest{arrived: make(chan struct{}), released: make(chan struct{})}
	waits := func() {
		close(h.arrived)
		select {
		case <-h.released:
		case <-t.Context().Done():
		}
	}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPut {
			proxy.ServeHTTP(w, request)
			return
		}
		h.mu.Lock()
		h.puts++
		first := h.puts == 1
		h.mu.Unlock()
		body, _ := io.ReadAll(request.Body)
		late := request.Clone(context.WithoutCancel(request.Context()))
		late.Body = io.NopCloser(bytes.NewReader(body))
		if holds && first && !after {
			waits()
		}
		answer := httptest.NewRecorder()
		proxy.ServeHTTP(answer, late)
		if holds && first && after {
			waits()
		}
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(service.Close)
	h.url = service.URL
	return h
}

func TestZARepairFromAList(t *testing.T) {
	s := newRestoreStand(t, newMoveStand(t))
	hub := s.moveStand.hub
	s.at("").KeepsLists(t)
	side := s.at("ses_any").NewSide(t, s.log)
	side.SessionRecords(t)
	side.Draws("", 0)
	first, moves := uint64(1), 0
	moved := func(t *testing.T, name string) *lostPath {
		t.Helper()
		moves++
		l := s.loses(t, name, "native", 1, moveID(moves)).movedAtTheSignIn(t)
		side.Hub = l.hub
		m := s.moverOf(l.login)
		list := side.States(1, 0, listentry.List{Topics: []string{l.hub.Follows}, CameBy: &first, From: &listentry.Position{LogID: side.LogName(), LogSeq: 1}})
		side.ServesSince(list, m.mail(t, "finished on native"), m.mail(t, "waits on native"))
		return l
	}
	damaged := func(t *testing.T, name string) (id, link string) {
		t.Helper()
		l := moved(t, name)
		s.damages(t, l.hub.ID)
		return l.hub.ID, s.linkOf(t, l.hub.ID)
	}
	service := newLinkService(t, s.signIn)
	listed := func(id, path, link string) []string {
		return []string{id, listedPath, path, listedLink, digestOf(link)}
	}
	unchanged := func(t *testing.T, id, link, record string) {
		t.Helper()
		if now := s.linkOf(t, id); now != link {
			t.Errorf("the link of %s changed", id)
		}
		if raw := s.rawRecord(t, id); raw != record {
			t.Errorf("the record of %s changed from %.80s to %.200s", id, record, raw)
		}
	}
	inOrder := func(t *testing.T, id string) {
		t.Helper()
		if record, err := s.recordOf(id); err != nil || record.State != native.TransferClosed || record.Change == nil || record.Change.Side != native.SideNative {
			t.Errorf("the record of %s is not in order: %+v, %v", id, record, err)
		}
	}

	t.Run("the values are right", func(t *testing.T) {
		id, link := damaged(t, "right")
		service.fails(nil)
		if run := s.asksForLinks(t, "check, the values are right", hub, service.url, nil, append(listed(id, "native", link), "--check")...); run.code != 0 {
			t.Errorf("the dry run ended with %d", run.code)
		}
		unchanged(t, id, link, "{")
		run := s.asksForLinks(t, "the values are right", hub, service.url, nil, listed(id, "native", link)...)
		if asked, took := service.counts(); run.code != 0 || asked != 1 || took != 1 || s.linkOf(t, id) == link {
			t.Errorf("exit %d, %d requests, %d new links, want 0, 1, 1 and another link", run.code, asked, took)
		}
		inOrder(t, id)
		now, record := s.linkOf(t, id), s.rawRecord(t, id)
		again := s.asksForLinks(t, "the same list once the record is in order", hub, service.url, nil, listed(id, "native", link)...)
		if again.code != 0 || !strings.Contains(again.out, "in order") {
			t.Errorf("a record in order ended with %d: %s", again.code, again.out)
		}
		unchanged(t, id, now, record)
	})

	t.Run("the values differ at the first reading", func(t *testing.T) {
		id, link := damaged(t, "differs")
		other := strings.Repeat("a", 64)
		for name, args := range map[string][]string{"another link": listed(id, "native", other), "another path": listed(id, "legacy", link)} {
			service.fails(nil)
			for _, more := range [][]string{nil, {"--check"}} {
				if run := s.asksForLinks(t, name, hub, service.url, nil, append(args, more...)...); run.code != 1 || !strings.Contains(run.out, "not_as_listed") || !strings.Contains(run.out, "Nothing was written") {
					t.Errorf("%s %v: it ended with %d: %s", name, more, run.code, run.out)
				}
			}
			if asked, _ := service.counts(); asked != 0 {
				t.Errorf("%s: %d requests for a new link, want none", name, asked)
			}
			unchanged(t, id, link, "{")
		}
	})

	t.Run("the flags that do not go together", func(t *testing.T) {
		id, link := damaged(t, "flags")
		service.fails(nil)
		for _, args := range [][]string{
			{id, listedPath, "native"}, {id, listedLink, digestOf(link)}, {"--all", listedPath, "native", listedLink, digestOf(link)},
			{id, listedPath, "", listedLink, ""}, {id, listedPath, "native", listedLink, ""}, {id, listedPath, "elsewhere", listedLink, digestOf(link)}, {id, listedPath, "native", listedLink, "short"},
		} {
			if run := s.asksForLinks(t, "flags that do not go together", hub, service.url, nil, args...); run.code == 0 {
				t.Errorf("%q ended with 0: %s", args, run.out)
			}
		}
		if asked, _ := service.counts(); asked != 0 {
			t.Errorf("%d requests for a new link, want none", asked)
		}
		unchanged(t, id, link, "{")
	})

	t.Run("the link itself stands where its digest belongs", func(t *testing.T) {
		id, link := damaged(t, "linkgiven")
		service.fails(nil)
		for _, args := range [][]string{{id, listedPath, "native", listedLink, link}, {id, listedPath, "native", listedLink, link + "x"}} {
			run := s.asksForLinks(t, "the link itself stands where its digest belongs", hub, service.url, nil, args...)
			if run.code == 0 || strings.Contains(run.out+run.errout, link) {
				t.Errorf("it ended with %d, and its output names the link: %t", run.code, strings.Contains(run.out+run.errout, link))
			}
		}
		if asked, _ := service.counts(); asked != 0 {
			t.Errorf("%d requests for a new link, want none", asked)
		}
		unchanged(t, id, link, "{")
	})

	t.Run("an agent without a stored path", func(t *testing.T) {
		const id = "ses_nostoredpath"
		s.damages(t, id)
		service.fails(nil)
		for _, path := range []string{"native", "legacy"} {
			run := s.asksForLinks(t, "an agent without a stored path", hub, service.url, nil, listed(id, path, strings.Repeat("c", 64))...)
			if run.code == 0 || !strings.Contains(run.out, "Nothing was written") {
				t.Errorf("listed on %s it ended with %d: %s", path, run.code, run.out)
			}
		}
		if asked, _ := service.counts(); asked != 0 {
			t.Errorf("%d requests for a new link, want none", asked)
		}
		if raw := s.rawRecord(t, id); raw != "{" {
			t.Errorf("the record changed to %.200s", raw)
		}
	})

	t.Run("the answer is lost, and the same list starts again", func(t *testing.T) {
		id, link := damaged(t, "lostanswer")
		service.fails(&linkFault{name: "the answer is lost once", forward: true, answer: losesIt})
		if run := s.asksForLinks(t, "the answer is lost", hub, service.url, nil, listed(id, "native", link)...); run.code == 0 {
			t.Errorf("the run whose answer was lost ended with 0")
		}
		now := s.linkOf(t, id)
		if now == link {
			t.Errorf("the service wrote no new link")
		}
		for range 2 {
			if run := s.asksForLinks(t, "the same list again", hub, service.url, nil, listed(id, "native", link)...); run.code != 1 || !strings.Contains(run.out, "not_as_listed") {
				t.Errorf("the same list again ended with %d: %s", run.code, run.out)
			}
		}
		if asked, took := service.counts(); asked != 1 || took != 1 {
			t.Errorf("%d requests and %d new links in all, want 1 and 1", asked, took)
		}
		unchanged(t, id, now, "{")
		service.fails(nil)
		if run := s.asksForLinks(t, "a new list", hub, service.url, nil, listed(id, "native", now)...); run.code != 0 {
			t.Errorf("a new list ended with %d", run.code)
		}
		if _, took := service.counts(); took != 1 {
			t.Errorf("a new list made %d new links, want 1", took)
		}
		inOrder(t, id)
	})

	for _, after := range []bool{false, true} {
		name := map[bool]string{false: "the first request is on its way", true: "the first answer is on its way"}[after]
		t.Run(name+" when the same list starts again", func(t *testing.T) {
			id, link := damaged(t, map[bool]string{false: "inflight", true: "answerinflight"}[after])
			service.fails(nil)
			held := holdsItsFirst(t, service.url, true, after)
			ended := make(chan linkRun, 1)
			go func() {
				ended <- s.asksForLinks(t, name+": the first run", hub, held.url, nil, listed(id, "native", link)...)
			}()
			select {
			case <-held.arrived:
			case run := <-ended:
				t.Fatalf("the first run made no request and ended with %d: %s", run.code, run.out)
			}
			second := s.asksForLinks(t, name+": the second run", hub, service.url, nil, listed(id, "native", link)...)
			between := s.linkOf(t, id)
			close(held.released)
			one := <-ended
			asked, took := service.counts()
			t.Logf("RESULT %s: the first run ended with %d, the second with %d; %d requests, %d new links in all", name, one.code, second.code, asked, took)
			if took != 1 || s.linkOf(t, id) != between || between == link {
				t.Errorf("%s: %d new links in all, want 1, and none after the second run ended", name, took)
			}
			if one.code == 0 && second.code == 0 && !strings.Contains(one.out+second.out, "in order") {
				t.Errorf("%s: both runs say that they repaired it", name)
			}
		})
	}

	t.Run("an open move whose link is not the listed one", func(t *testing.T) {
		l := moved(t, "openmove")
		id, link, now := l.hub.ID, s.linkOf(t, l.hub.ID), time.Now().UTC()
		closed := closedRecord(t, s.log, id, l.transfer, native.SideNative, 1)
		before, err := native.DecodeTransfer(closed)
		if err != nil {
			t.Fatal(err)
		}
		change := *before.Change
		change.Link = link
		opened, err := native.EncodeTransfer(native.Transfer{
			State: native.TransferOpen, SessionID: id, TransferID: moveID(9101), To: native.SideLegacy, OpenedAt: now, Run: moveID(9102), Log: s.log,
			Step: native.TransferStepAsk, StepSince: now, PathLink: link, Request: &native.TransferRequest{To: native.SideLegacy, After: link}, Change: &change,
		})
		if err != nil {
			t.Fatal(err)
		}
		l.hub.Put(t, native.TransfersBucket, opened)
		service.fails(nil)
		counts := holdsItsFirst(t, service.url, false, false)
		if run := s.asksForLinks(t, "an open move, another link listed", hub, counts.url, nil, listed(id, "native", strings.Repeat("b", 64))...); run.code == 0 {
			t.Errorf("it ended with 0: %s", run.out)
		}
		if puts := counts.all(); puts != 0 {
			t.Errorf("%d requests that change the path or the link, want none", puts)
		}
		unchanged(t, id, link, string(opened))
	})

	t.Run("a repair that goes on as a move", func(t *testing.T) {
		l := moved(t, "goeson")
		l.login.requireAdmittedOn(t, string(native.SideNative))
		testwait.Pause(8 * time.Second)
		l.move(t, l.hub.ID, pathAsked{Transfer: moveID(9201), From: string(native.SideNative), To: string(native.SideLegacy)})
		id := l.hub.ID
		s.damages(t, id)
		link := s.linkOf(t, id)
		service.fails(nil)
		counts := holdsItsFirst(t, service.url, false, false)
		stop := make(chan struct{})
		timer := time.AfterFunc(3*time.Minute, func() { close(stop) })
		defer timer.Stop()
		run := s.asksForLinks(t, "a repair that goes on as a move", hub, counts.url, stop, listed(id, "legacy", link)...)
		asked, took := service.counts()
		changes, _ := s.readPath(t, s.brokers[0], id)["changes"].([]any)
		t.Logf("RESULT a repair that goes on as a move: exit %d; %d requests of any kind, %d for a new link, %d new links; %d changes of the path; the record %.300s", run.code, counts.all(), asked, took, len(changes), s.rawRecord(t, id))
		if counts.all() != 1 || took != 1 || len(changes) != 2 {
			t.Errorf("a repair that goes on as a move made %d requests, %d new links, and the path has %d changes, want 1, 1 and the 2 from before", counts.all(), took, len(changes))
		}
	})
}
