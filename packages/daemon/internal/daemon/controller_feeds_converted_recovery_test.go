package daemon

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const convertedRecoveryWords = "A turn of yours was cancelled"

var (
	_ = convertedStep{order: 10, name: "the controller holds its recovery until a stop of its own turn", run: (*convertedFeeds).controllerHoldsItsRecovery}.add()
	_ = convertedStep{order: 20, name: "a stuck controller call during an outage gets one new turn and leaves Dispatch as it was", run: (*convertedFeeds).controllerRecoversDuringAnOutage}.afterRestart()
	_ = convertedStep{order: 25, name: "the stored turn ends reach the restarted daemon and only the worker's team architect hears of them", run: (*convertedFeeds).storedEndsReachTheRestartedDaemon}.afterRestart()
	_ = convertedStep{order: 30, name: "a stop of the ended launch holds its recovery and a stop for another team does not", run: (*convertedFeeds).stopsAfterTheForcedExit}.afterRestart()
)

type convertedRecovery struct {
	worker, architect       *convertedLauncher
	workerTurn              string
	architectTurn           string
	workerConversation      string
	architectConversation   string
	stuckTurn               string
	controllerRecoveries    int
	release                 chan struct{}
	ignoring                chan struct{}
	endsReachedTheRestarted bool
}

type convertedHold struct {
	mu      sync.Mutex
	began   time.Time
	release chan struct{}
}

func (h *convertedHold) arm() chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.began, h.release = time.Time{}, make(chan struct{})
	return h.release
}

func (h *convertedHold) calls() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.began = time.Now()
}

func (h *convertedHold) since() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.began
}

func (h *convertedHold) held() chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.release
}

func convertedRecoveries(l *convertedLauncher) int {
	n := 0
	for _, prompt := range l.prompts() {
		if strings.HasPrefix(prompt, convertedRecoveryWords) {
			n++
		}
	}
	return n
}

func convertedCancels(l *convertedLauncher) int {
	n := 0
	for _, request := range l.agent.Requests() {
		if request.Method == acp.AgentMethodSessionCancel {
			n++
		}
	}
	return n
}

func convertedStarted(t *testing.T, what string, answers <-chan []byte) string {
	t.Helper()
	select {
	case line, open := <-answers:
		if !open {
			t.Fatalf("%s: the launcher closed the socket without an answer", what)
		}
		answer, err := launcherwire.DecodeTurnAnswer(line)
		if err != nil {
			t.Fatalf("%s: decode %s: %v", what, line, err)
		}
		started, ok := answer.(launcherwire.TurnStarted)
		if !ok || started.Turn == "" {
			t.Fatalf("%s: the launcher answered %+v, want a started turn", what, answer)
		}
		return started.Turn
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: the launcher gave no answer within 10s", what)
	}
	return ""
}

func convertedStopAnswer(answers <-chan []byte, within time.Duration) (launcherwire.StopOutcome, string) {
	select {
	case line, open := <-answers:
		if !open {
			return "", "the launcher closed the socket without an answer"
		}
		answer, err := launcherwire.DecodeStopAnswer(line)
		if err != nil {
			return "", err.Error()
		}
		if result, ok := answer.(launcherwire.StopResult); ok {
			return result.State, string(line)
		}
		return "", string(line)
	case <-time.After(within):
		return "", "no answer within " + within.String()
	}
}

func convertedEventually(within time.Duration, done func() bool) bool {
	for end := time.Now().Add(within); ; time.Sleep(25 * time.Millisecond) {
		if done() {
			return true
		}
		if time.Now().After(end) {
			return done()
		}
	}
}

func convertedIgnoresTheCancel(ignoring <-chan struct{}) func(*agentruntest.Turn) agentruntest.Outcome {
	return func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turn.Text() != "Do it." {
			turn.Say("Done.")
			return agentruntest.Outcome{}
		}
		turn.Use("Bash", "make deploy", nil)
		outcome := turn.Hold()
		select {
		case <-ignoring:
		case <-time.After(25 * time.Second):
		}
		return outcome
	}
}

