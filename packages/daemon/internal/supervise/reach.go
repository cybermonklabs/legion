package supervise

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/timewords"
)

const UnreachableAfter = 20 * time.Minute

var (
	ErrRelaunchGuard = errors.New("the relaunch guard refuses the claim")
	ErrTreeRefusesLaunch = errors.New("the claim's tree allows it no launch, so nothing was stopped")
	ErrTreeCheckFailed = errors.New("the daemon could not read the claim's tree lifecycle, so nothing was stopped")
	ErrOperatorSuspensionHeld = errors.New("an operator's suspension is held over the claim")
	ErrSuspensionWaiting = errors.New("a suspension reached the claim during recovery and decides its process")
	ErrRelaunchPending = errors.New("the claim has a pending relaunch stop")
)

type RequestRelaunch struct {
	Claim claim.Token
	Step StepRecord
	Cause string
	MayReplacePod bool
	At time.Time
}

func (RequestRelaunch) isEvent() {}

func RelaunchGuard(c Claim, steppedAt, now time.Time) string {
	last := c.Step.LastStep()
	if steppedAt.After(last) { last = steppedAt }
	if !last.IsZero() && now.Sub(last) < UnreachableAfter {
		return fmt.Sprintf("its worker stream showed a step at %s, less than %s ago", last.UTC().Format(time.RFC3339), timewords.Words(UnreachableAfter))
	}
	if open := c.Step; open.CallID != "" && (open.EndedAt.IsZero() || open.EndedAt.Before(open.StartedAt)) && open.Tool != "wait" {
		return fmt.Sprintf("its open call is %s (%s), not a wait", open.Tool, open.CallID)
	}
	if c.ActivityAt.IsZero() { return "its session has sent no activity report since its launch, so nothing says what it is waiting on" }
	if c.ActivityBackground {
		kinds := "background work of no named kind"
		if len(c.ActivityKinds) > 0 { kinds = strings.Join(c.ActivityKinds, ", ") }
		return fmt.Sprintf("its last activity report, at %s, shows background work running: %s", c.ActivityAt.UTC().Format(time.RFC3339), kinds)
	}
	if c.inTurn() && c.ActivityAt.After(c.LastTurnStart) && now.Sub(c.ActivityAt) < UnreachableAfter {
		return fmt.Sprintf("its session sent an activity report at %s, less than %s ago, in the turn it began at %s, so its process still runs that turn", c.ActivityAt.UTC().Format(time.RFC3339), timewords.Words(UnreachableAfter), c.LastTurnStart.UTC().Format(time.RFC3339))
	}
	return ""
}

func (c Claim) inTurn() bool {
	_, open := c.OpenTurn()
	return c.State == StateWorking && open
}

func EvaluateRelaunchGuard(c Claim, steppedAt, now time.Time, heartbeatContract int) string {
	if why := RelaunchGuard(c, steppedAt, now); why != "" { return why }
	return openTurnGuardRefusal(c, heartbeatContract)
}

func openTurnGuardRefusal(c Claim, heartbeatContract int) string {
	if !c.inTurn() { return "" }
	if c.PluginContract < heartbeatContract { return "its open turn's plugin does not support the activity heartbeat required for reach recovery" }
	if !c.ProcessBackend.Matches(c) { return "its open turn has an unknown process backend" }
	backend := c.ProcessBackend.Backend
	if runtime.Of(backend) == runtime.BackendClaude { return "its open turn on Claude Code has no in-turn activity heartbeat" }
	return ""
}
