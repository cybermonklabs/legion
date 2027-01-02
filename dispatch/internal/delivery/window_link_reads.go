package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// hiddenCreditReadsOwed owes the merge window a read of each open pull request of $1 whose credit
// may have been judged under another visibility than the one the repository's read records in
// the same transaction, so no check reads that visibility beside such a credit. While the read is
// owed the check takes the pull request's issue as not read (WindowPullRequest.LinkReadOwed), as it
// does for a link a read has not answered; the window's next read of linked heads judges the pull
// request again (readLinkedHeads), and a judgement does not keep an issue the public check would
// hide (storedIssueUnidentified).
//
// Where the read turns the check public or private ($2), it owes every open pull request of the
// repository a read, credited or not, whatever any project records. Every pull request then reads
// as not read alike, so the check does not show the words it shows for an issue of a private
// project, which differ from those of a key that names no issue, beside the rank it shows for that
// key, and whether a turn owes the reads tells nothing of any project (INFRA-6481).
//
// On every read it also owes a read of each open pull request whose stored issue the public check
// would hide and whose own repository does not hold it for the pull request (hiddenCredit): only
// the project hold gives such a credit, and that hold refuses it where the check is public, so with
// no turn the credit was judged before the issue's project became private, while the check showed
// the issue to anyone. The check takes such an issue as not read from the moment the project turns
// private (windowPullRequestsQuery), before this owes its read.
//
// Each read it owes gets a new generation, also one already owed, so a read judged before this
// statement, under the former visibility or with the project still public, does not answer it
// (answerLinkRead).
//
// It owes no read of a row that the parent pull requests move checks
// (pull_request_heads_moves_to): a pull request of another repository, the fork's parent, stored
// under the fork's key. The window's read of it asks GitHub for the fork's own pull request of that
// number, which is another pull request or none, so such a read never answers the debt.
// $3 and $4 wake the window's refresh and the check's evaluator. Both wakes carry nothing: the
// refresh selects the reads owed from pull_request_link_reads, not from the wake.
var hiddenCreditReadsOwed = `
	with recursive open_heads as materialized (
		select lower(h.repo) as repo, h.number, h.issue_key, ` + windowHeldID + ` as held_id
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.state = 'open'
			and pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via) is null
	), subjects as (
		select distinct issue_key as key from open_heads where issue_key is not null
	), ` + refs.IssueRepoTerms + `, owed as (
		select o.repo, o.number from open_heads o where $2::boolean
		union
		select o.repo, o.number
		from open_heads o join issues i on i.key = o.issue_key ` + refs.IssueRepoJoin + `
		where ` + hiddenCredit("o.repo", "o.held_id") + `
	), written as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select repo, number, nextval('pull_request_link_read_generations'), clock_timestamp()
		from owed order by repo, number
		on conflict (repo, number) do update set generation = excluded.generation, due_at = excluded.due_at
		returning repo
	)
	select pg_notify($3, ''), pg_notify($4, '') from (select distinct repo from written) notified`

// windowHeldID is the repository id an open head row h holds its pull request by, 0 where it
// stores none (pullIdentity.heldID).
const windowHeldID = `coalesce(h.held_repository_id, h.pull_repository_id, 0)`

// hiddenCredit answers whether i, the issue a pull request of repo is credited to, is one a public
// merge window check of repo would hide (attributionPublicCheckHides) and that heldID, the
// repository id its head row holds it by, does not hold by the issue's own repository
// (attributionHeld): a credit only the project hold gave, which that hold refuses where the check
// is public. It reads the terms of refs.IssueRepoTerms for i.
func hiddenCredit(repo, heldID string) string {
	return `(` + attributionPublicCheckHides(repo) + ` and not ` + attributionHeld("", heldID) + `)`
}

type windowLinkRead struct {
	repo       string
	number     int
	generation int64
	headRepo   string
	parentsRow bool
}

const parkableLinkReads = `
	select l.number from pull_request_link_reads l
	where l.repo = lower($1) and l.due_at < 'infinity'
		and not exists (select from pull_request_heads h
			where lower(h.repo) = l.repo and h.number = l.number and ` + linkReadHeadState + `)`

const parkLockedLinkReads = `
	with locked as materialized (` + parkableLinkReads + `
		and l.number = any($2::bigint[])
		order by l.number for no key update of l)
	update pull_request_link_reads l set due_at = 'infinity'
	from locked where l.repo = lower($1) and l.number = locked.number`

