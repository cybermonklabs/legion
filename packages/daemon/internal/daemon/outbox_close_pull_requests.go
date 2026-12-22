package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closeTaskPullRequests handles explicit plan-removal cleanup and ancestry-checked sibling
// cleanup. A legacy merge-comment row with no candidate identities must do nothing.
func (r *outbox) closeTaskPullRequests(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose) error {
	if payload.SiblingDone || payload.BlindSiblingClose() {
		return nil
	}
	if len(payload.SiblingHeads) != 0 {
		return r.closeSiblingPullRequests(ctx, row, payload)
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox close of task pull requests serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	for _, number := range payload.Numbers {
		closed, err := ghbranch.ClosePullRequest(ctx, github, repo, number, payload.Comment, r.privateNameRules)
		if err != nil {
			return fmt.Errorf("close the pull request #%d of a task of %s: %w", number, issue.Key, err)
		}
		if closed {
			r.log.Info("outbox closed the pull request of a task of the issue", "row", row.ID, "issue", issue.Key, "pullRequest", number,
				"comment", payload.Comment)
		}
	}
	return nil
}

func (r *outbox) closeSiblingPullRequests(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose) error {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	var renames ghrepo.Renames
	if r.repositories != nil {
		renames = r.repositories.renames
	}
	for _, head := range payload.SiblingHeads {
		if err := r.closeSiblingHead(ctx, row, payload, head, renames); err != nil {
			return err
		}
	}
	return nil
}

func (r *outbox) closeSiblingHead(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose,
	head record.CloseTaskHead, renames ghrepo.Renames) error {
	recovering := payload.ClosingHead != nil && *payload.ClosingHead == head
	if !recovering {
		payload.ClosedAt, payload.ClosedHead, payload.ConfirmedClosed, payload.CommentFailure = nil, "", false, ""
	}
	var before record.SiblingCloseBaseline
	var refRevision int64
	var revision int64
	// heldAt is the push count of the default branch at which the comparison that found the closed
	// head off it was made; zero where no failed comparison decides the hold.
	var heldAt int64
	var unconfirmedOpen, missing, heldClose bool
	var commentFailure string
	settle := func(pull *githubrest.PullRequest) error {
		_, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("sibling-close:%d:%s:%d", row.ID, row.LeaseToken, head.Number),
			intake.SiblingCloseSettled{Issue: row.Issue, Generation: payload.Generation, RowID: row.ID,
				Lease: row.LeaseToken, Candidate: head, Before: before, Pull: pull,
				CloseRevision: revision, UnconfirmedOpen: unconfirmedOpen, Missing: missing,
				HeldClose: heldClose, HeldRefRevision: heldAt, CommentFailure: commentFailure}, r.handlers...)
		return err
	}
	settleMissing := func() error {
		missing = true
		return settle(nil)
	}
	if !head.Complete() {
		return settle(nil)
	}
	recorded, err := ghrepo.Parse("the sibling pull request repository", head.Repo)
	if err != nil {
		return err
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if !recovering && (issue == nil || issue.Generation != payload.Generation || issue.DefaultBranch != head.DefaultBranch) {
		return settle(nil)
	}
	if issue != nil && renames.Same(issue.Repo, head.Repo) {
		if spell, err := ghrepo.Parse("the recorded issue repository", cmp.Or(issue.GitHubRepo, issue.Repo)); err == nil && renames.Same(spell.String(), head.Repo) {
			recorded = spell
		}
	}
	repo := r.repositories.serving(recorded)
	if r.tokens == nil {
		return errors.New("sibling pull request cleanup has no GitHub App token manager")
	}
	github, err := implementClient(ctx, r.tokens, r.githubAPI, repo)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/pulls/%d", head.Number)
	read := func(inFlight bool) (githubrest.PullRequest, error) {
		err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			if inFlight {
				at, err := record.SiblingCloseRevision(ctx, tx, row.ID)
				if err != nil {
					return err
				}
				revision = at
			}
			pr, err := ghrepo.Under(renames, head.Repo, func(repo string) (*record.PullRequest, error) {
				return r.records.PullRequestRowByNumber(ctx, tx, repo, head.Number)
			})
			before = record.SiblingCloseBaselineOf(pr)
			return err
		})
		if err != nil {
			return githubrest.PullRequest{}, err
		}
		var pull githubrest.PullRequest
		if err := github.Get(ctx, path, &pull); err != nil {
			return pull, err
		}
		if pull.Number != head.Number || !renames.Same(pull.BaseRepository(), head.Repo) ||
			pull.Head.SHA == "" || (pull.State != "open" && pull.State != "closed") {
			return pull, fmt.Errorf("GitHub did not return the state and head of %s#%d", head.Repo, head.Number)
		}
		return pull, nil
	}
	if recovering && payload.Reconcile {
		// This attempt holds no close of Legion's, but a close or reopen of the pull request may be
		// unrecorded: record what GitHub shows, and write nothing to it.
		live, err := read(true)
		if githubAnswered(err, http.StatusNotFound) {
			return settleMissing()
		}
		if err != nil {
			return err
		}
		return settle(&live)
	}
	if !recovering {
		err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			refRevision, err = record.ObserveDefaultRef(ctx, tx, head.Repo, head.DefaultBranch)
			return err
		})
		if err != nil {
			return err
		}
		tip, err := ghbranch.Head(ctx, github, repo, head.DefaultBranch)
		if err == nil {
			var holds bool
			holds, err = ghbranch.Holds(ctx, github, repo, tip, head.Head)
			if err == nil && !holds {
				return settle(nil)
			}
		}
		if err != nil {
			r.log.Warn("outbox could not prove the sibling head before cleanup", "repo", head.Repo, "pullRequest", head.Number, "error", err)
			return settle(nil)
		}
	}
	live, err := read(recovering)
	if githubAnswered(err, http.StatusNotFound) {
		return settleMissing()
	}
	if err != nil {
		return err
	}
	if live.IsMerged() {
		return settle(&live)
	}
	if live.State == "open" {
		if recovering || live.Head.SHA != head.Head {
			unconfirmedOpen = recovering && payload.ClosedAt == nil && !payload.ConfirmedClosed
			return settle(&live)
		}
		saved, err := r.checkpointSiblingClose(ctx, row, payload.Generation, head, renames, refRevision, nil, "")
		if err != nil {
			return err
		}
		if !saved {
			return settle(nil)
		}
		payload.RefRevision = refRevision
		prior, updatedAt := before, live.UpdatedAt
		var closed githubrest.PullRequest
		writeErr := github.Patch(ctx, path, map[string]string{"state": "closed"}, &closed)
		var refusal *githubrest.Answer
		if errors.As(writeErr, &refusal) && refusal.Status >= 400 && refusal.Status < 500 && refusal.Status != http.StatusRequestTimeout {
			// The refused write made no close, but a close webhook deferred while it was in flight
			// is still unrecorded. Such an attempt is kept until a read records what GitHub shows,
			// on this run or a retry.
			kept, err := r.endRefusedSiblingClose(ctx, row, head)
			if err != nil {
				return errors.Join(writeErr, err)
			}
			if !kept && refusal.Status != http.StatusNotFound {
				return writeErr
			}
			// A 404 from the write route refuses the write. Only a read shows the pull request gone.
			live, err := read(kept)
			if githubAnswered(err, http.StatusNotFound) {
				return settleMissing()
			}
			if err != nil || !kept && live.State == "open" {
				return errors.Join(writeErr, err)
			}
			return settle(&live)
		}
		if writeErr == nil {
			if closed.Number != head.Number || !renames.Same(closed.BaseRepository(), head.Repo) ||
				closed.State != "closed" || closed.Head.SHA == "" || closed.ClosedAt == nil || closed.ClosedAt.IsZero() {
				writeErr = fmt.Errorf("GitHub did not return the close identity of %s#%d", head.Repo, head.Number)
			} else {
				saved, err := r.checkpointSiblingClose(ctx, row, payload.Generation, head, renames, refRevision, closed.ClosedAt, closed.Head.SHA)
				if err != nil || !saved {
					return err
				}
				payload.ClosedAt, payload.ClosedHead = closed.ClosedAt, closed.Head.SHA
			}
		}
		live, err = read(true)
		if githubAnswered(err, http.StatusNotFound) {
			return settleMissing()
		}
		if err != nil {
			return errors.Join(writeErr, err)
		}
		if live.IsMerged() {
			return settle(&live)
		}
		if live.State == "open" {
			// After a server error, the same head and clock fit both a close GitHub never made and
			// one a person reopened in the same second. Retry only if the events show no close
			// of Legion's since the pull request's last update.
			if refusal != nil && refusal.Status >= 500 && refusal.Status < 600 &&
				live.Head.SHA == head.Head && revision == 0 && before == prior &&
				!updatedAt.IsZero() && live.UpdatedAt.Equal(updatedAt) &&
				r.siblingCloseNotWritten(ctx, github, repo, head, updatedAt) {
				retried, err := r.retrySiblingClose(ctx, row, head, renames, revision, before)
				if err != nil || retried {
					return errors.Join(writeErr, err)
				}
				return errors.Join(writeErr, fmt.Errorf("%s#%d changed while Legion read its events; read GitHub again", head.Repo, head.Number))
			}
			unconfirmedOpen = payload.ClosedAt == nil
			return settle(&live)
		}
	} else if !recovering {
		// A close before our first write is an explicit close, not sibling integration.
		return settle(&live)
	}
	if laterSiblingClose(live, payload.ClosedAt) {
		// The first close is no longer the live close. Leave this explicit close alone.
		return settle(&live)
	}
	if payload.ClosedAt == nil {
		closed := live.UpdatedAt
		if live.ClosedAt != nil {
			closed = *live.ClosedAt
		}
		if closed.IsZero() {
			return fmt.Errorf("the close of %s#%d names no GitHub clock", head.Repo, head.Number)
		}
		saved, err := r.checkpointSiblingClose(ctx, row, payload.Generation, head, renames, refRevision, &closed, live.Head.SHA)
		if err != nil || !saved {
			return err
		}
		payload.ClosedAt, payload.ClosedHead = &closed, live.Head.SHA
	}
	// The checkpoint can only fence a push processed before the write. One processed after it can
	// move the default branch off the closed head while its SHA stays the same.
	proved, comparedAt := true, int64(0)
	if live.Head.SHA == head.Head && payload.ClosedHead == head.Head {
		if proved, comparedAt, err = r.siblingHeadStillProved(ctx, row, github, repo, head, &payload); err != nil {
			return err
		}
	}
	// stillUnproved says, just before Legion acts on a failed comparison, that no push was processed
	// since it; after one, the head is compared again on a retry.
	stillUnproved := func() error {
		if proved {
			return nil
		}
		moved, err := r.defaultRefMovedSince(ctx, head, comparedAt)
		if err != nil || !moved {
			return err
		}
		return fmt.Errorf("%s's %s moved again while Legion acted on #%d's ancestry; compare it again", head.Repo, head.DefaultBranch, head.Number)
	}
	if live.Head.SHA != head.Head || payload.ClosedHead != head.Head || !proved {
		closed := cmp.Or(live.ClosedAt, &live.UpdatedAt)
		if !payload.ClosedAt.Equal(*closed) {
			return fmt.Errorf("GitHub has not confirmed the original close of %s#%d or a later explicit close", head.Repo, head.Number)
		}
		// GitHub's clocks count whole seconds, so a person's reopen and close in the second of
		// Legion's close look the same in the pull request. Undo only a close GitHub names as the
		// implement App's own.
		switch r.siblingCloser(ctx, github, repo, head, *payload.ClosedAt) {
		case closerLegion:
			// A close webhook or a change of the record that came during that read is newer than
			// it, so the read no longer authorizes the reopen.
			same, err := r.siblingAttemptUnchanged(ctx, row, head, renames, revision, before)
			if err != nil {
				return err
			}
			if !same {
				return fmt.Errorf("%s#%d changed while Legion read who closed it; read GitHub again", head.Repo, head.Number)
			}
			if err := stillUnproved(); err != nil {
				return err
			}
		case closerStale:
			// The pull request was reopened, or closed again, after the read that found it closed.
			return fmt.Errorf("%s#%d changed after Legion read it closed; read GitHub again", head.Repo, head.Number)
		default:
			if err := stillUnproved(); err != nil {
				return err
			}
			heldClose = true
			if !proved {
				heldAt = comparedAt
			}
			return settle(&live)
		}
		// A 404 here refuses the reopen; the read below says whether the pull request is gone.
		writeErr := github.Patch(ctx, path, map[string]string{"state": "open"}, nil)
		reopened, err := read(true)
		if githubAnswered(err, http.StatusNotFound) {
			return settleMissing()
		}
		if err != nil {
			return errors.Join(writeErr, err)
		}
		if !reopened.IsMerged() && reopened.State != "open" && !laterSiblingClose(reopened, closed) {
			return errors.Join(writeErr, fmt.Errorf("the compensation did not reopen %s#%d", head.Repo, head.Number))
		}
		return settle(&reopened)
	}
	if payload.ConfirmedClosed {
		// The one comment attempt came before an earlier settlement GitHub's state sent back.
		commentFailure = payload.CommentFailure
		return settle(&live)
	}
	saved, err := r.editSiblingCloseCheckpoint(ctx, row, head, func(current *record.TaskPullRequestsClose) {
		current.ConfirmedClosed = true
	})
	if err != nil || !saved {
		return err
	}
	if err := r.trySiblingCloseComment(ctx, github, head.Number, payload.Comment); err != nil {
		commentFailure = err.Error()
		if _, err := r.editSiblingCloseCheckpoint(ctx, row, head, func(current *record.TaskPullRequestsClose) {
			current.CommentFailure = commentFailure
		}); err != nil {
			return err
		}
	}
	return settle(&live)
}

