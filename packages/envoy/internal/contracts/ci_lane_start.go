package contracts

// GithubLaneStartCoverKind is the CI-lane kind of the backfill's answer that one of its reads, made
// after the lane's first start, covered a head of the start set (INFRA-7179 spec v23): the head's
// check runs, suites and workflow runs, and its status list to the list's end within 10 pages. The
// backfill publishes it on the head's repair subject, reason RepairColdStart, after every other
// answer of that read is stored; its body is a LaneStartCover, and ObjectName and HeadSHA name the
// head's commit.
const GithubLaneStartCoverKind = "lane_start_cover"

// LaneStartCover is a lane_start_cover answer's body. Complete says the read covered the head whole:
// every list read to its end (the status list within 10 pages), no page refused or failed.
// Components are the message ids (RepairMessageID) of every answer that read published for the
// head, in publish order: the intake clears the head's lane-start mark only once each is applied.
type LaneStartCover struct {
	Complete   bool     `json:"complete"`
	Components []string `json:"components"`
}
