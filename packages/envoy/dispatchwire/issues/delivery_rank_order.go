package issues

import "time"

// DeliveryRankOrderRequest names the issues of any projects whose delivery rank POST
// /api/v2/delivery-rank reads, each a valid issue key, once.
type DeliveryRankOrderRequest struct {
	Issues []string `json:"issues" required:"true" nullable:"false"`
}

// DeliveryRankOrder is the delivery rank of the named issues at one reading, highest first, with
// the stack lending that moves them.
type DeliveryRankOrder struct {
	Order        []OrderEntry   `json:"order" nullable:"false"`
	StackLending []StackLending `json:"stack_lending" nullable:"false"`
	ReadAt       time.Time      `json:"read_at"`
}

// DeliveryRankOrderUnread answers a delivery-rank request whose order Dispatch could not read.
type DeliveryRankOrderUnread struct {
	Unread RankUnread `json:"unread"`
	ReadAt time.Time  `json:"read_at"`
}

// OrderEntry is one issue of a delivery-rank order: whether its rank is another issue's own
// rank, that source, the path of blocked_by links from the source to it, the unfinished dependents
// that can move its rank and the done issues at the edge of those links.
type OrderEntry struct {
	Issue        string     `json:"issue"`
	Inherits     bool       `json:"inherits"`
	RankSource   string     `json:"rank_source,omitempty"`
	RankChain    []RankLink `json:"rank_chain" nullable:"false"`
	RankInputs   []string   `json:"rank_inputs" nullable:"false"`
	DoneBoundary []string   `json:"done_boundary" nullable:"false"`
}

// RankLink is one blocked_by link of a rank chain.
type RankLink struct {
	Issue     string `json:"issue"`
	BlockedBy string `json:"blocked_by"`
}

// StackLending is a pull request of an issue whose stack lends it the place of a lender's pull
// request until PassAt.
type StackLending struct {
	Issue             string         `json:"issue" nullable:"false"`
	PullRequest       PullRequestRef `json:"pull_request" nullable:"false"`
	Lender            string         `json:"lender" nullable:"false"`
	LenderPullRequest PullRequestRef `json:"lender_pull_request" nullable:"false"`
	Stack             StackRef       `json:"stack" nullable:"false"`
	PassAt            time.Time      `json:"pass_at" nullable:"false"`
}

// PullRequestRef names a pull request by its repository and number.
type PullRequestRef struct {
	Repository string `json:"repository" nullable:"false"`
	Number     int    `json:"number" nullable:"false"`
}

// StackRef names a stack by the repository and number of its pull request and its trunk.
type StackRef struct {
	Repository string `json:"repository" nullable:"false"`
	Number     int    `json:"number" nullable:"false"`
	Trunk      string `json:"trunk" nullable:"false"`
}