func (s *convertedFeeds) awaitCancelAtLimit(t *testing.T, l *convertedLauncher, hold *convertedHold, turn string, before int) {
	t.Helper()
	if !convertedEventually(10*time.Second, func() bool { return !hold.since().IsZero() }) {
		t.Fatalf("the controller's program never began the calls of turn %s", turn)
	}
	since := hold.since()
	time.Sleep(time.Until(since.Add(convertedToolLimit - time.Second)))
	if got := convertedCancels(l) - before; got != 0 {
		t.Fatalf("the controller's program got %d cancels %s after its call began, before its configured limit of %s", got, convertedToolLimit-time.Second, convertedToolLimit)
	}
	if !convertedEventually(time.Until(since.Add(convertedToolLimit+2*time.Second)), func() bool { return convertedCancels(l) > before }) {
		t.Fatalf("the controller's call in turn %s is stuck: no cancel reached the program %s after the call began, with a limit of %s",
			turn, time.Since(since).Round(time.Millisecond), convertedToolLimit)
	}
	kept := l.journal()
	open, _ := kept.OpenTurn()
	end, ended := kept.End(turn)
	if (open.ID != turn || open.Overdue == nil || open.Stopped) && (!ended || end.Reason != launcherwire.EndReasonInterrupted || end.Overdue == nil) {
		t.Fatalf("the controller's journal holds the open turn %+v and the end %+v after the cancel, want turn %s cancelled by its own launcher for the overdue call, not stopped by a client", open, end, turn)
	}
}

func (s *convertedFeeds) controllerHoldsItsRecovery(t *testing.T) {
	a := s.a
	otherConversation, otherTurn := "ses-other-team-"+strings.ToLower(a.team2), "turn-of-the-other-team"

	c := a.controllerRun
	conversation := c.conversation()
	hold := &convertedHold{}
	c.plays(func(turn *agentruntest.Turn) agentruntest.Outcome {
		if !strings.HasPrefix(turn.Text(), "Trial") {
			return turn.Reply("Done.")
		}
		turn.Show()
		release := hold.held()
		turn.Use("Bash", "read the board for "+turn.Text(), nil)
		hold.calls()
		outcome := turn.Hold()
		select {
		case <-release:
		case <-time.After(15 * time.Second):
		}
		return outcome
	})

	release := hold.arm()
	cancels, recoveries := convertedCancels(c), convertedRecoveries(c)
	first := convertedStarted(t, "the controller's first trial", c.turn("trial-1", "Trial one: read the board."))
	s.awaitCancelAtLimit(t, c, hold, first, cancels)
	time.Sleep(300 * time.Millisecond)
	if got := convertedRecoveries(c) - recoveries; got != 0 {
		t.Fatalf("the controller got %d recovery turns while its cancelled turn was still open, want none yet", got)
	}
	otherStop := c.stopTurn(otherConversation, otherTurn)
	otherAnswer, otherLine := convertedStopAnswer(otherStop, 2*time.Second)
	close(release)
	convertedEventually(5*time.Second, func() bool { return convertedRecoveries(c) > recoveries })
	time.Sleep(time.Second)
	if got := convertedRecoveries(c) - recoveries; got != 1 {
		t.Errorf("the controller started %d recovery turns after a stop for another team's agent, want one", got)
	}
	if shown := c.agent.Shown(conversation); !slices.ContainsFunc(shown, func(text string) bool { return strings.HasPrefix(text, convertedRecoveryWords) }) {
		t.Errorf("the controller's conversation %s shows %q, want the recovery turn in it", conversation, shown)
	}
	if otherAnswer != launcherwire.StopOutcomeNothing {
		t.Errorf("the controller's launcher answered %q to a stop for another team's agent, want nothing", otherLine)
	}

	release = hold.arm()
	cancels, recoveries = convertedCancels(c), convertedRecoveries(c)
	second := convertedStarted(t, "the controller's second trial", c.turn("trial-2", "Trial two: read the board."))
	s.awaitCancelAtLimit(t, c, hold, second, cancels)
	ownStop := c.stopTurn(conversation, second)
	if !convertedEventually(2*time.Second, func() bool {
		open, _ := c.journal().OpenTurn()
		return open.ID == second && open.Stopped
	}) {
		open, _ := c.journal().OpenTurn()
		t.Fatalf("the controller's journal holds %+v, want the stop of turn %s kept before the program lets the turn go", open, second)
	}
	close(release)
	ownAnswer, ownLine := convertedStopAnswer(ownStop, 10*time.Second)
	time.Sleep(2 * time.Second)
	if got := convertedRecoveries(c) - recoveries; got != 0 {
		t.Errorf("the controller started %d recovery turns after a stop of its own cancelled turn, want none", got)
	}
	if ownAnswer != launcherwire.StopOutcomeStopped {
		t.Errorf("the controller's launcher answered %q to the stop of its own turn, want stopped", ownLine)
	}
}

