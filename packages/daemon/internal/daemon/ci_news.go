package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The CI news a task's roles are told, as the outbox delivers it: a row of record.CINews for a
// reader of the task's work, which is owed to that reader while the work it was written for is
// still current. The rows themselves are the workflow's (internal/workflow/ci_news.go and
// review.go); this file is the executor of the kind, which stands with them so that no release
// queues a row of a kind the daemon beside it cannot run.

// ciNews delivers a row of a task's CI news (record.CINews) to the claim it names. A row with no
// reader is a role message, which roleMessage delivers as it does every other. A row for a
// reader is owed to that reader while its work is current (ciNewsStale): one whose work is not
// finishes with one INFO line and wakes nothing. Otherwise a released reader is woken
// (wakeForDelivery), as a hook prompt's role is, and the row waits on its backoff, or for the
// launch the wake pacing holds (parkedWait), until a session holds the role; then it is published
// once under the row's own key (record.OutboxKey), the outbox being the row's one keeper. A role
// with no live holder, a holder that is unresponsive, one that does not advertise the delivery
// mode and a forward the listener's grant denies are each a wait, never a delivery: the row stays
// and runs again on its backoff, and the role's one open resume keeps it from waking the claim a
// second time. A reader whose claim failed or retired will hold its role no more, and the row
// finishes undelivered.
func (r *outbox) ciNews(ctx context.Context, row record.OutboxRow, payload record.CINews) error {
	if payload.Reader == nil {
		return r.roleMessage(ctx, row, record.RoleMessage{Role: payload.Role, Body: payload.Body})
	}
	if r.notices == nil {
		return errors.New("CI news executor has no Envoy publisher")
	}
	token := claim.Token(payload.Role)
	if _, _, ok := token.Cut(); !ok {
		return fmt.Errorf("outbox row %d: the CI news role %q is no claim token", row.ID, payload.Role)
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "purpose", payload.Purpose, "role", payload.Role, "task", payload.Task,
		"generation", payload.Generation, "head", payload.Head, "readerPhase", payload.Reader.Phase, "readerFix", payload.Reader.Fix,
		"readerEntry", payload.Reader.Entry}
	stale, err := r.ciNewsStale(ctx, row.Issue, token, payload)
	if err != nil {
		return err
	}
	if stale != "" {
		r.log.Info("outbox CI news finished undelivered: the work it is for is no longer current", append(attributes, "why", stale)...)
		return nil
	}
	if r.supervisor != nil {
		if held := r.supervisedClaim(token); supervise.FailedOrRetired(held.State) {
			r.log.Info("outbox CI news finished undelivered: its reader's claim has failed or retired", append(attributes, "state", held.State)...)
			return nil
		}
	}
	what := fmt.Sprintf("the CI news (%s) of %s for claim %s", payload.Purpose, row.Issue, token)
	if waits, turn, err := r.wakeForDelivery(ctx, token, what, row.HeldByPause); err != nil {
		return err
	} else if !turn.IsZero() {
		return r.parkedWait(turn, fmt.Sprintf("%s waits for the role's launch, which the wake pacing holds until %s", what, turn.UTC().Format(time.RFC3339)))
	} else if waits {
		return wait.Errorf("%s waits for the role's released pod to come back", what)
	}
	published := r.publish(ctx, notify.RoleTopicPrefix+payload.Role, payload.Body, payload.Body, record.OutboxKey(row.ID))
	if published == nil {
		r.log.Info("outbox CI news delivered to its reader", attributes...)
		return nil
	}
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	switch {
	case errors.Is(published, notify.ErrNoHolder):
		return wait.Errorf("%s waits for a session to hold the role: %w", what, published)
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return wait.Errorf("%s waits for its holder, whose session the listener reports %s: %w", what, notify.StateUnresponsive, published)
	case errors.As(published, &refused):
		return wait.Errorf("%s waits for a holder that advertises the delivery mode; %s does not: %w", what, refused.Holder, published)
	case errors.As(published, &denied):
		return wait.Errorf("%s waits for the listener's grant to allow the forward: %w", what, published)
	}
	return fmt.Errorf("publish %s: %w", what, published)
}

// ciNewsStale is why the work a CI news row's reader was given the row for is no longer current,
// "" while it is: the issue's generation and task are the row's; a step's reader stands in the
// row's phase with the phases-row entry the row names, the owner in accepting with none; a fix's
// reader runs the row's fix at the row's entry; and a report or a prompt is of the head and the
// repository of the task's open pull request. These are the members EnqueueReadPrompt joins a
// prompt by. token is the actual claim, whose role can differ from its agent name. A run with no
// plan rows is on task planwords.DefaultTask, as its rows say, while its pull request is the
// issue's own, which record.Store.PullRequestOfTask reads under the task "", as the workflow's
// reads of a task's pull request do (TaskScope.pullRequestTask).
func (r *outbox) ciNewsStale(ctx context.Context, key string, token claim.Token, payload record.CINews) (string, error) {
	var why string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			why = "the record holds no such issue"
			return nil
		}
		if issue.Generation != payload.Generation {
			why = fmt.Sprintf("the issue's run is generation %d, not %d", issue.Generation, payload.Generation)
			return nil
		}
		task, pullRequestTask := planwords.DefaultTask, ""
		stored, err := r.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if stored != nil {
			running, err := stored.Task()
			if err != nil {
				return err
			}
			task, pullRequestTask = running.Task, running.Task
		}
		if task != payload.Task {
			why = fmt.Sprintf("the issue's run is on task %s, not %s", task, payload.Task)
			return nil
		}
		reader := payload.Reader
		switch {
		case reader.Fix > 0:
			fix, err := r.records.RunningFix(ctx, tx, key, issue.Generation, task)
			if err != nil {
				return err
			}
			if fix == nil || fix.State != record.FixRunning || fix.Fix != reader.Fix || fix.Entry != reader.Entry {
				why = fmt.Sprintf("fix %d of the task at entry %d no longer runs", reader.Fix, reader.Entry)
				return nil
			}
		case record.StandsAt(*issue) != reader.Phase:
			why = fmt.Sprintf("the issue stands in %s, not %s", record.StandsAt(*issue), reader.Phase)
			return nil
		case reader.Phase != phase.Accepting:
			rows, err := r.records.Phases(ctx, tx, key)
			if err != nil {
				return err
			}
			current := false
			for _, row := range rows {
				if row.StepTask != "" && row.StepTask != task {
					continue
				}
				worker, err := record.WorkerClaim(r.project, key, row.Role, []record.PhaseRow{row})
				if err != nil {
					return err
				}
				if worker == token && row.Entry == reader.Entry {
					current = true
					break
				}
			}
			if !current {
				why = fmt.Sprintf("claim %s no longer works the task's entry %d", token, reader.Entry)
				return nil
			}
		}
		if payload.Purpose != record.CINewsRuns && payload.Purpose != record.CINewsState {
			return nil
		}
		pr, err := r.records.PullRequestOfTask(ctx, tx, key, pullRequestTask)
		if err != nil {
			return err
		}
		if pr == nil || !strings.EqualFold(pr.Repo, payload.Repo) || pr.HeadSHA != payload.Head {
			why = "the head or the repository it reports on is no longer the pull request's"
		}
		return nil
	}); err != nil {
		return "", fmt.Errorf("read whether the CI news of %s is for current work: %w", key, err)
	}
	return why, nil
}
