package api

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// OperatorClaim is a claim as the operator sees it: every field of the claim record the decision
// table files in the operator column, which these routes alone carry, and all but five of the
// fields it files in the agents column (ClaimRecordFields, internal/api's recordfields.go). The
// five it leaves to the agent surfaces are `servingGeneration`, `pendingCause`,
// `providerErrorRun`, `updateReasons` and `givenEntry`, the last of which an issue's own view
// carries and no claim's; the table's withheld column reaches no surface at all,
// the claim's two hashes among it. Two fields stand here whole where a claim view reduces them:
// the four counts, under `budgets` and again inside `failure`, and the pending task with its
// text, under `pending`, where a look's task has its look id withheld (DeliveryView.Task). Three
// keys below are no field of the claim record and stand on the answer of the one route that
// writes them rather than on every claim: ForgottenSession, ForgottenSessionFile and
// PhaseNotRestarted.
type OperatorClaim struct {
	Token                claim.Token       `json:"token"`
	Tree                 string            `json:"tree"`
	Issue                string            `json:"issue"`
	Role                 claim.Role        `json:"role"`
	Generation           uint64            `json:"generation"`
	State                string            `json:"state"`
	Session              string            `json:"session"`
	SessionFile          string            `json:"sessionFile"`
	ForgottenSession     string            `json:"forgottenSession,omitempty"`
	ForgottenSessionFile string            `json:"forgottenSessionFile,omitempty"`
	PhaseNotRestarted    string            `json:"phaseNotRestarted,omitempty"`
	Locator              *runtime.Locator  `json:"locator,omitempty"`
	Budgets              BudgetsView       `json:"budgets"`
	UncertainStreak      int               `json:"uncertainStreak"`
	Pending              *DeliveryView     `json:"pending,omitempty"`
	SuspendedBy          string            `json:"suspendedBy,omitempty"`
	SuspensionHeld       bool              `json:"suspensionHeld,omitempty"`
	SuspensionHeldBy     string            `json:"suspensionHeldBy,omitempty"`
	Compacting           bool              `json:"compacting,omitempty"`
	ProcessGone          bool              `json:"processGone,omitempty"`
	PluginContract       int               `json:"pluginContract"`
	UpdateRound          string            `json:"updateRound,omitempty"`
	UpdateHead           string            `json:"updateHead,omitempty"`
	LastTurnStart        *time.Time        `json:"lastTurnStart,omitempty"`
	LastTurnEnd          *time.Time        `json:"lastTurnEnd,omitempty"`
	LastDeathCause       string            `json:"lastDeathCause,omitempty"`
	LastDeathAt          *time.Time        `json:"lastDeathAt,omitempty"`
	LastStartFailure     string            `json:"lastStartFailure,omitempty"`
	LastStartFailureAt   *time.Time        `json:"lastStartFailureAt,omitempty"`
	LastReady            *time.Time        `json:"lastReady,omitempty"`
	Step                 *StepView         `json:"step,omitempty"`
	Failure              *ClaimFailureView `json:"failure,omitempty"`
	LeakCheckCause       string            `json:"leakCheckCause,omitempty"`
	LaunchProfile        string            `json:"launchProfile,omitempty"`
}

// BudgetsView is the claim's retry counters (`supervise.Budgets`).
type BudgetsView struct {
	LaunchFailures int `json:"launchFailures"`
	Deaths         int `json:"deaths"`
	PromptFailures int `json:"promptFailures"`
	PromptRetires  int `json:"promptRetires"`
}

// BudgetsViewOf is b as the claim views show it. The counters are the claim's own and are
// always served, so this answers a value rather than a pointer, unlike StepViewOf and
// PendingTaskViewOf: every surface that shows a claim shows its four counts, and the failure
// record shows the four it failed with (FailureViewOf).
func BudgetsViewOf(b supervise.Budgets) BudgetsView {
	return BudgetsView{
		LaunchFailures: b.LaunchFailures,
		Deaths:         b.Deaths,
		PromptFailures: b.PromptFailures,
		PromptRetires:  b.PromptRetires,
	}
}

// DeliveryView is the claim's pending task (`supervise.Delivery`): DeliveredAt is the latest
// acknowledgement of this task's prompt, cleared when that prompt is refused, and ConfirmedAt the
// turn a send started; each absent until it happens. SendFailures, LastSendFailureAt and
// LastSendError stand beside them as the record of the sends that did not get that far.
type DeliveryView struct {
	ID                string      `json:"id"`
	Task              string      `json:"task"`
	Phase             phase.Phase `json:"phase,omitempty"`
	QueuedAt          time.Time   `json:"queuedAt"`
	DeliveredAt       *time.Time  `json:"deliveredAt,omitempty"`
	ConfirmedAt       *time.Time  `json:"confirmedAt,omitempty"`
	Interrupted       bool        `json:"interrupted,omitempty"`
	SendFailures      int         `json:"sendFailures,omitempty"`
	LastSendFailureAt *time.Time  `json:"lastSendFailureAt,omitempty"`
	LastSendError     string      `json:"lastSendError,omitempty"`
}

// OperatorClaims is the list route's answer, in token order, with what the daemon's last
// pod-update sweep decided beside the claims.
type OperatorClaims struct {
	Claims          []OperatorClaim  `json:"claims"`
	PodUpdateRounds *PodUpdateRounds `json:"pod_update_rounds"`
	Next            string           `json:"next,omitempty"`
}

