package daemon

import (
	"bufio"
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type savedEnd struct {
	token claim.Token
	ended shimwire.LauncherTurnEnded
	at    time.Time
}

type endRecorder struct {
	mu    sync.Mutex
	saved []savedEnd
	err   error
	again bool
}

func (r *endRecorder) RecordTaskwayRun(context.Context, store.TaskwayRun, time.Time) error {
	return nil
}

func (r *endRecorder) SaveTurnEnd(_ context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return false, r.err
	}
	r.saved = append(r.saved, savedEnd{token, ended, at})
	return !r.again, nil
}

func (r *endRecorder) ends() []savedEnd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]savedEnd(nil), r.saved...)
}

func turnEndRuns(t *testing.T, recorder taskwayRunRecorder, at time.Time) (*taskwayRuns, claim.Token) {
	t.Helper()
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 8, PodUID: "pod-8"})
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		recorder, func() time.Time { return at }, quietLogger())
	return runs, token
}

func turnEnd(generation uint64, session, turn string, number int) shimwire.LauncherTurnEnded {
	return shimwire.LauncherTurnEnded{ID: "end-" + turn, Generation: generation, Session: session,
		End: shimwire.LauncherTurnEnd{Turn: turn, Number: uint64(number), Reason: "completed"}}
}

func TestATurnEndedIsSavedAndAnsweredWithoutAnError(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
	recorder := &endRecorder{}
	runs, token := turnEndRuns(t, recorder, at)
	ended := turnEnd(8, "ses-8", "turn-1", 1)
	if err := runs.TurnEnded(context.Background(), token, "pod-8", ended, at, false); err != nil {
		t.Fatalf("the end of the present run = %v, want it saved and answered", err)
	}
	saved := recorder.ends()
	if len(saved) != 1 || saved[0].token != token || saved[0].ended.End.Turn != "turn-1" || !saved[0].at.Equal(at) {
		t.Fatalf("saved ends = %+v, want the one end of %s at %s", saved, token, at)
	}
}

func TestAnEndOfAnEarlierRunOrOfADroppedConversationIsSavedAndAnswered(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		ended shimwire.LauncherTurnEnded
	}{
		{name: "an end of generation 7 while 8 runs", ended: turnEnd(7, "ses-7", "turn-7", 3)},
		{name: "an end of the conversation that a -4 dropped", ended: turnEnd(8, "ses-dropped", "turn-d", 1)},
		{name: "a repeat of an end the store already holds", ended: turnEnd(8, "ses-8", "turn-1", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorder := &endRecorder{again: true}
			runs, token := turnEndRuns(t, recorder, at)
			if err := runs.TurnEnded(context.Background(), token, "pod-8", tc.ended, at, false); err != nil {
				t.Fatalf("%s = %v, want no error: an error makes the launcher send it for ever", tc.name, err)
			}
			if saved := recorder.ends(); len(saved) != 1 {
				t.Fatalf("saved ends = %+v, want the end kept once", saved)
			}
		})
	}
}

func TestAnEndTheStoreDoesNotTakeIsAnsweredWithItsError(t *testing.T) {
	t.Parallel()
	unwritten := errors.New("the store did not take the end")
	recorder := &endRecorder{err: unwritten}
	runs, token := turnEndRuns(t, recorder, time.Now())
	if err := runs.TurnEnded(context.Background(), token, "pod-8", turnEnd(8, "ses-8", "turn-2", 2), time.Now(), false); !errors.Is(err, unwritten) {
		t.Fatalf("the end the store refused = %v, want %v, so the launcher sends it again", err, unwritten)
	}
}

func TestADaemonThatHoldsNoStoreYetRefusesAnEndSoTheLauncherKeepsIt(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	if err := runs.TurnEnded(context.Background(), token, "pod-8", turnEnd(8, "ses-8", "turn-3", 3), time.Now(), false); err == nil {
		t.Fatal("the end at a daemon that holds no store = nil, want an error: nothing saved it")
	}
}

