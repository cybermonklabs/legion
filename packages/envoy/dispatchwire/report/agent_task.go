package report

// AgentTaskQuery names launches whose reports are on their way to Dispatch.
type AgentTaskQuery struct {
	Reported []string `query:"reported"`
}

// TaskLaunchTaken is the conflict response when the session's newest launch was taken.
type TaskLaunchTaken struct {
	Code    string `json:"code"`
	Error   string `json:"error"`
	Attempt string `json:"attempt"`
	Launch  int64  `json:"launch"`
}
