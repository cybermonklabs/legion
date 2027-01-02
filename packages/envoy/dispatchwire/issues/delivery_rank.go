package issues

import "time"

// DeliveryRankRule says in the descriptions of the calls how the delivery rank of an issue is made.
const DeliveryRankRule = "An issue's own rank is its board rank in byte order, then its creation time, then its key; no priority and no project orders it. Its rank is the highest of its own and the rank of each issue that it blocks through unfinished blocked_by links of any project, and two issues of one rank order by their own ranks."

// DeliveryRankMaxIssues is how many issues one request of a delivery rank names at most.
const DeliveryRankMaxIssues = 2000

// DeliveryRankRequest names the issues of a project that a daemon's admission orders.
type DeliveryRankRequest struct {
	Returned []string `json:"returned" required:"true" nullable:"false"`
	Starting []string `json:"starting" required:"true" nullable:"false"`
	Holding  []string `json:"holding,omitempty" nullable:"false"`
	Waiting  []string `json:"waiting,omitempty" nullable:"false"`
}

// DeliveryRankDecision is the order of a project's issues at one reading.
type DeliveryRankDecision struct {
	Project      string       `json:"project"`
	Setting      string       `json:"rank_order" enum:"board_rank_alone"`
	Bands        []RankBand   `json:"bands" nullable:"false"`
	First        *string      `json:"first"`
	Holders      []RankHolder `json:"holders" nullable:"false"`
	ReadSet      RankReadSet  `json:"read_set"`
	Revisions    *RankReadSet `json:"rank_revisions,omitempty"`
	HiddenInputs bool         `json:"hidden_inputs"`
	ReadAt       time.Time    `json:"read_at"`
}

// DeliveryRankUnread answers a request whose order Dispatch could not read.
type DeliveryRankUnread struct {
	Project string     `json:"project"`
	Unread  RankUnread `json:"unread"`
	ReadAt  time.Time  `json:"read_at"`
}

// RankBand holds the issues of one band, each list in rank order.
type RankBand struct {
	Band     string   `json:"band" enum:"all"`
	Returned []string `json:"returned" nullable:"false"`
	Starting []string `json:"starting" nullable:"false"`
}

// RankHolder is an issue that holds a slot.
type RankHolder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

// RankReadSet names the sequence of each issue and each project that an order was read at.
type RankReadSet struct {
	Issues   map[string]int64 `json:"issues" nullable:"false"`
	Projects map[string]int64 `json:"projects" nullable:"false"`
}

// RankUnread says why Dispatch read no order.
type RankUnread struct {
	Code   string `json:"code" enum:"RANK_BOUND,RANK_INPUT_MISSING"`
	Reason string `json:"reason"`
}

// ProjectWork is the order in which the issues of a project start, or the rank of each issue where
// Dispatch can read no order.
type ProjectWork struct {
	Project  string      `json:"project"`
	Revision int64       `json:"revision"`
	Keys     []string    `json:"keys,omitzero" nullable:"false" description:"The issues that may run, in the order in which they start."`
	Unread   *RankUnread `json:"unread,omitempty" description:"Why the order cannot be read."`
	Ranks    *OpenRanks  `json:"ranks,omitempty" description:"Without an order: the rank of each issue that is not done, for a caller that may ask for ranks."`
}

// OpenRanks is the delivery rank of each issue of a project that is not done. Order holds the issues
// whose rank Dispatch read, as they start, and Unread holds the others, by key: each open issue stands
// in one of the two, once. ReadSet and Revisions say what the ranks were read from, as they do in a
// DeliveryRankDecision.
type OpenRanks struct {
	Order     []PlacedIssue `json:"order" nullable:"false"`
	Unread    []UnreadIssue `json:"unread" nullable:"false"`
	ReadSet   RankReadSet   `json:"read_set"`
	Revisions RankReadSet   `json:"rank_revisions"`
}

// PlacedIssue is an issue of OpenRanks and the place of its rank among theirs, the highest 1. An
// order gives a place at one rank to an issue that is started before one that waits, so Order can
// differ from the order of Rank.
type PlacedIssue struct {
	Issue string `json:"issue"`
	Rank  int    `json:"rank"`
}

// UnreadIssue is an issue of OpenRanks whose rank Dispatch did not read, and why: its own read was
// refused, or that of the last group of issues that it was read with, where Dispatch stopped there.
type UnreadIssue struct {
	Issue      string `json:"issue"`
	RankUnread `dispatch:"private"`
}
