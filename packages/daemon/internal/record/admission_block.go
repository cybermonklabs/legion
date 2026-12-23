package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type AdmissionBlock struct {
	Cap         int            `json:"cap"`
	P0Holders   int            `json:"p0Holders"`
	Active      []string       `json:"active"`
	Waiting     []string       `json:"waiting"`
	Trees       []string       `json:"trees"`
	Blocked     []BlockedIssue `json:"blocked"`
	Held        []HeldIssue    `json:"held"`
	Rank        AdmissionRank  `json:"rank"`
	FlowEntries []FlowEntry    `json:"flowEntries,omitempty"`
}

func (b AdmissionBlock) MarshalJSON() ([]byte, error) {
	type wire AdmissionBlock
	out := wire(b)
	if out.Active == nil {
		out.Active = []string{}
	}
	if out.Waiting == nil {
		out.Waiting = []string{}
	}
	if out.Trees == nil {
		out.Trees = []string{}
	}
	if out.Blocked == nil {
		out.Blocked = []BlockedIssue{}
	}
	if out.Held == nil {
		out.Held = []HeldIssue{}
	}
	return json.Marshal(out)
}

func (s *Postgres) QueueAdmissionBlock(ctx context.Context, tx pgx.Tx, project string, block AdmissionBlock) (bool, error) {
	state := s.state.Load()
	if state == nil {
		return false, fmt.Errorf("queue the admission block of %s: the state events are off (PublishState), and the caller reads StatePublished before it judges a block", project)
	}
	encoded, err := json.Marshal(block)
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: encode it: %w", project, err)
	}
	event := encoded
	hasEntries := len(block.FlowEntries) != 0
	if hasEntries {
		block.FlowEntries = nil
		encoded, err = json.Marshal(block)
		if err != nil {
			return false, fmt.Errorf("queue the admission block of %s without flow entries: %w", project, err)
		}
	}
	row, err := NewOutboxRow(project, StateAdmission{Project: project, Run: state.run, Admission: event}, time.Time{})
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	err = tx.QueryRow(ctx, `with changed as (
		insert into state_admission_blocks as stored (project, block) values ($1, $2::jsonb)
		on conflict (project) do update set block = excluded.block
			where stored.block is distinct from excluded.block
		returning 1)
		select now() where $3 or exists (select 1 from changed)`, project, string(encoded), hasEntries).Scan(&row.NextAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	if err := s.Enqueue(ctx, tx, row); err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	state.queued(ctx)
	return true, nil
}