func TestATurnEndFromAnEarlierPodIsNotSavedAndCannotResetTheCurrentPodsNotices(t *testing.T) {
	t.Parallel()
	recorder := &endRecorder{}
	runs, token := turnEndRuns(t, recorder, time.Now())
	shortened := 0
	runs.tellAgain(func(claim.Token) { shortened++ })
	ended := turnEnd(7, "ses-7", "replayed-turn", 1)
	if err := runs.TurnEnded(t.Context(), token, "earlier-pod", ended, time.Now(), false); err == nil {
		t.Error("the earlier pod's turn end was accepted")
	}
	if got := recorder.ends(); len(got) != 0 || shortened != 0 {
		t.Fatalf("the earlier pod saved %+v and shortened %d notices, want neither", got, shortened)
	}
	if err := runs.TurnEnded(t.Context(), token, "pod-8", ended, time.Now(), false); err != nil {
		t.Fatalf("the current pod could not replay its earlier generation: %v", err)
	}
	if got := recorder.ends(); len(got) != 1 || shortened != 1 {
		t.Fatalf("the current pod saved %+v and shortened %d notices, want one of each", got, shortened)
	}
}

type delayedTurnEndRecorder struct {
	endRecorder
	afterSave func()
}

func (r *delayedTurnEndRecorder) SaveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error) {
	saved, err := r.endRecorder.SaveTurnEnd(ctx, token, ended, at)
	r.afterSave()
	return saved, err
}

func TestAStoredLauncherRefusalKeepsItsReceiptTime(t *testing.T) {
	t.Parallel()
	origin := time.Unix(1000, 0).UTC()
	now := origin
	pacer := wakepace.NewPacer(wakepace.New(8, 1, nil), func() time.Time { return now }, func(time.Time, func()) {})
	pacer.ReportCapacityRefusal("first", 429, origin)
	pacer.ReportCapacityRefusal("second", 529, origin)
	now = origin.Add(59 * time.Second)
	arrival := now
	recorder := &delayedTurnEndRecorder{afterSave: func() { now = now.Add(2 * time.Second) }}
	runs, token := turnEndRuns(t, recorder, arrival)
	runs.reportCapacityRefusals(pacer.ReportReceivedCapacityRefusal)
	end := turnEnd(8, "ses-8", "provider-delayed", 1)
	end.End.Reason, end.End.At = "failed", origin
	end.End.Error = &shimwire.LauncherTurnError{Code: "429", Message: "provider capacity refused", ProviderCode: true}
	if err := runs.TurnEnded(t.Context(), token, "pod-8", end, arrival, true); err != nil {
		t.Fatal(err)
	}
	if saved := recorder.ends(); len(saved) != 1 || !saved[0].at.Equal(arrival) || !now.Equal(origin.Add(61*time.Second)) {
		t.Fatalf("the 59-second launcher error did not reach storage before the delay: %+v, at %s", saved, now)
	}
	if hold := pacer.CapacityHold(); hold == nil || !hold.Until.Equal(origin.Add(2*time.Minute)) {
		t.Fatalf("the accepted launcher refusal did not start a hold from the original receipt: %+v", hold)
	}
}

func TestALauncherRefusalIsFencedWhenItsOrderedRunChangesDuringStorage(t *testing.T) {
	t.Parallel()
	for _, next := range []taskway.Run{{Generation: 9, PodUID: "pod-8"}, {Generation: 8, PodUID: "replacement-pod"}} {
		t.Run(next.PodUID, func(t *testing.T) {
			at := time.Now()
			recorder := &delayedTurnEndRecorder{}
			runs, token := turnEndRuns(t, recorder, at)
			recorder.afterSave = func() { runs.runs.Ordered(token, next) }
			reported := false
			runs.reportCapacityRefusals(func(string, int, time.Time, time.Time) { reported = true })
			ended := turnEnd(8, "ses-8", "late-refusal", 1)
			ended.End.At = at
			ended.End.Reason = "failed"
			ended.End.Error = &shimwire.LauncherTurnError{Code: "529", Message: "provider capacity refused", ProviderCode: true}
			if err := runs.TurnEnded(t.Context(), token, "pod-8", ended, at, true); err != nil {
				t.Fatalf("the accepted turn end did not finish saving: %v", err)
			}
			if got, ok := runs.runs.AgentRun(token); !ok || got != next || len(recorder.ends()) != 1 {
				t.Fatalf("the save did not finish after the ordered run changed to %+v: ordered %+v, ends %+v", next, got, recorder.ends())
			}
			if reported {
				t.Fatalf("a refusal was reported after the ordered run changed to %+v during storage", next)
			}
		})
	}
}

type launcherReadMarker struct {
	net.Conn
	nextRead chan struct{}
}

