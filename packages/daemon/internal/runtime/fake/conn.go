package fake

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	_ runtime.Conn  = (*Conn)(nil)
	_ runtime.Conns = (*Conns)(nil)
)

type Prompt struct {
	DeliveryID string
	SendID     string
	Message    string
}

type WorkspaceWorkRead struct {
	Issue       string
	Timeout     time.Duration
	MergedHeads []string
}

type Compaction struct {
	CustomInstructions string
	Bound              time.Duration
}

type GitHubSessionStep struct {
	EnrollmentID, StepID string
	Active               bool
}

type Conn struct {
	seq           uint64
	mu            sync.Mutex
	prompts       []Prompt
	compactions   []Compaction
	compactGate   chan struct{}
	compactsHeld  int
	workReads     []WorkspaceWorkRead
	work          *runtime.WorkspaceWork
	unpushedReads []runtime.UnpushedRead
	unpushed      *runtime.UnpushedWork
	enrollments   []string
	gitHubSteps   []GitHubSessionStep
	podToken      string
	tokenReads    int
	shutdowns     int
	state         runtime.ConnState
	unresulted    string
	failures      map[string]error

	githubRoleStep bool
}

func NewConn() *Conn {
	return &Conn{failures: map[string]error{}, githubRoleStep: true}
}

func (c *Conn) Sequence() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seq
}

func (c *Conn) registered(seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq = seq
}

func (c *Conn) Prompt(_ context.Context, send runtime.Send, message string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	deliveryID := send.Delivery
	c.prompts = append(c.prompts, Prompt{DeliveryID: deliveryID, SendID: send.ID, Message: message})
	if err := c.failures["Prompt"]; err != nil {
		return err
	}
	c.unresulted = deliveryID
	return nil
}

func (c *Conn) TakePromptResult() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delivery := c.unresulted
	c.unresulted = ""
	return delivery, delivery != ""
}

func (c *Conn) GetState(_ context.Context) (runtime.ConnState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.failures["GetState"]; err != nil {
		return runtime.ConnState{}, err
	}
	return c.state, nil
}

func (c *Conn) Shutdown(_ context.Context) error { return nil }

func (c *Conn) Compact(ctx context.Context, customInstructions string, bound time.Duration) error {
	c.mu.Lock()
	c.compactions = append(c.compactions, Compaction{CustomInstructions: customInstructions, Bound: bound})
	gate, err := c.compactGate, c.failures["Compact"]
	if gate != nil {
		c.compactsHeld++
	}
	c.mu.Unlock()
	if gate != nil {
		defer func() {
			c.mu.Lock()
			c.compactsHeld--
			c.mu.Unlock()
		}()
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (c *Conn) CompactsHeld() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.compactsHeld
}

func (c *Conn) Compactions() []Compaction {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.compactions)
}

func (c *Conn) HoldCompact() func() {
	gate := make(chan struct{})
	c.mu.Lock()
	c.compactGate = gate
	c.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (c *Conn) RefuseCompact(reason string) {
	if reason == "" {
		c.fail("Compact", nil)
		return
	}
	c.fail("Compact", compactRefusal{reason: reason})
}

type compactRefusal struct{ reason string }

func (r compactRefusal) Error() string         { return "compact: " + r.reason }
func (r compactRefusal) RefusalReason() string { return r.reason }

func (c *Conn) FailCompact(err error) { c.fail("Compact", err) }

func (c *Conn) ReadUnpushed(_ context.Context, read runtime.UnpushedRead, _ time.Duration) (runtime.UnpushedWork, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unpushedReads = append(c.unpushedReads, read)
	if c.unpushed == nil {
		return runtime.UnpushedWork{}, errors.New("fake: the agent's side reads no workspace for unpushed work")
	}
	return *c.unpushed, nil
}

func (c *Conn) SetUnpushedWork(w runtime.UnpushedWork) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unpushed = &w
}

func (c *Conn) UnpushedReads() []runtime.UnpushedRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.unpushedReads)
}

