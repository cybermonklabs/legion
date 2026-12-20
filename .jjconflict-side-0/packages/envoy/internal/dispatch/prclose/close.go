// Package prclose closes stale pull requests during Dispatch's delivery reconcile.
package prclose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closesPerPass     = 5
	freshReadsPerPass = 20
)

// ownCommentEcho is how far after its own comment an idle retry treats GitHub's updated_at
// as an echo of that comment. GitHub can write a pull request's updated_at up to a second
// after a comment's created_at.
// A person who changes the pull request within this minute can still reopen it after the
// retry closes it; reopening counts as a change under R2. A shorter allowance can leave
// the pull request open under a comment that says it closed, then post again seven days later.
const ownCommentEcho = time.Minute

// Closer closes stale pull requests under the delivery reconcile's lease.
type Closer struct {
	pool       *store.Pool
	github     *githubapp.Client
	broker     *events.Broker
	attributor *delivery.Attributor
	envoy      *envoy.Client
}

// New builds the delivery close step. With no Envoy client, R2 does not close any pull requests.
func New(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, envoyClient *envoy.Client) *Closer {
	return &Closer{pool: pool, github: github, broker: broker, attributor: attributor, envoy: envoyClient}
}

var _ delivery.PullRequestCloses = (*Closer)(nil)

type pass struct {
	*Closer
	now                                                                                                     time.Time
	envoyUnavailable                                                                                        bool
	tokens                                                                                                  map[string]string
	missingOwners                                                                                           map[string]struct{}
	unreadableRepos                                                                                         map[string]struct{}
	missingGrants                                                                                           map[int64]struct{}
	appID                                                                                                   int64
	appBot                                                                                                  string
	appIdentityErr                                                                                          error
	reads, eventReads, closes, rateLimits, missing, unreadable, githubRefusals, forks, unwritable, rejudged int
	incomplete, commitReadRefused                                                                           int
}

// ClosePass limits GitHub reads and writes during both the first sweep and later passes.
// A rate limit stops the pass (R3); a missing grant leaves the rest of the repositories eligible (R5).
func (c *Closer) ClosePass(ctx context.Context, now time.Time) error {
	p := pass{Closer: c, now: now, envoyUnavailable: c.envoy == nil}
	rows, err := c.candidates(ctx, now)
	defer func() {
		slog.InfoContext(ctx, "dispatch pull request close: pass",
			"candidates", len(rows), "fresh_reads", p.reads, "event_reads", p.eventReads, "closes", p.closes,
			"rate_limit", p.rateLimits, "missing_grant", p.missing, "unreadable", p.unreadable, "github_refusal", p.githubRefusals,
			"fork", p.forks, "unwritable", p.unwritable, "rejudge", p.rejudged, "incomplete", p.incomplete,
			"commit_read_refused", p.commitReadRefused)
	}()
	if err != nil {
		return err
	}
	for _, row := range rows {
		if p.closes == closesPerPass || p.reads == freshReadsPerPass {
			break
		}
		if err := p.try(ctx, row); err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			return fmt.Errorf("close %s PR #%d: %w", row.repo, row.number, err)
		}
	}
	return nil
}

