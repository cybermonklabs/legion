package supervise

type WorkerEvent struct {
	Kind    string `json:"kind"`
	Issue   string `json:"issue"`
	Role    string `json:"role"`
	Session string `json:"session"`
	Model   string `json:"model,omitempty"`
	Release string `json:"release,omitempty"`
	Image   string `json:"image,omitempty"`
	Start   string `json:"start,omitempty"`
	Resumes string `json:"resumes,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Pod     string `json:"pod,omitempty"`
}

func (d Delivery) promptReason() string {
	reason := "task (reason not recorded)"
	switch {
	case d.Reason != "":
		reason = d.Reason
	case d.Relaunch():
		reason = "relaunch after process end"
	case d.RetroWake():
		reason = "retro finding"
	case d.NewsOnly:
		reason = "approved design news"
	case len(d.Resume) > 0:
		reason = "answer to a person's decision"
	case d.CheckLook.Look > 0:
		reason = "production check"
	case d.RetroRun != 0:
		reason = "retro"
	case d.Phase != "":
		reason = string(d.Phase) + " phase task"
	}
	switch {
	case d.ProviderErrorRetries > 0:
		return "provider-error retry of " + reason
	case d.Interrupted:
		return "interrupted " + reason
	case d.Prompted:
		return "retry of " + reason
	}
	return reason
}