func (r *WindowReconcile) parkLinkReads(ctx context.Context, repo windowRepo) error {
	for {
		if more, err := r.parkSomeLinkReads(ctx, repo); err != nil || !more {
			return err
		}
	}
}

func (r *WindowReconcile) parkSomeLinkReads(ctx context.Context, repo windowRepo) (more bool, err error) {
	var numbers []int64
	err = r.pool.InBackground(ctx, store.BackgroundStep{
		Name: "link-read-parking", Subject: repo.full,
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			var limit *int
			if most > 0 {
				limit = &most
			}
			rows, err := tx.Query(ctx, parkableLinkReads+` order by l.number limit $2`, repo.full, limit)
			if err != nil {
				return err
			}
			if numbers, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
				return err
			}
			more = most > 0 && len(numbers) == most
			return store.LockPullRequestHeads(ctx, tx, repo.full, numbers)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if len(numbers) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, parkLockedLinkReads, repo.full, numbers)
			return err
		},
	})
	return more, err
}

func (r *WindowReconcile) readLinkedHeads(ctx context.Context, repo windowRepo, cost *windowPassCost, all bool) error {
	if all {
		if err := r.parkLinkReads(ctx, repo); err != nil {
			return err
		}
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
		select l.repo, l.number, l.generation, case when h.state = 'open' then h.repo else '' end,
			h.state = 'open' and h.moves_to is not null
				and not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = l.number)
		from pull_request_link_reads l
		join lateral (
			select h.repo, h.state, pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via) as moves_to
			from pull_request_heads h
			where lower(h.repo) = l.repo and h.number = l.number and `+linkReadHeadState+`
			order by (h.state = 'open') desc limit 1
		) h on true
		where l.repo = lower($1) and l.due_at < 'infinity'
			and l.due_at <= case when $3 then 'infinity'::timestamptz else $2 end
		order by l.due_at, l.generation limit $4`, repo.full, started, all, windowHeadReads)
	if err != nil {
		return err
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowLinkRead, error) {
		var read windowLinkRead
		err := row.Scan(&read.repo, &read.number, &read.generation, &read.headRepo, &read.parentsRow)
		return read, err
	})
	if err != nil {
		return err
	}
	for _, read := range owed {
		if read.headRepo == "" {
			if err := r.answerLinkRead(ctx, read, true); err != nil {
				return err
			}
			continue
		}
		attributed, missing, err := r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, read.headRepo, read.number, r.clock.Now())
		if _, limited := githubapp.AsRateLimit(err); limited {
			return err
		}
		if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		switch {
		case err != nil:
			r.logger.Warn("dispatch: merge window reconcile: read a pull request an issue link changed",
				"repo", read.headRepo, "number", read.number, "error", err)
		case missing && read.parentsRow:
			r.logger.Info("dispatch: merge window reconcile: GitHub answered not found for a pull request whose row holds the parent's pull request, where the window holds no facts of that number; the read stays owed",
				"repo", read.headRepo, "number", read.number)
		case !attributed:
			r.logger.Warn("dispatch: merge window reconcile: GitHub answered a pull request an issue link changed with nothing to attribute",
				"repo", read.headRepo, "number", read.number)
		default:
			cost.linkedHeadsRead++
		}
		if err := r.answerLinkRead(ctx, read, attributed && err == nil); err != nil {
			return err
		}
	}
	if len(owed) < windowHeadReads {
		return nil
	}
	_, err = r.pool.Exec(ctx, `
		select pg_notify($3, '')
		where exists (
			select from pull_request_link_reads l where l.repo = lower($1) and l.due_at <= $2
				and exists (select from pull_request_heads h where lower(h.repo) = l.repo
					and h.number = l.number and `+linkReadHeadState+`))`,
		repo.full, started, MergeWindowRefreshChannel)
	return err
}

func (r *WindowReconcile) answerLinkRead(ctx context.Context, read windowLinkRead, answered bool) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	var err error
	if answered {
		_, err = duty.ExecFenced(writeCtx, r.pool, `
			with ended as (
				delete from pull_request_link_reads where repo = $1 and number = $2 and generation = $3 returning repo
			)
			select pg_notify($4, '') from ended`,
			read.repo, read.number, read.generation, mergewindow.MergeWindowChannel)
	} else {
		_, err = duty.ExecFenced(writeCtx, r.pool, `
			update pull_request_link_reads set due_at = clock_timestamp() + $4::interval
			where repo = $1 and number = $2 and generation = $3 and due_at < 'infinity'`,
			read.repo, read.number, read.generation, windowLinkRetryAfter)
	}
	return err
}
