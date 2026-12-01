package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stall notice tells an issue's phase owner of a stall other than a conflict that keeps its
// pull request from merging (dispatch://INFRA-6565 R4): a check that failed, a required check
// that never started, a merge state GitHub would not answer. Each producer reads its own
// evidence and calls tellStall while the stall stands and resolveStall once a reliable newer
// read clears it. The delivery is the conflict notice's (tellConfirmedConflict): the entry on
// the record (record.PullRequest.StallNotices) names the owner it is assigned to, its row waits
// for that owner's session and wakes a released role (internal/daemon's stallRoleMessage), the
// row is fenced against the entry at each attempt (StallNoticeAt), a delivery credits the launch
// it reached (StallNoticeEnded), and a later launch of that owner is told once more while the
// stall stands (tellStallAgain). An entry nobody received follows the phase (stallsOnEntry). It
// is no ordinary role message, whose row ends when nobody holds the role: a stall the daemon owes
// is owed until someone hears it or it no longer stands.

// stallOwed says whether issue's pull request can owe a stall notice at all: it is open and the
// issue works in the workflow. A tree that lingers is read by each caller where it acts.
func stallOwed(issue record.Issue, pr *record.PullRequest) bool {
	return pr != nil && pr.State == record.PullRequestOpen && record.InWorkflow(issue)
}

// stallIndex is the index of the entry of cause and detail the record holds at its head for
// generation, -1 for none. An entry of another head or generation is no entry of this one.
func stallIndex(pr *record.PullRequest, generation uint64, cause record.StallCause, detail string) int {
	return slices.IndexFunc(pr.StallNotices, func(n record.StallNoticeState) bool {
		return n.Head == pr.HeadSHA && n.Generation == generation && n.Cause == cause && n.Detail == detail
	})
}

// stallDelivery is the row's identity of notice (record.StallDelivery).
func stallDelivery(pr *record.PullRequest, notice record.StallNoticeState) record.StallDelivery {
	return record.StallDelivery{Generation: notice.Generation, Phase: notice.Phase, Repo: pr.Repo, Number: pr.Number,
		Head: notice.Head, Cause: notice.Cause, Detail: notice.Detail, Since: notice.Since}
}

// sameStall says whether notice is the stall and episode stall names, whoever it is assigned to.
func sameStall(notice record.StallNoticeState, stall record.StallDelivery) bool {
	return notice.Head == stall.Head && notice.Generation == stall.Generation && notice.Cause == stall.Cause &&
		notice.Detail == stall.Detail && notice.Since.Equal(stall.Since)
}

// putStall writes notice in place of its entry, or adds it, and keeps only the entries of the
// recorded head and notice's generation: an entry of an earlier generation is owed to nobody.
func putStall(ctx context.Context, records record.Store, tx pgx.Tx, pr *record.PullRequest, notice record.StallNoticeState) error {
	kept := make([]record.StallNoticeState, 0, len(pr.StallNotices)+1)
	placed := false
	for _, n := range pr.StallNotices {
		if n.Head != pr.HeadSHA || n.Generation != notice.Generation {
			continue
		}
		if n.Cause == notice.Cause && n.Detail == notice.Detail {
			n, placed = notice, true
		}
		kept = append(kept, n)
	}
	if !placed {
		kept = append(kept, notice)
	}
	pr.StallNotices = kept
	return records.PutStallNotices(ctx, tx, pr.Issue, pr.HeadSHA, kept)
}

// tellStall tells issue's phase owner of detail of cause at the recorded head, in body, as
// tellConfirmedConflict tells a conflict: it assigns the entry and queues its first row in one
// transaction. A stall already owed keeps its episode and its text, whatever body says now; one a
// launch received stays with that owner; one nobody received whose phase moved is assigned to the
// new phase's owner. It reads the pull request's row itself, so a caller's copy of the record
// decides nothing.
func (e *Engine) tellStall(ctx context.Context, tx pgx.Tx, issue record.Issue, cause record.StallCause, detail, body string) error {
	return e.tellStallOf(ctx, tx, issue, record.StallNoticeState{Cause: cause, Detail: detail, Body: body})
}

// tellStallOf is tellStall of the cause, detail, body and App stall names: a stall first told is
// that entry at the recorded head and issue generation, with this episode's Since.
func (e *Engine) tellStallOf(ctx context.Context, tx pgx.Tx, issue record.Issue, stall record.StallNoticeState) error {
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil || !stallOwed(issue, pr) {
		return err
	}
	notice := record.StallNoticeState{Cause: stall.Cause, Detail: stall.Detail, App: stall.App, Head: pr.HeadSHA, Generation: issue.Generation,
		Since: e.now().UTC(), Body: stall.Body}
	if i := stallIndex(pr, issue.Generation, stall.Cause, stall.Detail); i >= 0 {
		notice = pr.StallNotices[i]
	}
	return e.assignStall(ctx, tx, issue, pr, notice)
}

