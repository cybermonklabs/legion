package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

type WaitingOnView struct {
	Kind       string     `json:"kind"`
	Ask        string     `json:"ask,omitempty"`
	Since      *time.Time `json:"since,omitempty"`
	AnsweredAt *time.Time `json:"answeredAt,omitempty"`
	AnsweredBy Answer     `json:"answeredBy,omitempty"`
}

func waitingOnOf(w Awaiting) *WaitingOnView {
	view := &WaitingOnView{Kind: "ask", Ask: w.Ask}
	if !w.Since.At.IsZero() {
		since := w.Since.At
		view.Since = &since
	}
	if w.AnsweredAt != nil {
		answeredAt := *w.AnsweredAt
		view.AnsweredAt, view.AnsweredBy = &answeredAt, w.AnsweredBy
	}
	return view
}

type IssueObservation struct {
	Phase      phase.Phase
	Tree       *string
	WaitingOn  *WaitingOnView
	StepRole   string
	Generation uint64
}

func ObservationOf(issue Issue) IssueObservation {
	return observationAt(issue.Phase, issue.Tree, issue.Awaiting, string(issue.ObservedStepRole), issue.Generation)
}

func observationAt(at phase.Phase, tree string, awaiting *Awaiting, stepRole string, generation uint64) IssueObservation {
	observed := IssueObservation{Phase: at, StepRole: stepRole, Generation: generation}
	if tree != "" {
		observed.Tree = &tree
	}
	if at == phase.AwaitingPerson && awaiting != nil {
		observed.WaitingOn = waitingOnOf(*awaiting)
	}
	return observed
}

var observedIssueFields = [...]StateField{StateFieldPhase, StateFieldTree, StateFieldWaitingOn, StateFieldStepRole, stateevent.FieldGeneration}

func (o IssueObservation) encoded() ([len(observedIssueFields)]json.RawMessage, error) {
	var values [len(observedIssueFields)]json.RawMessage
	var stepRole *string
	if o.StepRole != "" {
		stepRole = &o.StepRole
	}
	var generation *uint64
	if o.Generation != 0 {
		generation = &o.Generation
	}
	for i, value := range [...]any{o.Phase, o.Tree, o.WaitingOn, stepRole, generation} {
		encoded, err := json.Marshal(value)
		if err != nil {
			return values, fmt.Errorf("encode the %s Dispatch observes: %w", observedIssueFields[i], err)
		}
		values[i] = encoded
	}
	return values, nil
}

func issueChanges(before *IssueObservation, after IssueObservation) ([]StateFieldChange, error) {
	news, err := after.encoded()
	if err != nil {
		return nil, err
	}
	var olds [len(observedIssueFields)]json.RawMessage
	for i := range olds {
		olds[i] = stateevent.Null
	}
	if before != nil {
		if olds, err = before.encoded(); err != nil {
			return nil, err
		}
	}
	var changes []StateFieldChange
	for i, field := range observedIssueFields {
		if bytes.Equal(olds[i], news[i]) {
			continue
		}
		changes = append(changes, StateFieldChange{Field: field, Old: olds[i], New: news[i]})
	}
	return changes, nil
}

const observedIssueColumns = `phase, tree, awaiting_ask, awaiting_answered_at, coalesce(awaiting_answered_by, ''), awaiting_since, observed_step_role, generation`

func scanObservedIssue(row scanner, extra ...any) (IssueObservation, error) {
	var phaseValue, tree, stepRole string
	var awaitingAsk *string
	var answeredBy string
	var answeredAt, since *time.Time
	var generation int64
	if err := row.Scan(append([]any{&phaseValue, &tree, &awaitingAsk, &answeredAt,
		&answeredBy, &since, &stepRole, &generation}, extra...)...); err != nil {
		return IssueObservation{}, err
	}
	awaiting := awaitingOf(awaitingAsk, answeredAt, answeredBy, "", nil, since)
	return observationAt(phase.Phase(phaseValue), tree, awaiting, stepRole, uint64(generation)), nil
}

func awaitingOf(ask *string, answeredAt *time.Time, answeredBy, answeredDetail string, sinceSeq *int64, since *time.Time) *Awaiting {
	if ask == nil {
		return nil
	}
	if answeredAt != nil {
		utc := answeredAt.UTC()
		answeredAt = &utc
	}
	return &Awaiting{Ask: *ask, AnsweredAt: answeredAt, AnsweredBy: Answer(answeredBy),
		AnsweredDetail: answeredDetail, Since: scannedMark(sinceSeq, since)}
}
