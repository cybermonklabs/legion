package contracts

const GithubLaneStartCoverKind = "lane_start_cover"

type LaneStartCover struct {
	Activation int64    `json:"activation"`
	Complete   bool     `json:"complete"`
	Components []string `json:"components"`
}
