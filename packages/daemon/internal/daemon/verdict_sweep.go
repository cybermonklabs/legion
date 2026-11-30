package daemon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/verdict"
)

// verdictSweepInterval is how often the writers' sweep runs after the one at boot
// (tickVerdictSweep). It repairs what a lost event or a lost write left, so it has only to come
// well inside the merge queue's 180-minute timeout, and each run costs a read of every open pull
// request of each verdict repository.
const verdictSweepInterval = 10 * time.Minute

// verdictSwept is the line the sweep logs of each pass over a verdict repository: the pull
// requests it read, its GraphQL queries and the points GitHub charged them, the heads it queued a
// write on and the merge queue's groups.
const verdictSwept = "verdict: the writers' sweep read a verdict repository"

// verdictSweptPageRefused is what the sweep logs of a page GitHub answered with errors beside its
// data, with how many of its heads, those the errors name (markRefused), are read over REST
// (sweptPullRequest.view).
const verdictSweptPageRefused = "verdict: GitHub answered a page of the open pull requests with errors, so the sweep reads the heads they name over REST"

// verdictSweptNull is what the sweep logs of a page that holds pull requests GitHub answered as
// null, with how many: GitHub nulls a node where a field of it that may not be null fails, and such
// a node names no pull request, so the pass passes it over and its head waits for the next pass.
const verdictSweptNull = "verdict: GitHub answered a pull request of the open list as null, so the sweep passes it over"

// The page sizes of openPullRequestsQuery, written into its text once each: the pull requests of
// a page, the reviews GitHub dismissed of a pull request, the check suites of the implement App on
// a head, and the legion-verdict runs of a suite. GitHub makes one check suite of an App for each
// commit it makes check runs on, and a run that is rerun counts as another, so a head that fills
// either page is read over REST (sweptPullRequest.view); of a pull request with more dismissed
// reviews than a page holds, the newest are listed. A page is 50 pull requests, not 100: GitHub
// fails a read of a page of 100 with the head checks on its own side often enough (a timeout, or
// an error page) to fail passes, since a failed page fails the repository's pass, and pages of 50
// answer. GitHub charges by the nodes a query could answer, so 50 a page costs about what 100
// does: 3 points a page with reviews or without, against 5 and 6.
const (
	sweptPullsPerPage     = 50
	sweptDismissedPerPull = 100
	sweptSuitesPerHead    = 2
	sweptRunsPerSuite     = 20
)

// openPullRequestsQuery reads one page of a repository's open pull requests, sweptPullsPerPage at
// most: each one's number, head branch, head commit and GitHub's clock of its last change, the id
// of each of its reviews GitHub dismissed (recordSwept records the dismissal a webhook lost), and,
// where $reviews asks for them, each author's last opinionated review - an approval or a request
// for changes - with its id, author, state, body and submission time. That is the review
// verdict.Decide reads as an author's word: a comment left after it decides nothing and hides
// nothing, where latestReviews would list the comment in its place; GitHub lists no review of an
// author whose last such review it dismissed. A review's id is fullDatabaseId, a string, which
// GitHub's schema gives in place of the deprecated databaseId. GraphQL names a bot by its login
// without the [bot] REST ends it with, and by its type.
//
// It also reads what each writer lists at each open head: the head commit (the last of
// the pull request's commits, as Dispatch's reconcile pass reads it) with the check runs named
// $check, legion-verdict, of every attempt (checkType ALL, as the REST listing's filter=all), in
// the check suites of the App $app; and the newest status of that name, as the commit's combined
// status holds one for each name, with its node id, its state and the id of its creator where that
// is a bot. So a head needs a REST call only where that shows a write is owed (sweptHeadOwed).
// GitHub charges the query by its documented rule: one request for the pull requests, one for each
// pull request's commits, dismissed reviews and reviews, one for each commit's suites, and one for
// each suite's runs, 301 at most, so 3 points. rateLimit's cost reads what GitHub charged each page.
var openPullRequestsQuery = fmt.Sprintf(`query($owner:String!,$name:String!,$after:String,$reviews:Boolean!,$app:Int!,$check:String!){
rateLimit{cost}
repository(owner:$owner,name:$name){pullRequests(states:OPEN,first:%d,after:$after){
pageInfo{hasNextPage endCursor}
nodes{number headRefName headRefOid isCrossRepository updatedAt dismissedReviews:reviews(states:DISMISSED,last:%d){nodes{fullDatabaseId}}
latestOpinionatedReviews(first:100)@include(if:$reviews){
nodes{fullDatabaseId author{__typename login}state body submittedAt}}
commits(last:1){nodes{commit{oid
checkSuites(first:%d,filterBy:{appId:$app}){pageInfo{hasNextPage}nodes{
checkRuns(first:%d,filterBy:{checkName:$check,checkType:ALL}){pageInfo{hasNextPage}nodes{databaseId conclusion title summary}}}}
status{context(name:$check){id state creator{...on Bot{databaseId}}}}}}}}}}}`, sweptPullsPerPage, sweptDismissedPerPull, sweptSuitesPerHead,
	sweptRunsPerSuite)

