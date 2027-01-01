package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type OperatorClaim struct {
	Token              claim.Token          `json:"token"`
	Tree               string               `json:"tree"`
	Issue              string               `json:"issue"`
	Role               claim.Role           `json:"role"`
	Generation         uint64               `json:"generation"`
	State              string               `json:"state"`
	InTurn             bool                 `json:"inTurn"`
	Session            string               `json:"session"`
	SessionFile        string               `json:"sessionFile"`
	PhaseNotRestarted  string               `json:"phaseNotRestarted,omitempty"`
	Locator            *runtime.LocatorView `json:"locator,omitempty"`
	Budgets            BudgetsView          `json:"budgets"`
	UncertainStreak    int                  `json:"uncertainStreak"`
	Pending            *DeliveryView        `json:"pending,omitempty"`
	Compacting         bool                 `json:"compacting,omitempty"`
	ProcessGone        bool                 `json:"processGone,omitempty"`
	PluginContract     int                  `json:"pluginContract"`
	UpdateRound        string               `json:"updateRound,omitempty"`
	UpdateHead         string               `json:"updateHead,omitempty"`
	LastTurnStart      *time.Time           `json:"lastTurnStart,omitempty"`
	LastTurnEnd        *time.Time           `json:"lastTurnEnd,omitempty"`
	LastDeathCause     string               `json:"lastDeathCause,omitempty"`
	LastDeathAt        *time.Time           `json:"lastDeathAt,omitempty"`
	LastStartFailure   string               `json:"lastStartFailure,omitempty"`
	LastStartFailureAt *time.Time           `json:"lastStartFailureAt,omitempty"`
	LastReady          *time.Time           `json:"lastReady,omitempty"`
	Step               *StepView            `json:"step,omitempty"`
	Failure            *ClaimFailureView    `json:"failure,omitempty"`
	LeakCheckCause     string               `json:"leakCheckCause,omitempty"`
	LaunchProfile      string               `json:"launchProfile,omitempty"`
	stored             supervise.ClaimState
}

type legacyOperatorClaim struct {
	OperatorClaim
	InTurn *bool `json:"inTurn,omitempty"`
}

func operatorClaimWords(r *http.Request) bool {
	contract, stated := statedContract(r)
	return stated && contract >= entryNumber(claimWordsContract)
}

func operatorClaimFor(view OperatorClaim) legacyOperatorClaim {
	view.State = claimStateAt(string(view.stored), 0)
	return legacyOperatorClaim{OperatorClaim: view}
}

// operatorClaimAt is view with the claim word the contract r states reads (claimStateAt). A reader
// before the claim words is served operatorClaimFor's stored state in its place.
func operatorClaimAt(r *http.Request, view OperatorClaim) OperatorClaim {
	contract, _ := statedContract(r)
	view.State = claimStateAt(view.State, contract)
	return view
}

func (s *server) writeOperatorClaim(w http.ResponseWriter, r *http.Request, status int, view OperatorClaim) {
	view.Locator = operatorClaimLocator(r, view.Locator)
	if !operatorClaimWords(r) {
		s.writeUnparsedAnswer(w, r, status, operatorClaimFor(view))
		return
	}
	s.writeUnparsedAnswer(w, r, status, operatorClaimAt(r, view))
}

type BudgetsView struct {
	LaunchFailures int `json:"launchFailures"`
	Deaths         int `json:"deaths"`
	PromptFailures int `json:"promptFailures"`
	PromptRetires  int `json:"promptRetires"`
}

func BudgetsViewOf(b supervise.Budgets) BudgetsView {
	return BudgetsView{
		LaunchFailures: b.LaunchFailures,
		Deaths:         b.Deaths,
		PromptFailures: b.PromptFailures,
		PromptRetires:  b.PromptRetires,
	}
}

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

type OperatorClaims struct {
	Claims          []OperatorClaim  `json:"claims"`
	PodUpdateRounds *PodUpdateRounds `json:"pod_update_rounds"`
	Next            string           `json:"next,omitempty"`
	legacy          bool
}

func (c OperatorClaims) MarshalJSON() ([]byte, error) {
	type wire OperatorClaims
	out := wire(c)
	if out.Claims == nil {
		out.Claims = []OperatorClaim{}
	}
	if out.PodUpdateRounds == nil {
		out.PodUpdateRounds = &PodUpdateRounds{}
	}
	if !c.legacy {
		return json.Marshal(out)
	}
	claims := make([]legacyOperatorClaim, len(out.Claims))
	for i, view := range out.Claims {
		claims[i] = operatorClaimFor(view)
	}
	return json.Marshal(struct {
		wire
		Claims []legacyOperatorClaim `json:"claims"`
	}{wire: out, Claims: claims})
}

type PodUpdateRounds struct {
	Swept                    bool     `json:"swept"`
	MaxOpenRounds            *int     `json:"max_open_rounds"`
	RoundsPerMinute          *int     `json:"rounds_per_minute"`
	InRound                  []string `json:"in_round"`
	WaitingOnMaxOpenRounds   []string `json:"waiting_on_max_open_rounds"`
	WaitingOnRoundsPerMinute []string `json:"waiting_on_rounds_per_minute"`
}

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
		State:              string(ClaimWordOf(c.State)),
		InTurn:             InTurn(c.State),
		Session:            c.Session,
		SessionFile:        c.SessionFile,
		Locator:            c.Locator.View(),
		Budgets:            BudgetsViewOf(c.Budgets),
		UncertainStreak:    c.UncertainStreak,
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
		stored:             c.State,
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