// assignStall assigns notice to the owner of the phase issue stands at and queues its row, unless
// a launch received it. A notice already that owner's is queued again only where no row of it is
// queued, as after a row a wait or a claim's end finished undelivered. A parent waiting in
// awaiting_children has no role working it (dispatch://INFRA-3320 R11): its stall is kept with no
// owner, and the return out of the wait assigns it (ReturnFromChildren's stallsOnEntry).
func (e *Engine) assignStall(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, notice record.StallNoticeState) error {
	if notice.Delivered {
		return nil
	}
	if issue.Phase == phase.AwaitingChildren {
		if notice.Owner == "" && stallIndex(pr, notice.Generation, notice.Cause, notice.Detail) >= 0 {
			return nil
		}
		notice.Phase, notice.Owner = "", ""
		return putStall(ctx, e.store, tx, pr, notice)
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	to, ok, err := e.phaseOwner(ctx, tx, issue, "workflow: could not address a stall notice", pr.Number)
	if err != nil || !ok {
		return err
	}
	at := record.StandsAt(issue)
	if notice.Owner != to.token || notice.Phase != at {
		notice.Phase, notice.Owner = at, to.token
		if err := putStall(ctx, e.store, tx, pr, notice); err != nil {
			return err
		}
	}
	stall := stallDelivery(pr, notice)
	if queued, err := e.store.QueuedStallNotice(ctx, tx, to.issue, to.token, stall); err != nil || queued {
		return err
	}
	e.logOnCommit(ctx, "workflow: stall notice assigned", "issue", issue.Key, "phase", at, "owner", string(to.token),
		"pullRequest", pr.Number, "head", pr.HeadSHA, "cause", string(notice.Cause), "detail", notice.Detail)
	return e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: notice.Body, Stall: &stall})
}

// resolveStall ends detail of cause at the recorded head: a reliable newer read cleared it. Its
// queued row then ends undelivered (StallNoticeAt), and the stall coming back is a new episode.
func (e *Engine) resolveStall(ctx context.Context, tx pgx.Tx, issue record.Issue, cause record.StallCause, detail string) error {
	return e.resolveStalls(ctx, tx, issue, cause, func(d string) bool { return d == detail })
}

// resolveStalls ends every detail of cause at the recorded head that resolved answers true for.
func (e *Engine) resolveStalls(ctx context.Context, tx pgx.Tx, issue record.Issue, cause record.StallCause, resolved func(detail string) bool) error {
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil || pr == nil {
		return err
	}
	kept := slices.DeleteFunc(slices.Clone(pr.StallNotices), func(n record.StallNoticeState) bool {
		return n.Head == pr.HeadSHA && n.Cause == cause && resolved(n.Detail)
	})
	if len(kept) == len(pr.StallNotices) {
		return nil
	}
	e.logOnCommit(ctx, "workflow: stall resolved", "issue", issue.Key, "pullRequest", pr.Number, "head", pr.HeadSHA, "cause", string(cause))
	return e.store.PutStallNotices(ctx, tx, issue.Key, pr.HeadSHA, kept)
}

// stallsOnEntry assigns each stall nobody received to the owner of the phase issue just entered,
// as a conflict notice nobody received follows its phase (mergeForwardOnEntry's
// tellConfirmedConflict). A stall a launch received stays with that owner. A dequeue is the
// merger's alone (record.StallDequeued): once the issue no longer stands at merging it ends, told
// to no other owner.
func (e *Engine) stallsOnEntry(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil || !stallOwed(issue, pr) {
		return err
	}
	if record.StandsAt(issue) != phase.Merging {
		if err := e.resolveStalls(ctx, tx, issue, record.StallDequeued, func(string) bool { return true }); err != nil {
			return err
		}
		if pr, err = e.store.PullRequestRow(ctx, tx, issue.Key); err != nil || pr == nil {
			return err
		}
	}
	for _, notice := range slices.Clone(pr.StallNotices) {
		if notice.Head != pr.HeadSHA || notice.Generation != issue.Generation {
			continue
		}
		if err := e.assignStall(ctx, tx, issue, pr, notice); err != nil {
			return err
		}
	}
	return nil
}

