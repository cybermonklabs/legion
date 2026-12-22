package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

// WaitingOnView is what a root in awaiting_person waits on from a person (Awaiting), as the state
// route serves it on the root's `waitingOn` (api.WaitingOnView, an alias of this type) and as a
// state event carries it (StateFieldWaitingOn). Kind is `ask` with Ask, the id of the oldest
// question of its tree still with the person, or `gate` with GateVersion and ArtifactID, the spec
// version of its registered document a person has not reviewed. Since is Dispatch's time of the
// hand-back the wait began at, absent when unknown. AnsweredAt and AnsweredBy are absent until a
// person's act answers the wait; the answered root then waits in admission's line as well until
// the pass that resumes it (Waiting).
// AnsweredBy is every value of Answer, `declined` — a person who closed an ask of the root rather
// than answer it (contract 68) — among them, and it names how the wait was answered, not always by
// a person.
type WaitingOnView struct {
	Kind        string     `json:"kind"`
	Ask         string     `json:"ask,omitempty"`
	GateVersion int        `json:"gateVersion,omitempty"`
	ArtifactID  string     `json:"artifactId,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	AnsweredAt  *time.Time `json:"answeredAt,omitempty"`
	AnsweredBy  Answer     `json:"answeredBy,omitempty"`
}

// waitingOnOf is the view of what a root in awaiting_person waits on: the gate shape when the wait
// names a spec version, otherwise the question; the answer only once a person gave one. The act
// that answered travels as the record's own word for it (Answer), `declined` for a person who
// closed an ask of the root rather than answer it among them, so a value the record gains is
// served as it stands and the contract number is what holds a plugin to the list it parses
// (api.DaemonAPIVersion). AnsweredDetail and the sequence of Since are no part of it.
func waitingOnOf(w Awaiting) *WaitingOnView {
	view := &WaitingOnView{Kind: "ask", Ask: w.Ask}
	if w.GateVersion != 0 {
		view = &WaitingOnView{Kind: "gate", GateVersion: w.GateVersion, ArtifactID: w.Artifact}
	}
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

// IssueObservation holds the issue fields Dispatch uses in state snapshots and events.
// Slots and claims have separate records.
type IssueObservation struct {
	Phase              phase.Phase
	Tree               *string
	WaitingOn          *WaitingOnView
	StepRole           string
	Generation         uint64
	CloseWaits         bool
	CloseWaitRequester string
}

// The step role is computed on read but also stored at each standing write: the step rows that
// determine it can change before PutStanding reads the previous observation.
func ObservationOf(issue Issue) IssueObservation {
	return observationAt(issue.Phase, issue.Tree, issue.Awaiting, string(issue.ObservedStepRole), issue.Generation, issue.ObservedCloseWaits, issue.ObservedCloseWaitRequester)
}

// observationAt builds the observation shared by ObservationOf and scanObservedIssue.
// WaitingOn is shown only in awaiting_person.
func observationAt(at phase.Phase, tree string, awaiting *Awaiting, stepRole string, generation uint64, closeWaits bool, requester string) IssueObservation {
	observed := IssueObservation{Phase: at, StepRole: stepRole, Generation: generation, CloseWaits: closeWaits, CloseWaitRequester: requester}
	if tree != "" {
		observed.Tree = &tree
	}
	if at == phase.AwaitingPerson && awaiting != nil {
		observed.WaitingOn = waitingOnOf(*awaiting)
	}
	return observed
}

// observedIssueFields is the fields of an issue a state change of PutStanding can name, in the order
// it names them, which is the order IssueObservation.encoded answers their values in.
var observedIssueFields = [...]StateField{StateFieldPhase, StateFieldTree, StateFieldWaitingOn, StateFieldStepRole, stateevent.FieldGeneration, StateFieldCloseWaitRequester, StateFieldCloseWaits}

// encoded is each field of o as a state event carries it, in the order of observedIssueFields: the
// JSON the state route serves at the issue, and null where it serves none.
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
	values[len(values)-2] = closeWaitRequesterValue(o.CloseWaitRequester)
	values[len(values)-1] = closeWaitsValue(o.CloseWaits)
	return values, nil
}

var closeWaitsTrue = json.RawMessage("true")

func closeWaitsValue(waits bool) json.RawMessage {
	if waits {
		return closeWaitsTrue
	}
	return stateevent.Null
}

func closeWaitRequesterValue(requester string) json.RawMessage {
	if requester == "" {
		return stateevent.Null
	}
	value, _ := json.Marshal(requester)
	return value
}

// issueChanges encodes the fields that moved; the first write compares against null for every field.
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

// observedIssueColumns lists the columns in scanObservedIssue's order.
const observedIssueColumns = `phase, tree, awaiting_ask, awaiting_gate_version, coalesce(awaiting_artifact, ''), awaiting_answered_at, coalesce(awaiting_answered_by, ''), awaiting_since, observed_step_role, generation, coalesce(observed_close_waits, false), coalesce(observed_close_wait_requester, '')`

// scanObservedIssue reads one row of observedIssueColumns, then extra: the destinations of any
// columns the statement selects after them. It builds the record's wait from the columns as
// scanIssue does (awaitingOf), so a value read here and the one the state route reads through
// Issue are the same value.
func scanObservedIssue(row scanner, extra ...any) (IssueObservation, error) {
	var phaseValue, tree, stepRole, requester string
	var awaitingAsk *string
	var awaitingGate *int
	var awaitingArtifact, answeredBy string
	var answeredAt, since *time.Time
	var generation int64
	var closeWaits bool
	if err := row.Scan(append([]any{&phaseValue, &tree, &awaitingAsk, &awaitingGate, &awaitingArtifact, &answeredAt,
		&answeredBy, &since, &stepRole, &generation, &closeWaits, &requester}, extra...)...); err != nil {
		return IssueObservation{}, err
	}
	awaiting := awaitingOf(awaitingAsk, awaitingGate, awaitingArtifact, answeredAt, answeredBy, "", nil, since)
	return observationAt(phase.Phase(phaseValue), tree, awaiting, stepRole, uint64(generation), closeWaits, requester), nil
}

// awaitingOf is the record's wait as the issues row stores it, nil for a row that names neither an
// ask nor a gate version. Its times are read in UTC, as every other time the record answers is.
func awaitingOf(ask *string, gate *int, artifact string, answeredAt *time.Time, answeredBy, answeredDetail string,
	sinceSeq *int64, since *time.Time) *Awaiting {
	if ask == nil && gate == nil {
		return nil
	}
	if answeredAt != nil {
		utc := answeredAt.UTC()
		answeredAt = &utc
	}
	awaiting := &Awaiting{Artifact: artifact, AnsweredAt: answeredAt, AnsweredBy: Answer(answeredBy),
		AnsweredDetail: answeredDetail, Since: scannedMark(sinceSeq, since)}
	if ask != nil {
		awaiting.Ask = *ask
	}
	if gate != nil {
		awaiting.GateVersion = *gate
	}
	return awaiting
}
