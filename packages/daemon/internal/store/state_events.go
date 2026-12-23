package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// StateQueue queues one state change in tx, due at due: record.Postgres.EnqueueStateChange, the
// queue package stateevent's comment names.
type StateQueue func(ctx context.Context, tx pgx.Tx, change stateevent.Change, due time.Time) error

type statePublication struct {
	project string
	run     string
	queue   StateQueue
	woken   func()
}

// PublishState turns the state events of the claim writes on: from this call on, each claim write
// that moves what the state route serves of its claim queues one state_change row (queueClaimState)
// in the write's own transaction, through queue, and woken is told once that transaction commits,
// where the daemon wakes the project's state lane so the row waits for no sweep. A transaction that
// rolls back tells nothing, since it queued nothing. project is the Dispatch project key, which the
// row's issue column holds so that every state row of the project runs on its one state lane
// (record.LaneState), and which the payload names; run is the id of the daemon run that writes the
// rows, the run the record store's events carry (record.Postgres.PublishState); queue is the record
// store's (StateQueue), and must not be nil.
//
// Until it is called the store queues no state row; only a daemon with a workflow calls it
// (internal/daemon's run says why).
func (s *Store) PublishState(project, run string, queue StateQueue, woken func()) {
	if woken == nil {
		woken = func() {}
	}
	s.stateQueued.Store(&statePublication{project: project, run: run, queue: queue, woken: woken})
}

func (s *Store) queuesState(c supervise.Claim) *statePublication {
	if !statesClaim(c) {
		return nil
	}
	return s.stateQueued.Load()
}

func statesClaim(c supervise.Claim) bool {
	return holdsIssueRole(c) && claim.IsIssueKey(c.Issue) && claim.IsRole(c.Role)
}

func queueClaimState(ctx context.Context, tx pgx.Tx, state *statePublication, c supervise.Claim, stored storedClaim) (bool, error) {
	var changes []stateevent.FieldChange
	if stored.unlisted {
		changes = append(changes, stateevent.FieldChange{Field: stateevent.FieldPhase, Old: stateevent.Null, New: encodedString(string(stateevent.Unrecorded))})
	}
	if c.State != stored.state {
		changes = append(changes, stateevent.FieldChange{Field: stateevent.FieldClaim, Role: c.Role, Old: claimStateValue(stored.state), New: claimStateValue(c.State)})
	}
	if len(changes) == 0 {
		return false, nil
	}
	change := stateevent.Change{Project: state.project, Run: state.run, Issue: c.Issue, Changes: changes}
	if err := state.queue(ctx, tx, change, time.Now().UTC()); err != nil {
		return false, fmt.Errorf("queue the state change of %s: %w", c.Issue, err)
	}
	return true, nil
}

func claimStateValue(state supervise.ClaimState) json.RawMessage {
	if state == "" {
		return stateevent.Null
	}
	return encodedString(string(state))
}

func encodedString(value string) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}
