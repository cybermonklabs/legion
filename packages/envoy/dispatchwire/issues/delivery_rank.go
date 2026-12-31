package issues

import "time"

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

// ProjectRankOrderAnswer is the order of a project's issues at one revision of the project.
type ProjectRankOrderAnswer struct {
	Project  string   `json:"project"`
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys" nullable:"false"`
}

// ProjectRankOrderUnread answers for a project whose order Dispatch could not read.
type ProjectRankOrderUnread struct {
	Project  string     `json:"project"`
	Revision int64      `json:"revision"`
	Unread   RankUnread `json:"unread"`
}
