//go:build testhooks

package apitest

type OutsideApprovalAnswer struct {
	Ask        *OutsideAsk `json:"ask"`
	ArtifactID string      `json:"artifact_id"`
	Version    int         `json:"version"`
	Approval   struct {
		State         string        `json:"state"`
		LatestVersion int           `json:"latest_version"`
		AskID         string        `json:"ask_id"`
		WaitingOn     string        `json:"waiting_on"`
		RequestedBy   *OutsideActor `json:"requested_by"`
	} `json:"approval"`
	Coverage []string `json:"coverage"`
}

func ApprovalRequestsAt(version, document string) string {
	return "/api/" + version + "/artifacts/" + document + "/approval-requests"
}
