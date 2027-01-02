package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// LeftMessage is a message that the earlier release stored for the next session of a claim, and that no session took before the
// daemon was updated.
type LeftMessage struct {
	Claim supervise.Claim
	Task  supervise.StartTask
	// Reason says what the message was written for: a task that an operator typed, or the wake of a start. It can be empty.
	Reason string
	// RoundNamed says that the text names the head its reviewer reviewed last.
	RoundNamed bool
	// Kept are the decisions of a person that the message named, and Awaiting is the wait that it answered.
	Kept, Awaiting []byte
	QueuedAt       time.Time
}

// storedLeftMessage is one row of the earlier release's messages.
type storedLeftMessage struct {
	Claim                string
	ID                   string
	Untaken, Launch      bool
	Task, Phase          string
	Generation, Entry    int64
	Look                 int
	LookOpenedAt         *time.Time
	LookID               string
	RetroRun             int64
	NewsOnly, RoundNamed bool
	PlanTask, Role, Wait string
	Assignment           string
	AssignmentEntry      int64
	OwnerStep            []byte
	Reason               string
	Kept, Awaiting       []byte
	QueuedAt             time.Time
}

// The news of the design is no part of the text here: what an agent is owed of it is read when its message is sent.
const takeLeftMessages = `delete from pending_task_deliveries d using claims c
	where c.token = d.claim_token and c.project = $1
	returning d.claim_token, d.delivery_id, d.confirmed_at is null, coalesce(d.task_launch->>'delivery_id' = d.delivery_id, false),
	coalesce(d.design_news->>'task', d.task), coalesce(d.phase, ''), d.generation, coalesce(d.entry, 0),
	coalesce(d.check_look, 0), d.check_opened_at, coalesce(d.look_id, ''), coalesce(d.retro_run, 0),
	coalesce(d.news_only, false), coalesce(d.round_named, false), coalesce(d.plan_task, ''), coalesce(d.role, ''), coalesce(d.wait_id, ''),
	coalesce(d.phase_assignment_id, ''), coalesce(d.phase_assignment_entry, 0), d.owner_step, coalesce(d.prompt_reason, ''),
	nullif(d.kept_decisions, '{}'::jsonb), d.resume, d.queued_at`

// TakeLeftMessages deletes the messages that the earlier release stored for the claims of the project, and gives carry each one that
// an agent still has to be told, in the same transaction. The daemon calls it once, before it starts an agent: a claim reads no such
// message, so the text of one that stayed would reach nobody. What a person decided and a message named is kept for the next start,
// and the news of a message that no session took is looked at again.
func (s *Store) TakeLeftMessages(ctx context.Context, project string, carry func(context.Context, pgx.Tx, LeftMessage) error) error {
	const left = `exists (select 1 from pending_task_deliveries d where d.claim_token = c.token)`
	found, err := ReadOnly(ctx, s.pool, "read whether the earlier release left messages", func(ctx context.Context, tx pgx.Tx) (found bool, err error) {
		err = tx.QueryRow(ctx, `select exists (select 1 from claims c where c.project = $1 and `+left+`)`, project).Scan(&found)
		return found, err
	})
	if err != nil || !found {
		return err
	}
	return TransactKept(ctx, s.pool, "take the messages the earlier release left", func(ctx context.Context, tx pgx.Tx) error {
		held, err := readClaims(ctx, tx, " where c.project = $1 and "+left, project)
		if err != nil {
			return err
		}
		claims := make(map[string]supervise.Claim, len(held))
		for _, c := range held {
			claims[string(c.Token)] = c
		}
		rows, err := tx.Query(ctx, takeLeftMessages, project)
		if err != nil {
			return fmt.Errorf("take the messages the earlier release left: %w", err)
		}
		messages, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedLeftMessage])
		if err != nil {
			return fmt.Errorf("take the messages the earlier release left: %w", err)
		}
		for _, stored := range messages {
			c := claims[stored.Claim]
			if news := s.newsLookOf(c); news != nil && stored.Untaken {
				if err := news(ctx, tx, c.Tree); err != nil {
					return fmt.Errorf("take the message the earlier release left for %s: queue the look at the news of tree %s: %w", c.Token, c.Tree, err)
				}
			}
			if err := releaseKeptDecisions(ctx, tx, c.Token, stored.ID); err != nil {
				return err
			}
			if !stored.owed(c) {
				continue
			}
			message, err := stored.message(c)
			if err != nil {
				return err
			}
			if err := carry(ctx, tx, message); err != nil {
				return fmt.Errorf("carry the message the earlier release left for %s: %w", c.Token, err)
			}
		}
		return nil
	})
}

// owed says whether an agent of c still has to be told the message. A launch of a task brings its own prompt, a start of the
// controller its own first words, which had no reason, and a process that runs again is told so by its catch-up. An end that did
// not keep the task of its phase ended the message too.
func (m storedLeftMessage) owed(c supervise.Claim) bool {
	again := m.Launch || strings.HasPrefix(m.ID, "relaunch:") || c.Role == claim.RoleController && m.Reason == ""
	ended := m.Phase != "" && c.State == supervise.StateQueued && c.Launched() && c.Locator == nil && !c.EndKeptTask
	return m.Untaken && m.Task != "" && !again && !ended
}

func (m storedLeftMessage) message(c supervise.Claim) (LeftMessage, error) {
	task := supervise.StartTask{Task: m.Task, Generation: uint64(m.Generation), Entry: m.Entry, Role: cmp.Or(claim.Role(m.Role), c.Role),
		Phase: phase.Phase(m.Phase), PhaseAssignment: m.Assignment == m.ID, PlanTask: m.PlanTask, NewsOnly: m.NewsOnly, LookID: m.LookID,
		RetroRun: supervise.RetroRun(m.RetroRun), RetroWake: strings.HasPrefix(m.ID, "retro-wake:"), WaitID: m.Wait}
	if task.PhaseAssignment {
		task.PhaseAssignmentEntry = m.AssignmentEntry
	}
	if m.Look > 0 {
		task.CheckLook = supervise.CheckLook{Look: m.Look, OpenedAt: orZero(m.LookOpenedAt).UTC()}
	}
	if len(m.OwnerStep) > 0 {
		var of struct {
			Delivery string                 `json:"delivery"`
			Step     supervise.OwnerStepRun `json:"step"`
		}
		if err := json.Unmarshal(m.OwnerStep, &of); err != nil {
			return LeftMessage{}, fmt.Errorf("read the owner's step of the message the earlier release left for %s: %w", c.Token, err)
		}
		if of.Delivery == m.ID {
			task.OwnerStep = &of.Step
		}
	}
	return LeftMessage{Claim: c, Task: task, Reason: m.Reason, RoundNamed: m.RoundNamed, Kept: m.Kept, Awaiting: m.Awaiting,
		QueuedAt: m.QueuedAt.UTC()}, nil
}
