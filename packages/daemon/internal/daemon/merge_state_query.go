package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// queryTimeoutNear is the nine-second threshold that classifies a failed GraphQL query near
// GitHub's ten-second query limit. GitHub can answer 502 after the limit: a measured response
// arrived 10.9 seconds after the query was sent.
const queryTimeoutNear = 9 * time.Second

// queryTimedOut says whether err, a query's failure after took, is the query running out of
// GitHub's time rather than GitHub failing it: it ran for queryTimeoutNear or longer, its own bound
// ended it, or GitHub's answer says it could not respond in time (githubrest.NamesTimeout). A rate
// limit is none.
func queryTimedOut(err error, took time.Duration) bool {
	if err == nil {
		return false
	}
	if after, _ := githubrest.RetryAfter(err); after > 0 {
		return false
	}
	return took >= queryTimeoutNear || errors.Is(err, context.DeadlineExceeded) || githubrest.NamesTimeout(err)
}

// baseReadChunk is how many pull requests one GraphQL query of a base's batch asks for, each by
// number (chunkQuery). GitHub ends a query that runs 10 s, and computing merge state costs time
// per pull request: even twenty can exhaust that limit. Five leaves more room for the work than a
// query of every open pull request on the base. A query that still runs out of GitHub's time is
// asked again one pull request at a time (readBase).
const baseReadChunk = 5

// chunkSize is baseReadChunk, or the size a test sets (workflowRuntime.baseChunk).
func (w *workflowRuntime) chunkSize() int {
	if w.baseChunk > 0 {
		return w.baseChunk
	}
	return baseReadChunk
}

// pullRequestFields is what a read of a base's batch asks GitHub of each pull request: its
// number, lifecycle state, head and base branches and commits, updatedAt and body for following
// an open head, and base repository, close time, merge commit and mergedAt for recording its state.
// It also asks GitHub's lazily computed mergeability and merge state for that head, which a GET
// /pulls/{number} answers as `mergeable` and `mergeable_state` (graphQLPull.githubPullRequest),
// and the rest of the answer the round reads for a `blocked` head (classify.MergeOutcomeOf):
// how many review requests it holds open, and the head commit's
// `statusCheckRollup`, its check runs and its commit statuses counted by state, which say whether
// one of them still runs. The counts are asked with `contexts(first: 0)`, so the answer carries no
// context itself and needs no page: GitHub counts every context of the commit; the rollup's own
// state is not asked, since GitHub answers it FAILURE while other contexts still run. The REST
// read asks the same query of the one pull request it read when that read answers `blocked` and
// MERGEABLE, or CONFLICTING at the head of a conflict whose decision reads the head's checks
// (readWholeAnswer, readMergeabilityAnswer), and takes the verdict and the count of review requests
// from this answer too, so all three are one response's.
const pullRequestFields = "number state headRefOid headRefName baseRefName baseRefOid updatedAt closedAt body baseRepository { nameWithOwner } mergeCommit { oid } mergedAt mergeable mergeStateStatus " +
	"reviewRequests { totalCount } commits(last: 1) { nodes { commit { oid statusCheckRollup { " +
	"contexts(first: 0) { checkRunCountsByState { state count } statusContextCountsByState { state count } } } } } }"

// chunkQuery is the GraphQL query of numbers, pull requests of the repository $owner/$name: each
// asked for by its number under its own alias (pullAlias), so one that GitHub cannot answer leaves
// the others answered.
func chunkQuery(numbers []int) string {
	var query strings.Builder
	query.WriteString("query($owner: String!, $name: String!) {\n  repository(owner: $owner, name: $name) {\n")
	for _, number := range numbers {
		fmt.Fprintf(&query, "    %s: pullRequest(number: %d) { %s }\n", pullAlias(number), number, pullRequestFields)
	}
	query.WriteString("  }\n}")
	return query.String()
}

// pullAlias is the alias chunkQuery asks for pull request number under, which GitHub answers it
// under and names in an error of its own about it (queryChunk).
func pullAlias(number int) string {
	return "p" + strconv.Itoa(number)
}