// ciReviewHead is the line a CI reviewer's review body names the head it read with:
// `<!-- ci-review-head <commit> -->`.
var ciReviewHead = regexp.MustCompile(`<!--\s*ci-review-head\s+(\S+)\s*-->`)

// sweptPullRequest is one open pull request as openPullRequestsQuery lists it, IsCrossRepository
// whether its head lives in a fork. unread is the sweep's mark of a pull request on a page GitHub
// answered with errors, whose head it reads over REST.
type sweptPullRequest struct {
	Number            int       `json:"number"`
	HeadRefName       string    `json:"headRefName"`
	HeadRefOid        string    `json:"headRefOid"`
	IsCrossRepository bool      `json:"isCrossRepository"`
	UpdatedAt         time.Time `json:"updatedAt"`
	DismissedReviews  struct {
		Nodes []struct {
			FullDatabaseID string `json:"fullDatabaseId"`
		} `json:"nodes"`
	} `json:"dismissedReviews"`
	LatestOpinionatedReviews struct {
		Nodes []opinionatedReview `json:"nodes"`
	} `json:"latestOpinionatedReviews"`
	Commits struct {
		Nodes []struct {
			Commit sweptCommit `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
	unread bool
}

// sweptCommit is a pull request's last commit as openPullRequestsQuery lists it: its oid, the
// implement App's check suites there, each with its legion-verdict runs, and the newest
// legion-verdict status of its combined status. GitHub answers null for a field it refuses, so the
// suites and the runs are pointers; a null status is a commit with no status at all.
type sweptCommit struct {
	OID         string `json:"oid"`
	CheckSuites *struct {
		PageInfo struct {
			HasNextPage bool `json:"hasNextPage"`
		} `json:"pageInfo"`
		Nodes []struct {
			CheckRuns *struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Nodes []sweptRun `json:"nodes"`
			} `json:"checkRuns"`
		} `json:"nodes"`
	} `json:"checkSuites"`
	Status *struct {
		Context *sweptStatus `json:"context"`
	} `json:"status"`
}

// sweptRun is one legion-verdict check run of the App as openPullRequestsQuery lists it: its id,
// which REST names it by too, its conclusion in GraphQL's capitals ("" while it runs), and the
// title and summary of its output.
type sweptRun struct {
	DatabaseID int64  `json:"databaseId"`
	Conclusion string `json:"conclusion"`
	Title      string `json:"title"`
	Summary    string `json:"summary"`
}

// sweptStatus is a head's newest legion-verdict status as openPullRequestsQuery lists it: its node
// id, the one name GraphQL gives a status, and REST's node_id of it (store.VerdictWrite.NodeID); its
// state in GraphQL's capitals; and the id of its creator, which the query asks of a bot alone, so a
// person's status carries none.
type sweptStatus struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Creator struct {
		DatabaseID int64 `json:"databaseId"`
	} `json:"creator"`
}

// view is what the listing shows of pull's head (headView), bot being the id of the App's bot user,
// 0 for none known, which shows no status; and whether it shows the head whole. It does not where
// the last commit GitHub answered is not the head the pull request names, GitHub nulled a field it
// refused or answered the page with errors (unread), or a page of suites or of runs has more. Nor
// does it where the newest legion-verdict status there is another account's and no write read what
// lies beneath it (under, verdictWriter.under): GraphQL names the newest status of each context
// alone. The head's write then reads it over REST.
func (pull sweptPullRequest) view(bot int64, under func(node string) (*shownStatus, bool)) (headView, bool) {
	if pull.unread || len(pull.Commits.Nodes) != 1 {
		return headView{}, false
	}
	commit := pull.Commits.Nodes[0].Commit
	if commit.OID != pull.HeadRefOid || commit.CheckSuites == nil || commit.CheckSuites.PageInfo.HasNextPage {
		return headView{}, false
	}
	var view headView
	for _, suite := range commit.CheckSuites.Nodes {
		if suite.CheckRuns == nil || suite.CheckRuns.PageInfo.HasNextPage {
			return headView{}, false
		}
		for _, run := range suite.CheckRuns.Nodes {
			view.runs = append(view.runs, shownRun{id: run.DatabaseID, conclusion: strings.ToLower(run.Conclusion),
				output: checkOutput{Title: run.Title, Summary: run.Summary}})
		}
	}
	newest := commit.newestStatus()
	if bot == 0 || newest == nil {
		return view, true
	}
	if newest.Creator.DatabaseID == bot {
		view.status = &shownStatus{nodeID: newest.ID, state: strings.ToLower(newest.State)}
		return view, true
	}
	status, read := under(newest.ID)
	view.status = status
	return view, read
}

// newestStatus is the commit's newest legion-verdict status as the listing shows it, nil for none.
func (commit sweptCommit) newestStatus() *sweptStatus {
	if commit.Status == nil {
		return nil
	}
	return commit.Status.Context
}

// sweptListing is a repository's open pull requests as the sweep read them (openPullRequests), how
// many GitHub answered as null, which name no pull request, the queries the read took, and the
// points GitHub charged them (rateLimit.cost).
type sweptListing struct {
	pulls   []sweptPullRequest
	nulled  int
	queries int
	points  int
}

// opinionatedReview is one author's last opinionated review of a pull request as
// openPullRequestsQuery lists it, its id as GitHub's schema spells it, a decimal string. A deleted
// account's review has no author.
type opinionatedReview struct {
	FullDatabaseID string `json:"fullDatabaseId"`
	Author         *struct {
		Typename string `json:"__typename"`
		Login    string `json:"login"`
	} `json:"author"`
	State       string     `json:"state"`
	Body        string     `json:"body"`
	SubmittedAt *time.Time `json:"submittedAt"`
}

// sweptEntriesPerPage is how many entries of a merge queue one query of mergeQueueQuery reads.
const sweptEntriesPerPage = 100

// mergeQueueQuery reads one page of the merge queue of a repository's default branch, each entry's
// group commit and pull request: the rulesets that require legion-verdict target the default
// branch, so its queue is the one whose groups wait on the check. GitHub charges it 1 point a page.
var mergeQueueQuery = fmt.Sprintf(`query($owner:String!,$name:String!,$after:String){
rateLimit{cost}
repository(owner:$owner,name:$name){mergeQueue{entries(first:%d,after:$after){pageInfo{hasNextPage endCursor}
nodes{headCommit{oid}pullRequest{number}}}}}}`, sweptEntriesPerPage)

// queueEntry is one entry of a repository's merge queue as mergeQueueQuery lists it: the commit of
// its group, which GitHub's queue makes once it groups the entry and which waits on every required
// check, and its pull request. An entry the queue has not grouped yet has no head commit, and a
// node GitHub nulled has neither.
type queueEntry struct {
	HeadCommit *struct {
		OID string `json:"oid"`
	} `json:"headCommit"`
	PullRequest *struct {
		Number int `json:"number"`
	} `json:"pullRequest"`
}

// tickVerdictSweep runs the writers' sweep (sweepVerdicts) once as the runtime starts and then
// every verdictSweepInterval, until ctx ends. The pass at boot is what repairs a restart: every
// write a fact asked for is held in memory until the writer makes it (verdictWriter). A runtime
// whose configuration names no verdict repository sweeps nothing. Every GitHub call a pass makes
// counts as callerVerdictSweep's in the rate reading.
func (w *workflowRuntime) tickVerdictSweep(ctx context.Context) {
	if len(w.verdicts.entries) == 0 {
		return
	}
	ctx = githubrate.WithCaller(ctx, callerVerdictSweep)
	w.sweepVerdicts(ctx)
	ticker := time.NewTicker(verdictSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.sweepVerdicts(ctx)
		}
	}
}

// sweepVerdicts is one pass of the writers' sweep over each verdict repository (sweepRepository).
// A repository whose pass fails is logged, and the next pass reads it again; one GitHub answered
// 401 drops the implement App's leases on its owner first (forgetRefusedLease). A repository whose
// pass GitHub's rate limit cut has the limit held on its owner in the budget GitHub named
// (heldVerdictLimit), and one that a limit on its owner holds before a call (verdictLimitStands) is
// logged as left to the next pass (verdictSweepHeld); the pass goes on with the others and ends
// once each has had its turn, waiting on no limit. So a limit on one owner, which can stand until
// GitHub's reset an hour on, holds no other owner's repository in any pass, and each pass while
// it stands costs the held repository no call: the first pass after the wait reads it again.
func (w *workflowRuntime) sweepVerdicts(ctx context.Context) {
	for _, entry := range w.verdicts.entries {
		err := w.sweepRepository(ctx, entry)
		if ctx.Err() != nil {
			return
		}
		var stands verdictLimitStands
		switch {
		case errors.As(err, &stands):
			w.log.Info(verdictSweepHeld, "repository", entry.Repository.String(), "owner", stands.owner, "budget", string(stands.budget),
				"left", stands.left.Round(time.Second).String())
		case w.heldVerdictLimit(w.verdictOwner(entry.Repository), err, "repository", entry.Repository.String()) > 0:
			// Held on its owner and logged; the first pass after the wait reads it again.
		case err != nil:
			w.forgetRefusedLease(entry.Repository, err)
			w.log.Warn("verdict: the writers' sweep of a verdict repository failed; its next pass reads it again",
				"repository", entry.Repository.String(), "error", err)
		}
	}
}

// verdictSweepHeld is what the sweep logs of a repository it leaves to its next pass while GitHub's
// rate limit stands on its owner, with the budget and the wait left.
const verdictSweepHeld = "verdict: the writers' sweep left a verdict repository to its next pass: GitHub's rate limit stands on its owner"

// verdictLimitStands is the sweep's answer for a call it did not make because GitHub's rate limit
// of the budget the call spends still stands on the repository's owner (verdictWriter.limitLeft),
// with how long it has left: sweepVerdicts leaves that repository to its next pass.
type verdictLimitStands struct {
	owner  string
	budget githubrest.Budget
	left   time.Duration
}

func (e verdictLimitStands) Error() string {
	return fmt.Sprintf("GitHub's %s rate limit stands on %s for another %s, so the call was not made", e.budget, e.owner, e.left)
}

// verdictLimit is a verdictLimitStands where GitHub's rate limit of budget still stands on owner
// for the writers' sweep, nil where none does.
func (w *workflowRuntime) verdictLimit(owner string, budget githubrest.Budget) error {
	if left := w.verdicts.limitLeft(owner, budget); left > 0 {
		return verdictLimitStands{owner: strings.ToLower(owner), budget: budget, left: left}
	}
	return nil
}

// sweepRepository sweeps one verdict repository. It reads the repository's open pull requests with
// one GraphQL query for each 50, with the id of each review GitHub dismissed, each author's last
// opinionated review where the entry names a ci_reviewer and each head's legion-verdict runs of the
// App and newest legion-verdict status, and records what a webhook may have lost of a pull request
// that is no Legion head (recordSwept): its head, whether it is a fork's, the dismissal of each of
// its reviews, and the CI reviewer's review of that head; and the closing of each outside pull
// request the record holds open that the listing no longer shows (recordClosed).
// It then decides each open head from the record (decideListed over every pull request the list
// shows there) and queues for the writer a write on each head the listing shows a write is owed at
// (sweptHeadOwed), one that puts the daemon's own conclusion over another writer's run or status
// (overForeign): the writer decides the head from the record again, creates the run a lost or failed
// write left unwritten, turns each run of the App there to the head's conclusion, and writes that
// conclusion - failure where none stands - over each status of the App its record does not hold. A
// head where nothing is owed costs no REST call. A Legion head (claim.LegionHead) is swept too, of
// this project's issue or another's, as a head no success stands at. Each head is decided, and
// written, over the open pull requests the listing shows there, taken by the one rule a fact's
// write takes them by too (decidedOver); the write reads GitHub for none of them (pullRequestsAt).
// Last, it reads the merge queue of the repository's default branch from GitHub (queueEntries) and
// queues a write on each entry's group commit, for that entry's pull request (queueMergeGroupWrite).
// It writes nothing on a gh-readonly-queue/ branch that is no entry of the queue: a writer of the
// repository can push such a branch at any commit under any name, so a branch's name proves
// nothing. Every write is made by the writer's one goroutine (writeVerdicts), so a write the sweep
// queues runs beside no other write, and decides its head from the record as it stands when the
// write is made. It logs what the pass read and queued, and what its queries cost (verdictSwept).
//
// A daemon whose token source mints no verdict token, as one in token mode does, reads nothing,
// since no read here could lead to a write, and says so once, as the writer does. A daemon that
// holds no App id reads nothing either, since its writer writes nothing (writeDecided), and the
// ERROR where the writer is built says why.
func (w *workflowRuntime) sweepRepository(ctx context.Context, entry config.VerdictRepository) error {
	if w.verdicts.appID == 0 {
		return nil
	}
	serving := w.repositories.serving(entry.Repository)
	if err := w.verdictLimit(serving.Owner(), githubrest.BudgetGraphQL); err != nil {
		return err
	}
	verdictLease, minted, err := w.verdictLease(ctx, serving.Owner())
	if err != nil || !minted {
		return err
	}
	lease, err := w.tokens.ReadToken(ctx, appauth.Implement, serving.Owner())
	if err != nil {
		return fmt.Errorf("mint the read token for %s: %w", serving, err)
	}
	began := w.clockNow().UTC()
	listed, err := w.openPullRequests(ctx, lease.Token, serving, entry.CIReviewer != "")
	if err != nil {
		return err
	}
	var heads []string
	atHead := map[string][]sweptPullRequest{}
	newest := map[string]bool{}
	for _, pull := range listed.pulls {
		key, legion := claim.LegionHead(pull.HeadRefName, !pull.IsCrossRepository)
		switch {
		case legion && !claim.KeyOfProject(w.dispatchProject, key):
			w.noteOtherProject(entry.Repository.String(), pull.Number, key)
		case !legion:
			if err := w.recordSwept(ctx, entry, pull); err != nil {
				return err
			}
		}
		if _, seen := atHead[pull.HeadRefOid]; !seen {
			heads = append(heads, pull.HeadRefOid)
		}
		atHead[pull.HeadRefOid] = append(atHead[pull.HeadRefOid], pull)
		if len(pull.Commits.Nodes) == 1 {
			if status := pull.Commits.Nodes[0].Commit.newestStatus(); status != nil {
				newest[status.ID] = true
			}
		}
	}
	w.verdicts.keepBeneath(serving, newest)
	if err := w.recordClosed(ctx, entry, listed, began); err != nil {
		return err
	}
	bot := appauth.BotUserID(verdictLease.Identity)
	queued := 0
	for _, head := range heads {
		pulls := decidedOver(atHead[head], func(pull sweptPullRequest) bool { return pull.IsCrossRepository })
		owed, err := w.sweptHeadOwed(ctx, entry, pulls, bot)
		if err != nil {
			return err
		}
		if owed {
			queued++
			numbers := make([]string, 0, len(pulls))
			for _, pull := range pulls {
				numbers = append(numbers, strconv.Itoa(pull.Number))
			}
			w.verdicts.add(verdictTarget{repository: entry.Repository, number: pulls[0].Number, head: head, overForeign: true,
				pulls: strings.Join(numbers, ",")})
		}
	}
	entries, err := w.queueEntries(ctx, lease.Token, serving, &listed)
	if err != nil {
		return err
	}
	groups := 0
	for _, grouped := range entries {
		if grouped.HeadCommit == nil || grouped.HeadCommit.OID == "" || grouped.PullRequest == nil {
			continue
		}
		groups++
		w.queueMergeGroupWrite(entry.Repository, grouped.PullRequest.Number, grouped.HeadCommit.OID, true)
	}
	w.log.Info(verdictSwept, "repository", entry.Repository.String(), "pull_requests", len(listed.pulls), "queries", listed.queries,
		"graphql_points", listed.points, "queued", queued, "groups", groups)
	return nil
}

// sweptHeadOwed says whether the writer owes a write at the head pulls, the open pull requests the
// head is decided over (decidedOver), stand at: where the listing does not show the head whole
// (sweptPullRequest.view), which the write then reads over REST, or where owedWrites owes anything
// at what it shows, the head's decision from the record (decideListed, combined over pulls as
// atHead combines them) and what the record holds the daemon wrote there. bot is the id of the
// App's bot user. A head the listing shows no run or status of the App at reads nothing of the
// record's writes.
func (w *workflowRuntime) sweptHeadOwed(ctx context.Context, entry config.VerdictRepository, pulls []sweptPullRequest, bot int64) (bool, error) {
	view, whole := pulls[0].view(bot, w.verdicts.under)
	if !whole {
		return true, nil
	}
	decisions := make([]verdictDecision, 0, len(pulls))
	for _, pull := range pulls {
		decided, err := w.decideListed(ctx, entry, entry.Repository, pull)
		if err != nil {
			return false, err
		}
		decisions = append(decisions, decided)
	}
	decided := combinedAtHead(decisions)
	var recorded verdictWritesAt
	if len(view.runs) > 0 || view.status != nil {
		var err error
		if recorded, err = w.recordedVerdictWrites(ctx, verdictTarget{repository: entry.Repository, head: decided.head}, &headWrites{}); err != nil {
			return false, err
		}
	}
	return !owedWrites(decided, view, recorded).none(), nil
}

// sweptCost is what GitHub charged one query of the sweep's paged reads (rateLimit.cost), which
// each page of them carries.
type sweptCost struct {
	RateLimit *struct {
		Cost int `json:"cost"`
	} `json:"rateLimit"`
}

// charged is the points GitHub charged the query, 0 where its answer names none.
func (c sweptCost) charged() int {
	if c.RateLimit == nil {
		return 0
	}
	return c.RateLimit.Cost
}

// sweptPageInfo is where a page of one of the sweep's paged reads ends, and whether another page
// follows it.
type sweptPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// next is the cursor of the page after this one, nil after the last.
func (p sweptPageInfo) next() *string {
	if !p.HasNextPage {
		return nil
	}
	cursor := p.EndCursor
	return &cursor
}

// sweepPages reads query of repository a page at a time with token, variables being every variable
// of it but $after, the cursor, which it adds: none for the first page, and then each page's end.
// Before each query it makes none while GitHub's GraphQL limit stands on repository's owner
// (verdictLimit), and it counts each query, and the points GitHub charged it, on listing. take is
// handed each page with its query's error, keeps what the page holds, and answers the cursor of the
// page after it, nil after the last, or the error that ends the read.
func sweepPages[P interface{ charged() int }](ctx context.Context, w *workflowRuntime, token string, repository ghrepo.Repository,
	query string, variables map[string]any, listing *sweptListing, take func(page P, err error) (*string, error)) error {
	client := githubrest.Client{Token: token, API: githubrest.GraphQLEndpoint(w.githubAPI)}
	var after *string
	for {
		if err := w.verdictLimit(repository.Owner(), githubrest.BudgetGraphQL); err != nil {
			return err
		}
		variables["after"] = after
		var page P
		read, cancel := context.WithTimeout(ctx, issueRead)
		err := client.GraphQL(read, query, variables, &page)
		cancel()
		listing.queries++
		listing.points += page.charged()
		next, err := take(page, err)
		if err != nil || next == nil {
			return err
		}
		after = next
	}
}

// openPullRequestsPage is one page of openPullRequestsQuery's answer.
type openPullRequestsPage struct {
	sweptCost
	Repository *struct {
		PullRequests struct {
			PageInfo sweptPageInfo      `json:"pageInfo"`
			Nodes    []sweptPullRequest `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

// openPullRequests is every open pull request of repository, read sweptPullsPerPage to a page
// (openPullRequestsQuery, sweepPages) with token, with each author's last opinionated review where
// reviews is set and each head's legion-verdict runs of the App and newest legion-verdict status,
// with the queries it made and the points GitHub charged them. A page GitHub answers with errors
// beside its data is taken, with each pull request an error names marked unread (markRefused), so
// its head is read over REST, and logged with how many heads that is (verdictSweptPageRefused). A
// pull request GitHub answered as null names nothing, so it is passed over, counted and logged
// (verdictSweptNull). A page whose list GitHub answered as null, or with no repository in it,
// fails the read.
func (w *workflowRuntime) openPullRequests(ctx context.Context, token string, repository ghrepo.Repository, reviews bool) (sweptListing, error) {
	var listing sweptListing
	err := sweepPages(ctx, w, token, repository, openPullRequestsQuery, map[string]any{"owner": repository.Owner(), "name": repository.Name(),
		"reviews": reviews, "app": w.verdicts.appID, "check": verdict.CheckName}, &listing, func(page openPullRequestsPage, err error) (*string, error) {
		var refused githubrest.GraphQLErrors
		switch {
		case errors.As(err, &refused) && page.Repository != nil && page.Repository.PullRequests.Nodes == nil:
			return nil, fmt.Errorf("read the open pull requests of %s: GitHub answered a page's list as null: %w", repository, err)
		case errors.As(err, &refused) && page.Repository != nil:
			markRefused(page.Repository.PullRequests.Nodes, refused)
		case err != nil:
			return nil, fmt.Errorf("read the open pull requests of %s: %w", repository, err)
		case page.Repository == nil:
			return nil, fmt.Errorf("read the open pull requests of %s: GitHub answered no repository", repository)
		}
		listed := page.Repository.PullRequests
		answered := len(listed.Nodes)
		nodes := slices.DeleteFunc(listed.Nodes, func(pull sweptPullRequest) bool { return pull.Number == 0 })
		if passed := answered - len(nodes); passed > 0 {
			listing.nulled += passed
			w.log.Warn(verdictSweptNull, "repository", repository.String(), "pull_requests", passed, "error", err)
		}
		if unread := countUnread(nodes); unread > 0 {
			w.log.Warn(verdictSweptPageRefused, "repository", repository.String(), "rest_heads", unread, "error", err)
		}
		listing.pulls = append(listing.pulls, nodes...)
		return listed.PageInfo.next(), nil
	})
	return listing, err
}

// mergeQueuePage is one page of mergeQueueQuery's answer.
type mergeQueuePage struct {
	sweptCost
	Repository *struct {
		MergeQueue *struct {
			Entries struct {
				PageInfo sweptPageInfo `json:"pageInfo"`
				Nodes    []queueEntry  `json:"nodes"`
			} `json:"entries"`
		} `json:"mergeQueue"`
	} `json:"repository"`
}

// queueEntries is every entry of the merge queue of repository's default branch (mergeQueueQuery,
// sweepPages), sweptEntriesPerPage to a page, read with token, the implement App's read token,
// which holds no merge_queues permission and needs none: GitHub answered the queue's entries, with
// their group commits and pull requests, to an App's token that held none. It adds its queries,
// and the points GitHub charged them, to listing. A repository whose default branch has no merge
// queue has no entry. A page GitHub answered with errors fails the read, which the next pass makes
// again: an entry it left out is a group no write of this pass reaches.
func (w *workflowRuntime) queueEntries(ctx context.Context, token string, repository ghrepo.Repository, listing *sweptListing) ([]queueEntry, error) {
	var entries []queueEntry
	err := sweepPages(ctx, w, token, repository, mergeQueueQuery, map[string]any{"owner": repository.Owner(), "name": repository.Name()}, listing,
		func(page mergeQueuePage, err error) (*string, error) {
			switch {
			case err != nil:
				return nil, fmt.Errorf("read the merge queue of %s: %w", repository, err)
			case page.Repository == nil:
				return nil, fmt.Errorf("read the merge queue of %s: GitHub answered no repository", repository)
			case page.Repository.MergeQueue == nil:
				return nil, nil
			}
			listed := page.Repository.MergeQueue.Entries
			entries = append(entries, listed.Nodes...)
			return listed.PageInfo.next(), nil
		})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// markRefused marks unread each pull request of nodes, one page of the listing, that an error of
// refused names by its path (repository.pullRequests.nodes[i] and on, refusedNode), each a head the
// sweep then reads over REST. An error whose path names no pull request of the page says nothing of
// which head it is about, so it marks the whole page.
func markRefused(nodes []sweptPullRequest, refused githubrest.GraphQLErrors) {
	for _, entry := range refused {
		i, named := refusedNode(entry.Path)
		if !named || i >= len(nodes) {
			for j := range nodes {
				nodes[j].unread = true
			}
			return
		}
		nodes[i].unread = true
	}
}

// countUnread is how many pull requests of nodes markRefused marked unread.
func countUnread(nodes []sweptPullRequest) int {
	unread := 0
	for _, node := range nodes {
		if node.unread {
			unread++
		}
	}
	return unread
}

// refusedNode is the index of the pull request a GraphQL error's path names under
// repository.pullRequests.nodes, as GitHub writes a path, an index a JSON number, and whether it
// names one.
func refusedNode(path []any) (int, bool) {
	if len(path) < 4 || path[0] != "repository" || path[1] != "pullRequests" || path[2] != "nodes" {
		return 0, false
	}
	index, ok := path[3].(float64)
	if !ok || index < 0 || index != math.Trunc(index) {
		return 0, false
	}
	return int(index), true
}

// recordSwept records what the sweep read of an open pull request that is no Legion head
// (claim.LegionHead), where the record lacks it: the head GitHub lists, whether it lives in a
// fork, and GitHub's clock of the pull request, as a sighting of the outside pull request when its
// newest sighting stands at another head, says otherwise of a fork, is of its closing, or there is
// none; the dismissal of each recorded review GitHub lists as dismissed (lostDismissals), whose
// webhook event was lost; and the CI reviewer's listed review of that head (ciReviewerReview),
// once. A listed review whose id does not read is logged and counts for nothing. A person's listed
// review is recorded nowhere: GitHub lists a review at the pull request's current head whatever
// head it read, so only a webhook's delivery tells which head a person approved.
func (w *workflowRuntime) recordSwept(ctx context.Context, entry config.VerdictRepository, pull sweptPullRequest) error {
	now := w.clockNow().UTC()
	review, counted, err := ciReviewerReview(entry, pull)
	if err != nil {
		w.log.Warn("verdict: the sweep could not read the id of the CI reviewer's listed review, so that review counts for nothing",
			"repository", entry.Repository.String(), "pull_request", pull.Number, "error", err)
	}
	var dismissed []int64
	for _, node := range pull.DismissedReviews.Nodes {
		id, err := strconv.ParseInt(node.FullDatabaseID, 10, 64)
		if err != nil {
			w.log.Warn("verdict: the sweep could not read the id of a review GitHub lists as dismissed, so no dismissal of it is recorded",
				"repository", entry.Repository.String(), "pull_request", pull.Number, "full_database_id", node.FullDatabaseID, "error", err)
			continue
		}
		dismissed = append(dismissed, id)
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		sighted, found, err := store.OutsidePullRequestTx(ctx, tx, entry.Repository, pull.Number)
		if err != nil {
			return err
		}
		if !found || sighted.Head != pull.HeadRefOid || sighted.Fork != pull.IsCrossRepository || sighted.Closed {
			if _, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: entry.Repository, Number: pull.Number,
				Head: pull.HeadRefOid, Fork: pull.IsCrossRepository, UpdatedAt: pull.UpdatedAt, RecordedAt: now}); err != nil {
				return err
			}
		}
		if !counted && len(dismissed) == 0 {
			return nil
		}
		recorded, err := store.VerdictReviewsTx(ctx, tx, entry.Repository, pull.Number)
		if err != nil {
			return err
		}
		for _, lost := range lostDismissals(recorded, dismissed, now) {
			if _, err := store.RecordVerdictReviewTx(ctx, tx, lost); err != nil {
				return err
			}
		}
		if !counted || slices.ContainsFunc(recorded, func(r store.VerdictReview) bool {
			return r.GitHubID == review.GitHubID && r.Head == review.Head && r.State == review.State
		}) {
			return nil
		}
		review.RecordedAt = now
		_, err = store.RecordVerdictReviewTx(ctx, tx, review)
		return err
	})
}

// lostDismissals is a dismissal (verdict.StateDismissed) of each review of recorded, a pull
// request's recorded reviews, whose id GitHub lists as dismissed (dismissed) and of which recorded
// holds no dismissal, at the head the review read and under its author, as recordDismissal records
// one a webhook delivers, recorded at now. A dismissed review the record does not hold dismisses
// nothing the record counts.
func lostDismissals(recorded []store.VerdictReview, dismissed []int64, now time.Time) []store.VerdictReview {
	var lost []store.VerdictReview
	for _, id := range dismissed {
		if id == 0 || slices.ContainsFunc(recorded, func(r store.VerdictReview) bool { return r.GitHubID == id && r.State == verdict.StateDismissed }) {
			continue
		}
		if at := slices.IndexFunc(recorded, func(r store.VerdictReview) bool { return r.GitHubID == id }); at >= 0 {
			reviewed := recorded[at]
			lost = append(lost, store.VerdictReview{Repository: reviewed.Repository, Number: reviewed.Number, GitHubID: id, Head: reviewed.Head,
				Author: reviewed.Author, State: verdict.StateDismissed, RecordedAt: now})
		}
	}
	return lost
}

// recordClosed records the closing of each outside pull request of entry's repository that the
// record holds open and listing, its open pull requests as the pass read them, does not show: one
// whose closing webhook was lost, or a fork's on an issue's branch, of whose events intake makes no
// fact. The closing is sighted at the head the record holds, with that sighting's clock, so a
// later sighting by GitHub's clock stands over it. A pull request whose newest sighting was
// recorded once the pass's read began (began), which the listing may not show yet, is left to the
// next pass, and so is every one where GitHub answered a pull request of the listing as null,
// which names none.
func (w *workflowRuntime) recordClosed(ctx context.Context, entry config.VerdictRepository, listing sweptListing, began time.Time) error {
	if listing.nulled > 0 {
		return nil
	}
	listed := map[int]bool{}
	for _, pull := range listing.pulls {
		listed[pull.Number] = true
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := store.OpenOutsidePullRequestsTx(ctx, tx, entry.Repository)
		if err != nil {
			return err
		}
		for _, pr := range open {
			if listed[pr.Number] || !pr.RecordedAt.Before(began) {
				continue
			}
			pr.Closed, pr.RecordedAt = true, w.clockNow().UTC()
			if _, err := store.RecordOutsidePullRequestTx(ctx, tx, pr); err != nil {
				return err
			}
		}
		return nil
	})
}

