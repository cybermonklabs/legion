package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// archivedStates is each state of a task whose task_cancel row keeps its head under the archival
// tag: running, passed or held, the states the commit of a cancellation takes a task out of
// (record.Store.CancelTask), and cancelled, whose first disposition stands while a second row at
// another head still keeps that head under a tag of its own.
var archivedStates = []record.TaskState{record.TaskRunning, record.TaskPassed, record.TaskHeld, record.TaskCancelled}

// cancelTask carries out a task_cancel row (record.TaskCancel), the workflow core's cancel_task of a
// task with no implementation worker to keep its head (R16 and design row 1 of INFRA-3570), in this
// order, each step only after the one before it ends: it pushes the archival tag
// refs/tags/legion-cancelled/<work id>/<head> at the head of the task's own pull request with the
// implement App's credential, the one the outbox makes an issue's and a task's branches with
// (implementClient, as branchClient mints it); it reads the tag back from the repository and holds it
// to that head, and refuses a tag of that name at another commit, which it never overwrites
// (pushArchivalTag); and only then it commits the cancellation, the task's disposition and the task
// cancelled, in one transaction that serializes with every fact (settleUnderFacts,
// record.Store.CancelTask). A push that fails, a tag that does not reach the head and a conflicting
// tag each fail the row, which records why as its last error and runs again on its backoff, the
// task uncancelled meanwhile: the record holds no cancellation without its tag.
//
// The row reads the task first, in a read-only transaction, and finishes without acting, pushing
// nothing, where the issue's generation is not the row's, its plan holds no such task, or the task
// moved on since the core's step (archivedStates): done, left, stopped, or waiting again. The commit
// writes nothing for a task cancelled already, so a second row at another head keeps that head under
// its own tag and leaves the first disposition as it stands. The disposition names the repository
// GitHub holds the tag in now (repositories.serving).
func (r *outbox) cancelTask(ctx context.Context, row record.OutboxRow, payload record.TaskCancel) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox task cancellation serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	var task record.PlanTask
	var held bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Plan(ctx, tx, issue.Key, payload.Generation)
		if err != nil {
			return err
		}
		task, held = stored.TaskOf(payload.Task)
		return nil
	}); err != nil {
		return fmt.Errorf("read task %s of %s for its cancellation: %w", payload.Task, issue.Key, err)
	}
	if !held || !slices.Contains(archivedStates, task.State) {
		r.log.Info("outbox task cancellation of a task that moved on; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "held", held, "state", task.State)
		return nil
	}
	recorded, err := ghrepo.Parse("the repository of a task_cancel row", payload.Repository)
	if err != nil {
		return err
	}
	repo := r.repositories.serving(recorded)
	github, err := implementClient(ctx, r.tokens, r.githubAPI, repo)
	if err != nil {
		return fmt.Errorf("mint the implement App token for %s: %w", repo, err)
	}
	tag := record.ArchivalTag(payload.WorkID, payload.Head)
	if err := r.pushArchivalTag(ctx, github, repo, tag, payload.Head); err != nil {
		return fmt.Errorf("keep the head %s of task %s of %s under its archival tag; the task stays uncancelled: %w", payload.Head, payload.Task, issue.Key, err)
	}
	var cancelled bool
	if err := r.settleUnderFacts(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		cancelled, err = r.records.CancelTask(ctx, tx, record.TaskDisposition{Issue: issue.Key, Generation: payload.Generation, Task: payload.Task,
			WorkID: payload.WorkID, Repository: repo.String(), Head: payload.Head, Tag: tag, Reason: payload.Reason, CancelledAt: r.now().UTC()})
		return err
	}); err != nil {
		return fmt.Errorf("commit the cancellation of task %s of %s, whose head %s keeps: %w", payload.Task, issue.Key, tag, err)
	}
	r.log.Info("outbox kept a cancelled task's head under its archival tag", "row", row.ID, "issue", issue.Key, "task", payload.Task,
		"repository", repo.String(), "head", payload.Head, "tag", tag, "cancelled", cancelled)
	return nil
}

// pushArchivalTag keeps head under tag, an archival tag (record.ArchivalTag), on repo through github,
// within branchRowTimeout (R16 of INFRA-3570). It runs the deployment's private-name rules over the
// tag's name first, as every ref write of the outbox does; then it creates the lightweight tag at head
// (POST /git/refs), and a tag GitHub has already (422 "Reference already exists") is no failure;
// then it reads the tag back from the repository (GET /git/ref/tags/…) and answers nil only where the
// tag names head. A tag of that name at another commit is refused and never overwritten: no update
// of a tag is ever sent. A tag the create made that does not reach head is refused, as a tag whose
// object is no commit is, and every failure of the create or of the read is answered as it came, so
// the row runs again.
func (r *outbox) pushArchivalTag(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, tag, head string) error {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	if r.privateNameRules != nil {
		if err := r.privateNameRules.Check(ctx, "the write", leakguard.RefRecord(tag)); err != nil {
			return fmt.Errorf("push %s to %s: %w", tag, repo, err)
		}
	}
	created := true
	err := github.Post(ctx, "/git/refs", map[string]string{"ref": tag, "sha": head}, nil)
	var answer *githubrest.Answer
	switch {
	case err == nil:
	case errors.As(err, &answer) && answer.Status == http.StatusUnprocessableEntity && refExists(answer.Body):
		created = false
	default:
		return fmt.Errorf("push %s at %s to %s: %w", tag, head, repo, err)
	}
	var read struct {
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	if err := github.Get(ctx, "/git/ref/"+githubrest.RefPath(strings.TrimPrefix(tag, "refs/")), &read); err != nil {
		return fmt.Errorf("read %s back from %s: %w", tag, repo, err)
	}
	if read.Object.Type == "commit" && read.Object.SHA == head {
		return nil
	}
	if created {
		return fmt.Errorf("%s on %s names the %s %s after its push, which does not reach the head %s", tag, repo, read.Object.Type, read.Object.SHA, head)
	}
	return fmt.Errorf("%s on %s names the %s %s, not the head %s: a conflicting archival tag is refused, never overwritten",
		tag, repo, read.Object.Type, read.Object.SHA, head)
}

// refExists says whether a 422's body is GitHub's answer to a create of a ref it already has, as the
// branch writes read it (ghbranch's alreadyExists): GitHub answers other refusals of a create with
// 422 too, a malformed ref name or an unknown commit among them.
func refExists(body string) bool {
	var refusal struct {
		Message string `json:"message"`
	}
	return json.Unmarshal([]byte(body), &refusal) == nil && refusal.Message == "Reference already exists"
}
