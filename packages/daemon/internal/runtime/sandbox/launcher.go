package sandbox

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	launcherPodUIDAnnotation = "legion.dev/launcher-pod-uid"
	annotationIssue          = "legion.dev/issue"
)

type LeakCheckReader interface {
	Get(ctx context.Context, tag string) (leakguard.Served, error)
}

func (r *Runtime) LeakCheck() LeakCheckReader { return r.launchers.leakCheck }

type launchers struct {
	mu       sync.Mutex
	sessions map[claim.Token]*launcherSession
	opened   uint64

	leakCheckSetting leakguard.Setting
	leakCheck        LeakCheckReader
	leakCheckHop     time.Duration
	beforeStart      func(ctx context.Context, token claim.Token)
	keptStart        runtime.KeptPodStart
	memoryKills      memoryKillQueues
	volume           runtime.VolumeReported
	reported         func(token claim.Token)
	agentRuns        AgentRuns
	log              *slog.Logger
}

type launcherSession struct {
	owner            *launchers
	token            claim.Token
	issue            string
	keptSince        time.Time
	id               string
	podUID           string
	resumesBySession bool
	readsWorkspace   bool
	credentialWait   bool
	agentPrograms    []string
	orders           []string
	sequence         uint64

	mu                 sync.Mutex
	conn               net.Conn
	write              *shimwire.Writer
	state              shimwire.LauncherState
	reported           shimwire.LauncherState
	ready              chan struct{}
	waiters            map[string]chan shimwire.Frame
	closed             bool
	leakCheckTag       string
	leakCheckInstalled bool
}

func newLaunchers(setting leakguard.Setting, leakCheck LeakCheckReader, keptStart runtime.KeptPodStart, guardKilled runtime.MemoryGuardKilled,
	controllerKilled runtime.ControllerMemoryGuardKilled, volume runtime.VolumeReported, agentRuns AgentRuns, log *slog.Logger) *launchers {
	return &launchers{sessions: map[claim.Token]*launcherSession{}, leakCheckSetting: setting, leakCheck: leakCheck, leakCheckHop: leakCheckHopBound,
		keptStart: keptStart, memoryKills: newMemoryKillQueues(guardKilled, controllerKilled, log), volume: volume, agentRuns: agentRuns, log: log}
}

func (d *launchers) accept(token claim.Token, issue string, keptSince time.Time, hello shimwire.LauncherHello) *launcherSession {
	s := &launcherSession{owner: d, token: token, issue: issue, keptSince: keptSince, id: hello.LauncherID, podUID: hello.PodUID,
		ready: make(chan struct{}), waiters: map[string]chan shimwire.Frame{},
		leakCheckTag: hello.LeakCheckTag, leakCheckInstalled: hello.LeakCheckInstalled, resumesBySession: hello.ResumesBySession,
		readsWorkspace: hello.ReadsWorkspace, credentialWait: hello.CredentialWait, agentPrograms: hello.AgentPrograms,
		orders: hello.Orders}
	d.mu.Lock()
	d.opened++
	s.sequence = d.opened
	old := d.sessions[token]
	d.sessions[token] = s
	d.mu.Unlock()
	if old != nil {
		old.close()
	}
	return s
}

func (s *launcherSession) ServeLauncher(conn net.Conn, reader *bufio.Reader, writer *shimwire.Writer) {
	s.mu.Lock()
	s.conn, s.write = conn, writer
	closed := s.closed
	s.mu.Unlock()
	defer s.close()
	if closed {
		return
	}
	serving, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames := shimwire.NewReader(reader)
	for {
		line, err := frames.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		switch value := frame.(type) {
		case shimwire.LauncherState:
			if err := value.Validate(); err != nil {
				s.owner.log.Warn("launcher: a state cannot be applied", "claim", s.token, "launcher", s.id, "pod", s.podUID, "error", err)
				continue
			}
			s.mu.Lock()
			s.state = value
			s.reported = value
			select {
			case <-s.ready:
			default:
				close(s.ready)
			}
			s.mu.Unlock()
			s.agentStateTold(value)
			if s.owner.reported != nil {
				s.owner.reported(s.token)
			}
		case shimwire.LauncherStartResult:
			s.mu.Lock()
			if value.OK && (s.state.LastExit == nil || s.state.LastExit.Generation < value.RunningGeneration) &&
				(s.state.Child == nil || s.state.Child.Generation < value.RunningGeneration) {
				s.state.Child = &shimwire.LauncherChild{Generation: value.RunningGeneration}
			}
			s.mu.Unlock()
			s.deliver(value.ID, value)
		case shimwire.LauncherStopResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherRefreshGitHubResult:
			s.deliver(value.ID, value)
		case shimwire.WorkspaceWorkResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherLeakCheckResult:
			s.deliver(sliceWaiter(value.ID, value.Index), value)
		case shimwire.LauncherRestored:
			s.owner.earlierRestoreReport(s, value)
		case shimwire.LauncherMemoryKill:
			s.owner.memoryKilled(s, value)
		case shimwire.LauncherVolumeReport:
			s.owner.volumeReported(s, value)
		case shimwire.AgentSecretsEnrollmentResult:
			s.deliver(value.ID, value)
		case shimwire.AgentSecretsTokenResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherCancelTurnAnswer:
			s.deliver(value.ID, value)
		case shimwire.LauncherCompactAnswer:
			s.deliver(value.ID, value)
		case shimwire.LauncherStartTask:
			go s.startTask(serving, value)
		case shimwire.LauncherTurnEnded:
			go s.turnEnded(serving, value)
		case shimwire.LauncherSavedReport:
			go s.savedReport(serving, value)
		default:
			return
		}
	}
}