// graphQLPull is one pull request as chunkQuery answers it, including the lifecycle, head-follow
// and merged metadata in pullRequestFields. ReviewRequests and a commit's StatusCheckRollup are
// pointers because GitHub's schema makes both nullable: a null count is no count, and a null
// rollup is a commit with no check and no status at all. The base branch is GitHub's words, read
// as it came and as the rule reads it (githubText), as the REST read reads it (pullRequestBase).
type graphQLPull struct {
	Number         int        `json:"number"`
	State          string     `json:"state"`
	HeadRefOid     string     `json:"headRefOid"`
	HeadRefName    string     `json:"headRefName"`
	BaseRefName    githubText `json:"baseRefName"`
	BaseRefOid     string     `json:"baseRefOid"`
	Mergeable      string     `json:"mergeable"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	ClosedAt       time.Time  `json:"closedAt"`
	Body           string     `json:"body"`
	MergedAt       time.Time  `json:"mergedAt"`
	BaseRepository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"baseRepository"`
	MergeCommit struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
	MergeStateStatus string `json:"mergeStateStatus"`
	ReviewRequests   *struct {
		TotalCount int `json:"totalCount"`
	} `json:"reviewRequests"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				OID               string `json:"oid"`
				StatusCheckRollup *struct {
					Contexts *struct {
						CheckRuns []stateCount `json:"checkRunCountsByState"`
						Statuses  []stateCount `json:"statusContextCountsByState"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// stateCount is one state of a rollup's contexts and how many of them stand in it.
type stateCount struct {
	State string `json:"state"`
	Count int    `json:"count"`
}

// githubPullRequest is p as GET /pulls/{number} answers the same pull request, the shape
// the authoritative readers and applyMergeabilityAnswer read: GitHub's GraphQL `state` OPEN is
// the REST `open`, and CLOSED and MERGED are its `closed`, with Merged set only for MERGED.
// The head, base, repository, body, update and close clocks, merge commit and merge time carry through too.
// Its `mergeable` MERGEABLE, CONFLICTING and UNKNOWN are the REST `mergeable` true, false and null;
// and its `mergeStateStatus` is the REST
// `mergeable_state` in capitals (CLEAN, BLOCKED, BEHIND, DIRTY, DRAFT, HAS_HOOKS, UNSTABLE,
// UNKNOWN). A state outside those reads as unknown, as a REST one does
// (githubPullRequest.mergeState). The count of review requests and the head's rollup, which no
// REST field of the pull request carries as such, ride beside it as the batch's own read
// (batchRead).
func (p graphQLPull) githubPullRequest() githubPullRequest {
	read := &batchRead{checks: p.headChecks()}
	if p.ReviewRequests != nil {
		count := p.ReviewRequests.TotalCount
		read.reviews = &count
	}
	pull := githubPullRequest{Number: p.Number, State: "closed", MergeableState: strings.ToLower(p.MergeStateStatus), Merged: p.State == "MERGED",
		UpdatedAt: p.UpdatedAt, ClosedAt: p.ClosedAt, Body: p.Body, MergeCommitSHA: p.MergeCommit.OID, MergedAt: p.MergedAt, batch: read}
	if p.State == "OPEN" {
		pull.State = "open"
	}
	pull.Base.Ref, pull.Base.SHA, pull.Head.Ref, pull.Head.SHA = p.BaseRefName, p.BaseRefOid, p.HeadRefName, p.HeadRefOid
	pull.Base.Repo = &githubrest.Repo{FullName: p.BaseRepository.NameWithOwner}
	switch p.Mergeable {
	case "MERGEABLE":
		mergeable := true
		pull.Mergeable = &mergeable
	case "CONFLICTING":
		mergeable := false
		pull.Mergeable = &mergeable
	}
	return pull
}

// headChecks is the rollup of p's head commit as record.HeadChecks: the answer's last commit must
// be the head it names, or the answer says nothing of that head. A rollup GitHub answers null is
// a commit with no check and no status, so nothing of it runs. Otherwise the counts decide, never
// the rollup's own state, which GitHub answers FAILURE as soon as one context fails while others
// still run: a check run QUEUED, IN_PROGRESS, PENDING or WAITING, or a commit status PENDING, is
// one still running. A status counted EXPECTED is a required context nobody has reported, and is
// not running: nothing is under way to report it, so a round that waited on it would wait for
// good, and the merger's merge names it (classify.MergeOutcomeOf). A rollup with no counts - an
// answer that left them null, or named them in an error - is read as no rollup.
func (p graphQLPull) headChecks() record.HeadChecks {
	if len(p.Commits.Nodes) == 0 || p.Commits.Nodes[len(p.Commits.Nodes)-1].Commit.OID != p.HeadRefOid || p.HeadRefOid == "" {
		return record.HeadChecksUnread
	}
	rollup := p.Commits.Nodes[len(p.Commits.Nodes)-1].Commit.StatusCheckRollup
	if rollup == nil {
		return record.HeadChecksConcluded
	}
	if rollup.Contexts == nil || rollup.Contexts.CheckRuns == nil || rollup.Contexts.Statuses == nil {
		return record.HeadChecksUnread
	}
	for _, c := range rollup.Contexts.CheckRuns {
		switch c.State {
		case "QUEUED", "IN_PROGRESS", "PENDING", "WAITING":
			if c.Count > 0 {
				return record.HeadChecksRunning
			}
		}
	}
	for _, c := range rollup.Contexts.Statuses {
		if c.State == "PENDING" && c.Count > 0 {
			return record.HeadChecksRunning
		}
	}
	return record.HeadChecksConcluded
}

// chunkAnswer is what one query of a base's batch read (queryChunk): github, the implement App's
// client of the repository whose token the query was made with, which a CONFLICTING answer's base
// rules are read with too (applyMergeability); answers, each pull request GitHub answered, by
// number; unanswered, GitHub's word on each it did not; readAt, the moment the answer was in hand,
// on the ladders' clock (ladderClock); and, for a query that failed, whether it was never sent
// because the token could not be minted (unminted) or ran out of GitHub's time (timedOut,
// queryTimedOut).
type chunkAnswer struct {
	github     githubrest.Client
	answers    map[int]graphQLPull
	unanswered map[int]string
	readAt     time.Time
	unminted   bool
	timedOut   bool
}

// queryChunk asks GitHub's GraphQL API for numbers, pull requests of repo, in one query
// (chunkQuery) bounded by issueRead, as a REST read of one pull request is, made through the gate
// of the implement App's installation for repo's owner (queryGate.run: its rate-limit hold, its
// pace and one query at a time). The installation token is minted in the query's own turn, once
// the gate's hold and pace have passed: a hold can outlast what a lease is promised to have left
// (appauth's refreshWindow), and a token minted before it could expire while the query waits,
// which GitHub would answer 401, an answer of its own that ends the gate's backoff (settle). The
// token cache makes a mint for each query cheap, and the mint is bounded by issueRead as the query
// is, so a cold mint that hangs holds the installation's other queries no longer than one query
// can. It answers each pull request GitHub answered by number, GitHub's word on each it did not (an
// error of the answer's for that pull request alone, which names it by its alias and leaves the
// others answered), and the moment the answer was in hand. A token that could not be minted, a
// query GitHub refused and one it answered with no repository at all are errors.
func (w *workflowRuntime) queryChunk(ctx context.Context, repo ghrepo.Repository, numbers []int) (chunkAnswer, error) {
	var got chunkAnswer
	var minted error
	var took time.Duration
	var answer struct {
		Repository map[string]*graphQLPull `json:"repository"`
	}
	err := w.queryGate(implementScope(repo)).run(ctx, func() error {
		minting, cancelMint := context.WithTimeout(ctx, issueRead)
		got.github, minted = implementClient(minting, w.tokens, w.githubAPI, repo)
		cancelMint()
		if minted != nil {
			return minted
		}
		query := githubrest.Client{Token: got.github.Token, API: githubrest.GraphQLEndpoint(w.githubAPI)}
		bounded, cancel := context.WithTimeout(ctx, issueRead)
		defer cancel()
		sent := time.Now()
		err := query.GraphQL(bounded, chunkQuery(numbers), map[string]any{"owner": repo.Owner(), "name": repo.Name()}, &answer)
		took = time.Since(sent)
		got.readAt = w.ladderClock().Now().UTC()
		return err
	})
	if minted != nil {
		got.unminted = true
		return got, minted
	}
	var partial githubrest.GraphQLErrors
	if err != nil && !(errors.As(err, &partial) && answer.Repository != nil) {
		got.timedOut = queryTimedOut(err, took)
		return got, fmt.Errorf("read pull requests %v of %s: %w", numbers, repo, err)
	}
	if answer.Repository == nil {
		return got, fmt.Errorf("read pull requests %v of %s: GitHub answered no repository", numbers, repo)
	}
	asked := make(map[string]int, len(numbers))
	for _, number := range numbers {
		asked[pullAlias(number)] = number
	}
	got.answers, got.unanswered = map[int]graphQLPull{}, map[int]string{}
	for alias, number := range asked {
		if node := answer.Repository[alias]; node != nil {
			got.answers[number] = *node
		} else {
			got.unanswered[number] = "no answer"
		}
	}
	for _, entry := range partial {
		if len(entry.Path) < 2 {
			continue
		}
		alias, _ := entry.Path[1].(string)
		number, ok := asked[alias]
		if !ok {
			continue
		}
		if _, left := got.unanswered[number]; left {
			got.unanswered[number] = entry.Message
			continue
		}
		// An error inside an answered pull request names one of its fields, and GitHub answers
		// that field null. The count and the rollup are the nullable ones a round decides on, so
		// both read as no answer rather than as none open and nothing running.
		if len(entry.Path) > 2 {
			node := got.answers[number]
			node.ReviewRequests, node.Commits.Nodes = nil, nil
			got.answers[number] = node
		}
	}
	return got, nil
}
