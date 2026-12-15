package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ownerPullMarker survives a lost POST response and does not expose the opaque owner claim.
func ownerPullMarker(join record.OwnerJoin) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", join.OwnerRunID, join.Attempt)))
	return fmt.Sprintf("<!-- legion-owner-join:%x -->", sum)
}

type ownerPullRead struct {
	githubrest.PullRequest
	User struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

func (r *outbox) ownerPullCurrent(ctx context.Context, payload record.OwnerPullRequestOpen) (bool, error) {
	if r.engine == nil {
		return false, fmt.Errorf("owner pull request has no workflow engine")
	}
	var current bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = r.records.OwnerPullRequestCurrent(ctx, tx, payload, r.engine.OwnerJoinConfig())
		return err
	})
	return current, err
}

// ownerPullCleanup closes only an orphan whose author is the actual implement App and whose body
// contains this exact attempt's marker. A reused human PR or one with another marker stays open.
// The outbox row itself is the retry record, including if the POST's response was lost.
func (r *outbox) ownerPullCleanup(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, payload record.OwnerPullRequestOpen) error {
	open, err := github.OpenPullRequestsOn(ctx, repo.Owner(), payload.Prepare.Branch)
	if err != nil {
		return err
	}
	marker := ownerPullMarker(payload.Prepare.Join)
	for _, listed := range open {
		if listed.Base.Ref != payload.Prepare.Base || !slices.Contains(strings.Split(listed.Body, "\n"), marker) {
			continue
		}
		var pull ownerPullRead
		if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", listed.Number), &pull); err != nil {
			return err
		}
		if pull.State != "open" || pull.Head.Ref != payload.Prepare.Branch || pull.Base.Ref != payload.Prepare.Base || !slices.Contains(strings.Split(pull.Body, "\n"), marker) {
			continue
		}
		logins, ok := r.tokens.(appauth.Logins)
		if !ok {
			return fmt.Errorf("verify owner pull request author: token source has no App login")
		}
		login, err := logins.AppLogin(ctx, appauth.Implement)
		if err != nil {
			return err
		}
		if pull.User.Type != "Bot" || login == "" || !strings.EqualFold(pull.User.Login, login) {
			continue
		}
		current, err := r.ownerPullCurrent(ctx, payload)
		if err != nil {
			return err
		}
		if current {
			return nil
		}
		if err := github.Patch(ctx, fmt.Sprintf("/pulls/%d", pull.Number), map[string]string{"state": "closed"}, nil); err != nil {
			return fmt.Errorf("close stale daemon owner pull request %d: %w", pull.Number, err)
		}
	}
	return nil
}

// ownerPullRequestOpen runs after the workflow has bound the isolated branch. It reads back the
// PR and applies its normal opening fact before the ready fact; either fact can be replayed.
func (r *outbox) ownerPullRequestOpen(ctx context.Context, row record.OutboxRow, payload record.OwnerPullRequestOpen) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if issue.Key != payload.Prepare.Join.Issue || payload.Prepare.Branch != payload.Prepare.Join.Branch || payload.Head != payload.Prepare.Join.Head || payload.Head == "" {
		return fmt.Errorf("owner pull request does not name its verified join")
	}
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	work, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	current, err := r.ownerPullCurrent(ctx, payload)
	if err != nil {
		return err
	}
	if !current {
		return r.ownerPullCleanup(work, github, repo, payload)
	}
	head, err := ghbranch.Head(work, github, repo, payload.Prepare.Branch)
	if err != nil {
		return err
	}
	if head != payload.Head {
		return fmt.Errorf("owner pull request branch moved from %s to %s", payload.Head, head)
	}
	id := fmt.Sprintf("owner-pull-opened:%s:%d:%d", issue.Key, payload.Prepare.Join.Generation, row.ID)
	open, err := github.OpenPullRequestsOn(work, repo.Owner(), payload.Prepare.Branch)
	if err != nil {
		return err
	}
	hasPull := slices.ContainsFunc(open, func(p githubrest.PullRequest) bool { return p.Base.Ref == payload.Prepare.Base })
	if !hasPull {
		base, err := ghbranch.Head(work, github, repo, payload.Prepare.Base)
		if err != nil {
			return err
		}
		compared, err := github.Compare(work, base, head)
		if err != nil {
			return err
		}
		if compared.AheadBy == 0 {
			for _, heads := range []map[string]string{payload.Prepare.Join.PartHeads, payload.Prepare.Join.AttestationHeads} {
				for _, id := range slices.Sorted(maps.Keys(heads)) {
					covered, err := github.Compare(work, heads[id], base)
					if err != nil {
						return err
					}
					if covered.Status != "ahead" && covered.Status != "identical" {
						return fmt.Errorf("base %s does not contain owner input %s", base, id)
					}
				}
			}
			baseNow, err := ghbranch.Head(work, github, repo, payload.Prepare.Base)
			if err != nil {
				return err
			}
			branchNow, err := ghbranch.Head(work, github, repo, payload.Prepare.Branch)
			if err != nil {
				return err
			}
			if baseNow != base || branchNow != head {
				return fmt.Errorf("owner branch or base moved during no-change proof")
			}
			current, err = r.ownerPullCurrent(ctx, payload)
			if err != nil {
				return err
			}
			if !current {
				return r.ownerPullCleanup(work, github, repo, payload)
			}
			ready := intake.OwnerPullRequestReady{Prepare: payload.Prepare, Head: head, NoChange: true}
			_, err = intake.ApplyFact(ctx, r.pool, "outbox", id+":ready", ready, r.handlers...)
			return err
		}
	}
	body := fmt.Sprintf("Legion opened this pull request for the joined work of task %s.\n\nDispatch: %s\n\n%s", payload.Prepare.Join.Task, issue.Key, ownerPullMarker(payload.Prepare.Join))
	number, err := ghbranch.OpenPullRequest(work, github, repo, payload.Prepare.Branch, payload.Prepare.Base,
		fmt.Sprintf("%s: %s", issue.Key, payload.Prepare.Join.Task), body, r.privateNameRules)
	if err != nil {
		return err
	}
	current, err = r.ownerPullCurrent(ctx, payload)
	if err != nil {
		return err
	}
	if !current {
		return r.ownerPullCleanup(work, github, repo, payload)
	}
	var pull githubrest.PullRequest
	if err := github.Get(work, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return err
	}
	if pull.State != "open" || pull.Number != number || pull.Head.Ref != payload.Prepare.Branch || pull.Head.SHA != payload.Head || pull.Base.Ref != payload.Prepare.Base || !pull.HeadInBase() {
		return fmt.Errorf("owner pull request %d no longer names the verified branch, head and base", number)
	}
	opened := intake.OpenedOn(repo.String(), payload.Prepare.Branch, pull)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, opened, r.handlers...); err != nil {
		return err
	}
	current, err = r.ownerPullCurrent(ctx, payload)
	if err != nil {
		return err
	}
	if !current {
		return r.ownerPullCleanup(work, github, repo, payload)
	}
	ready := intake.OwnerPullRequestReady{Prepare: payload.Prepare, Head: payload.Head, Number: number}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id+":ready", ready, r.handlers...); err != nil {
		return err
	}
	return nil
}