func (s *launcherSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for _, waiter := range s.waiters {
		close(waiter)
	}
	s.waiters = nil
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	s.owner.remove(s.token, s)
}

func (s *launcherSession) deliver(id string, frame shimwire.Frame) {
	s.mu.Lock()
	waiter := s.waiters[id]
	delete(s.waiters, id)
	s.mu.Unlock()
	if waiter != nil {
		waiter <- frame
		close(waiter)
	}
}

func (d *launchers) remove(token claim.Token, session *launcherSession) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions[token] == session {
		delete(d.sessions, token)
	}
}

func (d *launchers) forPod(token claim.Token, podUID string) *launcherSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	if session := d.sessions[token]; session != nil && session.podUID == podUID {
		return session
	}
	return nil
}

func (d *launchers) state(token claim.Token, podUID string) (shimwire.LauncherState, bool) {
	session := d.forPod(token, podUID)
	if session == nil {
		return shimwire.LauncherState{}, false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return shimwire.LauncherState{}, false
	}
	select {
	case <-session.ready:
	default:
		return shimwire.LauncherState{}, false
	}
	return session.state, true
}

func (d *launchers) nativeScopeEnded(token claim.Token, podUID string, generation uint64, restarted bool) bool {
	session := d.forPod(token, podUID)
	if session == nil {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	// A launcher can report an exit while it still owns a child awaiting
	// namespace cleanup. Ordinary stop replies also update the process cache.
	// Only the launcher's own drained state proves the native generation ended.
	state := session.reported
	if session.closed || session.state.Child != nil || state.Child != nil {
		return false
	}
	if state.LastExit != nil {
		return state.LastExit.Generation == generation
	}
	if !restarted || session.state.LastExit != nil {
		return false
	}
	select {
	case <-session.ready:
		return true
	default:
		return false
	}
}

func (d *launchers) resumesBySession(token claim.Token, podUID string) bool {
	d.mu.Lock()
	session := d.sessions[token]
	d.mu.Unlock()
	if session == nil || session.podUID != podUID {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return !session.closed && session.resumesBySession
}

func (d *launchers) podLaunchers(issue, podUID string) (reader *launcherSession, silent []claim.Token) {
	d.mu.Lock()
	candidates := make([]*launcherSession, 0, len(d.sessions))
	for _, session := range d.sessions {
		if session.issue == issue && session.podUID == podUID {
			candidates = append(candidates, session)
		}
	}
	d.mu.Unlock()
	slices.SortFunc(candidates, func(a, b *launcherSession) int { return strings.Compare(string(a.token), string(b.token)) })
	for _, session := range candidates {
		session.mu.Lock()
		closed := session.closed
		session.mu.Unlock()
		if closed {
			continue
		}
		select {
		case <-session.ready:
		default:
			continue
		}
		switch {
		case !session.readsWorkspace:
			silent = append(silent, session.token)
		case reader == nil:
			reader = session
		}
	}
	return reader, silent
}

var _ runtime.PodWorkspaceReader = (*Runtime)(nil)

func (r *Runtime) PodWorkspaceWork(ctx context.Context, issue string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	pod, read := r.IssuePod(issue)
	switch {
	case !read:
		return runtime.WorkspaceWork{}, fmt.Errorf("read %s's workspace: the runtime cannot say which pod holds it", issue)
	case pod == "":
		return runtime.WorkspaceWork{}, fmt.Errorf("read %s's workspace: the runtime holds no pod of the issue", issue)
	}
	return r.launcherWorkspaceWork(ctx, issue, pod, mergedHeads)
}

func (r *Runtime) launcherWorkspaceWork(ctx context.Context, issue, pod string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.launcherWorkspaceRead(ctx, issue, pod, mergedHeads)
	if err != nil {
		return work, err
	}
	return r.leaveOutOriginHeld(ctx, issue, mergedHeads, work, func(heads []string) (runtime.WorkspaceWork, error) {
		return r.podLauncherRead(ctx, issue, pod, &requestHeads{sent: heads})
	}), nil
}

func (r *Runtime) launcherWorkspaceRead(ctx context.Context, issue, pod string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	return firstWorkspaceRead(mergedHeads, func(heads *requestHeads) (runtime.WorkspaceWork, error) {
		return r.podLauncherRead(ctx, issue, pod, heads)
	})
}

func (r *Runtime) podLauncherRead(ctx context.Context, issue, pod string, heads *requestHeads) (runtime.WorkspaceWork, error) {
	session, silent := r.launchers.podLaunchers(issue, pod)
	if session == nil {
		return runtime.WorkspaceWork{PodUID: pod}, noLauncherRead(issue, pod, silent, nil, nil)
	}
	return r.launcherRead(ctx, issue, pod, session, false, heads)
}

func noLauncherRead(issue, pod string, silent []claim.Token, shims []string, unasked []claim.Token) error {
	switch {
	case len(silent) == 0:
		err := fmt.Errorf("read %s's workspace: no launcher of pod %s is connected and ready, so the daemon cannot tell yet if the pod has a reader", issue, pod)
		if len(shims) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.Join(shims, "; "))
		}
		return err
	case len(shims) == 0 && len(unasked) > 0:
		names := make([]string, 0, len(unasked))
		for _, token := range unasked {
			names = append(names, string(token))
		}
		return fmt.Errorf("read %s's workspace: no launcher of pod %s reads a workspace, and the shim of %s in that pod could not be asked, so the daemon cannot tell yet if the pod has a reader",
			issue, pod, strings.Join(names, ", "))
	}
	evidence := slices.Clone(shims)
	for _, token := range silent {
		evidence = append(evidence, fmt.Sprintf("launcher %s of pod %s did not say in its hello that it reads a workspace", token, pod))
	}
	return &runtime.NoWorkspaceReaderError{Issue: issue, PodUID: pod, Evidence: evidence, ShimRefused: len(shims) > 0}
}

