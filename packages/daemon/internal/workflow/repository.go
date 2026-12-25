package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type Repositories interface {
	ResolveRepository(resolved string) (Resolution, error)
}

type Resolution struct {
	Repo          string
	DefaultBranch string
	GitHubRepo    string
	Refusal       string
	RefusalKind   intake.RepositoryRefusalKind
	LeftOut       bool
	Unread        bool
}

const resolvesToNone = "its repository resolves to none"

func (e *Engine) ResolveRepository(resolved string) (Resolution, error) {
	if resolved == "" {
		return Resolution{Refusal: resolvesToNone, RefusalKind: intake.RefusedName}, nil
	}
	if e.cfg.Repositories == nil {
		return Resolution{}, errors.New("the workflow holds no repository state to record an issue's repository from")
	}
	return e.cfg.Repositories.ResolveRepository(resolved)
}

func (e *Engine) ResolveIssueRepository(fact intake.DispatchIssue) (Resolution, error) {
	if fact.RepositoryRefusal != "" {
		return Resolution{Refusal: fact.RepositoryRefusal, RefusalKind: fact.RepositoryRefusalKind, LeftOut: true}, nil
	}
	return e.ResolveRepository(fact.ResolvedRepo)
}

func (e *Engine) correctionResolution(fact intake.DispatchIssue) (Resolution, error) {
	if fact.RepositoryRefusal != "" || fact.ResolvedRepo == "" {
		return e.ResolveIssueRepository(fact)
	}
	read := fact.RepositoryRead
	if read == nil {
		return Resolution{Refusal: "GitHub was not read for " + fact.ResolvedRepo + " at this preparation", Unread: true}, nil
	}
	name := read.Name.String()
	return Resolution{Repo: name, DefaultBranch: read.DefaultBranch, GitHubRepo: name}, nil
}

func SettleRetainedRepository(fact intake.DispatchIssue, recorded *record.Issue) (intake.DispatchIssue, error) {
	if !fact.ResolvedRepoMissing {
		return fact, nil
	}
	if recorded == nil {
		return fact, fmt.Errorf("the event %d of %s predates Dispatch's resolved_repo and %s is not recorded: it is applied once its repository is read from Dispatch",
			fact.Seq, fact.Key, fact.Key)
	}
	fact.ResolvedRepo, fact.ResolvedRepoMissing = recorded.Repo, false
	return fact, nil
}

const setRepositoryHint = "the issue header's Repository picker, or dispatch issue-update --repo owner/name"

func (e *Engine) RefuseRecording(ctx context.Context, tx pgx.Tx, key, resolved string, refused Resolution) (bool, error) {
	if refused.Unread {
		if note := e.cfg.NoteUnread; note != nil {
			note(key, resolved)
		}
		return false, nil
	}
	note := "Legion did not admit this issue: " + refused.Refusal + ". Set its repository (" + setRepositoryHint + "), or the default repository of project " +
		e.cfg.Project + ", in Dispatch, and move it to todo again."
	if refused.LeftOut {
		note = "Legion did not admit this issue: " + refused.Refusal + ". GitHub answers for " + resolved +
			" neither as installed nor as present: install the App on it, or correct the repository (" + setRepositoryHint + "), and move the issue to todo again."
	}
	return e.noteOnce(ctx, tx, key, resolved, note)
}

func (e *Engine) ApplyRepositoryChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	if issue.Unfilled() {
		return nil
	}
	resolved := fact.ResolvedRepo
	if fact.PreparedAgainst != "" && !e.sameRepository(fact.PreparedAgainst, issue.Repo) {
		key := issue.Key
		e.followOnCommit(ctx, key)
		e.logOnCommit(ctx, "workflow: a repository correction prepared before the record moved writes nothing; the issue is followed again",
			"issue", key, "prepared", fact.PreparedAgainst, "record", issue.Repo, "resolved", resolved)
		return nil
	}
	if e.sameRepository(resolved, issue.Repo) {
		if issue.RepoChange == nil {
			return nil
		}
		return e.store.NoteIssueRepositoryChange(ctx, tx, issue.Key, nil)
	}
	resolution, err := e.correctionResolution(fact)
	if err != nil {
		return err
	}
	if resolution.Unread {
		if fact.PreparedAgainst == "" {
			e.followOnCommit(ctx, issue.Key)
			e.logOnCommit(ctx, "workflow: a repository change prepared while the issue had no record, or a record with no repository, carries no read of GitHub; the issue is followed",
				"issue", issue.Key, "record", issue.Repo, "resolved", resolved)
		}
		return nil
	}
	if resolution.Refusal != "" {
		if err := e.noteRepositoryChangeWaits(ctx, tx, issue, resolved, resolution); err != nil {
			return err
		}
		var change *record.RepositoryChange
		if resolved != "" {
			change = &record.RepositoryChange{Pending: resolved, Reason: resolution.Refusal}
		}
		if held := issue.RepoChange; (held == nil && change == nil) || (held != nil && change != nil && *held == *change) {
			return nil
		}
		return e.store.NoteIssueRepositoryChange(ctx, tx, issue.Key, change)
	}
	at := e.now()
	corrected, err := e.store.CorrectIssueRepository(ctx, tx, issue.Key, resolution.Repo, resolution.DefaultBranch, resolution.GitHubRepo, at)
	if err != nil || !corrected {
		return err
	}
	e.HearRepository(ctx, resolution.GitHubRepo)
	e.logOnCommit(ctx, "workflow: an issue's repository follows the one Dispatch resolves it to", "issue", issue.Key,
		"from", issue.Repo, "to", resolution.Repo, "at", at)
	return e.reopenEndsWhileLeft(ctx, tx, issue.Key, resolution.GitHubRepo)
}

