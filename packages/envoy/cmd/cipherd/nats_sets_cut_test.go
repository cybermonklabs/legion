//go:build unix

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTodaysServersAloneFinishNothing ends rights whose connections are gone at today's servers, which are the
// only ones that the looks ask, while the same login could still stand on the new ones.
func TestTodaysServersAloneFinishNothing(t *testing.T) {
	t.Parallel()
	for name, restarts := range map[string]bool{"one process": false, "a restart in between": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStoppedCutStand(t, frozenBuild())
			native := newNativeHub(t, s.keys)
			native.start(t)
			settings := s.withEntries(twoLists()...)
			for process := range settings {
				settings[process] = append(settings[process], "BROKER_NATIVE_NATS_URLS="+native.url())
			}
			s.startCutting(t, settings...)
			url := s.hubs[0].URL()

			moving := s.session(t, "ses_moving")
			token, told, problem := moving.token(t, s.brokers[0])
			if told != "native" || problem != "" {
				t.Fatalf("the first token names the path %q and the problem %q, want native and none", told, problem)
			}
			pod := uuid.NewString()
			conns := map[string]*nats.Conn{"path": s.in(t, moving, url, token), "pod": requireServiceIn(t, url, s.podToken(t, pod), "the pod")}
			listed := s.twoListed(t, "ses_listed", url)
			listed.conn.Close()
			over := s.listIsOver(t, listed.name)
			listed.requireOtherRefused(t, "before any look")

			asked, moved := s.nextMove(), time.Now()
			asked.From, asked.To = asked.To, asked.From
			rows := map[string]int64{"path": s.changePath(t, moving.name, asked)}
			_, rows["pod"] = s.end(t, map[string]any{"pod_uid": pod})
			rows["token"] = valueOf[int64](t, s, `insert into nats_cuts (kind, record, cause) values ('token', 'example-token', 'access_lost') returning number`)
			for kind, conn := range conns {
				requireCutInTime(t, conn, moved, "the "+kind)
			}
			for _, number := range rows {
				s.awaitRow(t, number, "to be found", `found_at is not null`)
			}

			tried, in := time.Time{}, false
			watch := func() {
				t.Helper()
				if in || time.Since(tried) < aRefusedProgramsPause {
					return
				}
				tried = time.Now()
				// The broker judges a call at a time before its answer comes back, so each answer is held
				// to the time after it came. tried is from before the call, and an answer judged just after
				// an end would seem to come before it.
				in = listed.tryOther(t) != nil
				if letIn := time.Now(); in && letIn.Before(over) {
					t.Errorf("the other list is let in %s before the login with the first one is over", over.Sub(letIn))
				}
				status, answer := s.askOf(t, s.brokers[0], moving.name, asked)
				answered := time.Now()
				if status != http.StatusOK {
					t.Fatalf("the same change again = %d %v, want 200", status, answer)
				}
				if answer["from_path_ended"] == true && answered.Before(moved.Add(frozenLoginAndSpare)) {
					t.Errorf("the change says %s after it was asked for that the old path has ended, want %s", answered.Sub(moved), frozenLoginAndSpare)
				}
			}
			for restartAt := moved.Add(natslogin.RowOverdue + natslogin.LookEvery); time.Now().Before(restartAt); testwait.Pause(pathAskEvery) {
				watch()
			}
			s.requireNoneOverdue(t, "once today's servers have answered")
			for kind, number := range rows {
				if !testwait.Holds(soon, pathAskEvery, func() bool {
					return valueOf[bool](t, s, `select answered_at is not null from nats_cuts where number = $1`, number)
				}) {
					t.Fatalf("today's servers have answered for the end of a %s, and its row does not say so, so a new auth process asks them again", kind)
				}
			}
			if restarts {
				s.startCutting(t, settings...)
			}
			finished := func() (kinds int) {
				for _, number := range rows {
					if valueOf[bool](t, s, `select finished_at is not null from nats_cuts where number = $1`, number) {
						kinds++
					}
				}
				return kinds
			}
			testwait.UntilPolling(t, pathAskEvery, "each end to be finished and the other list to be in", func() (int, bool) {
				watch()
				done := finished()
				return done, done == len(rows) && in
			})
			for kind, number := range rows {
				open := time.Duration(valueOf[float64](t, s, `select extract(epoch from finished_at - found_at)::float8 from nats_cuts where number = $1`, number) * float64(time.Second))
				if open < frozenLoginAndSpare || open > frozenLoginAndSpare+3*natslogin.LookLate {
					t.Errorf("the end of a %s is finished %s after its find, want %s", kind, open, frozenLoginAndSpare)
				}
			}
			if look := s.lookOf(t, listed.name); look != nil && look.finished {
				t.Error("the look for the other list is finished by the answers of today's servers")
			}
			s.requireNoneOverdue(t, "once each end is finished")
			s.brokers[0].AwaitRecord(t, natslogin.CutAsksTodaysAlone, map[string]any{"unset": config.NativeNATSServerNamesVariable})
		})
	}
}

func (s *cutStand) requireNoneOverdue(t *testing.T, when string) {
	t.Helper()
	for process, counts := range s.overdue(t) {
		for reason, count := range counts {
			if count != 0 {
				t.Errorf("auth process %d counts %v ends as overdue for %s %s, want none", process, count, reason, when)
			}
		}
	}
}

func TestASignInThatWasJudgedBeforeTheEndIsCutWithASecondSet(t *testing.T) {
	t.Parallel()
	s := newStoppedCutStand(t, deployedTimesBuild(), "late-tcp", "late-websocket")
	native := newNativeHub(t, s.keys)
	native.start(t)
	both := []string{offersNative, "BROKER_NATIVE_NATS_URLS=" + native.url()}
	s.startCutting(t, both, both)
	requireLateSignInCut(t, s)
}