func (r *Runtime) launcherRead(ctx context.Context, issue, pod string, session *launcherSession, allHeads bool, heads *requestHeads) (runtime.WorkspaceWork, error) {
	work, err := retryMergedHeadWidth(r, heads, workspaceWorkFrames, []any{"issue", issue, "pod", pod, "launcher", session.token},
		func(sent []string) (runtime.WorkspaceWork, error) {
			return r.launcherRequest(ctx, issue, pod, session, allHeads, sent)
		})
	if !allHeads && (errors.Is(err, runtime.ErrWorkspaceSideHeadsNotRead) ||
		refusedSideHeadWidth(runtime.ResultRefusal(err, shimwire.TypeWorkspaceWorkResult))) {
		return r.launcherRead(ctx, issue, pod, session, true, heads)
	}
	return work, err
}

type launcherRefusal string

func (e launcherRefusal) Error() string { return string(e) }

func (e launcherRefusal) RefusalReason() string { return string(e) }

func (launcherRefusal) RefusalFrame() string { return shimwire.TypeWorkspaceWorkResult }

func (r *Runtime) launcherRequest(ctx context.Context, issue, pod string, session *launcherSession, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	none := runtime.WorkspaceWork{PodUID: pod}
	id := rand.Text()
	budget := runtime.WorkspaceReadBudget(ctx, r.slowCommandTimeout)
	frame := shimwire.WorkspaceWork{ID: id, Issue: issue, TimeoutMs: int(budget.Milliseconds()), AllHeads: allHeads, MergedHeads: mergedHeads}
	if err := frame.Validate(); err != nil {
		return none, fmt.Errorf("read %s's workspace: %w", issue, err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget+apiTimeout)
	defer cancel()
	answer, _, err := r.launchers.requestSession(bounded, session, frame, id)
	if err != nil {
		return none, fmt.Errorf("read %s's workspace through launcher %s of pod %s: %w", issue, session.token, pod, err)
	}
	result, ok := answer.(shimwire.WorkspaceWorkResult)
	if !ok {
		return none, fmt.Errorf("read %s's workspace through launcher %s: answered by a %s frame", issue, session.token, answer.FrameType())
	}
	if result.OK && allHeads && !result.AllHeads {
		return none, fmt.Errorf("read %s's workspace through launcher %s: the launcher answered clean without counting side heads and did not make the all-head read asked in its place: its reply did not affirm it (a launcher older than that read reads only the work under working copies and bookmarks)", issue, session.token)
	}
	work, refused, err := runtime.WorkspaceWorkOf(result)
	switch {
	case err != nil:
		return none, fmt.Errorf("read %s's workspace through launcher %s: %w", issue, session.token, err)
	case refused != "":
		return none, fmt.Errorf("read %s's workspace through launcher %s: the launcher refused: %w", issue, session.token, launcherRefusal(refused))
	}
	work.PodUID = pod
	return work, nil
}

func (d *launchers) await(ctx context.Context, token claim.Token, podUID string) (*launcherSession, error) {
	for {
		d.mu.Lock()
		session := d.sessions[token]
		d.mu.Unlock()
		if session != nil && session.podUID == podUID {
			select {
			case <-session.ready:
				session.mu.Lock()
				closed := session.closed
				session.mu.Unlock()
				if !closed {
					return session, nil
				}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		select {
		case <-time.After(25 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (d *launchers) request(ctx context.Context, token claim.Token, podUID string, frame shimwire.Frame, id string) (shimwire.Frame, *launcherSession, error) {
	session, err := d.await(ctx, token, podUID)
	if err != nil {
		return nil, nil, fmt.Errorf("launcher %s did not connect: %w", token, err)
	}
	return d.requestSession(ctx, session, frame, id)
}

func (d *launchers) requestSession(ctx context.Context, session *launcherSession, frame shimwire.Frame, id string) (shimwire.Frame, *launcherSession, error) {
	waiter := make(chan shimwire.Frame, 1)
	session.mu.Lock()
	if session.closed || session.write == nil {
		session.mu.Unlock()
		return nil, nil, errors.New("launcher connection closed")
	}
	session.waiters[id] = waiter
	deadline := time.Now().Add(apiTimeout)
	ctxBound := false
	if until, ok := ctx.Deadline(); ok && until.Before(deadline) {
		deadline, ctxBound = until, true
	}
	err := session.conn.SetWriteDeadline(deadline)
	if err == nil {
		err = d.writeFrame(ctx, session, frame)
		_ = session.conn.SetWriteDeadline(time.Time{})
	}
	session.mu.Unlock()
	defer func() {
		session.mu.Lock()
		delete(session.waiters, id)
		session.mu.Unlock()
	}()
	if err != nil {
		session.close()
		if errors.Is(err, os.ErrDeadlineExceeded) && (ctxBound || ctx.Err() != nil) {
			<-ctx.Done()
			return nil, nil, fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		return nil, nil, err
	}
	select {
	case answer, ok := <-waiter:
		if !ok {
			return nil, nil, errors.New("launcher connection closed before its answer")
		}
		d.mu.Lock()
		current := d.sessions[session.token]
		d.mu.Unlock()
		if current != session {
			return nil, nil, errors.New("launcher process changed before its answer was confirmed")
		}
		return answer, session, nil
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func (d *launchers) writeFrame(ctx context.Context, session *launcherSession, frame shimwire.Frame) error {
	cut := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cut)
		_ = session.conn.SetWriteDeadline(time.Now())
	})
	err := session.write.WriteFrame(frame)
	if !stop() {
		<-cut
	}
	return err
}

func (d *launchers) current(session *launcherSession) bool {
	d.mu.Lock()
	current := d.sessions[session.token]
	d.mu.Unlock()
	if current != session || session.podUID == "" {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return !session.closed
}

type startRefusal struct {
	token      claim.Token
	generation uint64
	reason     string
	session    shimwire.SessionRefusal
}

func (e startRefusal) Error() string {
	return fmt.Sprintf("launcher %s start generation %d: %s", e.token, e.generation, e.reason)
}

func (e startRefusal) Unwrap() error {
	switch e.session {
	case shimwire.SessionGone:
		return runtime.ErrSessionFileMissing
	case shimwire.SessionStoreUnreachable:
		return runtime.ErrSessionStore
	}
	return nil
}

func (d *launchers) start(ctx context.Context, token claim.Token, session *launcherSession, command shimwire.LauncherStart) error {
	if err := d.recordAgentRun(ctx, token, session, command); err != nil {
		return err
	}
	answer, _, err := d.requestSession(ctx, session, command, command.ID)
	if err != nil {
		return err
	}
	result, ok := answer.(shimwire.LauncherStartResult)
	if !ok {
		return fmt.Errorf("launcher %s start: got %T", token, answer)
	}
	if !result.OK {
		return startRefusal{token: token, generation: command.Generation, reason: result.Error, session: result.Session}
	}
	if result.RunningGeneration != command.Generation {
		return fmt.Errorf("launcher %s start generation %d: answered OK naming generation %d", token, command.Generation, result.RunningGeneration)
	}
	return nil
}

const leakCheckHopBound = 2 * time.Minute

func (d *launchers) serveLeakCheck(ctx context.Context, token claim.Token, podUID string,
	prepare func(*launcherSession, leakguard.Served) (string, error),
) (*launcherSession, error) {
	refuse := func(what string, err error) error {
		return runtime.LeakCheckRefusal{Cause: leakguard.Cause(what, err)}
	}
	session, err := d.await(ctx, token, podUID)
	if err != nil {
		return nil, fmt.Errorf("launcher %s did not connect: %w", token, err)
	}
	tag := session.leakCheckTag
	session.mu.Lock()
	installed := session.leakCheckInstalled
	session.mu.Unlock()
	if tag == "" || installed || !d.leakCheckSetting.Configured() {
		return session, nil
	}
	if d.leakCheck == nil {
		return nil, refuse("the daemon runs with no GitHub App, so it cannot read "+d.leakCheckSetting.Repository.String(), nil)
	}
	served, err := d.leakCheck.Get(ctx, tag)
	if err != nil {
		if marked := appauth.LaunchFailure(err); errors.As(marked, new(*runtime.CredentialRefused)) || errors.As(marked, new(*runtime.CredentialWaits)) {
			return nil, fmt.Errorf("read it at %s: %w", tag, marked)
		}
		return nil, refuse(err.Error(), nil)
	}
	if served.ManifestSHA256 == "" {
		return nil, refuse("the check the daemon read at "+tag+" has no manifest digest", nil)
	}
	if !d.current(session) {
		return nil, refuse("the pod's launcher reconnected before the shared public leak check could be pushed", nil)
	}
	checker, err := prepare(session, served)
	if err != nil {
		return nil, refuse("the daemon could not record the shared public leak check it will push", err)
	}
	if checker != served.ManifestSHA256 {
		return nil, refuse(fmt.Sprintf("the check the daemon served at %s has manifest digest %s, but the role would be told %s",
			tag, served.ManifestSHA256, checker), nil)
	}
	hop, cancel := context.WithTimeout(ctx, d.leakCheckHop)
	defer cancel()
	for _, frame := range served.Frames {
		answer, confirmed, err := d.requestSession(hop, session, frame, sliceWaiter(frame.ID, frame.Index))
		if err != nil {
			if hop.Err() != nil && ctx.Err() == nil {
				return nil, refuse(fmt.Sprintf("the pod's launcher did not answer the install of %s within %s", tag, d.leakCheckHop), nil)
			}
			return nil, refuse(fmt.Sprintf("the pod's launcher did not answer the install of %s", tag), err)
		}
		result, ok := answer.(shimwire.LauncherLeakCheckResult)
		if !ok {
			return nil, refuse(fmt.Sprintf("the pod's launcher answered slice %d of %s with a %s frame", frame.Index, tag, answer.FrameType()), nil)
		}
		if err := result.Validate(); err != nil {
			return nil, refuse(fmt.Sprintf("the pod's launcher answered slice %d of %s with a malformed result", frame.Index, tag), err)
		}
		if !result.OK {
			return nil, refuse(result.Error, nil)
		}
		if !result.Installed {
			continue
		}
		confirmed.mu.Lock()
		confirmed.leakCheckInstalled = true
		confirmed.mu.Unlock()
		d.log.Info("launcher leak check: the pod's launcher installed the shared public leak check the daemon read",
			"launcher", token, "pod", podUID, "repository", d.leakCheckSetting.Repository.String(), "tag", tag,
			"manifest_sha256", served.ManifestSHA256, "configured_manifest_sha256", d.leakCheckSetting.ManifestSHA256,
			"bytes", len(served.Body), "slices", len(served.Frames))
		return session, nil
	}
	return nil, refuse(fmt.Sprintf("the pod's launcher took every slice of %s without installing it", tag), nil)
}

const keptPodRecordBound = 2 * time.Minute

func (d *launchers) recordKeptPod(ctx context.Context, session *launcherSession) error {
	if d.keptStart == nil || session.issue == "" || session.keptSince.IsZero() {
		return nil
	}
	recording, cancel := context.WithTimeout(ctx, keptPodRecordBound)
	defer cancel()
	if err := d.keptStart(recording, session.issue, session.podUID, session.keptSince); err != nil {
		return runtime.KeptPodUnrecorded{PodUID: session.podUID, KeptSince: session.keptSince, Err: err}
	}
	return nil
}

func (d *launchers) earlierRestoreReport(s *launcherSession, report shimwire.LauncherRestored) {
	level := slog.LevelInfo
	if !report.OK {
		level = slog.LevelWarn
	}
	d.log.Log(context.Background(), level, "launcher: an earlier launcher reported a restore of a released workspace's saved work, which this daemon does not keep; the report is dropped and the connection stays open",
		"issue", s.issue, "launcher", s.token, "pod", s.podUID, "sequence", report.ID, "release", report.Release, "ok", report.OK, "error", report.Error)
}

func (d *launchers) memoryKilled(s *launcherSession, report shimwire.LauncherMemoryKill) {
	if err := report.Validate(); err != nil {
		d.log.Warn("launcher memory guard: the pod's launcher sent a kill report the daemon cannot apply, which is dropped; the connection stays open",
			"issue", s.issue, "launcher", s.token, "pod", s.podUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID, "error", err)
		return
	}
	controller := s.issue == ""
	if (controller && d.memoryKills.controllerKilled == nil) || (!controller && d.memoryKills.guardKilled == nil) {
		setter := "opts.MemoryGuardKilled"
		if controller {
			setter = "opts.ControllerMemoryGuardKilled"
		}
		d.log.Warn("launcher memory guard: the pod's launcher reported a kill and this runtime has no receiver for it, which is dropped; "+
			"the daemon sets one in internal/daemon/kubernetes.go's sandboxRuntime ("+setter+")",
			"issue", s.issue, "launcher", s.token, "pod", s.podUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID)
		return
	}
	d.memoryKills.enqueue(s.issue, s.token, s.podUID, report)
}

func (d *launchers) volumeReported(s *launcherSession, report shimwire.LauncherVolumeReport) {
	if err := report.Validate(); err != nil {
		d.log.Warn("launcher volume: the pod's cache trimmer sent a report the daemon refuses, which is dropped; the connection stays open",
			"issue", s.issue, "launcher", s.token, "pod", s.podUID, "trimmer", report.Trimmer, "episode", report.Episode, "error", err)
		return
	}
	if d.volume == nil {
		d.log.Warn("launcher volume: the pod's cache trimmer reported a sweep and this runtime has no receiver for it, which is dropped; "+
			"the daemon sets one in internal/daemon/kubernetes.go's sandboxRuntime (opts.VolumeReported = reports.report)",
			"issue", s.issue, "launcher", s.token, "pod", s.podUID, "trimmer", report.Trimmer, "episode", report.Episode)
		return
	}
	if s.issue == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
	defer cancel()
	if err := d.volume(ctx, s.issue, s.podUID, report); err != nil {
		d.log.Warn("launcher volume: the pod's cache trimmer reported a sweep the daemon could not record, which is dropped",
			"issue", s.issue, "launcher", s.token, "pod", s.podUID, "trimmer", report.Trimmer, "episode", report.Episode, "error", err)
	}
}

func sliceWaiter(sequence string, index int) string { return sequence + "/" + strconv.Itoa(index) }

func (d *launchers) stop(ctx context.Context, token claim.Token, podUID string, command shimwire.LauncherStop) error {
	answer, session, err := d.request(ctx, token, podUID, command, command.ID)
	if err != nil {
		return err
	}
	result, ok := answer.(shimwire.LauncherStopResult)
	if !ok {
		return fmt.Errorf("launcher %s stop: got %T", token, answer)
	}
	if !result.OK {
		return fmt.Errorf("launcher %s stop generation %d: %s", token, command.Generation, result.Error)
	}
	if command.ProveScope && !result.ScopeEnded {
		return fmt.Errorf("launcher %s did not prove the process scope of generation %d ended", token, command.Generation)
	}
	if session != nil {
		session.mu.Lock()
		if child := session.state.Child; child != nil && child.Generation == command.Generation {
			session.state.Child = nil
			session.state.LastExit = &shimwire.LauncherExit{Generation: command.Generation, ScopeEnded: result.ScopeEnded}
		}
		session.mu.Unlock()
	}
	return nil
}

func (r *Runtime) bindLauncherSecrets(ctx context.Context, s *sandbox, roles []claim.Role, uid string) error {
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	for _, role := range roles {
		name := roleSecretName(s.Name, role)
		read := func() (*corev1.Secret, error) {
			secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, fmt.Errorf("bind launcher secret %s: %w", name, err)
			}
			if !ownedBySandbox(secret.OwnerReferences, s.UID) {
				return nil, fmt.Errorf("bind launcher secret %s: it is not owned by Sandbox %s", name, s.Name)
			}
			return secret, nil
		}
		secret, err := read()
		if err != nil {
			return err
		}
		for retried := false; ; retried = true {
			if secret.Annotations == nil {
				secret.Annotations = map[string]string{}
			}
			secret.Annotations[launcherPodUIDAnnotation] = uid
			_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
			if err == nil {
				break
			}
			if !fault.Kubernetes(fault.KubeSecretUpdate, err).RecognizedTransient() || retried {
				return fmt.Errorf("bind launcher secret %s to pod UID: %w", name, err)
			}
			if secret, err = read(); err != nil {
				return err
			}
		}
		r.cacheLauncherCredential(s, secret)
	}
	return nil
}

const (
	unboundLaunchers = "the pod's launchers are not bound to it"
	unboundTemplate  = "the pod's stored template names no role's launcher, so the launch cannot tell what the pod carries"
)

func (r *Runtime) launcherBound(ctx context.Context, s *sandbox, pod *corev1.Pod, l *launch) (string, error) {
	roles := templateRoles(s)
	if len(roles) == 0 {
		return unboundTemplate, nil
	}
	for _, role := range roles {
		name := roleSecretName(s.Name, role)
		secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
			return unboundLaunchers, nil
		case err != nil:
			return "", fmt.Errorf("read launcher secret %s: %w", name, err)
		case !ownedBySandbox(secret.OwnerReferences, s.UID) || secret.Annotations[launcherPodUIDAnnotation] != string(pod.UID):
			return unboundLaunchers, nil
		}
		recorded, ok := secret.Data[GitHubDefaultKey]
		if !ok {
			return unboundLaunchers, nil
		}
		l.gitHubDefault = string(recorded)
		if len(secret.Data[LauncherTokenFile]) > 0 {
			r.cacheLauncherCredential(s, secret)
		}
	}
	return "", nil
}

type agentProgram struct {
	adapter []string
	order   func(l launch, order *shimwire.LauncherAgentOrder)
}

var agentPrograms = map[string]agentProgram{
	shimwire.AgentProgramClaudeCode: {
		adapter: []string{"/usr/local/bin/node", "/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"},
		order:   orderClaudeCode,
	},
	shimwire.AgentProgramCodex: {
		adapter: []string{"/usr/local/bin/node", "/opt/legion/codex-acp/node_modules/@agentclientprotocol/codex-acp/dist/index.js"},
		order:   orderCodex,
	},
}

const (
	skillInstaller = "/opt/legion/bin/activate-role"
	agentNewTries  = 6
	envoyProgram   = "/opt/legion/bin/envoy-agent"
)

// runsEnvoyProgram reports whether Envoy's own program runs beside an agent of the new way. It delivers
// the agent's messages then, and the program's own Envoy tool server must not: each message would come twice.
func (r *Runtime) runsEnvoyProgram() bool { return r.envoyURL != "" && len(r.natsURLs) > 0 }

func agentOrder(l launch, r *Runtime) *shimwire.LauncherAgentOrder {
	order := shimwire.LauncherAgentOrder{
		Program: l.spec.AgentProgram, Issue: l.spec.Issue, Role: string(l.spec.Role), RoleType: cmp.Or(l.spec.RoleType, string(l.spec.Role)),
		Directory: l.workspace, RoleTextFile: systemPromptPath(l.spec.Generation),
		SkillInstaller: skillInstaller, NewTries: agentNewTries,
	}
	agentPrograms[l.spec.AgentProgram].order(l, &order)
	if r.mountsProviders() {
		order.ProviderEnvDir = ProvidersDir
	}
	if r.runsEnvoyProgram() {
		for i := range order.ToolServers {
			env := map[string]string{}
			maps.Copy(env, order.ToolServers[i].Env)
			env["ENVOY_INBOUND"] = "off"
			order.ToolServers[i].Env = env
		}
		order.Beside = [][]string{{envoyProgram}}
	}
	return &order
}

func orderClaudeCode(l launch, order *shimwire.LauncherAgentOrder) {
	order.Executable, order.Model = claudeCodeBinary(roleStateHome(l.slot()), l.spec.Generation), l.spec.Model
	order.PluginDirs = []string{claudePluginDir}
	if l.claude.resume {
		order.Conversation = l.claude.session
	}
	for _, name := range slices.Sorted(maps.Keys(l.claude.servers)) {
		server := l.claude.servers[name]
		order.ToolServers = append(order.ToolServers,
			shimwire.LauncherToolServer{Name: name, Command: server.Command, Args: server.Args, Env: server.Env})
	}
}

func orderCodex(l launch, order *shimwire.LauncherAgentOrder) {
	order.Executable, order.Model, order.Effort = codexInstall.Binary, l.codex.model.ID, l.codex.model.Effort
	order.ModelGateway = &shimwire.LauncherModelGateway{URL: l.codex.base, CommandFile: l.codex.commandFile}
	if l.codex.commandFile == "" {
		order.ModelGateway.TokenFile = runtime.CodexPodTokenFile
	}
	order.Conversation = cmp.Or(l.spec.ResumeSession, l.spec.ResumeSessionID)
	order.ConversationFile = l.spec.ResumeSessionFile
	order.ToolServers = []shimwire.LauncherToolServer{{Name: "envoy", Command: codexInstall.Bun,
		Args: runtime.CodexRoleArgs(codexInstall.Plugin+"/dist/envoy-channel.js", "--host", "codex")}}
}

func launcherCommand(l launch, r *Runtime) shimwire.LauncherStart {
	dir := generationDir(l.spec.Generation)
	shim := []string{r.tools.Legion, "worker-shim", connectFlag, r.streamURL, "--boot-token-file", dir + "/" + bootTokenKey, "--pod-safety", "--stop-grace", r.terminationGrace.String()}
	if l.spec.Role != claim.RoleController {
		shim = append(shim, "--warm-codegraph")
	}
	if r.mountsProviders() {
		shim = append(shim, "--provider-env-dir", ProvidersDir)
	}
	if l.enrolls(r) {
		shim = append(shim, "--agent-secrets-key-dir", AgentSecretsKeyDir, "--pod-token-file", AgentSecretsTokenDir+"/"+AgentSecretsTokenFile, "--"+shimwire.AgentSecretsBinFlag, r.tools.AgentSecrets)
	}
	_, values := r.launchEnvironment(l)
	values = append(values, bootTokenKey+"_FILE="+dir+"/"+bootTokenKey)
	if l.spec.TaskPodUID != "" && l.spec.TaskRepositoryCredential != nil {
		values = append(values,
			workspace.TaskRepositoryVariable+"="+l.spec.Repository.String(),
			workspace.TaskDefaultBranchVariable+"="+l.spec.DefaultBranch)
	}
	if r.captureSessionEvidence && l.runsOMP() {
		shim = append(shim, "--"+shimwire.SessionEvidenceFlag, l.omp.session)
	}
	files := maps.Clone(l.secrets)
	if files == nil {
		files = map[string]string{}
	}
	if l.spec.TaskPodUID != "" && l.spec.TaskRepositoryCredential != nil && len(r.gitCA) != 0 {
		files[workspace.GitOriginCASecret] = string(r.gitCA)
		values = append(values, workspace.GitOriginCAFileVariable+"="+dir+"/"+workspace.GitOriginCASecret)
	}
	files[bootTokenKey] = l.spec.BootToken
	files[runtime.SystemPromptFile] = l.prompt
	if l.spec.UsesOMPWorkerSettings() {
		name := runtime.OMPWorkerSettingsFile
		files[name] = runtime.OMPWorkerSettingsYAML
		overlays := dir + "/" + name
		if configured := shimwire.EnvValue(values, settingsOverlays); configured != "" {
			overlays = configured + ":" + overlays
		}
		values = append(shimwire.WithoutEnv(values, settingsOverlays), settingsOverlays+"="+overlays)
	}
	if l.promptArms != "" {
		name := runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix
		files[name] = l.promptArms
		values = append(values, runtime.SystemPromptArmsVariable+"="+dir+"/"+name)
	}
	slot := l.slot()
	claudeDir, stateHome := "", roleStateHome(slot)
	if l.runsClaude() {
		claudeDir = claudeConfigDir(slot)
		files[claudeMCPFile] = l.claude.mcp
	}
	agent := l.agentArgv(r.agent)
	if l.spec.AgentProgram != "" {
		agent = slices.Clone(agentPrograms[l.spec.AgentProgram].adapter)
	}
	agentArgv := startArgv(stateHome, l.spec.Generation, l.spec.Plugins, claudeDir, r.setup,
		agent, installLockWait(r.bootTimeout, r.registrationIntervals))
	command := shimwire.LauncherStart{
		ID: "start-" + fmt.Sprint(l.spec.Generation), Generation: l.spec.Generation, Claim: string(l.spec.Claim),
		TaskScope: l.spec.TaskScope,
		Argv:      append(shim, append([]string{"--"}, agentArgv...)...), Env: values, Files: files,
		GitHubCredential: l.gitHubCredential,
	}
	if l.spec.AgentProgram != "" {
		command.Argv = agentArgv
		command.Agent = agentOrder(l, r)
		if r.runsEnvoyProgram() {
			// The launcher makes this directory for the programs beside the agent.
			command.Env = append(command.Env, "ENVOY_AGENT_SOCKET="+stateHome+"/agent/beside/envoy.sock")
		}
		return command
	}
	if !l.runsCodex() {
		command.ResumeFile = l.spec.ResumeSessionFile
		if !l.spec.ResumeByAgent {
			command.ResumeSession = l.spec.ResumeSession
		}
	}
	if l.runsOMP() {
		command.AgentExecutable = agent[0]
		if command.ResumeFile != "" {
			command.ResumeSessionID = l.spec.ResumeSessionID
		}
	}
	return command
}

func (d *launchers) checkAgentRun(token claim.Token, session *launcherSession, command shimwire.LauncherStart) error {
	if command.Agent == nil {
		return nil
	}
	if !slices.Contains(session.agentPrograms, command.Agent.Program) {
		return fmt.Errorf("launcher %s start: its launcher in pod %s runs the programs %v, and not %s",
			token, session.podUID, session.agentPrograms, command.Agent.Program)
	}
	if d.agentRuns == nil {
		return fmt.Errorf("launcher %s start: this daemon records no run of a %s program", token, command.Agent.Program)
	}
	return nil
}

func (d *launchers) recordAgentRun(ctx context.Context, token claim.Token, session *launcherSession, command shimwire.LauncherStart) error {
	if err := d.checkAgentRun(token, session, command); err != nil {
		return err
	}
	if command.Agent == nil {
		return nil
	}
	if err := d.agentRuns.Ordered(ctx, token, session.podUID, command.Generation, command.Agent.Conversation); err != nil {
		return fmt.Errorf("record the agent run of %s in pod %s before its start: %w", token, session.podUID, err)
	}
	return nil
}

func (l launch) checkStartFrame(command shimwire.LauncherStart) error {
	frame, err := shimwire.FrameLen(command)
	if err != nil {
		return err
	}
	if frame > shimwire.MaxFrameBytes {
		return &runtime.PromptTooLarge{Role: l.spec.Role, Bytes: len(l.prompt), Frame: frame}
	}
	return nil
}
