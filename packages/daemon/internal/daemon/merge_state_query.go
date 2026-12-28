package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/envoy/checknames"
)

const queryTimeoutNear = 9 * time.Second

func queryTimedOut(err error, took time.Duration) bool {
	if err == nil {
		return false
	}
	if after, _ := githubrest.RetryAfter(err); after > 0 {
		return false
	}
	return took >= queryTimeoutNear || errors.Is(err, context.DeadlineExceeded) || githubrest.NamesTimeout(err)
}

const baseReadChunk = 5

func (w *workflowRuntime) chunkSize() int {
	if w.baseChunk > 0 {
		return w.baseChunk
	}
	return baseReadChunk
}

const pullRequestFields = "number state headRefOid headRefName baseRefName baseRefOid updatedAt closedAt body baseRepository { nameWithOwner } mergeCommit { oid } mergedAt mergeable mergeStateStatus " +
	"reviewRequests { totalCount } commits(last: 1) { nodes { commit { oid statusCheckRollup { " +
	"contexts(first: 0) { checkRunCountsByState { state count } statusContextCountsByState { state count } } } } } }"

func chunkQuery(numbers []int) string {
	var query strings.Builder
	query.WriteString("query($owner: String!, $name: String!) {\n  repository(owner: $owner, name: $name) {\n")
	for _, number := range numbers {
		fmt.Fprintf(&query, "    %s: pullRequest(number: %d) { %s }\n", pullAlias(number), number, pullRequestFields)
	}
	query.WriteString("  }\n}")
	return query.String()
}

func pullAlias(number int) string {
	return "p" + strconv.Itoa(number)
}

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

type stateCount struct {
	State string `json:"state"`
	Count int    `json:"count"`
}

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
