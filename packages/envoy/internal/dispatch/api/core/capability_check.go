package core

type CapabilityStepAnswer struct {
	Method  string     `json:"method"`
	Route   string     `json:"route"`
	Path    string     `json:"path,omitempty"`
	Verdict string     `json:"verdict" enum:"allowed,denied,at-call"`
	Code    string     `json:"code,omitempty"`
	Reason  StepReason `json:"reason,omitempty" enum:"TARGET_NOT_READABLE,INPUT_REFUSED,INPUT_NOT_RESOLVED,RULE_AT_CALL"`
	Input   string     `json:"input,omitempty"`
	Message string     `json:"message,omitempty"`
}
