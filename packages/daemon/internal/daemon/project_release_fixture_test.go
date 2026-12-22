package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// releaseRecord keeps the release's record in memory while its claims use the supervisor's store.
// It can refuse a write or lose the answer after accepting it to exercise the release's retries.
type releaseRecord struct {
	stop             []store.ProjectReleaseClaim
	takenOver        []store.TakenOverIdleRelease
	claims           *outboxClaimStore
	finished         chan json.RawMessage
	finishFails      int
	loseFinishAnswer bool
	claimsFails      int
	claimsErr        error
	replacementsErr  error
	forgetErr        error
	activityRead     func(claim.Token)

	mu           sync.Mutex
	finishes     int
	taken        bool
	reads        int
	replacements []store.PodReplacement
	forgot       []string
}

// PauseRefusesProjectRelease answers that no pause holds the project: the release's refusal is
// the store's own, which TestAProjectReleaseIsRefusedWhileAPauseHoldsTheProject runs over a real
// one.
func (*releaseRecord) PauseRefusesProjectRelease(context.Context, string) error { return nil }

func (s *releaseRecord) StartProjectRelease(_ context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (store.ProjectRelease, []store.TakenOverIdleRelease, []store.ProjectReleaseClaim, error) {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return store.ProjectRelease{}, nil, nil, err
	}
	startedAt := now().UTC()
	return store.ProjectRelease{ID: 1, Project: project, StartedAt: startedAt, BoundAt: startedAt.Add(bound)}, s.takenOver, s.stop, nil
}

func (*releaseRecord) RecordProjectRelease(context.Context, int64, json.RawMessage) error { return nil }

func (s *releaseRecord) FinishProjectRelease(_ context.Context, id int64, result json.RawMessage, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishes++
	switch {
	case s.taken:
		return fmt.Errorf("finish project release %d: %w", id, store.ErrNoUnfinishedProjectRelease)
	case s.finishes <= s.finishFails:
		return errors.New("the store refused the finish")
	}
	s.taken = true
	s.finished <- result
	if s.loseFinishAnswer {
		return errors.New("the connection closed before the store answered")
	}
	return nil
}

func (s *releaseRecord) finishWrites() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finishes
}

func (*releaseRecord) ReadProjectRelease(context.Context, string) (store.ProjectRelease, bool, error) {
	return store.ProjectRelease{}, false, nil
}

func (*releaseRecord) ProjectReleaseStopSet(context.Context, string) ([]store.ProjectReleaseClaim, error) {
	return nil, nil
}

func (s *releaseRecord) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.claims.mu.Lock()
	defer s.claims.mu.Unlock()
	c, ok := s.claims.claims[token]
	return c, ok, nil
}

func (s *releaseRecord) IssuesClaims(_ context.Context, _ string, issues []string) ([]supervise.Claim, error) {
	s.mu.Lock()
	s.reads++
	refused := s.reads <= s.claimsFails
	s.mu.Unlock()
	if refused {
		if s.claimsErr != nil {
			return nil, s.claimsErr
		}
		return nil, errors.New("the store refused the read of the claims")
	}
	s.claims.mu.Lock()
	defer s.claims.mu.Unlock()
	claims := make([]supervise.Claim, 0, len(s.claims.claims))
	for _, c := range s.claims.claims {
		if slices.Contains(issues, c.Issue) {
			claims = append(claims, c)
		}
	}
	return claims, nil
}

// ClaimActivity is the activity report the machines store for token's claim at launch generation,
// as the store reads it (store.Store.ClaimActivity): none for another launch, nor for a launch
// that has reported nothing. Once it read the claim, it calls activityRead where that is set.
func (s *releaseRecord) ClaimActivity(ctx context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	c, ok, _ := s.ReadClaim(ctx, token)
	if s.activityRead != nil {
		s.activityRead(token)
	}
	if !ok || c.Generation != generation || c.ActivityAt.IsZero() {
		return supervise.ActivityReport{}, false, nil
	}
	return supervise.ActivityReport{At: c.ActivityAt, Background: c.ActivityBackground, Kinds: c.ActivityKinds}, true, nil
}

func (s *releaseRecord) claimReads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// EndPodHoldStreaks ends nothing: no hold of this store's pods stands. The end of a deleted pod's
// streaks is the store's own, which TestAProjectReleaseEndsTheHoldOfThePodItDeletes runs over a
// real one.
func (*releaseRecord) EndPodHoldStreaks(context.Context, string, string) error { return nil }

func (s *releaseRecord) PodReplacements(context.Context, string) ([]store.PodReplacement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replacementsErr != nil {
		return nil, s.replacementsErr
	}
	return slices.Clone(s.replacements), nil
}

func (s *releaseRecord) ForgetPodReplacement(_ context.Context, _, issue, operation string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forgetErr != nil {
		return s.forgetErr
	}
	s.replacements = slices.DeleteFunc(s.replacements, func(r store.PodReplacement) bool { return r.Issue == issue && r.Operation == operation })
	s.forgot = append(s.forgot, operation)
	return nil
}

