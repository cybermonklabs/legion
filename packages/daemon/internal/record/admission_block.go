package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/stateevent"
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
	FlowEntries []FlowEntry    `json:"-"`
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
	stored, flows, err := admissionEvents(block)
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: encode it: %w", project, err)
	}
	rows := make([]OutboxRow, 0, 1+len(flows))
	beside := stored
	if len(block.FlowEntries) != 0 {
		entries, err := json.Marshal(block.FlowEntries)
		if err != nil {
			return false, fmt.Errorf("queue the admission block of %s: encode its flow entries: %w", project, err)
		}
		beside = append(append(append(json.RawMessage{}, stored[:len(stored)-1]...), []byte(`,"flowEntries":`)...), entries...)
		beside = append(beside, '}')
	}
	row, err := NewOutboxRow(project, StateAdmission{Project: project, Run: state.run, Admission: beside}, time.Time{})
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	rows = append(rows, row)
	var queuedAt time.Time
	err = tx.QueryRow(ctx, `with changed as (
		insert into state_admission_blocks as stored (project, block) values ($1, $2::jsonb)
		on conflict (project) do update set block = excluded.block
			where stored.block is distinct from excluded.block
		returning 1)
		select now() where $3 or exists (select 1 from changed)`, project, string(stored), len(block.FlowEntries) != 0).Scan(&queuedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
	}
	for _, row := range rows {
		row.NextAt = queuedAt
		if err := s.Enqueue(ctx, tx, row); err != nil {
			return false, fmt.Errorf("queue the admission block of %s: %w", project, err)
		}
	}
	state.queued(ctx)
	return true, nil
}

func admissionEvents(block AdmissionBlock) (json.RawMessage, []json.RawMessage, error) {
	entries := block.FlowEntries
	bare, err := json.Marshal(block)
	if err != nil || len(entries) == 0 {
		return bare, nil, err
	}
	var flows []json.RawMessage
	for len(entries) > 0 {
		carried, take := stateevent.Carried([]byte(`[]`)), 0
		for ; take < len(entries); take++ {
			entry, err := json.Marshal(entries[take])
			if err != nil {
				return nil, nil, err
			}
			grown := carried + stateevent.Carried(entry) + min(take, 1)
			if take > 0 && grown > stateevent.EventBound {
				break
			}
			carried = grown
		}
		flow, err := json.Marshal(entries[:take])
		if err != nil {
			return nil, nil, err
		}
		flows, entries = append(flows, flow), entries[take:]
	}
	return bare, flows, nil
}