func (p *pass) try(ctx context.Context, row candidate) error {
	owner, repo, err := refs.SplitGitHubRepo(row.repo)
	if err != nil {
		return err
	}
	key, ownerKey := strings.ToLower(row.repo), strings.ToLower(owner)
	// A stored closed head or sent close can still need repair without the write grant.
	if _, missing := p.missingOwners[ownerKey]; missing && row.storedHeadState != "closed" && !row.attempt.closeSent {
		p.missing++
		return nil
	}
	if _, known := p.unreadableRepos[key]; known {
		p.unreadable++
		return nil
	}
	if row.attempt.id == 0 {
		// Save a fresh read for a new candidate that can still qualify.
		if row.rule == ruleIdle && p.envoyUnavailable {
			return nil
		}
		ok, err := p.eligible(ctx, &row)
		if errors.Is(err, envoy.ErrUnavailable) {
			return nil
		}
		if err != nil || !ok {
			return err
		}
	}
	p.reads++
	head, answered, err := p.attributor.FreshPullRequestHead(ctx, p.pool, p.github, p.broker, row.repo, row.number, p.now)
	if err != nil {
		return p.githubRefusal(ctx, row, "read the pull request", err)
	}
	if !answered {
		installed, err := p.github.Installed(ctx, owner, repo)
		if err != nil {
			return p.githubRefusal(ctx, row, "check the repository's installation", err)
		}
		if !installed {
			if p.unreadableRepos == nil {
				p.unreadableRepos = make(map[string]struct{})
			}
			p.unreadableRepos[key] = struct{}{}
			p.unreadable++
			return nil
		}
		return p.githubRefusal(ctx, row, "read the pull request", errors.New("GitHub did not return a pull request"))
	}
	if !strings.EqualFold(head.Repo, row.repo) || head.Number != row.number {
		p.rejudged++
		return nil
	}
	if head.URL != "" {
		row.url = head.URL
	}
	commentURL := ""
	if row.attempt.id != 0 {
		var ok bool
		commentURL, ok, err = p.recoverComment(ctx, &row, owner, repo)
		if err != nil || !ok {
			return err
		}
		if row.attempt.commentID != nil && (head.State == "closed" || (head.State == "open" && row.attempt.closeSent)) {
			ours, err := p.appClose(ctx, row, owner, repo, head.State == "closed")
			if err != nil {
				return p.githubRefusal(ctx, row, "read the pull request's issue events", err)
			}
			if ours {
				return p.finish(ctx, row, commentURL)
			}
			if head.State == "open" {
				if err := p.clearCloseSent(ctx, row.attempt.id); err != nil {
					return err
				}
			}
		}
		if head.State == "closed" || head.State == "merged" {
			return p.dropAttempt(ctx, row.attempt.id)
		}
	}
	// A fork, including one whose repository GitHub no longer names, is outside R1 and R2.
	if head.FromFork() {
		p.forks++
		slog.DebugContext(ctx, "dispatch pull request close: fork", "repo", row.repo, "number", row.number, "head_repo", head.HeadRepository)
		if row.attempt.id == 0 {
			return p.recordUnwritable(ctx, &row, startDropped)
		}
		return p.abandonAttempt(ctx, row)
	}
	// A head whose attribution did not read every source, as when GitHub failed or refused the
	// read of its commits, does not say which issue the pull request belongs to: the read cleared
	// its issue for want of the commit trailers, not for another issue. The step never abandons the
	// attempt on such a head, since a dropped attempt is never made again for its entry
	// (candidates) and the pull request would stay open under a posted close comment.
	// A commit list GitHub failed to return now (an outage status, a timeout, a broken connection)
	// waits for a later pass to read the head again. One GitHub refuses for good meets the same
	// answer at every read, so waiting on it would spend one of the pass's fresh reads on it at
	// every pass, ahead of the other candidates; it is deferred behind new work instead, as a
	// locked head is (deferAttempt). Either way, a later read that completes the attribution lets
	// the attempt proceed.
	if !head.AttributionComplete {
		if head.CommitReadUnanswered {
			p.incomplete++
			return nil
		}
		p.commitReadRefused++
		return p.deferAttempt(ctx, row, head)
	}
	if head.IssueKey == nil || *head.IssueKey != row.issue {
		p.rejudged++
		return p.abandonAttempt(ctx, row)
	}
	if head.Locked || head.BaseArchived {
		p.unwritable++
		return p.deferAttempt(ctx, row, head)
	}
	if head.State != "open" || !row.acceptFreshTime(head.EventAt, p.now) {
		p.rejudged++
		return p.abandonAttempt(ctx, row)
	}
	ok, err := p.eligible(ctx, &row)
	if errors.Is(err, envoy.ErrUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	if !ok {
		p.rejudged++
		return p.abandonAttempt(ctx, row)
	}
	if row.rule == ruleIdle && row.attempt.id == 0 {
		row.idleSince, row.enteredAt = head.EventAt, *head.EventAt
	}
	token, err := p.closeToken(ctx, row, key, ownerKey, owner, repo)
	if err != nil || token == "" {
		return err
	}
	if row.attempt.id == 0 {
		var inserted bool
		ok, inserted, err = p.recordAttempt(ctx, &row)
		if err != nil || !ok {
			return err
		}
		if !inserted {
			commentURL, ok, err = p.recoverComment(ctx, &row, owner, repo)
			if err != nil || !ok {
				return err
			}
		}
	}
	if row.attempt.commentID == nil {
		comment, err := p.github.CreateIssueComment(ctx, token, owner, repo, row.number, row.commentBody())
		if err != nil {
			return p.githubWriteRefusal(ctx, row, "post the close comment", err, false)
		}
		if err := checkCommentReceipt(comment); err != nil {
			return p.githubRefusal(ctx, row, "read the close comment receipt", err)
		}
		if err := p.recordComment(ctx, &row, comment); err != nil {
			return err
		}
		commentURL = comment.HTMLURL
	}
	if err := p.markCloseSent(ctx, &row); err != nil {
		return err
	}
	if err := p.github.ClosePullRequest(ctx, token, owner, repo, row.number); err != nil {
		return p.githubWriteRefusal(ctx, row, "close the pull request", err, true)
	}
	return p.finish(ctx, row, commentURL)
}

// deferAttempt puts an entry whose fresh head the step cannot act on now behind new work, where
// later passes read it again with the reads left, oldest refusal first (candidates). It marks an
// attempt refused, keeping any posted comment and its sent marker, and records a new entry of an
// open pull request as a refused attempt. A new idle entry whose GitHub update time still
// qualifies is recorded under that time (acceptFreshTime).
func (p *pass) deferAttempt(ctx context.Context, row candidate, head delivery.FreshHead) error {
	if row.attempt.id != 0 {
		return p.markRefused(ctx, row.attempt.id, false)
	}
	if head.State != "open" {
		return nil
	}
	if row.rule == ruleIdle && row.acceptFreshTime(head.EventAt, p.now) {
		row.idleSince, row.enteredAt = head.EventAt, *head.EventAt
	}
	return p.recordUnwritable(ctx, &row, startRefused)
}

// acceptFreshTime uses GitHub's timestamp, not the old cached time, for a new idle attempt (R2, R3).
// A retry allows GitHub's update in response to the pass's own comment.
func (row *candidate) acceptFreshTime(updated *time.Time, now time.Time) bool {
	if row.rule != ruleIdle {
		return true
	}
	if updated == nil {
		return false
	}
	cutoff := now.Add(-idleAfter)
	if row.attempt.id == 0 {
		return updated.Before(cutoff)
	}
	if !row.idleSince.Before(cutoff) {
		return false
	}
	if row.attempt.commentedAt != nil {
		return !updated.After(row.attempt.commentedAt.Add(ownCommentEcho))
	}
	return updated.Equal(*row.idleSince)
}

// eligible checks that the store still covers this entry before and after the GitHub read (R3).
// An unavailable Envoy listener prevents later R2 closes in this pass, not R1 closes (R2).
func (p *pass) eligible(ctx context.Context, row *candidate) (bool, error) {
	ok, err := p.storeEligible(ctx, row, p.now)
	if err != nil || !ok || row.rule != ruleIdle {
		return ok, err
	}
	if p.envoyUnavailable {
		return false, envoy.ErrUnavailable
	}
	if row.claim == nil || row.claim.Kind != "session" {
		return true, nil
	}
	session, err := p.envoy.Session(ctx, row.claim.ID)
	switch {
	case errors.Is(err, envoy.ErrNotFound):
		return true, nil
	case errors.Is(err, envoy.ErrUnavailable):
		p.envoyUnavailable = true
		slog.WarnContext(ctx, "dispatch pull request close: no more idle closes; cannot read session liveness",
			"repo", row.repo, "number", row.number, "error", err)
		return false, envoy.ErrUnavailable
	case err != nil:
		return false, err
	default:
		// An unknown state is not evidence that the claim holder is gone.
		return session.State == envoy.StateGone, nil
	}
}

// closeToken keeps the write token scoped to one repository and pass (R5). A missing grant is
// logged once per installation, even when several of its repositories need the permission.
func (p *pass) closeToken(ctx context.Context, row candidate, key, ownerKey, owner, repo string) (string, error) {
	if _, missing := p.missingOwners[ownerKey]; missing {
		p.missing++
		return "", nil
	}
	if token, ok := p.tokens[key]; ok {
		return token, nil
	}
	token, _, err := p.github.RepositoryPullRequestsToken(ctx, owner, repo)
	var missing *githubapp.PullRequestsGrantError
	if errors.As(err, &missing) {
		if p.missingOwners == nil {
			p.missingOwners = make(map[string]struct{})
		}
		p.missingOwners[ownerKey] = struct{}{}
		if p.missingGrants == nil {
			p.missingGrants = make(map[int64]struct{})
		}
		if _, logged := p.missingGrants[missing.InstallationID]; !logged {
			slog.WarnContext(ctx, "dispatch pull request close: installation lacks pull_requests: write",
				"repo", row.repo, "installation", missing.InstallationID)
			p.missingGrants[missing.InstallationID] = struct{}{}
		}
		p.missing++
		return "", nil
	}
	if err != nil {
		return "", p.githubRefusal(ctx, row, "mint the close token", err)
	}
	if p.tokens == nil {
		p.tokens = make(map[string]string)
	}
	p.tokens[key] = token
	return token, nil
}

func (p *pass) githubRefusal(ctx context.Context, row candidate, operation string, err error) error {
	if limited, ok := githubapp.AsRateLimit(err); ok {
		p.rateLimits++
		return limited
	}
	p.githubRefusals++
	slog.WarnContext(ctx, "dispatch pull request close: could not "+operation, "repo", row.repo, "number", row.number, "error", err)
	return nil
}

// githubWriteRefusal defers a retry on a non-limit HTTP error. A 5xx does not
// prove the close failed, so keep the sent marker for the next fresh read.
func (p *pass) githubWriteRefusal(ctx context.Context, row candidate, operation string, err error, closeWrite bool) error {
	if limit := p.githubRefusal(ctx, row, operation, err); limit != nil {
		return limit
	}
	var status *githubapp.StatusError
	if !errors.As(err, &status) {
		return nil
	}
	return p.markRefused(ctx, row.attempt.id, closeWrite && status.Status >= http.StatusBadRequest && status.Status < http.StatusInternalServerError)
}

func (p *pass) finish(ctx context.Context, row candidate, commentURL string) error {
	if commentURL == "" {
		commentURL = row.commentURL()
	}
	recorded, err := p.recordClose(ctx, row, commentURL)
	if recorded {
		p.closes++
	}
	return err
}