func (s *convertedFeeds) startIgnoringAgents(t *testing.T) *convertedRecovery {
	t.Helper()
	a := s.a
	rec := &convertedRecovery{ignoring: make(chan struct{})}
	s.recovery = rec
	s.t.Cleanup(func() { close(rec.ignoring) })
	rec.worker = a.launcher(a.taskAgent(t, a.key), "implementer", a.key, "pod-worker-"+strings.ToLower(a.key))
	rec.architect = a.launcher(a.rig.architectToken(a.team2), "architect", a.team2, "pod-architect-"+strings.ToLower(a.team2))
	for _, l := range []*convertedLauncher{rec.worker, rec.architect} {
		l.plays(convertedIgnoresTheCancel(rec.ignoring))
	}
	rec.workerConversation = rec.worker.start(1, "")
	rec.architectConversation = rec.architect.start(1, "")
	rec.workerTurn = convertedStarted(t, "the worker's work", rec.worker.turn("m1", "Do it."))
	rec.architectTurn = convertedStarted(t, "the other team architect's work", rec.architect.turn("m1", "Do it."))
	return rec
}

func (p *convertedProject) taskAgent(t *testing.T, key string) claim.Token {
	t.Helper()
	prefix := strings.TrimSuffix(string(p.rig.architectToken(key)), string(claim.RoleArchitect)) + "task-"
	var token claim.Token
	if !convertedEventually(10*time.Second, func() bool {
		for _, call := range p.rig.rt.Calls() {
			if call.Method == "Spawn" && strings.HasPrefix(string(call.Spec.Claim), prefix) {
				token = call.Spec.Claim
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the daemon launched no task agent of %s", key)
	}
	return token
}

func (s *convertedFeeds) controllerRecoversDuringAnOutage(t *testing.T) {
	a := s.a
	rec := s.startIgnoringAgents(t)
	c := a.controllerRun
	conversation := c.conversation()
	teams := map[string][]scratchEvent{a.key: scratchEventsOf(t, s.board.base, a.key), a.team2: scratchEventsOf(t, s.board.base, a.team2)}
	hold := &convertedHold{}
	hold.arm()
	var stuckMu sync.Mutex
	var stuck string
	c.plays(func(turn *agentruntest.Turn) agentruntest.Outcome {
		if !strings.Contains(turn.Text(), "controller.feed") {
			return turn.Reply("Done.")
		}
		turn.Show()
		turn.Use("Bash", "dispatch issue show the new issue", nil)
		turn.Use("WebFetch", "the release page", nil)
		hold.calls()
		return turn.Hold()
	})
	a.stop()
	cancels, recoveries, delivered, feedsBefore := convertedCancels(c), convertedRecoveries(c), len(c.ended()), len(a.controller.feeds())
	created := a.rig.create(asPerson, "Inspect the stuck deploy", nil)
	if !convertedEventually(15*time.Second, func() bool {
		return slices.ContainsFunc(a.controller.feeds(), func(feed receivedControllerFeed) bool {
			return slices.ContainsFunc(feed.Changes, func(change controllerFeedChange) bool { return change.Issue == created.Key })
		})
	}) {
		t.Fatalf("the controller was given %s, want the feed of %s", a.controller.summaries(), created.Key)
	}
	feeds := a.controller.feeds()
	if len(feeds) != feedsBefore+1 {
		t.Fatalf("the controller has %d feeds, want %d: the earlier ones and the creation of %s", len(feeds), feedsBefore+1, created.Key)
	}
	events := scratchEventsOf(t, s.board.base, created.Key)
	if !convertedEventually(10*time.Second, func() bool { return !hold.since().IsZero() && c.running() != "" }) {
		t.Fatalf("the controller's program did not take the feed of %s as a turn", created.Key)
	}
	stuckMu.Lock()
	stuck = c.running()
	stuckMu.Unlock()
	s.awaitCancelAtLimit(t, c, hold, stuck, cancels)
	convertedEventually(5*time.Second, func() bool { return convertedRecoveries(c) > recoveries })
	time.Sleep(time.Second)
	if got := convertedRecoveries(c) - recoveries; got != 1 {
		t.Fatalf("the controller started %d recovery turns while its daemon was down, want exactly one: %q", got, c.prompts())
	}
	prompts := c.prompts()
	prompt := prompts[len(prompts)-1]
	for _, want := range []string{"`dispatch issue show the new issue` (Bash)", "the release page", "within 3s"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the recovery turn says %q, want it to name %q", prompt, want)
		}
	}
	if shown := c.agent.Shown(conversation); !slices.ContainsFunc(shown, func(text string) bool {
		return strings.HasPrefix(text, convertedRecoveryWords) && strings.Contains(text, "the release page")
	}) {
		t.Errorf("the controller's conversation %s shows %q, want the new turn in the same conversation", conversation, shown)
	}
	kept := c.journal()
	end, ended := kept.End(stuck)
	if !ended || end.Reason != launcherwire.EndReasonInterrupted || end.Overdue == nil || end.Overdue.Name != "Bash" || end.Confirmed || end.Conversation != conversation {
		t.Errorf("the controller's journal ends the stuck turn %s as %+v (found %v), want it interrupted for the Bash call in %s and not yet told to the daemon", stuck, end, ended, conversation)
	}
	if said := kept.Message("cancelled-call/" + stuck); said.Turn == "" || said.Conversation != conversation {
		t.Errorf("the journal holds the recovery of %s as %+v, want it given in a turn of %s", stuck, said, conversation)
	}
	if got := len(c.ended()); got != delivered {
		t.Errorf("the daemon took %d ends of the controller's turns while it was down", got-delivered)
	}
	requireEventsUnchanged(t, s.board.base, created.Key, "the controller's recovery", events)
	for key, before := range teams {
		requireEventsUnchanged(t, s.board.base, key, "the controller's recovery", before)
	}
	if now := a.controller.feeds(); len(now) != len(feeds) {
		t.Errorf("the controller holds %d feeds after its recovery, want the %d it held before", len(now), len(feeds))
	}
	rec.stuckTurn = stuck
	rec.controllerRecoveries = convertedRecoveries(c)
	c.plays(nil)
}

func (s *convertedFeeds) storedEndsReachTheRestartedDaemon(t *testing.T) {
	a, rec := s.a, s.recovery
	if rec == nil || rec.stuckTurn == "" {
		t.Fatal("the earlier steps left no stuck turn of the controller")
	}
	stored := map[*convertedLauncher]string{}
	for _, l := range []*convertedLauncher{rec.worker, rec.architect} {
		if err := l.awaitOver(40 * time.Second); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the launcher of the %s returned %v, want the end of the program that ignored the cancel", l.roleType, err)
		}
		unsent := l.journal().Unconfirmed()
		want := rec.workerTurn
		if l == rec.architect {
			want = rec.architectTurn
		}
		if len(unsent) != 1 || unsent[0].Turn != want || unsent[0].Overdue == nil || unsent[0].Run != "g1" {
			t.Fatalf("the journal of the %s keeps the unsent ends %+v, want only turn %s with its call", l.roleType, unsent, want)
		}
		stored[l] = unsent[0].Turn
	}
	a.start(t)
	c := a.controllerRun
	convertedStarted(t, "the controller's first turn after the restart", c.turn("after-restart", "The daemon is back: read the board."))
	if !convertedEventually(15*time.Second, func() bool {
		return slices.ContainsFunc(c.ended(), func(end journal.End) bool { return end.Turn == rec.stuckTurn })
	}) {
		t.Fatalf("the restarted daemon did not take the end of the controller's stuck turn %s", rec.stuckTurn)
	}
	rec.release = make(chan struct{})
	release := rec.release
	for _, l := range []*convertedLauncher{rec.worker, rec.architect} {
		l.plays(nil)
		l.worksAtOpen(func(*agentruntest.Turn) agentruntest.Outcome {
			select {
			case <-release:
			case <-time.After(15 * time.Second):
			}
			return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		})
		want := rec.workerConversation
		if l == rec.architect {
			want = rec.architectConversation
		}
		if got := l.start(2, want); got != want {
			t.Fatalf("the next run of the %s opened %s, want its conversation %s", l.roleType, got, want)
		}
	}
	for l, turn := range stored {
		if !convertedEventually(15*time.Second, func() bool {
			return slices.ContainsFunc(l.ended(), func(end journal.End) bool { return end.Turn == turn })
		}) {
			t.Fatalf("the restarted daemon did not take the stored end %s of the %s", turn, l.roleType)
		}
		var replayed []string
		for _, end := range l.ended() {
			if end.Run == "g1" {
				replayed = append(replayed, end.Turn)
			}
		}
		if !slices.Equal(replayed, []string{turn}) {
			t.Errorf("the %s's launcher sent the ends %q of its first run, want only the stored %s", l.roleType, replayed, turn)
		}
	}
	worker, architect := rec.worker.token, a.rig.architectToken(a.team2)
	marked := a.rig.processed(cancelledCallSource, string(worker)+"/"+rec.workerTurn)
	if !marked {
		t.Errorf("the restarted daemon kept no mark of the worker's cancelled turn %s", rec.workerTurn)
	}
	for token, turn := range map[claim.Token]string{architect: rec.architectTurn, a.controllerToken: rec.stuckTurn} {
		if a.rig.processed(cancelledCallSource, string(token)+"/"+turn) {
			t.Errorf("the restarted daemon kept a notice of the cancelled turn %s of %s, want one for the worker alone", turn, token)
		}
	}
	noticeOf := func(token claim.Token) func(idleRigEnvelope) bool {
		return func(frame idleRigEnvelope) bool {
			return strings.Contains(frame.text(), string(token)) && strings.Contains(frame.text(), "was cancelled, because")
		}
	}
	if marked {
		convertedEventually(15*time.Second, func() bool { return slices.ContainsFunc(a.architect.frames(), noticeOf(worker)) })
	}
	time.Sleep(2 * time.Second)
	var heard []string
	for _, frame := range a.architect.frames() {
		if noticeOf(worker)(frame) && !slices.Contains(heard, frame.EventID) {
			heard = append(heard, frame.EventID)
		}
	}
	if len(heard) != 1 {
		t.Errorf("the worker's team architect %s heard %d notices of the worker's cancelled turn, want one: %s", a.architect.session, len(heard), a.architect.summaries())
	}
	for _, other := range []*convertedSession{a.team2Architect, a.controller, s.b.controller, s.b.architect} {
		if slices.ContainsFunc(other.frames(), func(frame idleRigEnvelope) bool {
			return strings.Contains(frame.text(), "was cancelled, because")
		}) {
			t.Errorf("the session %s also heard of a cancelled turn: %s", other.session, other.summaries())
		}
	}
	if got := convertedRecoveries(c); got != rec.controllerRecoveries {
		t.Errorf("the controller has %d recovery turns after the restart, want the %d it had", got, rec.controllerRecoveries)
	}
	for _, l := range []*convertedLauncher{rec.worker, rec.architect} {
		if got := convertedRecoveries(l); got != 0 {
			t.Errorf("the %s got %d recovery turns while its program's own turn runs, want none yet", l.roleType, got)
		}
	}
	rec.endsReachedTheRestarted = true
}

func (s *convertedFeeds) stopsAfterTheForcedExit(t *testing.T) {
	rec := s.recovery
	if rec == nil || !rec.endsReachedTheRestarted {
		t.Fatal("the earlier steps did not restart the two ended launches")
	}
	w, r := rec.worker, rec.architect
	if !convertedEventually(10*time.Second, func() bool { return w.running() != "" && r.running() != "" }) {
		t.Fatalf("the restarted programs run the turns %q and %q, want a turn of their own each", w.running(), r.running())
	}
	running := w.running()
	if got := w.conversation(); got != rec.workerConversation {
		t.Fatalf("the restarted worker is in %s, want the conversation %s of its ended launch", got, rec.workerConversation)
	}
	otherStop := r.stopTurn(rec.workerConversation, running)
	otherAnswer, otherLine := convertedStopAnswer(otherStop, 2*time.Second)
	ownStop := w.stopTurn(rec.workerConversation, running)
	if !convertedEventually(2*time.Second, func() bool {
		open, _ := w.journal().OpenTurn()
		return open.ID == running && open.Stopped && open.Conversation == rec.workerConversation
	}) {
		open, _ := w.journal().OpenTurn()
		t.Fatalf("the worker's journal holds %+v, want the stop of turn %s in %s kept before the program lets the turn go", open, running, rec.workerConversation)
	}
	if said := w.journal().Message("cancelled-call/" + rec.workerTurn); said.Conversation != rec.workerConversation {
		t.Errorf("the worker's journal holds the recovery of its ended turn %s as %+v, want it in %s", rec.workerTurn, said, rec.workerConversation)
	}
	close(rec.release)
	ownAnswer, ownLine := convertedStopAnswer(ownStop, 10*time.Second)
	convertedEventually(5*time.Second, func() bool { return convertedRecoveries(r) > 0 })
	time.Sleep(2 * time.Second)
	if got := convertedRecoveries(r); got != 1 {
		t.Errorf("the other team's architect started %d recovery turns after a stop for another team's agent, want one", got)
	}
	if got := convertedRecoveries(w); got != 0 {
		t.Errorf("the worker started %d recovery turns after a stop of its restarted turn, want none", got)
	}
	if shown := r.agent.Shown(rec.architectConversation); !slices.ContainsFunc(shown, func(text string) bool { return strings.HasPrefix(text, convertedRecoveryWords) }) {
		t.Errorf("the other team's architect shows %q in %s, want its recovery turn in its original conversation", shown, rec.architectConversation)
	}
	if otherAnswer != launcherwire.StopOutcomeNothing {
		t.Errorf("the other team architect's launcher answered %q to the worker's stop, want nothing", otherLine)
	}
	if ownAnswer != launcherwire.StopOutcomeStopped {
		t.Errorf("the worker's launcher answered %q to the stop of its turn, want stopped", ownLine)
	}
}