func (c *Conn) WorkspaceWork(_ context.Context, issue string, timeout time.Duration, mergedHeads []string) (runtime.WorkspaceWork, error) {
	frame := shimwire.WorkspaceWork{ID: "fake", Issue: issue, TimeoutMs: int(timeout.Milliseconds()), MergedHeads: mergedHeads}
	if err := frame.Validate(); err != nil {
		return runtime.WorkspaceWork{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workReads = append(c.workReads, WorkspaceWorkRead{Issue: issue, Timeout: timeout, MergedHeads: slices.Clone(mergedHeads)})
	if err := c.failures["WorkspaceWork"]; err != nil {
		return runtime.WorkspaceWork{}, err
	}
	if c.work == nil {
		return runtime.WorkspaceWork{}, errors.New("fake: the shim was asked to read its workspace, and the test set no reading (SetWorkspaceWork)")
	}
	work := *c.work
	work.Commits = slices.Clone(work.Commits)
	return work, nil
}

func (c *Conn) SetWorkspaceWork(w runtime.WorkspaceWork) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.work = &w
}

func (c *Conn) WorkspaceWorkReads() []WorkspaceWorkRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.workReads)
}

func (c *Conn) FailWorkspaceWork(err error) { c.fail("WorkspaceWork", err) }

func (c *Conn) AgentSecretsEnrollment(_ context.Context, enrollmentID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.enrollments = append(c.enrollments, enrollmentID)
	return c.failures["AgentSecretsEnrollment"]
}

func (c *Conn) SupportsGitHubRoleStep() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.githubRoleStep
}

func (c *Conn) SetSupportsGitHubRoleStep(supported bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.githubRoleStep = supported
}

func (c *Conn) GitHubSessionStep(_ context.Context, enrollmentID, stepID string, active bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gitHubSteps = append(c.gitHubSteps, GitHubSessionStep{EnrollmentID: enrollmentID, StepID: stepID, Active: active})
	return c.failures["GitHubSessionStep"]
}

func (c *Conn) GitHubSessionSteps() []GitHubSessionStep {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.gitHubSteps)
}

func (c *Conn) FailGitHubSessionStep(err error) { c.fail("GitHubSessionStep", err) }

func (c *Conn) AgentSecretsToken(_ context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokenReads++
	if err := c.failures["AgentSecretsToken"]; err != nil {
		return "", err
	}
	if c.podToken == "" {
		return "", errors.New("fake: the shim was asked for its projected token, and the test set none (SetAgentSecretsToken)")
	}
	return c.podToken, nil
}

func (c *Conn) SetAgentSecretsToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.podToken = token
}

func (c *Conn) TokenReads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokenReads
}

func (c *Conn) ModelTotals(_ context.Context) (runtime.LaunchTotals, error) {
	return runtime.LaunchTotals{}, errors.New("fake: the shim was asked for its model totals, and the double counts none")
}

func (c *Conn) Prompts() []Prompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Prompt(nil), c.prompts...)
}

func (c *Conn) Enrollments() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.enrollments...)
}

func (c *Conn) SetStreaming(streaming bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.IsStreaming = streaming
}

func (c *Conn) FailPrompt(err error) { c.fail("Prompt", err) }

func (c *Conn) RefusePrompt(reason string) {
	c.fail("Prompt", promptRefusal{reason: reason})
}

type promptRefusal struct{ reason string }

func (r promptRefusal) Error() string         { return r.reason + ": " + runtime.ErrPromptRefused.Error() }
func (r promptRefusal) Is(target error) bool  { return target == runtime.ErrPromptRefused }
func (r promptRefusal) RefusalReason() string { return r.reason }

func (c *Conn) FailGetState(err error) { c.fail("GetState", err) }

func (c *Conn) FailAgentSecretsToken(err error) { c.fail("AgentSecretsToken", err) }

func (c *Conn) fail(method string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures[method] = err
}

type Conns struct {
	mu            sync.Mutex
	conns         map[claim.Token]runtime.Conn
	registrations uint64
}

func NewConns() *Conns {
	return &Conns{conns: map[claim.Token]runtime.Conn{}}
}

func (c *Conns) Conn(token claim.Token) (runtime.Conn, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn, ok := c.conns[token]
	return conn, ok
}

func (c *Conns) Register(token claim.Token, conn runtime.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.registrations++
	if numbered, ok := conn.(interface{ registered(uint64) }); ok {
		numbered.registered(c.registrations)
	}
	c.conns[token] = conn
}

func (c *Conns) Remove(token claim.Token) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.conns, token)
}