// ciReviewerReview is the last opinionated review of pull by entry's ci_reviewer, as a verdict
// reads it, and whether one counts: an approval or a request for changes whose body's
// ci-review-head line names the pull request's current head. Its id is GitHub's
// fullDatabaseId read whole (strconv.ParseInt); one that does not read counts for nothing, and the
// error says why. The review is recorded as no person's, which the CI reviewer, a bot, is not.
func ciReviewerReview(entry config.VerdictRepository, pull sweptPullRequest) (store.VerdictReview, bool, error) {
	if entry.CIReviewer == "" {
		return store.VerdictReview{}, false, nil
	}
	for _, listed := range pull.LatestOpinionatedReviews.Nodes {
		if listed.Author == nil {
			continue
		}
		login := listed.Author.Login
		if listed.Author.Typename == "Bot" {
			login += "[bot]"
		}
		state := strings.ToLower(listed.State)
		if !strings.EqualFold(login, entry.CIReviewer) || state != verdict.StateApproved && state != verdict.StateChangesRequested ||
			reviewedHead(listed.Body) != pull.HeadRefOid {
			continue
		}
		id, err := strconv.ParseInt(listed.FullDatabaseID, 10, 64)
		if err != nil {
			return store.VerdictReview{}, false, fmt.Errorf("the fullDatabaseId %q of %s's review: %w", listed.FullDatabaseID, login, err)
		}
		review := store.VerdictReview{Repository: entry.Repository, Number: pull.Number, GitHubID: id, Head: pull.HeadRefOid,
			Author: login, State: state}
		if listed.SubmittedAt != nil {
			review.SubmittedAt = *listed.SubmittedAt
		}
		return review, true, nil
	}
	return store.VerdictReview{}, false, nil
}

// reviewedHead is the head a CI reviewer's review body names on its last ci-review-head line, ""
// for a body that names none.
func reviewedHead(body string) string {
	matches := ciReviewHead.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return ""
	}
	return matches[len(matches)-1][1]
}
