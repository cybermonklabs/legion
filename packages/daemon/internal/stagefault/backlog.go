package stagefault

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Backlog selects the issue and, where enabled, one durable start and one original process.
type Backlog struct {
	Issue           string           `json:"issue"`
	DispatchSeq     int64            `json:"dispatch_seq,omitempty"`
	OmitFirstStop   bool             `json:"omit_first_stop,omitempty"`
	PermitHeldStart bool             `json:"permit_held_start,omitempty"`
	HoldStart       *BacklogStart    `json:"hold_start,omitempty"`
	OmitShutdown    *BacklogShutdown `json:"omit_shutdown,omitempty"`
}

type BacklogStart struct {
	OutboxRow int64       `json:"outbox_row"`
	Claim     claim.Token `json:"claim"`
	Action    string      `json:"action"`
}

type BacklogShutdown struct {
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
}

func (b Backlog) check() error {
	namesIssue := func(token claim.Token) bool {
		issue, ok := token.Issue()
		return ok && issue == b.Issue
	}
	switch {
	case !claim.IsIssueKey(b.Issue):
		return errors.New("names no issue key")
	case b.DispatchSeq < 0 || b.OmitFirstStop && b.DispatchSeq == 0:
		return errors.New("omit_first_stop requires a positive dispatch_seq")
	case b.PermitHeldStart && (b.DispatchSeq <= 0 || b.HoldStart == nil || b.OmitFirstStop):
		return errors.New("permit_held_start requires dispatch_seq and hold_start and is separate from omit_first_stop")
	case b.HoldStart != nil && (b.HoldStart.OutboxRow <= 0 || !namesIssue(b.HoldStart.Claim)):
		return errors.New("hold_start requires a positive outbox_row and a claim of the issue")
	case b.HoldStart != nil && b.HoldStart.Action != "hold" && b.HoldStart.Action != "release":
		return errors.New("hold_start action must be hold or release")
	case b.OmitShutdown != nil && (b.OmitShutdown.Generation == 0 || !namesIssue(b.OmitShutdown.Claim)):
		return errors.New("omit_shutdown requires a claim of the issue and a positive process generation")
	}
	return nil
}

// BacklogFor reads the current staging selector for issue.
func (s *Seam) BacklogFor(issue string) (Backlog, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if backlog := s.current().Backlog; backlog != nil && backlog.Issue == issue {
		return *backlog, true
	}
	return Backlog{}, false
}

type backlogObservation struct {
	issue string
	seq   int64
	event int64
}

// ObserveBacklog records the authoritative read before any stop action. The held-start control
// withholds this issue's stop while the exact row runs through ordinary start admission.
func (s *Seam) ObserveBacklog(issue string, seq, event, revision int64, committed time.Time, source string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.current().Backlog
	if b == nil || b.Issue != issue || seq <= 0 || event <= 0 || revision < seq || committed.IsZero() ||
		b.DispatchSeq != 0 && b.DispatchSeq != seq {
		return false
	}
	key := backlogObservation{issue: issue, seq: seq, event: event}
	first, seen := s.observedBacklog[key]
	if seen {
		return b.PermitHeldStart && b.HoldStart.OutboxRow == first.OutboxRow && b.HoldStart.Claim == first.Claim
	}
	attrs := []any{"issue", issue, "dispatch_seq", seq, "dispatch_event", event, "revision", revision,
		"committed_at", committed.UTC(), "source", source, "status", "backlog"}
	s.log.Info("stagefault: backlog observed", attrs...)
	var held BacklogStart
	if b.PermitHeldStart && b.HoldStart.Action == "hold" {
		held = *b.HoldStart
		s.log.Warn("stagefault: backlog stop omitted", append(attrs, "control", "held_start", "outbox_row", held.OutboxRow, "claim", held.Claim)...)
	} else if b.OmitFirstStop {
		s.log.Warn("stagefault: backlog stop omitted", append(attrs, "control", "first_reconcile")...)
	}
	s.observedBacklog[key] = held
	return b.OmitFirstStop || held.OutboxRow != 0
}

type backlogStopKey struct{}

// WithBacklogStop carries the observed event into its stop transaction.
func (s *Seam) WithBacklogStop(ctx context.Context, issue string, seq, event int64) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	cause := backlogObservation{issue: issue, seq: seq, event: event}
	if _, observed := s.observedBacklog[cause]; !observed {
		return ctx
	}
	return context.WithValue(ctx, backlogStopKey{}, cause)
}

// QueuingBacklogStop reports whether this transaction is applying the selected issue's stop.
func QueuingBacklogStop(ctx context.Context, issue string) bool {
	if Active() == nil {
		return false
	}
	cause, ok := ctx.Value(backlogStopKey{}).(backlogObservation)
	return ok && cause.issue == issue
}

// BindBacklogStop associates a newly inserted supervise row with its stop transaction.
func BindBacklogStop(ctx context.Context, issue string, row int64) {
	s := Active()
	if s == nil || row <= 0 {
		return
	}
	cause, ok := ctx.Value(backlogStopKey{}).(backlogObservation)
	if !ok || cause.issue != issue {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backlogStopRows == nil {
		s.backlogStopRows = make(map[int64]backlogObservation)
	}
	s.backlogStopRows[row] = cause
}

type backlogStopExecutionKey struct{}

type backlogStopExecution struct {
	backlogObservation
	row   int64
	claim claim.Token
}

// WithBacklogStopRow carries a bound stop row through the call that executes it.
func WithBacklogStopRow(ctx context.Context, issue string, token claim.Token, row int64) context.Context {
	s := Active()
	if s == nil {
		return ctx
	}
	s.mu.Lock()
	cause, ok := s.backlogStopRows[row]
	s.mu.Unlock()
	if !ok || cause.issue != issue {
		return ctx
	}
	return context.WithValue(ctx, backlogStopExecutionKey{}, backlogStopExecution{cause, row, token})
}

// BacklogStopIdentity returns the Dispatch event and outbox row that caused this request.
func BacklogStopIdentity(ctx context.Context, issue string, token claim.Token) (seq, event, row int64) {
	execution, ok := ctx.Value(backlogStopExecutionKey{}).(backlogStopExecution)
	if !ok || execution.issue != issue || execution.claim != token {
		return 0, 0, 0
	}
	return execution.seq, execution.event, execution.row
}
