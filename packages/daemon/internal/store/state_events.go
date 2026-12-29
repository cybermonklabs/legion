package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type StateQueue func(ctx context.Context, tx pgx.Tx, change stateevent.Change, due time.Time) error

type statePublication struct {
	project string
	run     string
	queue   StateQueue
	woken   func()
}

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