// releasePods keeps the Kubernetes boundary in process. It runs the authorization and
// replacement settlement before recording a delete, in the same order as the real runtime.
type releasePods struct {
	sandboxes       []runtime.ProjectSandbox
	storeListFails  int
	listFails       int
	releaseErr      error
	deleteErr       error
	storeListErr    error
	acts            map[runtime.RecordedAct]runtime.ActState
	actErr          error

	mu            sync.Mutex
	deleted       []string
	removed       []string
	released      []claim.Token
	reads         int
	launcherReads int
	storeLists    int
	lists         int
}

func (p *releasePods) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	if ok, err := authorize(ctx); err != nil || !ok {
		return err
	}
	for _, s := range settle {
		if err := s(ctx, p.readAct); err != nil {
			return err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.deleteErr != nil {
		return p.deleteErr
	}
	p.deleted = append(p.deleted, issue)
	return nil
}

// readAct is the runtime's read of a recorded act under the pod's launch turn (runtime.ActRead):
// actErr where it is set, and otherwise the state acts names for act, uncertain for one it does
// not name.
func (p *releasePods) readAct(_ context.Context, act runtime.RecordedAct) (runtime.ActState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.actErr != nil {
		return runtime.ActUncertain, p.actErr
	}
	if state, ok := p.acts[act]; ok {
		return state, nil
	}
	return runtime.ActUncertain, nil
}

func (p *releasePods) PodWorkspaceWork(context.Context, string, bool, []string) (runtime.WorkspaceWork, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.launcherReads++
	return runtime.WorkspaceWork{}, errors.New("unexpected launcher workspace read")
}

func (p *releasePods) ProjectSandboxes(context.Context) ([]runtime.ProjectSandbox, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.storeLists++
	if p.storeLists <= p.storeListFails {
		if p.storeListErr != nil {
			return nil, p.storeListErr
		}
		return nil, errors.New("the Sandbox store may be stale: its watch has failed")
	}
	return p.sandboxes, nil
}

func (p *releasePods) ProjectSandboxesFromAPI(context.Context) ([]runtime.ProjectSandbox, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lists++
	if p.lists <= p.listFails {
		return nil, errors.New("the API server answered 503")
	}
	return p.sandboxes, nil
}

func (p *releasePods) ReadUnpushed(context.Context, runtime.UnpushedRead, claim.Token) (runtime.UnpushedWork, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return runtime.UnpushedWork{}, errors.New("unexpected role workspace read")
}

func (p *releasePods) DeleteProjectSandbox(_ context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.deleteErr != nil {
		return p.deleteErr
	}
	p.removed = append(p.removed, name)
	return nil
}

func (p *releasePods) ReleaseProjectController(_ context.Context, token claim.Token) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.released = append(p.released, token)
	return p.releaseErr
}

// releaseRetry is the first wait before a failed write of a release a test builds is tried again,
// the pause between two tries of its read of the claims or of its arm of a backstop, and the pause
// between two of its lists of the project: short, so a test that fails a write, a read, an arm or
// a list waits milliseconds rather than the daemon's seconds, and never zero, which would make a
// try follow a failed one at once.
const releaseRetry = 10 * time.Millisecond

func testReleaser(ctx context.Context, mark *projectRelease, st projectReleaseStore, sup *supervisor, pods *releasePods) *projectReleaser {
	return &projectReleaser{ctx: ctx, project: "legion", dispatchProject: "LEGION", mark: mark, store: st, machines: sup, pods: pods,
		defaultBound: time.Minute, stopTimeout: time.Second, reread: time.Second, poll: 10 * time.Millisecond,
		retry: releaseRetry, listPause: releaseRetry, now: time.Now, log: quietLogger()}
}

// runRelease runs a project release of the project legion over sup's machines, pods and records,
// whose finished channel it reads, with a bound of a second, and answers the result its finish
// recorded. A claim that never settles costs the bound and then the stop timeout before its pod is
// left (stopDeadline), so both are short. Each of configure is applied to the releaser before it
// starts.
func runRelease(t *testing.T, records *releaseRecord, sup *supervisor, pods *releasePods, configure ...func(*projectReleaser)) api.ProjectReleaseResult {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := testReleaser(ctx, &projectRelease{}, records, sup, pods)
	for _, c := range configure {
		c(r)
	}
	if _, started, err := r.Start(ctx, time.Second, false); err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	var result api.ProjectReleaseResult
	select {
	case raw := <-records.finished:
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the release did not record its finish")
	}
	return result
}

// answerAtOnce has a release write its asks as an outbox does, and has each asked role's session
// answer at once, as a role the ask reached answers it.
func answerAtOnce(sup *supervisor) func(*projectReleaser) {
	return func(r *projectReleaser) {
		r.enqueue = func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
			for _, payload := range payloads {
				ask, ok := payload.(record.UpdateAsk)
				if !ok {
					return false, fmt.Errorf("the release wrote %T, want only its asks", payload)
				}
				token, err := ask.ClaimOf("legion", issue)
				if err != nil {
					return false, err
				}
				m, ok := sup.Machine(token)
				if !ok {
					return false, fmt.Errorf("the release asked %s, which no machine supervises", token)
				}
				held := m.View()
				if err := r.Answer(ctx, token, held.Session, held.Generation, passedOverHead); err != nil {
					return false, err
				}
			}
			return true, nil
		}
	}
}