func (e *Engine) reopenEndsWhileLeft(ctx context.Context, tx pgx.Tx, issue, repo string) error {
	names := []string{repo}
	if partner, ok := e.cfg.RepositoryRenames.Partner(repo); ok {
		names = append(names, partner.String())
	}
	for _, name := range names {
		reopened, open, err := e.store.ReopenPullRequestsEndedWhileLeft(ctx, tx, issue, name)
		if err != nil {
			return err
		}
		if len(open) == 0 {
			continue
		}
		for _, number := range open {
			e.ReadMergeStateOnCommit(ctx, name, number)
		}
		e.logOnCommit(ctx, "workflow: an issue came back to a repository it worked on before; each pull request there whose end was written alone stands open again, and each open one is read",
			"issue", issue, "repo", name, "reopened", reopened, "read", open)
	}
	return nil
}

type followsAgainKey struct{}

// WithFollowsAgain has the repository changes of ctx's transaction note each issue they follow
// again once it commits, so that FollowsAgain answers inside that transaction.
func WithFollowsAgain(ctx context.Context) context.Context {
	return context.WithValue(ctx, followsAgainKey{}, map[string]bool{})
}

// FollowsAgain reports whether a repository change of ctx's transaction follows key again once the
// transaction commits, having written nothing of the resolution it was given.
func FollowsAgain(ctx context.Context, key string) bool {
	keys, _ := ctx.Value(followsAgainKey{}).(map[string]bool)
	return keys[key]
}

func (e *Engine) followOnCommit(ctx context.Context, key string) {
	if follow := e.cfg.FollowIssue; follow != nil {
		if keys, ok := ctx.Value(followsAgainKey{}).(map[string]bool); ok {
			keys[key] = true
		}
		pg.OnCommit(ctx, func() { follow(key) })
	}
}

func (e *Engine) noteRepositoryChangeWaits(ctx context.Context, tx pgx.Tx, issue record.Issue, resolved string, refused Resolution) error {
	action := "Set its repository (" + setRepositoryHint + ")."
	moves := " Legion moves the issue at its next event or at Legion's next boot, once Dispatch resolves it to a repository both Legion Apps are installed on."
	if refused.RefusalKind != intake.RefusedName {
		action = "Install it on " + resolved + ", or set another repository (" + setRepositoryHint + ")."
		moves = " Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on " + resolved + "."
	}
	note := "Legion did not move this issue off " + issue.Repo + ": " + refused.Refusal + ". " + action + moves
	_, err := e.noteOnce(ctx, tx, issue.Key, resolved, note)
	return err
}

func (e *Engine) noteOnce(ctx context.Context, tx pgx.Tx, key, resolved, note string) (bool, error) {
	last, err := e.store.RepoNote(ctx, tx, key)
	if err != nil {
		return false, err
	}
	if last != nil && e.sameRepository(last.ResolvedRepo, resolved) && last.Note == note {
		return false, nil
	}
	if err := e.enqueue(ctx, tx, key, record.MessagePost{Body: note}); err != nil {
		return false, err
	}
	return true, e.store.PutRepoNote(ctx, tx, record.RepoNote{Issue: key, ResolvedRepo: resolved, Note: note, PostedAt: e.now()})
}

func (e *Engine) refuseChild(ctx context.Context, tx pgx.Tx, root record.Issue, key, parent, resolved string, refused Resolution) error {
	noted, err := e.RefuseRecording(ctx, tx, key, resolved, refused)
	if err != nil || !noted {
		return err
	}
	on := root.Key
	if parent != "" {
		recorded, err := e.store.Issue(ctx, tx, parent)
		if err != nil {
			return err
		}
		if recorded != nil && recorded.Tree == root.Key {
			on = recorded.Key
		}
	}
	e.logOnCommit(ctx, "workflow: child not recorded; GitHub does not answer for its repository as one Legion's Apps reach", "issue", key, "tree", root.Key, "resolved", resolved, "reason", refused.Refusal)
	return e.notice(ctx, tx, on, record.Notice{Kind: "child-not-recorded", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s was not recorded under your tree: %s; the daemon said so on the issue. Set a repository both Legion Apps are installed on, spelled as GitHub spells it (dispatch issue-update --repo owner/name), then release it again.", key, refused.Refusal)})
}
