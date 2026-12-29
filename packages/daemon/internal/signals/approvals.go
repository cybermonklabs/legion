package signals

import (
	"maps"
	"slices"
)

type AskEventKind string

const (
	AskOpened     AskEventKind = "opened"
	AskAskedOf    AskEventKind = "asked_of"
	AskEdited     AskEventKind = "edited"
	AskHandedBack AskEventKind = "handed_back"
	AskAnswered   AskEventKind = "answered"
	AskResolved   AskEventKind = "resolved"
	AskCommented  AskEventKind = "commented"
)

type AskReport string

const (
	ReportsNothing AskReport = ""
	ReportsOpen    AskReport = "open"
	ReportsClosed  AskReport = "closed"
)

type AskWaiting string

const (
	WaitsOnHuman AskWaiting = "human"
	WaitsOnAgent AskWaiting = "agent"
)

type AskApproval struct {
	Version, RequestedVersion *int
}

type AskEvent struct {
	Kind       AskEventKind
	Ask        string
	Issue      string
	State      AskReport
	AskedOfSet bool
	AskedOf    string
	Approval   *AskApproval
	WaitingOn  AskWaiting
}

type Ask struct {
	ID, Issue string
	Open      bool
	Human     bool
	AskedOf   string
}

func (a Ask) Waits() bool { return a.Open && a.Human }

func NextAsk(prev Ask, known bool, e AskEvent) (Ask, bool) {
	if e.Kind == AskCommented {
		if !known || (e.WaitingOn != WaitsOnHuman && e.WaitingOn != WaitsOnAgent) {
			return prev, false
		}
		prev.Human = e.WaitingOn == WaitsOnHuman
		return prev, true
	}
	next := prev
	if !known {
		next = Ask{ID: e.Ask, Issue: e.Issue}
	}
	open, human := next.Open, next.Human
	switch e.Kind {
	case AskOpened:
		open, human = true, true
	case AskHandedBack:
		human = true
	case AskEdited:
		if a := e.Approval; a != nil && a.Version != nil && a.RequestedVersion != nil && *a.RequestedVersion < *a.Version {
			human = false
		}
	case AskAnswered, AskResolved:
		open = false
	}
	switch e.State {
	case ReportsOpen:
		open = true
	case ReportsClosed:
		open = false
	}
	if open && !next.Open {
		human = true
	}
	if e.AskedOfSet {
		next.AskedOf = e.AskedOf
	}
	next.Open, next.Human = open, human
	return next, true
}

type ApprovalState struct {
	asks            map[string]Ask
	assignees       map[string]string
	defaultAssignee string
}

func (s *ApprovalState) ApplyAsk(e AskEvent) bool {
	prev, known := s.asks[e.Ask]
	next, changed := NextAsk(prev, known, e)
	if !changed {
		return false
	}
	if s.asks == nil {
		s.asks = make(map[string]Ask)
	}
	s.asks[e.Ask] = next
	return true
}

func (s *ApprovalState) Assign(issue, person string) {
	if s.assignees == nil {
		s.assignees = make(map[string]string)
	}
	s.assignees[issue] = person
}

func (s *ApprovalState) SetDefaultAssignee(person string) { s.defaultAssignee = person }

func (s *ApprovalState) Waiting() []string {
	var waiting []string
	for _, id := range slices.Sorted(maps.Keys(s.asks)) {
		ask := s.asks[id]
		if ask.Waits() && WaitsOnDefault(ask.AskedOf, s.assignees[ask.Issue], s.defaultAssignee) {
			waiting = append(waiting, id)
		}
	}
	return waiting
}