// pullLifecycleEvent is one entry of GitHub's list of a pull request's issue events.
type pullLifecycleEvent struct {
	ID    int64  `json:"id"`
	Event string `json:"event"`
	Actor *struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

// siblingCloseNotWritten says whether the pull request's issue events show that Legion's close
// after a server error never happened, from one bounded request: the first page of its events, a
// hundred, oldest first. The pull request's clock, updated, is the second of its last close or
// reopen as the read after the write showed it, and the events carry that clock, not the Date of
// a response. A close or reopen in a later second is newer than that read, so the read no longer
// describes the pull request. One in that second is either a person's change before the attempt
// or part of the attempt, and only its actor tells which: Legion's App bot, compared by user id,
// marks the attempt. The events before that second give the state the pull request entered it
// in; replaying the ones in it must reach open by actors other than Legion's App, each a close of
// an open pull request or a reopen of a closed one, or a close is missing from the list. A failed
// read, a list past that page, or an event without its actor, id or clock shows nothing.
func (r *outbox) siblingCloseNotWritten(ctx context.Context, github githubrest.Client, repo ghrepo.Repository,
	head record.CloseTaskHead, updated time.Time) bool {
	since := updated.Truncate(time.Second)
	notWritten, seen, err := false, []string(nil), error(nil)
	defer func() {
		r.log.Info("outbox read the close and reopen events of a sibling pull request", "repo", head.Repo, "pullRequest", head.Number,
			"head", head.Head, "since", since, "notWritten", notWritten, "events", seen, "error", err)
	}()
	lease, err := r.tokens.Token(ctx, appauth.Implement, repo.Owner())
	if err != nil {
		return notWritten
	}
	bot, err := appBotUserID(lease.Identity)
	if err != nil {
		return notWritten
	}
	page, err := githubrest.GetPage[pullLifecycleEvent](ctx, github, fmt.Sprintf("/issues/%d/events?per_page=100", head.Number))
	if err != nil {
		return notWritten
	}
	if page.Next != "" || page.Redirect != "" {
		err = errors.New("the events run past the one page read")
		return notWritten
	}
	open := true
	for _, event := range page.Items {
		if event.Event != "closed" && event.Event != "reopened" {
			continue
		}
		at := event.CreatedAt.Truncate(time.Second)
		if !at.IsZero() && at.Before(since) {
			open = event.Event == "reopened"
			continue
		}
		actor, id := "", int64(0)
		if event.Actor != nil {
			actor, id = event.Actor.Login, event.Actor.ID
		}
		seen = append(seen, fmt.Sprintf("%d %s by %s (%d) at %s", event.ID, event.Event, actor, id, at.Format(time.RFC3339)))
		switch {
		case id == 0 || event.ID == 0 || at.IsZero():
			err = fmt.Errorf("event %d does not show who acted or when", event.ID)
			return notWritten
		case at.After(since):
			err = fmt.Errorf("event %d is newer than the read after the write", event.ID)
			return notWritten
		case id == bot:
			err = fmt.Errorf("event %d is the implement App's %s", event.ID, event.Event)
			return notWritten
		case open != (event.Event == "closed"):
			err = fmt.Errorf("event %d is a %s out of order: a close or reopen is missing from the list", event.ID, event.Event)
			return notWritten
		}
		open = event.Event == "reopened"
	}
	if !open {
		err = errors.New("the events leave the pull request closed")
		return notWritten
	}
	notWritten = true
	return notWritten
}

// closerAnswer is who made the close the pull request holds now, as one read of it as an issue shows.
type closerAnswer int

const (
	// closerUnknown: the read failed, or the close is not named as the implement App's: another
	// actor's, or none named.
	closerUnknown closerAnswer = iota
	// closerLegion: GitHub names the implement App's bot, by its user id, as who made this close.
	closerLegion
	// closerStale: the pull request is open again, or closed later than the close Legion read.
	closerStale
)

func (c closerAnswer) String() string {
	return [...]string{"unknown", "Legion's own close", "changed since the read"}[c]
}

// siblingCloser reads the pull request once as an issue: its state, closed_at and closed_by come
// from one record, so closed_by names who made the close that state shows, which no list of events
// can promise. Legion's own close names the bot of the implement App lease that wrote it, compared
// by user id.
func (r *outbox) siblingCloser(ctx context.Context, github githubrest.Client, repo ghrepo.Repository,
	head record.CloseTaskHead, closedAt time.Time) closerAnswer {
	var issue struct {
		State    string     `json:"state"`
		ClosedAt *time.Time `json:"closed_at"`
		ClosedBy *struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"closed_by"`
	}
	answer, bot, err := closerUnknown, int64(0), error(nil)
	defer func() {
		closer := "none"
		if issue.ClosedBy != nil {
			closer = fmt.Sprintf("%s (%d)", issue.ClosedBy.Login, issue.ClosedBy.ID)
		}
		r.log.Info("outbox read who closed a sibling pull request", "repo", head.Repo, "pullRequest", head.Number, "head", head.Head,
			"closedAt", closedAt, "state", issue.State, "closedBy", closer, "app", bot, "answer", answer.String(), "error", err)
	}()
	lease, err := r.tokens.Token(ctx, appauth.Implement, repo.Owner())
	if err != nil {
		return answer
	}
	if bot, err = appBotUserID(lease.Identity); err != nil {
		return answer
	}
	if err = github.Get(ctx, fmt.Sprintf("/issues/%d", head.Number), &issue); err != nil {
		return answer
	}
	switch {
	case issue.State == "open" || issue.State == "closed" && issue.ClosedAt != nil &&
		issue.ClosedAt.Truncate(time.Second).After(closedAt.Truncate(time.Second)):
		answer = closerStale
	case issue.State == "closed" && issue.ClosedAt != nil && issue.ClosedAt.Truncate(time.Second).Equal(closedAt.Truncate(time.Second)) &&
		issue.ClosedBy != nil && issue.ClosedBy.ID == bot:
		answer = closerLegion
	}
	return answer
}

// appBotUserID is the GitHub user id of an App's bot, which its git identity's noreply email
// carries as "<id>+<login>@users.noreply.github.com" (appauth's botIdentity).
func appBotUserID(identity appauth.GitIdentity) (int64, error) {
	digits, login, found := strings.Cut(identity.Email, "+")
	id, err := strconv.ParseInt(digits, 10, 64)
	if !found || err != nil || id <= 0 || !strings.HasPrefix(login, identity.Name+"@") || identity.Name == "" {
		return 0, fmt.Errorf("the implement App lease names no bot user id: %q", identity.Email)
	}
	return id, nil
}

// The note is not part of settling the pull request. Leave time for the settlement even
// when GitHub does not answer the comment.
func (r *outbox) trySiblingCloseComment(ctx context.Context, github githubrest.Client, number int, comment string) error {
	budget := branchRowTimeout / 6
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if r.privateNameRules != nil {
		if err := r.privateNameRules.Check(ctx, "the write", leakguard.Record{Label: "the pull request's comment", Text: comment}); err != nil {
			return err
		}
	}
	return github.Post(ctx, fmt.Sprintf("/issues/%d/comments", number), map[string]string{"body": comment}, nil)
}

func laterSiblingClose(pull githubrest.PullRequest, first *time.Time) bool {
	return first != nil && pull.State == "closed" && pull.ClosedAt != nil && pull.ClosedAt.After(*first)
}

// clearSiblingAttempt ends the attempt a checkpoint holds, so the next run starts a new one.
func clearSiblingAttempt(p *record.TaskPullRequestsClose) {
	p.ClosingHead, p.ClosedAt, p.ClosedHead = nil, nil, ""
	p.ConfirmedClosed, p.CommentFailure, p.CloseRevision = false, "", 0
	p.RefRevision, p.Reconcile = 0, false
}

// endRefusedSiblingClose ends, under the fact lock, an attempt whose write GitHub refused. It keeps
// the attempt, marked for a read that records what GitHub shows, when a close webhook was deferred
// while the write was in flight, and reports whether it did.
func (r *outbox) endRefusedSiblingClose(ctx context.Context, row record.OutboxRow, head record.CloseTaskHead) (bool, error) {
	var kept bool
	err := serializedTx(ctx, r.pool, "serialize the refused sibling close", func(ctx context.Context, tx pgx.Tx) error {
		current, held, err := record.ReadSiblingClose(ctx, tx, row.Issue, row.ID, row.LeaseToken)
		if err != nil || !held || current.ClosingHead == nil || *current.ClosingHead != head {
			return err
		}
		if kept = current.CloseRevision != 0; kept {
			current.Reconcile = true
		} else {
			clearSiblingAttempt(&current)
		}
		return record.WriteSiblingClose(ctx, tx, row.ID, current)
	})
	return kept, err
}

// siblingHeadStillProved says whether head, which this attempt closed, is still on its default
// branch after the pushes processed since it was proved there (payload.RefRevision). After such a
// push it proves the head again at the branch's new tip and saves the count it proved at; on a
// failed comparison it returns the count it compared at, which a decision taken from it checks
// again (defaultRefMovedSince). A checkpoint that recorded no count is taken as proved.
func (r *outbox) siblingHeadStillProved(ctx context.Context, row record.OutboxRow, github githubrest.Client, repo ghrepo.Repository,
	head record.CloseTaskHead, payload *record.TaskPullRequestsClose) (bool, int64, error) {
	if payload.RefRevision == 0 {
		return true, 0, nil
	}
	var current int64
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = record.ObserveDefaultRef(ctx, tx, head.Repo, head.DefaultBranch)
		return err
	}); err != nil {
		return false, 0, err
	}
	if current == payload.RefRevision {
		return true, current, nil
	}
	tip, err := ghbranch.Head(ctx, github, repo, head.DefaultBranch)
	if err != nil {
		return false, 0, err
	}
	holds, err := ghbranch.Holds(ctx, github, repo, tip, head.Head)
	if err != nil || !holds {
		return false, current, err
	}
	saved, err := r.editSiblingCloseCheckpoint(ctx, row, head, func(c *record.TaskPullRequestsClose) { c.RefRevision = current })
	if err != nil {
		return false, 0, err
	}
	if !saved {
		return false, 0, fmt.Errorf("the close attempt of %s#%d ended while its head was proved again", head.Repo, head.Number)
	}
	payload.RefRevision = current
	return true, current, nil
}

// defaultRefMovedSince says whether the daemon processed a push of head's default branch since
// the count at was read with an ancestry comparison.
func (r *outbox) defaultRefMovedSince(ctx context.Context, head record.CloseTaskHead, at int64) (bool, error) {
	var current int64
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = record.DefaultRefRevision(ctx, tx, head.Repo, head.DefaultBranch)
		return err
	})
	return current != at, err
}

// retrySiblingClose clears the checkpoint for another close only if, under the fact lock, the
// attempt is still as the read after the write found it (siblingAttemptAsRead).
func (r *outbox) retrySiblingClose(ctx context.Context, row record.OutboxRow, head record.CloseTaskHead, renames ghrepo.Renames,
	revision int64, before record.SiblingCloseBaseline) (bool, error) {
	var cleared bool
	err := serializedTx(ctx, r.pool, "serialize the sibling close retry", func(ctx context.Context, tx pgx.Tx) error {
		current, same, err := r.siblingAttemptAsRead(ctx, tx, row, head, renames, revision, before)
		if err != nil || !same {
			return err
		}
		clearSiblingAttempt(&current)
		cleared = true
		return record.WriteSiblingClose(ctx, tx, row.ID, current)
	})
	return cleared, err
}

// siblingAttemptUnchanged is siblingAttemptAsRead in a transaction of its own, under the fact lock.
func (r *outbox) siblingAttemptUnchanged(ctx context.Context, row record.OutboxRow, head record.CloseTaskHead, renames ghrepo.Renames,
	revision int64, before record.SiblingCloseBaseline) (bool, error) {
	var same bool
	err := serializedTx(ctx, r.pool, "serialize the sibling close check", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		_, same, err = r.siblingAttemptAsRead(ctx, tx, row, head, renames, revision, before)
		return err
	})
	return same, err
}

// siblingAttemptAsRead reads the leased checkpoint of head and says whether no close webhook arrived
// and the recorded pull request did not change since the read whose revision and baseline these are.
func (r *outbox) siblingAttemptAsRead(ctx context.Context, tx pgx.Tx, row record.OutboxRow, head record.CloseTaskHead,
	renames ghrepo.Renames, revision int64, before record.SiblingCloseBaseline) (record.TaskPullRequestsClose, bool, error) {
	current, held, err := record.ReadSiblingClose(ctx, tx, row.Issue, row.ID, row.LeaseToken)
	if err != nil || !held || current.ClosingHead == nil || *current.ClosingHead != head || current.CloseRevision != revision {
		return current, false, err
	}
	pr, err := ghrepo.Under(renames, head.Repo, func(repo string) (*record.PullRequest, error) {
		return r.records.PullRequestRowByNumber(ctx, tx, repo, head.Number)
	})
	return current, err == nil && record.SiblingCloseBaselineOf(pr) == before, err
}

func (r *outbox) editSiblingCloseCheckpoint(ctx context.Context, row record.OutboxRow, head record.CloseTaskHead,
	edit func(*record.TaskPullRequestsClose)) (bool, error) {
	var saved bool
	err := serializedTx(ctx, r.pool, "serialize sibling close recovery", func(ctx context.Context, tx pgx.Tx) error {
		current, held, err := record.ReadSiblingClose(ctx, tx, row.Issue, row.ID, row.LeaseToken)
		if err != nil || !held || current.ClosingHead == nil || *current.ClosingHead != head {
			return err
		}
		edit(&current)
		saved = true
		return record.WriteSiblingClose(ctx, tx, row.ID, current)
	})
	return saved, err
}

// checkpointSiblingClose serializes with facts. Before closing it requires the selected head
// in the current generation, and no processed push of the default branch since refRevision,
// the count read before the ancestry read. After closing it keeps the identity of the write,
// even if the issue changed generation while GitHub answered.
func (r *outbox) checkpointSiblingClose(ctx context.Context, row record.OutboxRow, generation uint64, head record.CloseTaskHead,
	renames ghrepo.Renames, refRevision int64, closedAt *time.Time, closedHead string) (bool, error) {
	var saved bool
	err := serializedTx(ctx, r.pool, "serialize the sibling close checkpoint", func(ctx context.Context, tx pgx.Tx) error {
		current, held, err := record.ReadSiblingClose(ctx, tx, row.Issue, row.ID, row.LeaseToken)
		if err != nil || !held || current.Generation != generation || !slices.Contains(current.SiblingHeads, head) {
			return err
		}
		if closedAt != nil {
			if current.ClosingHead == nil || *current.ClosingHead != head {
				return nil
			}
			if first := current.ClosedAt; first != nil {
				if !first.Equal(*closedAt) || current.ClosedHead != closedHead {
					return errors.New("sibling cleanup cannot replace the identity of its original close")
				}
				saved = true
				return nil
			}
			current.ClosedAt, current.ClosedHead = closedAt, closedHead
		} else {
			revision, err := record.DefaultRefRevision(ctx, tx, head.Repo, head.DefaultBranch)
			if err != nil {
				return err
			}
			if revision != refRevision {
				return fmt.Errorf("%s's %s moved after the ancestry read of %s#%d; prove the head again",
					head.Repo, head.DefaultBranch, head.Repo, head.Number)
			}
			issue, err := r.records.Issue(ctx, tx, row.Issue)
			if err != nil || issue == nil || issue.Generation != generation || issue.DefaultBranch != head.DefaultBranch {
				return err
			}
			open, err := record.OpenOwnTaskPullRequests(ctx, r.records, tx, issue.Key)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(open, func(pr record.PullRequest) bool { return record.CloseHeadOf(*issue, pr, renames) == head }) {
				return nil
			}
			current.ClosingHead, current.RefRevision = &head, refRevision
		}
		if err := record.WriteSiblingClose(ctx, tx, row.ID, current); err != nil {
			return err
		}
		saved = true
		return nil
	})
	return saved, err
}