// StallNoticeAt fences a queued stall notice against the issue and pull request at each attempt:
// the issue still works in the workflow at the row's generation and stands at the row's phase,
// the pull request is open at the row's head, and the record still holds the row's stall and
// episode assigned to token. It answers nil for a row the workflow no longer owes, and the entry
// it is of otherwise.
func StallNoticeAt(ctx context.Context, records record.Store, tx pgx.Tx, key string, stall record.StallDelivery, token claim.Token) (*record.Issue, *record.PullRequest, *record.StallNoticeState, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) || issue.Generation != stall.Generation || record.StandsAt(*issue) != stall.Phase {
		return nil, nil, nil, err
	}
	pr, err := records.PullRequestRow(ctx, tx, key)
	if err != nil || !stallOwed(*issue, pr) || pr.Repo != stall.Repo || pr.Number != stall.Number || pr.HeadSHA != stall.Head {
		return nil, nil, nil, err
	}
	i := slices.IndexFunc(pr.StallNotices, func(n record.StallNoticeState) bool {
		return sameStall(n, stall) && n.Phase == stall.Phase && n.Owner == token
	})
	if i < 0 {
		return nil, nil, nil, nil
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return nil, nil, nil, err
	}
	return issue, pr, &pr.StallNotices[i], nil
}

// tellStallAgain queues notice for launch of its owner token where neither a queued row nor a
// delivery to that launch or a later one covers it, as tellConflictAgain does a conflict's.
func tellStallAgain(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, pr *record.PullRequest,
	notice record.StallNoticeState, token claim.Token, launch uint64, now time.Time,
) error {
	if notice.Owner != token || notice.Phase != record.StandsAt(issue) || notice.Head != pr.HeadSHA ||
		notice.Generation != issue.Generation || launch <= notice.SentLaunch {
		return nil
	}
	stall := stallDelivery(pr, notice)
	if queued, err := records.QueuedStallNotice(ctx, tx, issue.Key, token, stall); err != nil || queued {
		return err
	}
	stall.SentLaunch = launch
	row, err := queuedRow(ctx, tx, records, issue.Key, record.RoleMessage{Role: string(token), Body: notice.Body, Stall: &stall}, now)
	if err != nil {
		return err
	}
	return records.Enqueue(ctx, tx, row)
}

// tellStallsAgain is tellStallAgain for every stall of issue's pull request.
func tellStallsAgain(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, pr *record.PullRequest,
	token claim.Token, launch uint64, now time.Time,
) error {
	for _, notice := range pr.StallNotices {
		if err := tellStallAgain(ctx, records, tx, issue, pr, notice, token, launch, now); err != nil {
			return err
		}
	}
	return nil
}

// StallNoticeEnded records the launch a delivered stall notice reached and catches a ready that
// arrived while the row was still queued, as ConflictNoticeEnded does a conflict's. The caller
// finishes the leased row under the same fact lock.
func StallNoticeEnded(ctx context.Context, records record.Store, tx pgx.Tx, key string, stall record.StallDelivery,
	token claim.Token, delivered bool, told, current uint64, now time.Time,
) error {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != stall.Generation {
		return err
	}
	pr, err := records.PullRequestRow(ctx, tx, key)
	if err != nil || pr == nil || pr.Repo != stall.Repo || pr.Number != stall.Number || pr.HeadSHA != stall.Head {
		return err
	}
	i := slices.IndexFunc(pr.StallNotices, func(n record.StallNoticeState) bool { return sameStall(n, stall) })
	if i < 0 {
		return nil
	}
	notice := pr.StallNotices[i]
	if reached := launchReached(delivered, told, stall.SentLaunch); reached != 0 {
		if notice.Cause == record.StallDequeued {
			// A dequeue is told once: the launch that heard it acts on it, and a later launch is not
			// told of a removal the merger has answered.
			kept := slices.Delete(slices.Clone(pr.StallNotices), i, i+1)
			pr.StallNotices = kept
			return records.PutStallNotices(ctx, tx, pr.Issue, pr.HeadSHA, kept)
		}
		own := notice.Phase == stall.Phase && notice.Owner == token
		if (own && reached > notice.SentLaunch) || (!own && !notice.Delivered) {
			// The old owner may receive the stall while a phase move assigns a new row. Only the
			// owner that first received it stays assigned, as a conflict notice's does.
			notice.Phase, notice.Owner, notice.Delivered, notice.SentLaunch = stall.Phase, token, true, reached
			if err := putStall(ctx, records, tx, pr, notice); err != nil {
				return err
			}
		}
	}
	if current == 0 || !stallOwed(*issue, pr) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return err
	}
	return tellStallAgain(ctx, records, tx, *issue, pr, notice, token, current, now)
}
