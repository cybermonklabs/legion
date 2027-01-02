package workerevent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

const (
	Launch          = "launch"
	Prompt          = "prompt"
	PromptResult    = "prompt_result"
	PromptConfirmed = "prompt_confirmed"
	PromptRefused   = "prompt_refused"
	Release         = "release"
	End             = "end"
	Notice          = "notice"
	SendBack        = "send_back"
	Tick            = "tick"
)

const (
	Timeout = "timeout"
	Closed  = "closed"
)

const (
	StartFresh  = "fresh"
	StartResume = "resume"
)

// TaskLaunchExecution is the durable outgoing observation for one Dispatch launch.
const TaskLaunchExecutionKind = "task_launch_execution"

type TaskLaunchExecution struct {
	SourceIssue string                 `json:"sourceIssue"`
	Attempt     string                 `json:"attempt"`
	Launch      uint64                 `json:"launch"`
	Execution   report.LaunchExecution `json:"execution"`
}

const NativeRetroExitCheckKind = "native_retro_exit_check"

type NativeRetroExitCheck struct {
	BindingID  string `json:"bindingID"`
	Generation uint64 `json:"generation"`
}

type Event struct {
	ID         string `json:"-"`
	Kind       string `json:"kind"`
	Issue      string `json:"issue"`
	Role       string `json:"role"`
	Session    string `json:"session"`
	Delivery   string `json:"delivery"`
	Send       string `json:"send"`
	Model      string `json:"model"`
	Release    string `json:"release"`
	Image      string `json:"image"`
	Start      string `json:"start"`
	Resumes    string `json:"resumes"`
	Reason     string `json:"reason"`
	Outcome    string `json:"outcome"`
	Pod        string `json:"pod"`
	Notice     string `json:"notice"`
	From       string `json:"from"`
	To         string `json:"to"`
	TextSHA256 string `json:"text_sha256"`
	StateSeq   int64  `json:"state_seq"`
}

func TextDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (e Event) MarshalJSON() ([]byte, error) {
	type identity struct {
		Kind    string `json:"kind"`
		Issue   string `json:"issue"`
		Role    string `json:"role"`
		Session string `json:"session"`
	}
	id := identity{e.Kind, e.Issue, e.Role, e.Session}
	switch e.Kind {
	case Launch:
		return json.Marshal(struct {
			identity
			Model   string `json:"model"`
			Release string `json:"release"`
			Image   string `json:"image,omitempty"`
			Start   string `json:"start"`
			Resumes string `json:"resumes,omitempty"`
		}{id, e.Model, e.Release, e.Image, e.Start, e.Resumes})
	case Prompt, PromptRefused:
		return json.Marshal(struct {
			identity
			Delivery string `json:"delivery"`
			Send     string `json:"send"`
			Reason   string `json:"reason"`
		}{id, e.Delivery, e.Send, e.Reason})
	case PromptResult:
		return json.Marshal(struct {
			identity
			Delivery string `json:"delivery"`
			Send     string `json:"send"`
			Outcome  string `json:"outcome"`
		}{id, e.Delivery, e.Send, e.Outcome})
	case PromptConfirmed:
		return json.Marshal(struct {
			identity
			Delivery string `json:"delivery"`
			Send     string `json:"send"`
		}{id, e.Delivery, e.Send})
	case Release:
		return json.Marshal(struct {
			identity
			Pod string `json:"pod"`
		}{id, e.Pod})
	case End:
		return json.Marshal(id)
	case Notice:
		return json.Marshal(struct {
			Kind       string `json:"kind"`
			Issue      string `json:"issue"`
			Role       string `json:"role"`
			Session    string `json:"session,omitempty"`
			Notice     string `json:"notice"`
			Reason     string `json:"reason"`
			TextSHA256 string `json:"text_sha256"`
		}{e.Kind, e.Issue, e.Role, e.Session, e.Notice, e.Reason, e.TextSHA256})
	case SendBack:
		return json.Marshal(struct {
			Kind       string `json:"kind"`
			Issue      string `json:"issue"`
			Role       string `json:"role"`
			From       string `json:"from"`
			To         string `json:"to"`
			Reason     string `json:"reason"`
			TextSHA256 string `json:"text_sha256"`
		}{e.Kind, e.Issue, e.Role, e.From, e.To, e.Reason, e.TextSHA256})
	case Tick:
		return json.Marshal(struct {
			Kind     string `json:"kind"`
			StateSeq int64  `json:"state_seq"`
		}{e.Kind, e.StateSeq})
	default:
		return json.Marshal(id)
	}
}
