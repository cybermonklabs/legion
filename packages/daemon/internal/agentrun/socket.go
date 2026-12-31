package agentrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	writeTimeout = 30 * time.Second
	acceptAgain  = time.Second
)

// startReportsTimeout is how long start-task waits for the final answers to the agent's reports. The
// daemon may take 25 seconds to say whether the agent may start, and both fit in DaemonTimeout.
const startReportsTimeout = 5 * time.Second

type line struct {
	net.Conn
	mu sync.Mutex
}

func (l *line) send(answer any) error {
	data, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	if _, err := l.Write(append(data, '\n')); err != nil {
		return errors.Join(err, l.Close())
	}
	return nil
}

func (r *runner) serve(ctx context.Context, listener net.Listener) {
	var open sync.WaitGroup
	defer open.Wait()
	for {
		conn, err := listener.Accept()
		if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			r.log.Error("the agent's socket did not take a connection", "error", err)
			_ = backoff.Sleep(ctx, acceptAgain)
			continue
		}
		open.Go(func() { r.converse(ctx, &line{Conn: conn}) })
	}
}

func (r *runner) converse(ctx context.Context, conn *line) {
	ctx, end := context.WithCancel(ctx)
	var requests sync.WaitGroup
	defer requests.Wait()
	defer end()
	defer func() { _ = conn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	reader := bufio.NewReader(conn)
	for {
		data, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		request, err := launcherwire.DecodeRequest(data)
		if unsupported := (*launcherwire.UnsupportedVersionError)(nil); errors.As(err, &unsupported) {
			r.send(conn, launcherwire.VersionRefused{ID: unsupported.ID, Supported: []int{launcherwire.Version}})
			continue
		}
		if err != nil {
			r.log.Warn("the agent's socket got a line that is no request", "error", err)
			continue
		}
		requests.Go(func() { r.serveRequest(ctx, request, conn) })
	}
}

func (r *runner) send(conn *line, answer any) (sent bool) {
	err := conn.send(answer)
	if err != nil {
		r.log.Debug("an answer did not reach the agent", "error", err)
	}
	return err == nil
}

func (r *runner) serveRequest(ctx context.Context, request launcherwire.Request, conn *line) {
	switch request := request.(type) {
	case launcherwire.TurnRequest:
		if answer, given := r.take(ctx, request); given {
			r.send(conn, answer)
		}
	case launcherwire.ConversationRequest:
		r.follow(ctx, request, conn)
	case launcherwire.StopRequest:
		r.send(conn, launcherwire.StopResult{ID: request.ID, State: r.stop(ctx, request, launcherwire.StopTimeout)})
	case launcherwire.AgentRequest:
		if r.opened(ctx) {
			r.send(conn, r.identity(request.ID))
		}
	case launcherwire.StartTaskRequest:
		if r.opened(ctx) && !r.send(conn, r.startTask(ctx, request.ID)) {
			r.stillWantsTask()
		}
	case launcherwire.DeclareWaitRequest:
		r.send(conn, r.declareWait(ctx, request))
	case launcherwire.EndingRequest:
		r.log.Warn("a tool server of the agent ends the agent", "reason", request.Reason)
		r.send(conn, launcherwire.EndingNoted{ID: request.ID})
	}
}

func (r *runner) opened(ctx context.Context) bool {
	for {
		r.mu.Lock()
		open, changed := r.conversation != "", r.changed
		r.mu.Unlock()
		if open {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
}

func (r *runner) follow(ctx context.Context, q launcherwire.ConversationRequest, conn *line) {
	var refused, open bool
	var last launcherwire.ConversationOpen
	seen := 0
	for {
		r.mu.Lock()
		changed := r.changed
		var lines []any
		if r.conversation == "" {
			if !refused {
				lines = []any{launcherwire.ConversationNotOpen{ID: q.ID}}
			}
			refused = true
		} else {
			state := launcherwire.ConversationOpen{ID: q.ID, Conversation: r.conversation, Cwd: r.settings.Directory}
			if r.turn != nil {
				state.Turn = r.turn.id
			}
			ends, first := r.ended[seen:], !open
			now := state
			if first {
				ends, state.Gap = r.endsAfter(q.After)
			}
			if len(ends) == 0 && (first || now != last) {
				lines = append(lines, state)
			}
			for _, end := range ends {
				state.Ended = &launcherwire.EndedTurn{Turn: end.Turn, Reason: end.Reason}
				lines = append(lines, state)
			}
			open, seen, last = true, len(r.ended), now
		}
		r.mu.Unlock()
		for _, state := range lines {
			if err := conn.send(state); err != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func (r *runner) endsAfter(turn string) (ends []journal.End, gap bool) {
	if turn != "" {
		later, known := r.journal.EndsAfter(turn)
		if known {
			return later, false
		}
	}
	if last, found := r.journal.LastEnd(); found {
		ends = []journal.End{last}
	}
	return ends, turn != ""
}

func (r *runner) identity(id string) launcherwire.AgentIdentity {
	r.mu.Lock()
	defer r.mu.Unlock()
	launch, _ := r.journal.Launch()
	return launcherwire.AgentIdentity{
		ID:        id,
		Issue:     r.settings.Agent.Issue,
		Role:      r.settings.Agent.Role,
		Session:   r.conversation,
		TaskIssue: launch.Issue,
		Attempt:   launch.Attempt,
		Launch:    launch.Number,
		BindingID: launch.BindingID,
		Saved:     r.settings.Saved,
	}
}

func (r *runner) saveQuestion() {
	if err := r.failure(r.journal.SetWantsTask()); err != nil {
		r.log.Error("the open question for a task is not saved yet, and the launcher tries again", "error", err)
		r.poke()
	}
}

func (r *runner) stillWantsTask() {
	r.saveQuestion()
	r.setWantsTask(true)
}

func (r *runner) setWantsTask(wants bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wantsTask != wants {
		r.wantsTask = wants
		r.announce()
	}
}

func (r *runner) startTask(ctx context.Context, id string) launcherwire.StartTaskAnswer {
	ctx, done := context.WithTimeout(ctx, launcherwire.DaemonTimeout)
	defer done()
	wait := func(reason string) launcherwire.StartTaskAnswer {
		return launcherwire.MustWait{ID: id, Reason: reason}
	}
	if r.isClosing() {
		return wait("This agent is being ended. There is nothing to start now.")
	}
	sending, sent := context.WithTimeout(ctx, startReportsTimeout)
	left := r.forwardSaved(sending, false)
	sent()
	if left {
		r.poke()
		return wait("A report that you saved has no answer of Dispatch yet. The launcher tries again until it has one. There is nothing to start until then, so end your turn.")
	}
	if _, found := r.untold(); found {
		return wait("A report that you saved was refused. A message about it comes when this turn has ended, so end your turn now.")
	}
	r.saveQuestion()
	answer, err := r.daemon.StartTask(ctx)
	if err != nil || answer.Launch == (journal.Launch{}) {
		r.stillWantsTask()
	}
	switch {
	case err != nil:
		r.log.Warn("the daemon did not say whether the agent may start", "error", err)
		return wait("Legion's daemon did not answer. You get a message again when a task waits for you.")
	case answer.Launch != journal.Launch{}:
		if err := r.failure(r.journal.SetLaunch(answer.Launch)); err != nil {
			r.log.Error("the launch is not saved, so the agent does not start", "error", err)
			r.stillWantsTask()
			return wait("The start of the task could not be saved. You get a message again when a task waits for you.")
		}
		r.setWantsTask(false)
		return launcherwire.MayStart{
			ID:        id,
			Issue:     answer.Launch.Issue,
			Task:      answer.Launch.Task,
			Attempt:   answer.Launch.Attempt,
			Launch:    answer.Launch.Number,
			BindingID: answer.Launch.BindingID,

			EarlierReport: r.lateReport(answer.Launch),
		}
	case answer.Wait != "":
		return wait(answer.Wait)
	default:
		return launcherwire.NoTask{ID: id}
	}
}

func (r *runner) isClosing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closing
}

func (r *runner) declareWait(ctx context.Context, q launcherwire.DeclareWaitRequest) launcherwire.DeclareWaitAnswer {
	ctx, done := context.WithTimeout(ctx, launcherwire.DaemonTimeout)
	defer done()
	unknown := launcherwire.WaitAnswered{ID: q.ID, Status: 404, Body: `{"error": "The launcher has no saved wait with this key."}`}
	if uuid.Validate(q.Key) != nil {
		return unknown
	}
	saved, err := r.savedRequest(q.Key)
	if err != nil {
		r.log.Warn("the agent named a wait that is not saved", "key", q.Key, "error", err)
		return unknown
	}
	if _, wait := saved.request.(launcherwire.SavedWait); !wait {
		return unknown
	}
	answer, err := r.forward(ctx, saved)
	if err != nil {
		r.log.Warn("a saved wait has no final answer yet", "key", q.Key, "error", err)
		r.poke()
		return launcherwire.WaitSaved{ID: q.ID}
	}
	return launcherwire.WaitAnswered{ID: q.ID, Status: answer.Status, Body: answer.Body}
}
