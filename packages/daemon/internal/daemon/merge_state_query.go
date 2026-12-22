package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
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
// and the rest of the answer the round reads for a `blocked` head (the workflow core's mergeOutcomeOf):
// how many review requests are open, and the head commit's check runs and commit statuses counted
// by state. The counts need no pages. A blocked, mergeable head with running contexts needs a
// second read to distinguish Dispatch's check runs for the review round. The rollup's own state
// can be FAILURE while other contexts run.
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
// rollup is a commit with no check and no status at all.
type graphQLPull struct {
	Number         int       `json:"number"`
	State          string    `json:"state"`
	HeadRefOid     string    `json:"headRefOid"`
	HeadRefName    string    `json:"headRefName"`
	BaseRefName    string    `json:"baseRefName"`
	BaseRefOid     string    `json:"baseRefOid"`
	Mergeable      string    `json:"mergeable"`
	UpdatedAt      time.Time `json:"updatedAt"`
	ClosedAt       time.Time `json:"closedAt"`
	Body           string    `json:"body"`
	MergedAt       time.Time `json:"mergedAt"`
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
// (githubPullRequest.mergeState). The count of review requests and the check evidence computed
// by the caller ride beside it in batchRead rather than in the REST fields.
func (p graphQLPull) githubPullRequest(checks record.HeadChecks) githubPullRequest {
	read := &batchRead{checks: checks}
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

// headChecksFromCounts only trusts the rollup of the head this answer names. GitHub returns
// a null rollup for a commit with no checks or statuses. EXPECTED means a required status was
// never reported, not that it runs; GitHub still enforces it at merge.
func (p graphQLPull) headChecksFromCounts() record.HeadChecks {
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
		if c.Count > 0 && checkRunRunning(c.State) {
			return record.HeadChecksRunning
		}
	}
	for _, c := range rollup.Contexts.Statuses {
		if c.State == "PENDING" && c.Count > 0 {
			return record.HeadChecksRunning
		}
	}
	return record.HeadChecksConcluded
}

func checkRunRunning(status string) bool {
	switch status {
	case "QUEUED", "IN_PROGRESS", "PENDING", "WAITING":
		return true
	default:
		return false
	}
}

const headContextsQuery = `query($owner: String!, $name: String!, $head: GitObjectID!, $after: String) {
  repository(owner: $owner, name: $name) {
    object(oid: $head) {
      ... on Commit {
        oid
        statusCheckRollup {
          contexts(first: 100, after: $after) {
            totalCount
            pageInfo { hasNextPage endCursor }
            nodes {
              __typename
              ... on CheckRun { name status }
              ... on StatusContext { context state }
            }
          }
        }
      }
    }
  }
}`

type headContextConnection struct {
	TotalCount *int `json:"totalCount"`
	PageInfo   struct {
		HasNextPage *bool  `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []struct {
		Type    string `json:"__typename"`
		Name    string `json:"name"`
		Status  string `json:"status"`
		Context string `json:"context"`
		State   string `json:"state"`
	} `json:"nodes"`
}

// readHeadContexts follows a commit ID, not the pull request's moving head. Only an exhaustive
// read can say that no other check is running; one valid page can show that one still is.
// GitHub does not give these pages a shared snapshot. A rerun between pages can change a
// context on a page already read without changing the total count.
func (w *workflowRuntime) readHeadContexts(ctx context.Context, repo ghrepo.Repository, head string) (record.HeadChecks, bool, error) {
	var after string
	seen, total := 0, -1
	variables := map[string]any{"owner": repo.Owner(), "name": repo.Name(), "head": head}
	for {
		var answer struct {
			Repository struct {
				Object struct {
					OID    string `json:"oid"`
					Rollup struct {
						Contexts headContextConnection `json:"contexts"`
					} `json:"statusCheckRollup"`
				} `json:"object"`
			} `json:"repository"`
		}
		_, mintFailed, err := w.runMergeStateQuery(ctx, repo, func(ctx context.Context, query githubrest.Client) error {
			return query.GraphQL(ctx, headContextsQuery, variables, &answer)
		})
		if err != nil {
			return record.HeadChecksUnread, mintFailed, err
		}
		object := &answer.Repository.Object
		if object.OID != head {
			return record.HeadChecksUnread, false, fmt.Errorf("GitHub answered with commit %q", object.OID)
		}
		page := &object.Rollup.Contexts
		if page.TotalCount == nil || page.PageInfo.HasNextPage == nil || page.Nodes == nil ||
			(total >= 0 && *page.TotalCount != total) {
			return record.HeadChecksUnread, false, errors.New("GitHub answered with an incomplete check context page")
		}
		total = *page.TotalCount
		seen += len(page.Nodes)
		more, cursor := *page.PageInfo.HasNextPage, page.PageInfo.EndCursor
		if (more && (seen >= total || len(page.Nodes) == 0 || cursor == "" || cursor == after)) ||
			(!more && seen != total) {
			return record.HeadChecksUnread, false, errors.New("GitHub answered with inconsistent check context pagination")
		}
		running := false
		for _, node := range page.Nodes {
			var name, state string
			switch node.Type {
			case "CheckRun":
				name, state = node.Name, node.Status
				// CheckRun.status includes REQUESTED, unlike the rollup's count state.
				running = running || state != "COMPLETED" && !checknames.DispatchWritten(name)
			case "StatusContext":
				name, state = node.Context, node.State
				running = running || state == "PENDING"
			}
			if name == "" || state == "" {
				return record.HeadChecksUnread, false, errors.New("GitHub left a check context without a name or state")
			}
		}
		if running {
			return record.HeadChecksRunning, false, nil
		}
		if !more {
			return record.HeadChecksConcluded, false, nil
		}
		after = cursor
		variables["after"] = after
	}
}

// chunkAnswer is what one query of a base's batch read (queryChunk): github, the implement App's
// client of the repository whose token the query was made with, which a CONFLICTING answer's base
// rules are read with too (applyMergeability); answers, each pull request GitHub answered, by
// number; unanswered, GitHub's word on each it did not; readAt, the moment the answer was in hand,
// on the ladders' clock (ladderClock); and, for a query that failed, whether it was never sent
// because the token could not be minted (unminted) or ran out of GitHub's time (timedOut,
// queryTimedOut).
// A context read can leave the count answer usable but stop the batch on an installation limit
// or a mint failure.
type chunkAnswer struct {
	github            githubrest.Client
	answers           map[int]githubPullRequest
	unanswered        map[int]string
	readAt            time.Time
	unminted          bool
	timedOut          bool
	contextMintFailed bool
	contextRetryAfter time.Duration
}

// runMergeStateQuery mints inside the installation's gate: a rate-limit hold can outlast a
// token minted while waiting. The token cache makes each mint cheap.
// A cold mint has the same timeout as a query, so it cannot hold the gate longer than a read.
func (w *workflowRuntime) runMergeStateQuery(ctx context.Context, repo ghrepo.Repository, read func(context.Context, githubrest.Client) error) (github githubrest.Client, mintFailed bool, err error) {
	err = w.queryGate(implementScope(repo)).run(ctx, func() error {
		minting, cancelMint := context.WithTimeout(ctx, issueRead)
		var mintErr error
		github, mintErr = implementClient(minting, w.tokens, w.githubAPI, repo)
		cancelMint()
		if mintErr != nil {
			mintFailed = true
			return mintErr
		}
		bounded, cancel := context.WithTimeout(ctx, issueRead)
		defer cancel()
		query := githubrest.Client{Token: github.Token, API: githubrest.GraphQLEndpoint(w.githubAPI)}
		return read(bounded, query)
	})
	return github, mintFailed, err
}

// queryChunk reads merge state for the base's batch and for a single pull request. A GraphQL
// field error leaves that pull request's review count and checks unread, not the rest of the
// batch. If expectedHead is set, a single pull request read may refine only that head.
func (w *workflowRuntime) queryChunk(ctx context.Context, repo ghrepo.Repository, numbers []int, expectedHead string) (chunkAnswer, error) {
	var got chunkAnswer
	var took time.Duration
	var answer struct {
		Repository map[string]*graphQLPull `json:"repository"`
	}
	github, mintFailed, err := w.runMergeStateQuery(ctx, repo, func(bounded context.Context, query githubrest.Client) error {
		sent := time.Now()
		err := query.GraphQL(bounded, chunkQuery(numbers), map[string]any{"owner": repo.Owner(), "name": repo.Name()}, &answer)
		took = time.Since(sent)
		got.readAt = w.ladderClock().Now().UTC()
		return err
	})
	got.github = github
	if mintFailed {
		got.unminted = true
		return got, err
	}
	var partial githubrest.GraphQLErrors
	if err != nil && !(errors.As(err, &partial) && answer.Repository != nil) {
		got.timedOut = queryTimedOut(err, took)
		return got, fmt.Errorf("read pull requests %v of %s: %w", numbers, repo, err)
	}
	if answer.Repository == nil {
		return got, fmt.Errorf("read pull requests %v of %s: GitHub answered no repository", numbers, repo)
	}
	got.answers = make(map[int]githubPullRequest, len(numbers))
	got.unanswered = map[int]string{}
	for _, number := range numbers {
		alias := pullAlias(number)
		node := answer.Repository[alias]
		for _, entry := range partial {
			if len(entry.Path) < 2 || entry.Path[1] != alias {
				continue
			}
			if node == nil {
				got.unanswered[number] = entry.Message
			} else if len(entry.Path) > 2 {
				node.ReviewRequests, node.Commits.Nodes = nil, nil
			}
		}
		if node == nil {
			if _, named := got.unanswered[number]; !named {
				got.unanswered[number] = "no answer"
			}
			continue
		}
		checkState := node.headChecksFromCounts()
		// Conflict recovery uses the full counts, including checks the review wait leaves out.
		if checkState == record.HeadChecksRunning && node.State == "OPEN" &&
			node.MergeStateStatus == "BLOCKED" && node.Mergeable == "MERGEABLE" &&
			(expectedHead == "" || node.HeadRefOid == expectedHead) {
			checkState = record.HeadChecksUnread
			if !got.contextMintFailed && got.contextRetryAfter == 0 && ctx.Err() == nil {
				checks, mintFailed, err := w.readHeadContexts(ctx, repo, node.HeadRefOid)
				checkState = checks
				if err != nil {
					got.contextMintFailed = mintFailed
					got.contextRetryAfter, _ = githubrest.RetryAfter(err)
					if ctx.Err() == nil {
						w.log.Warn("github: could not read the head's check contexts", "repo", repo, "pullRequest", number, "head", node.HeadRefOid, "error", err)
					}
				}
			}
		}
		got.answers[number] = node.githubPullRequest(checkState)
	}
	return got, nil
}
