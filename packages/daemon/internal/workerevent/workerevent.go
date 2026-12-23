// Package workerevent is the worker lane's one event type: what the supervising machine and the
// store hand the outbox, and what a worker lane row carries and publishes on
// notifications.legion.<token>.worker (legionWorkerMessage in packages/contracts). It is a leaf,
// as internal/stateevent is for the state lane, so the machine, the store and the outbox's record
// share it without one owning the others' wire shape.
package workerevent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// The kinds of a worker event.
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
	// Tick is the daemon's own beat on its worker lane, every tick period, which names no issue,
	// role or session: StateSeq, the highest state-lane sequence the outbox has published for the
	// project, so a reader tells a stopped daemon or a stuck state lane from a quiet project.
	Tick = "tick"
)

// The outcomes of a prompt_result whose send was written and left unanswered: timeout from
// runtime.ErrPromptUnanswered, closed from runtime.ErrPromptWritten. Both read unknown until a
// prompt_confirmed or a refusal names the send.
const (
	Timeout = "timeout"
	Closed  = "closed"
)

// The Start of a launch: a session the claim held none before, or one after the session the
// claim held (Event.Resumes names it).
const (
	StartFresh  = "fresh"
	StartResume = "resume"
)

// Event is one event of the worker lane: the fields its kind carries, the rest empty. A prompt's
// four kinds name its delivery and its send (runtime.Send), and a reader pairs them by the send:
// one delivery can be sent more than once. It is written by MarshalJSON, in each kind's shape;
// the tags are what a reader decodes it by.
type Event struct {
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

// TextDigest is a notice's or a send-back's text_sha256: the lowercase hex SHA-256 of the exact
// text sent, which lets a reader tell texts apart and match a text it holds without the lane
// carrying the text.
func TextDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// MarshalJSON writes each kind's fields and no other, a launch's model and a release's pod
// even when empty, as the contract's per-kind shapes read them.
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
