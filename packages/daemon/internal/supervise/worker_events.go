package supervise

type WorkerEvent struct {
	Kind       string `json:"kind"`
	Issue      string `json:"issue"`
	Role       string `json:"role"`
	Session    string `json:"session"`
	Model      string `json:"model,omitempty"`
	Release    string `json:"release,omitempty"`
	Image      string `json:"image,omitempty"`
	Start      string `json:"start,omitempty"`
	Resumes    string `json:"resumes,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Outcome    string `json:"outcome,omitempty"`
	Pod        string `json:"pod,omitempty"`
	Generation uint64 `json:"-"`
}