func (c launcherReadMarker) Read(p []byte) (int, error) {
	c.nextRead <- struct{}{}
	return c.Conn.Read(p)
}

func TestALauncherRefusalUsesTheFirstReadTime(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"live", "reconnected after durable save"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			saved, finishSave := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			release := func() { unblock.Do(func() { close(finishSave) }) }
			t.Cleanup(release)
			var firstSave sync.Once
			recorder := &delayedTurnEndRecorder{afterSave: func() {
				firstSave.Do(func() {
					close(saved)
					<-finishSave
				})
			}}
			runs, token := turnEndRuns(t, recorder, time.Time{})
			runs.now = time.Now
			finished := make(chan struct{}, 2)
			runs.tellAgain(func(claim.Token) { finished <- struct{}{} })
			type refusal struct {
				claim       string
				status      int
				took, event time.Time
			}
			reports := make(chan refusal, 2)
			runs.reportCapacityRefusals(func(claim string, status int, eventAt, at time.Time) {
				reports <- refusal{claim: claim, status: status, took: at, event: eventAt}
			})
			launchers := launcherconn.New(runs, nil, quietLogger())
			connect := func(id string) (*shimwire.Writer, *shimwire.Reader, <-chan struct{}) {
				t.Helper()
				session := launchers.Accept(token, "S1-2", time.Time{}, shimwire.LauncherHello{
					PodUID: "pod-8", LauncherID: id, AgentPrograms: []string{shimwire.AgentProgramClaudeCode},
				})
				server, peer := net.Pipe()
				t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
				if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
					t.Fatal(err)
				}
				attempt := make(chan struct{}, 4)
				reader := bufio.NewReader(launcherReadMarker{Conn: server, nextRead: attempt})
				go session.ServeLauncher(server, reader, shimwire.NewWriter(server))
				testwait.Receive(t, "the launcher reader", attempt)
				send := shimwire.NewWriter(peer)
				if err := send.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{
					Generation: 8, PID: 42, Agent: &shimwire.LauncherAgent{Session: "ses-8", Conversation: "conv-8"},
				}}); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the launcher state to be read and applied", attempt)
				return send, shimwire.NewReader(peer), attempt
			}
			readAnswer := func(read *shimwire.Reader, id string) {
				t.Helper()
				line, err := read.ReadLine()
				if err != nil {
					t.Fatal(err)
				}
				frame, err := shimwire.Decode(line)
				answer, ok := frame.(shimwire.LauncherTurnEndedAnswer)
				if err != nil || !ok || answer.ID != id || answer.Error != "" {
					t.Fatalf("turn end answer = %+v, decode error %v", frame, err)
				}
			}
			send, read, reader := connect("first")
			end := turnEnd(8, "ses-8", "first-receipt", 1)
			end.End.At = time.Now().Add(-time.Second).UTC()
			end.End.Reason = "failed"
			end.End.Error = &shimwire.LauncherTurnError{Code: "529", Message: "provider capacity refused", ProviderCode: true}
			before := time.Now()
			after := func() time.Time {
				runs.mu.Lock()
				defer runs.mu.Unlock()
				if err := send.WriteFrame(end); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the reader to return after taking the turn end", reader)
				return time.Now()
			}()
			testwait.Receive(t, "the first durable save", saved)
			stored := recorder.ends()
			if len(stored) != 1 || stored[0].at.Before(before) || stored[0].at.After(after) {
				t.Errorf("first durable timestamp was outside the authenticated read interval [%s, %s]: %+v", before, after, stored)
			}
			if name == "live" {
				release()
				testwait.Receive(t, "the live end callback", finished)
				readAnswer(read, end.ID)
			} else {
				send, read, _ = connect("replacement")
				release()
				testwait.Receive(t, "the old end callback", finished)
				recorder.mu.Lock()
				recorder.again = true
				recorder.mu.Unlock()
				if err := send.WriteFrame(end); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the replay callback", finished)
				readAnswer(read, end.ID)
			}
			if got := len(reports); got != 1 {
				t.Fatalf("capacity reports after first save and any reconnect replay = %d, want 1", got)
			}
			got := <-reports
			if got.claim != string(token) || got.status != 529 || !got.event.Equal(end.End.At) || len(stored) != 1 || !got.took.Equal(stored[0].at) {
				t.Fatalf("capacity report lost first receipt or provider time: %+v, store %+v", got, stored)
			}
		})
	}
}
