package dispatch

// This file holds the daemon's read of the merge window's per-issue receipts
// (dispatch://INFRA-6597): GET /api/v1/projects/{key}/merge-window/issue-waits, which the whole
// state shows beside the daemon's own facts (internal/api's state route). The read is display
// only. Nothing of the workflow reads it, so it is no method of Client.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MergeWaitsCurrent and MergeWaitsUnknown are the two states of an issue's receipt
// (IssueMergeWaits.State). Only a current receipt says what the issue waits on. An unknown one
// says nothing about it, and Unknown says why: the issue has no receipt, no attributed open pull
// request, or a receipt of another head or of other merge_after links than it has now.
const (
	MergeWaitsCurrent = "current"
	MergeWaitsUnknown = "unknown"
)

// ProjectMergeWaits is the merge window's receipts of one project as Dispatch reads them: every
// open issue of the project that holds a merge_after link or has a receipt, by issue key. Issues is
// never nil in a read, so an empty list is a project with no such issue and never a failed read.
type ProjectMergeWaits struct {
	Project string
	Issues  []IssueMergeWaits
}

// IssueMergeWaits is one issue's receipt as Dispatch reads it: its state (MergeWaitsCurrent or
// MergeWaitsUnknown), why an unknown one is unknown, the receipt's repository, head, check run,
// sequence and posting time where it has one, what the issue waits on (never nil, and empty for an
// unknown receipt), and the rank it inherited from the issues that lent it theirs (nil for none).
type IssueMergeWaits struct {
	Issue         string
	State         string
	Unknown       string
	Repo          string
	HeadSHA       string
	CheckRunID    int64
	ReceiptSeq    int64
	PostedAt      *time.Time
	Waits         []MergeWait
	InheritedRank *InheritedRank
}

// MergeWait is one predecessor an issue waits on before it merges, and why (Dispatch's
// MergeWait* reasons, such as `order_pending`). The client keeps the reason as Dispatch writes it,
// so a reason a later Dispatch adds is shown rather than refused.
type MergeWait struct {
	Predecessor string
	Reason      string
}

// InheritedRank is the merge rank an issue holds from other issues: the ranks, and the issues that
// lent them.
type InheritedRank struct {
	Ranks  []string
	LentBy []string
}

// ProjectMergeWaits reads GET /api/v1/projects/{key}/merge-window/issue-waits. A Dispatch without
// the route, and one that does not show the project, answers 404, which Missing reports. A body
// that is not the route's shape is an error naming what is wrong, and never a value: a reader must
// never take a body it could not read for a project whose issues wait on nothing.
func (c *HTTPClient) ProjectMergeWaits(ctx context.Context, project string) (ProjectMergeWaits, error) {
	route := "/api/v1/projects/" + url.PathEscape(project) + "/merge-window/issue-waits"
	var response projectMergeWaitsResponse
	if err := c.request(ctx, http.MethodGet, route, nil, &response); err != nil {
		return ProjectMergeWaits{}, err
	}
	waits, err := response.read(project)
	if err != nil {
		return ProjectMergeWaits{}, fmt.Errorf("read Dispatch GET %s: %w", route, err)
	}
	return waits, nil
}

// projectMergeWaitsResponse is the route's body as it is decoded. Every member the shape requires
// is a pointer, so read can tell a member Dispatch left out, or wrote null, from one it wrote empty.
type projectMergeWaitsResponse struct {
	Project *string                    `json:"project"`
	Issues  *[]issueMergeWaitsResponse `json:"issues"`
}

type issueMergeWaitsResponse struct {
	Issue         string                 `json:"issue"`
	State         string                 `json:"state"`
	Unknown       string                 `json:"unknown"`
	Repo          string                 `json:"repo"`
	HeadSHA       string                 `json:"head_sha"`
	CheckRunID    int64                  `json:"check_run_id"`
	ReceiptSeq    int64                  `json:"receipt_seq"`
	PostedAt      *time.Time             `json:"posted_at"`
	Waits         *[]mergeWaitResponse   `json:"waits"`
	InheritedRank *inheritedRankResponse `json:"inherited_rank"`
}

type mergeWaitResponse struct {
	Predecessor string `json:"predecessor"`
	Reason      string `json:"reason"`
}

type inheritedRankResponse struct {
	Ranks  *[]string `json:"ranks"`
	LentBy *[]string `json:"lent_by"`
}

// read is the body as the client answers it, for the read of project, or the first way it is not
// the route's shape.
func (r projectMergeWaitsResponse) read(project string) (ProjectMergeWaits, error) {
	if r.Project == nil || *r.Project == "" {
		return ProjectMergeWaits{}, errors.New("the body names no project")
	}
	// The route answers the project's key as Dispatch writes it, and the daemon's setting may
	// spell it in another case.
	if !strings.EqualFold(*r.Project, project) {
		return ProjectMergeWaits{}, fmt.Errorf("the body is of project %s, not %s", *r.Project, project)
	}
	if r.Issues == nil {
		return ProjectMergeWaits{}, errors.New("the body holds no issues list")
	}
	issues := make([]IssueMergeWaits, len(*r.Issues))
	for i, issue := range *r.Issues {
		read, err := issue.read()
		if err != nil {
			return ProjectMergeWaits{}, fmt.Errorf("issue %d (%q) of the body: %w", i, issue.Issue, err)
		}
		issues[i] = read
	}
	return ProjectMergeWaits{Project: *r.Project, Issues: issues}, nil
}

func (r issueMergeWaitsResponse) read() (IssueMergeWaits, error) {
	if r.Issue == "" {
		return IssueMergeWaits{}, errors.New("it names no issue key")
	}
	switch r.State {
	case MergeWaitsCurrent, MergeWaitsUnknown:
	case "":
		return IssueMergeWaits{}, errors.New("it has no state")
	default:
		return IssueMergeWaits{}, fmt.Errorf("its state %q is neither %s nor %s", r.State, MergeWaitsCurrent, MergeWaitsUnknown)
	}
	if r.Waits == nil {
		return IssueMergeWaits{}, errors.New("it has no waits list")
	}
	// An unknown receipt says nothing of what the issue waits on, so the route answers it with
	// why and no wait; one that names a wait could be read as the issue's waits.
	if r.State == MergeWaitsUnknown && (r.Unknown == "" || len(*r.Waits) != 0) {
		return IssueMergeWaits{}, fmt.Errorf("its state is unknown with reason %q and %d waits, want a reason and no wait", r.Unknown, len(*r.Waits))
	}
	waits := make([]MergeWait, len(*r.Waits))
	for i, wait := range *r.Waits {
		if wait.Predecessor == "" || wait.Reason == "" {
			return IssueMergeWaits{}, fmt.Errorf("wait %d names predecessor %q and reason %q, want both", i, wait.Predecessor, wait.Reason)
		}
		waits[i] = MergeWait(wait)
	}
	read := IssueMergeWaits{Issue: r.Issue, State: r.State, Unknown: r.Unknown, Repo: r.Repo, HeadSHA: r.HeadSHA,
		CheckRunID: r.CheckRunID, ReceiptSeq: r.ReceiptSeq, PostedAt: r.PostedAt, Waits: waits}
	if rank := r.InheritedRank; rank != nil {
		if rank.Ranks == nil || rank.LentBy == nil {
			return IssueMergeWaits{}, errors.New("its inherited rank lacks its ranks or its lent_by list")
		}
		read.InheritedRank = &InheritedRank{Ranks: *rank.Ranks, LentBy: *rank.LentBy}
	}
	return read, nil
}