// MarshalJSON keeps `claims` an array on the wire, empty rather than `null`, and
// `pod_update_rounds` an object, the zero record rather than `null`: the field is nil only where
// nobody filled it, and the readers on the other side of this wire take it as required
// (packages/contracts's LegionOperatorClaimsResponse). The sweep's record normalises its own
// lists, which this carries rather than repeats: `type wire` drops the methods of OperatorClaims
// alone, so the field keeps its own (PodUpdateRounds.MarshalJSON).
func (c OperatorClaims) MarshalJSON() ([]byte, error) {
	type wire OperatorClaims
	out := wire(c)
	if out.Claims == nil {
		out.Claims = []OperatorClaim{}
	}
	if out.PodUpdateRounds == nil {
		out.PodUpdateRounds = &PodUpdateRounds{}
	}
	return json.Marshal(out)
}

// PodUpdateRounds is what this daemon's last pod-update sweep decided under the project's two
// limits on how fast one pod template change reaches the fleet (internal/daemon's podUpdateSweep):
// the limits as the configuration holds them, the issues that hold an open round, and the issues
// each limit held back at that sweep. The claims alone cannot say it — a claim carries the round
// it is in, and an issue a limit held back is posted nothing at all — so an operator reading them
// could not tell a fleet the limits are pacing from one the daemon has stopped carrying.
//
// Swept is false for a daemon whose first sweep has not run, where every other field is empty and
// states nothing. Each limit is nil for a key legion.yaml does not set, which is no limit rather
// than a limit of none. Every list is in issue-key order.
type PodUpdateRounds struct {
	Swept                    bool     `json:"swept"`
	MaxOpenRounds            *int     `json:"max_open_rounds"`
	RoundsPerMinute          *int     `json:"rounds_per_minute"`
	InRound                  []string `json:"in_round"`
	WaitingOnMaxOpenRounds   []string `json:"waiting_on_max_open_rounds"`
	WaitingOnRoundsPerMinute []string `json:"waiting_on_rounds_per_minute"`
}

// MarshalJSON keeps the three lists arrays on the wire, empty rather than `null`, so a reader
// takes a sweep that held nothing back as the empty list it is rather than as a daemon that said
// nothing of it.
func (r PodUpdateRounds) MarshalJSON() ([]byte, error) {
	type wire PodUpdateRounds
	out := wire(r)
	for _, list := range []*[]string{&out.InRound, &out.WaitingOnMaxOpenRounds, &out.WaitingOnRoundsPerMinute} {
		if *list == nil {
			*list = []string{}
		}
	}
	return json.Marshal(out)
}

func operatorView(c supervise.Claim, step supervise.StepRecord) OperatorClaim {
	view := OperatorClaim{
		Token:              c.Token,
		Tree:               c.Tree,
		Issue:              c.Issue,
		Role:               c.Role,
		Generation:         c.Generation,
		State:              string(c.State),
		Session:            c.Session,
		SessionFile:        c.SessionFile,
		Locator:            c.Locator,
		Budgets:            BudgetsViewOf(c.Budgets),
		UncertainStreak:    c.UncertainStreak,
		SuspendedBy:        string(c.SuspendedBy),
		SuspensionHeld:     c.SuspensionHeld,
		SuspensionHeldBy:   string(c.SuspensionHeldBy),
		Compacting:         c.Compacting,
		ProcessGone:        c.ProcessGone,
		PluginContract:     c.PluginContract,
		UpdateRound:        c.UpdateRound,
		UpdateHead:         c.UpdateHead,
		LastTurnStart:      instant(c.LastTurnStart),
		LastTurnEnd:        instant(c.LastTurnEnd),
		LastDeathCause:     c.LastDeathCause,
		LastDeathAt:        instant(c.LastDeathAt),
		LastStartFailure:   c.LastStartFailure,
		LastStartFailureAt: instant(c.LastStartFailureAt),
		LastReady:          instant(c.LastReady),
		Step:               StepViewOf(step),
		Failure:            FailureViewOf(c),
		LeakCheckCause:     c.LeakCheckCause,
		LaunchProfile:      c.LaunchProfile,
	}
	if p := c.Pending; p != nil {
		view.Pending = &DeliveryView{
			ID: p.ID, Task: withheldTask(*p), Phase: p.Phase, QueuedAt: p.QueuedAt,
			DeliveredAt: instant(p.DeliveredAt), ConfirmedAt: instant(p.ConfirmedAt), Interrupted: p.Interrupted,
			SendFailures: p.SendFailures, LastSendFailureAt: instant(p.LastSendFailureAt), LastSendError: p.LastSendError,
		}
	}
	return view
}

const lookIDWithheld = "<look id withheld>"

func withheldTask(d supervise.Delivery) string {
	task := d.Task
	if d.LookID != "" {
		task = strings.ReplaceAll(task, d.LookID, lookIDWithheld)
	}
	return withheldLookIDLines(task)
}

func withheldLookIDLines(task string) string {
	if !strings.Contains(task, intake.LookIDLineOpen) {
		return task
	}
	var withheld strings.Builder
	withheld.Grow(len(task))
	for {
		at := strings.Index(task, intake.LookIDLineOpen)
		if at < 0 {
			break
		}
		at += len(intake.LookIDLineOpen)
		end := strings.Index(task[at:], intake.LookIDLineClose)
		if end < 0 {
			break
		}
		withheld.WriteString(task[:at])
		withheld.WriteString(lookIDWithheld)
		task = task[at+end:]
	}
	withheld.WriteString(task)
	return withheld.String()
}

func (s *server) operatorAnswer(ctx context.Context, c supervise.Claim) OperatorClaim {
	step, err := s.supervisor.Step(ctx, c.Token)
	if err != nil {
		s.log.Warn("api: read the step record of an operator's claim; answering with no record",
			"claim", c.Token, "error", err)
		step = supervise.StepRecord{}
	}
	return operatorView(c, step)
}

func instant(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
