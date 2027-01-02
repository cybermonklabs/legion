package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"slices"
	"strings"
=======
	"net"
	"os"
	"strconv"
	"sync"
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/omprules"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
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
	*launcherconn.Launchers

	leakCheckSetting leakguard.Setting
	leakCheck        LeakCheckReader
	leakCheckHop     time.Duration
	beforeStart      func(ctx context.Context, token claim.Token)
	keptStart        runtime.KeptPodStart
	memoryKills      memoryKillQueues
	volume           runtime.VolumeReported
	log              *slog.Logger
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
=======
type launcherSession struct {
	owner            *launchers
	token            claim.Token
	issue            string
	keptSince        time.Time
	id               string
	podUID           string
	resumesBySession bool
	credentialWait   bool

	mu                 sync.Mutex
	conn               net.Conn
	write              *shimwire.Writer
	state              shimwire.LauncherState
	ready              chan struct{}
	waiters            map[string]chan shimwire.Frame
	closed             bool
	leakCheckTag       string
	leakCheckInstalled bool
}

>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
func newLaunchers(setting leakguard.Setting, leakCheck LeakCheckReader, keptStart runtime.KeptPodStart, guardKilled runtime.MemoryGuardKilled,
	controllerKilled runtime.ControllerMemoryGuardKilled, volume runtime.VolumeReported, agentRuns launcherconn.AgentRuns, log *slog.Logger) *launchers {
	d := &launchers{leakCheckSetting: setting, leakCheck: leakCheck, leakCheckHop: leakCheckHopBound,
		keptStart: keptStart, memoryKills: newMemoryKillQueues(guardKilled, controllerKilled, log), volume: volume, log: log}
	d.Launchers = launcherconn.New(agentRuns, d.podReport, log)
	return d
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
func (d *launchers) podReport(session *launcherconn.Session, report shimwire.Frame) {
	switch report := report.(type) {
	case shimwire.LauncherRestored:
		d.earlierRestoreReport(session, report)
	case shimwire.LauncherMemoryKill:
		d.memoryKilled(session, report)
	case shimwire.LauncherVolumeReport:
		d.volumeReported(session, report)
	}
}

func (d *launchers) podLaunchers(issue, podUID string) (reader *launcherconn.Session, silent []claim.Token) {
	sessions := d.Sessions()
	slices.SortFunc(sessions, func(a, b *launcherconn.Session) int { return strings.Compare(string(a.Token), string(b.Token)) })
	for _, session := range sessions {
		switch {
		case session.Issue != issue || session.PodUID != podUID || !session.Ready():
		case !session.ReadsWorkspace:
			silent = append(silent, session.Token)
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

func (r *Runtime) launcherRead(ctx context.Context, issue, pod string, session *launcherconn.Session, allHeads bool, heads *requestHeads) (runtime.WorkspaceWork, error) {
	work, err := retryMergedHeadWidth(r, heads, workspaceWorkFrames, []any{"issue", issue, "pod", pod, "launcher", session.Token},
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

func (r *Runtime) launcherRequest(ctx context.Context, issue, pod string, session *launcherconn.Session, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	none := runtime.WorkspaceWork{PodUID: pod}
	id := rand.Text()
	budget := runtime.WorkspaceReadBudget(ctx, r.slowCommandTimeout)
	frame := shimwire.WorkspaceWork{ID: id, Issue: issue, TimeoutMs: int(budget.Milliseconds()), AllHeads: allHeads, MergedHeads: mergedHeads}
	if err := frame.Validate(); err != nil {
		return none, fmt.Errorf("read %s's workspace: %w", issue, err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget+apiTimeout)
	defer cancel()
	answer, _, err := r.launchers.RequestSession(bounded, session, frame, id)
	if err != nil {
		return none, fmt.Errorf("read %s's workspace through launcher %s of pod %s: %w", issue, session.Token, pod, err)
	}
	result, ok := answer.(shimwire.WorkspaceWorkResult)
	if !ok {
		return none, fmt.Errorf("read %s's workspace through launcher %s: answered by a %s frame", issue, session.Token, answer.FrameType())
	}
	if result.OK && allHeads && !result.AllHeads {
		return none, fmt.Errorf("read %s's workspace through launcher %s: the launcher answered clean without counting side heads and did not make the all-head read asked in its place: its reply did not affirm it (a launcher older than that read reads only the work under working copies and bookmarks)", issue, session.Token)
	}
	work, refused, err := runtime.WorkspaceWorkOf(result)
	switch {
	case err != nil:
		return none, fmt.Errorf("read %s's workspace through launcher %s: %w", issue, session.Token, err)
	case refused != "":
		return none, fmt.Errorf("read %s's workspace through launcher %s: the launcher refused: %w", issue, session.Token, launcherRefusal(refused))
	}
	work.PodUID = pod
	return work, nil
=======
func (d *launchers) accept(token claim.Token, issue string, keptSince time.Time, hello shimwire.LauncherHello) *launcherSession {
	s := &launcherSession{owner: d, token: token, issue: issue, keptSince: keptSince, id: hello.LauncherID, podUID: hello.PodUID,
		ready: make(chan struct{}), waiters: map[string]chan shimwire.Frame{},
		leakCheckTag: hello.LeakCheckTag, leakCheckInstalled: hello.LeakCheckInstalled, resumesBySession: hello.ResumesBySession,
		credentialWait: hello.CredentialWait}
	d.mu.Lock()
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
			s.mu.Lock()
			s.state = value
			select {
			case <-s.ready:
			default:
				close(s.ready)
			}
			s.mu.Unlock()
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
		case shimwire.LauncherLeakCheckResult:
			s.deliver(sliceWaiter(value.ID, value.Index), value)
		case shimwire.LauncherRestored:
			s.owner.earlierRestoreReport(s, value)
		case shimwire.LauncherMemoryKill:
			s.owner.memoryKilled(s, value)
		case shimwire.LauncherVolumeReport:
			s.owner.volumeReported(s, value)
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

func (d *launchers) state(token claim.Token, podUID string) (shimwire.LauncherState, bool) {
	d.mu.Lock()
	session := d.sessions[token]
	d.mu.Unlock()
	if session == nil || session.podUID != podUID {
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
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
}

const leakCheckHopBound = 2 * time.Minute

func (d *launchers) serveLeakCheck(ctx context.Context, token claim.Token, podUID string,
	prepare func(*launcherconn.Session, leakguard.Served) (string, error),
) (*launcherconn.Session, error) {
	refuse := func(what string, err error) error {
		return runtime.LeakCheckRefusal{Cause: leakguard.Cause(what, err)}
	}
	session, err := d.Await(ctx, token, podUID)
	if err != nil {
		return nil, fmt.Errorf("launcher %s did not connect: %w", token, err)
	}
	tag := session.LeakCheckTag
	if tag == "" || session.LeakCheckInstalled.Load() || !d.leakCheckSetting.Configured() {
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
	if !d.Current(session) {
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
		answer, confirmed, err := d.RequestSession(hop, session, frame, launcherconn.SliceWaiter(frame.ID, frame.Index))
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
		confirmed.LeakCheckInstalled.Store(true)
		d.log.Info("launcher leak check: the pod's launcher installed the shared public leak check the daemon read",
			"launcher", token, "pod", podUID, "repository", d.leakCheckSetting.Repository.String(), "tag", tag,
			"manifest_sha256", served.ManifestSHA256, "configured_manifest_sha256", d.leakCheckSetting.ManifestSHA256,
			"bytes", len(served.Body), "slices", len(served.Frames))
		return session, nil
	}
	return nil, refuse(fmt.Sprintf("the pod's launcher took every slice of %s without installing it", tag), nil)
}

const keptPodRecordBound = 2 * time.Minute

func (d *launchers) recordKeptPod(ctx context.Context, session *launcherconn.Session) error {
	if d.keptStart == nil || session.Issue == "" || session.KeptSince.IsZero() {
		return nil
	}
	recording, cancel := context.WithTimeout(ctx, keptPodRecordBound)
	defer cancel()
	if err := d.keptStart(recording, session.Issue, session.PodUID, session.KeptSince); err != nil {
		return runtime.KeptPodUnrecorded{PodUID: session.PodUID, KeptSince: session.KeptSince, Err: err}
	}
	return nil
}

func (d *launchers) earlierRestoreReport(s *launcherconn.Session, report shimwire.LauncherRestored) {
	level := slog.LevelInfo
	if !report.OK {
		level = slog.LevelWarn
	}
	d.log.Log(context.Background(), level, "launcher: an earlier launcher reported a restore of a released workspace's saved work, which this daemon does not keep; the report is dropped and the connection stays open",
		"issue", s.Issue, "launcher", s.Token, "pod", s.PodUID, "sequence", report.ID, "release", report.Release, "ok", report.OK, "error", report.Error)
}

func (d *launchers) memoryKilled(s *launcherconn.Session, report shimwire.LauncherMemoryKill) {
	if err := report.Validate(); err != nil {
		d.log.Warn("launcher memory guard: the pod's launcher sent a kill report the daemon cannot apply, which is dropped; the connection stays open",
			"issue", s.Issue, "launcher", s.Token, "pod", s.PodUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID, "error", err)
		return
	}
	controller := s.Issue == ""
	if (controller && d.memoryKills.controllerKilled == nil) || (!controller && d.memoryKills.guardKilled == nil) {
		setter := "opts.MemoryGuardKilled"
		if controller {
			setter = "opts.ControllerMemoryGuardKilled"
		}
		d.log.Warn("launcher memory guard: the pod's launcher reported a kill and this runtime has no receiver for it, which is dropped; "+
			"the daemon sets one in internal/daemon/kubernetes.go's sandboxRuntime ("+setter+")",
			"issue", s.Issue, "launcher", s.Token, "pod", s.PodUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID)
		return
	}
	d.memoryKills.enqueue(s.Issue, s.Token, s.PodUID, report)
}

func (d *launchers) volumeReported(s *launcherconn.Session, report shimwire.LauncherVolumeReport) {
	if err := report.Validate(); err != nil {
		d.log.Warn("launcher volume: the pod's cache trimmer sent a report the daemon refuses, which is dropped; the connection stays open",
			"issue", s.Issue, "launcher", s.Token, "pod", s.PodUID, "trimmer", report.Trimmer, "episode", report.Episode, "error", err)
		return
	}
	if d.volume == nil {
		d.log.Warn("launcher volume: the pod's cache trimmer reported a sweep and this runtime has no receiver for it, which is dropped; "+
			"the daemon sets one in internal/daemon/kubernetes.go's sandboxRuntime (opts.VolumeReported = reports.report)",
			"issue", s.Issue, "launcher", s.Token, "pod", s.PodUID, "trimmer", report.Trimmer, "episode", report.Episode)
		return
	}
	if s.Issue == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
	defer cancel()
	if err := d.volume(ctx, s.Issue, s.PodUID, report); err != nil {
		d.log.Warn("launcher volume: the pod's cache trimmer reported a sweep the daemon could not record, which is dropped",
			"issue", s.Issue, "launcher", s.Token, "pod", s.PodUID, "trimmer", report.Trimmer, "episode", report.Episode, "error", err)
	}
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

var agentAdapterArgv = []string{"/usr/local/bin/node",
	"/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"}

const skillInstaller = "/opt/legion/bin/activate-role"

func agentOrder(l launch, r *Runtime) *shimwire.LauncherAgentOrder {
	slot := l.slot()
	order := shimwire.LauncherAgentOrder{
		Program: l.spec.AgentProgram, Issue: l.spec.Issue, Role: string(l.spec.Role), RoleType: string(cmp.Or(l.spec.ServesAs, l.spec.Role)),
		Directory: l.workspace, RoleTextFile: systemPromptPath(l.spec.Generation),
		SkillInstaller: skillInstaller, NewTries: launcherconn.AgentNewTries,
	}
	if l.runsOMP() {
		order.Executable, order.Model, order.Conversation = r.agent[0], l.spec.OhMyPiModel(), l.omp.session
	} else {
		order.Executable, order.Model = rolestart.ClaudeCodeBinary(launcher.RoleStateHome(string(slot)), l.spec.Generation), l.spec.Model
		order.PluginDirs = []string{claudePluginDir}
		if l.claude.resume {
			order.Conversation = l.claude.session
		}
	}
	if r.mountsProviders() {
		order.ProviderEnvDir = ProvidersDir
	}
	for _, name := range slices.Sorted(maps.Keys(l.claude.servers)) {
		server := l.claude.servers[name]
		order.ToolServers = append(order.ToolServers,
			shimwire.LauncherToolServer{Name: name, Command: server.Command, Args: server.Args, Env: server.Env})
	}
	return &order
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
		values = append(values, workspace.TaskRepositoryVariable+"="+l.spec.Repository.String())
	}
	if l.spec.TaskWorktree != nil || l.spec.TaskPodUID != "" && l.spec.TaskRepositoryCredential != nil {
		values = append(values, workspace.TaskDefaultBranchVariable+"="+l.spec.DefaultBranch)
	}
	if task := l.spec.TaskWorktree; task != nil {
		values = append(values, workspace.TaskWorktreeNameVariable+"="+task.Name, workspace.TaskWorktreeHeadVariable+"="+task.Revision)
	}
	if r.captureSessionEvidence && l.runsOMPBridge() {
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
	if l.runsOMP() {
		name := runtime.OMPWorkerSettingsFile
		files[name] = runtime.OMPWorkerSettingsYAML
		overlays := dir + "/" + name
		if configured := shimwire.EnvValue(values, settingsOverlays); configured != "" {
			overlays += ":" + configured
		}
		values = append(shimwire.WithoutEnv(values, settingsOverlays), settingsOverlays+"="+overlays)
	}
	if l.promptArms != "" {
		name := runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix
		files[name] = l.promptArms
		values = append(values, runtime.SystemPromptArmsVariable+"="+dir+"/"+name)
	}
	if l.ompRules && l.runsOMP() {
		maps.Copy(files, omprules.Files())
	}
	slot := l.slot()
	claudeDir, stateHome := "", launcher.RoleStateHome(string(slot))
	if l.runsClaude() {
		claudeDir = rolestart.ClaudeConfigDir(slot)
		files[claudeMCPFile] = l.claude.mcp
	}
	agent := l.agentArgv(r.agent)
	if l.spec.AgentProgram != "" && !l.runsOMP() {
		agent = slices.Clone(agentAdapterArgv)
	}
	agentArgv := rolestart.StartArgv(stateHome, l.spec.Generation, l.spec.Plugins, claudeDir, r.setup,
		agent, rolestart.InstallLockWait(r.bootTimeout, r.registrationIntervals))
	command := shimwire.LauncherStart{
		ID: "start-" + fmt.Sprint(l.spec.Generation), Generation: l.spec.Generation, Claim: string(l.spec.Claim),
		TaskScope: l.spec.TaskScope,
		Argv:      append(shim, append([]string{"--"}, agentArgv...)...), Env: values, Files: files,
		GitHubCredential: l.gitHubCredential,
	}
	if l.spec.AgentProgram != "" {
		command.Argv = agentArgv
		command.Agent = agentOrder(l, r)
		if l.spec.Role != claim.RoleController {
			command.Env = append(command.Env, shimwire.WarmCodegraphEnv+"=1")
		}
		return command
	}
	switch {
	case l.runsClaude() && l.spec.ResumeSessionFile == "" && l.spec.ResumeSession != "":
		command.ResumeFile = l.claudeTranscript()
	case !l.runsCodex():
		command.ResumeFile = l.spec.ResumeSessionFile
		if !l.spec.ResumeByAgent {
			command.ResumeSession = l.spec.ResumeSession
		}
	}
	if l.spec.PrepareTaskPodStart != nil && (command.ResumeSession != "" || command.ResumeFile != "") {
		command.ID += "-resume"
	}
	if l.runsOMP() {
		command.AgentExecutable = agent[0]
		if command.ResumeFile != "" {
			command.ResumeSessionID = l.spec.ResumeSessionID
		}
	}
	return command
}

func (l launch) claudeTranscript() string {
	dir := l.workspace
	if task := l.spec.TaskWorktree; task != nil {
		if taskDir, err := workspace.TaskDir(l.workspace, task.Name); err == nil {
			dir = taskDir
		}
	}
	return claudelaunch.TranscriptPath(rolestart.ClaudeConfigDir(l.slot()), dir, l.spec.ResumeSession)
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
