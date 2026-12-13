package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	ErrLauncherNotConnected = errors.New("the original process's launcher is not connected")
	ErrRelaunchReplacesPod  = errors.New("the relaunch would replace the pod")
	ErrProcessOutlivedStop  = errors.New("the original process outlived its stop")
)

type InPlaceRelauncher interface {
	PrepareRelaunchStop(ctx context.Context, loc Locator, storedRole claim.Role, generation uint64, backend Backend, mayReplacePod bool, attemptID string) (RelaunchStopPlan, error)
	ContinueRelaunchStop(ctx context.Context, plan RelaunchStopPlan, maySend bool) (RelaunchStopFinding, error)
}

// ProcessConn binds a connection to the launch generation its hello authenticated. A connection
// without this fact cannot carry a stop for a recorded process.
type ProcessConn interface {
	Generation() uint64
}

// RelaunchStopPlan keeps its fields private so a caller cannot change a persisted command through
// a shared locator pointer. Data and constructors copy those pointers at the boundary.
type RelaunchStopPlan struct{ data RelaunchStopPlanData }

type RelaunchStopPlanData struct {
	AttemptID        string                `json:"attemptId"`
	Target           Locator               `json:"target"`
	Role             claim.Role            `json:"role"`
	Generation       uint64                `json:"generation"`
	Backend          Backend               `json:"backend,omitempty"`
	StopGrace        time.Duration         `json:"stopGrace"`
	TmuxServer       string                `json:"tmuxServer,omitempty"`
	SandboxUID       string                `json:"sandboxUid,omitempty"`
	LauncherID       string                `json:"launcherId,omitempty"`
	LauncherStop     shimwire.LauncherStop `json:"launcherStop"`
	RequestWait      time.Duration         `json:"requestWait,omitempty"`
	MayReplacePod    bool                  `json:"mayReplacePod,omitempty"`
	PodSuspension    bool                  `json:"podSuspension,omitempty"`
	DispatchID       string                `json:"dispatchId,omitempty"`
	DispatchSequence uint64                `json:"dispatchSequence,omitempty"`
}

func cloneRelaunchTarget(loc Locator) Locator {
	if loc.Tmux != nil {
		value := *loc.Tmux
		loc.Tmux = &value
	}
	if loc.Sandbox != nil {
		value := *loc.Sandbox
		loc.Sandbox = &value
	}
	return loc
}

func NewRelaunchStopPlan(data RelaunchStopPlanData) (RelaunchStopPlan, error) {
	data.Target = cloneRelaunchTarget(data.Target)
	plan := RelaunchStopPlan{data: data}
	if err := plan.Validate(); err != nil {
		return RelaunchStopPlan{}, err
	}
	return plan, nil
}

func (p RelaunchStopPlan) Data() RelaunchStopPlanData {
	data := p.data
	data.Target = cloneRelaunchTarget(data.Target)
	return data
}

func (p RelaunchStopPlan) Validate() error {
	d := p.data
	if d.AttemptID == "" || d.Role == "" || d.Generation == 0 || d.StopGrace <= 0 {
		return errors.New("relaunch stop: attempt, stored role, generation and positive grace are required")
	}
	if err := d.Target.Validate(); err != nil {
		return fmt.Errorf("relaunch stop: %w", err)
	}
	if (d.DispatchID == "") != (d.DispatchSequence == 0) {
		return errors.New("relaunch stop: dispatch nonce and sequence must be bound together")
	}
	if d.MayReplacePod && !d.Target.Claim.IsController() {
		return errors.New("relaunch stop: only the controller may replace its pod")
	}
	switch d.Target.Runtime {
	case RuntimeSandbox:
		if d.SandboxUID == "" || d.RequestWait <= 0 || d.Generation != d.Target.Sandbox.Generation || d.LauncherStop.Generation != d.Generation {
			return errors.New("relaunch stop: original Sandbox UID, request bound and matching generations are required")
		}
		if err := d.LauncherStop.Validate(); err != nil {
			return fmt.Errorf("relaunch stop: %w", err)
		}
		if d.PodSuspension && (!d.MayReplacePod || d.DispatchSequence == 1) {
			return errors.New("relaunch stop: pod suspension needs the controller's permission and a later dispatch than the first")
		}
	case RuntimeTmux:
		if d.TmuxServer == "" || d.PodSuspension || d.MayReplacePod {
			return errors.New("relaunch stop: a private tmux server and a child-only stop are required")
		}
	default:
		return errors.New("relaunch stop: unsupported runtime")
	}
	return nil
}

func (p RelaunchStopPlan) WithDispatch(id string, sequence uint64) (RelaunchStopPlan, error) {
	if id == "" || sequence == 0 {
		return RelaunchStopPlan{}, errors.New("relaunch stop: dispatch nonce and sequence are required")
	}
	data := p.Data()
	data.DispatchID, data.DispatchSequence = id, sequence
	return NewRelaunchStopPlan(data)
}

// WithPodSuspension proposes a new subaction, not permission to perform it. The machine must
// persist a fresh dispatch nonce and sequence before handing it back with maySend.
func (p RelaunchStopPlan) WithPodSuspension() (RelaunchStopPlan, error) {
	data := p.Data()
	data.PodSuspension = true
	data.DispatchID, data.DispatchSequence = "", 0
	return NewRelaunchStopPlan(data)
}

func (p RelaunchStopPlan) MarshalJSON() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p.data)
}

func (p *RelaunchStopPlan) UnmarshalJSON(raw []byte) error {
	var data RelaunchStopPlanData
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	parsed, err := NewRelaunchStopPlan(data)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

type RelaunchStopFindingKind string

const (
	RelaunchStopUnresolved         RelaunchStopFindingKind = "unresolved"
	RelaunchStopEnded              RelaunchStopFindingKind = "ended"
	RelaunchStopNotSent            RelaunchStopFindingKind = "not_sent"
	RelaunchStopOutlived           RelaunchStopFindingKind = "outlived"
	RelaunchStopNeedsPodSuspension RelaunchStopFindingKind = "needs_pod_suspension"
)

type RelaunchNoSendProof struct {
	AttemptID        string
	DispatchID       string
	DispatchSequence uint64
	Reason           string
}

type RelaunchStopFinding struct {
	Kind        RelaunchStopFindingKind
	Observation Observation
	NoSend      *RelaunchNoSendProof
	NextPlan    *RelaunchStopPlan
}

// FirstDispatchNotSent is invocation-specific. A replay can never establish that an earlier
// invocation had no effect, even when this invocation did not begin its own write.
func FirstDispatchNotSent(plan RelaunchStopPlan, reason error) RelaunchStopFinding {
	d := plan.data
	if d.DispatchSequence != 1 || d.DispatchID == "" || reason == nil {
		return RelaunchStopFinding{Kind: RelaunchStopUnresolved}
	}
	return RelaunchStopFinding{Kind: RelaunchStopNotSent, NoSend: &RelaunchNoSendProof{
		AttemptID: d.AttemptID, DispatchID: d.DispatchID, DispatchSequence: d.DispatchSequence, Reason: reason.Error(),
	}}
}
