package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// NativeLinks identifies keys whose links are written from their own Dispatch rows.
type NativeLinks struct {
	Owns func(string) bool
	Owed func()
}

// UseNativeLinks installs the native link policy before the engine handles facts.
func (e *Engine) UseNativeLinks(links NativeLinks) {
	e.nativeLinks = links
}

func (e *Engine) usesNativeLinks(key string) bool {
	return e.nativeLinks.Owns != nil && e.nativeLinks.Owns(key)
}

func (e *Engine) noteFactLinkDebt(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	if !fact.LinksKnown || fact.Seq <= 0 || store.InAdmission(ctx) {
		return nil
	}
	raised, err := e.store.NoteLinksOwed(ctx, tx, fact.Key, fact.Seq)
	if err == nil && raised && e.nativeLinks.Owed != nil {
		pg.OnCommit(ctx, e.nativeLinks.Owed)
	}
	return err
}

// LinkDebt records debt after other fact handlers may have created the issue row.
type LinkDebt struct{ Engine *Engine }

func (h LinkDebt) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if issue, ok := fact.(intake.DispatchIssue); ok && h.Engine.usesNativeLinks(issue.Key) {
		return intake.Result{}, h.Engine.noteFactLinkDebt(ctx, tx, issue)
	}
	return intake.Result{}, nil
}

// LinkRead reports why a native issue's current row did not replace its links.
type LinkRead struct {
	Stale       bool
	Held, Freed []record.PullRequestLink
}

// TakeReadLinks writes the links from a native issue's ticketed Dispatch detail.
// A held link leaves the revision owed and lets obsolete links go. A stale ticket
// rolls back the entire write.
func (e *Engine) TakeReadLinks(ctx context.Context, tx pgx.Tx, read intake.DispatchIssue, ticket int64) (LinkRead, error) {
	if !e.usesNativeLinks(read.Key) {
		return LinkRead{}, fmt.Errorf("the native link reader does not own %s", read.Key)
	}
	if !read.Observed || !read.LinksKnown || read.Seq <= 0 || ticket <= 0 {
		return LinkRead{}, fmt.Errorf("the native link reader requires %s's current detail, revision and read ticket", read.Key)
	}
	numbers := make([]int, len(read.Links))
	for at, link := range read.Links {
		numbers[at] = link.Number
	}
	if err := e.store.LockPullRequestLinkWrites(ctx, tx, read.Key, numbers); err != nil {
		return LinkRead{}, err
	}
	issue, err := e.store.Issue(ctx, tx, read.Key)
	if err != nil || issue == nil {
		return LinkRead{Stale: true}, err
	}
	if _, err := e.store.NoteLinksOwed(ctx, tx, read.Key, read.Seq); err != nil {
		return LinkRead{}, err
	}
	save, err := tx.Begin(ctx)
	if err != nil {
		return LinkRead{}, err
	}
	defer save.Rollback(ctx)
	claimed, err := e.store.ClaimOwnRowLinks(ctx, save, read.Key, read.Seq)
	if err != nil {
		return LinkRead{}, err
	}
	if !claimed {
		return LinkRead{Stale: true}, save.Rollback(ctx)
	}
	partner := func(repo string) (string, bool) {
		alias, ok := e.cfg.RepositoryRenames.Partner(repo)
		return alias.String(), ok
	}
	write, err := e.store.ReplaceOwnPullRequestLinks(ctx, save, read.Key, e.issueLinks(*issue, read.Links), partner, ticket)
	if err != nil {
		return LinkRead{}, err
	}
	if len(write.Freed) != 0 {
		return LinkRead{Held: write.Held, Freed: write.Freed}, save.Rollback(ctx)
	}
	if len(write.Held) != 0 {
		if err := e.store.LeaveOwnRowLinksOwed(ctx, save, read.Key, issue.LinksSeq, read.Seq); err != nil {
			return LinkRead{}, err
		}
	}
	for _, link := range write.Removed {
		if err := e.linkRemoved(ctx, save, *issue, link); err != nil {
			return LinkRead{}, err
		}
	}
	for _, link := range write.Added {
		if err := e.linkAdded(ctx, save, *issue, link); err != nil {
			return LinkRead{}, err
		}
	}
	record.NoteOwnLinkWrite(ctx, write)
	return LinkRead{Held: write.Held}, save.Commit(ctx)
}
