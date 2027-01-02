// Package projects holds the public JSON shapes of Dispatch's projects.
package projects

import "time"

// Patch is the part of a change of a project that Legion's daemon sends, without the member actor,
// which names its writer.
type Patch struct {
	// kept for one release: steps-write-admits
	GatedSteps *[]string `json:"gated_steps,omitempty" nullable:"true" enum:"decisions,criteria,spec"`
}

// AccessAnswer is who may see one project, as the secrets broker reads it: the project's owner and
// visibility, the person's member kind, whether that person sees the project at a browser, and the
// project's Slack channels. It names no repositories: GitHub events carry no project, so no reader
// needs a project's repositories.
type AccessAnswer struct {
	Project                string     `json:"project"`
	Visibility             string     `json:"visibility" enum:"public,private"`
	Owner                  string     `json:"owner"`
	Person                 string     `json:"person"`
	MemberKind             string     `json:"member_kind" enum:"full,restricted,none"`
	Visible                bool       `json:"visible"`
	SlackChannels          []string   `json:"slack_channels"`
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
	Holder                 *bool      `json:"holder,omitempty"`
}

// PersonAnswer is one person's member kind, as AccessAnswer spells it. AsOf is the database time of
// the read the answer rests on. Held is whether Dispatch holds the person's personal tokens and
// broker credentials until they sign in again: the route answers false, since this Dispatch holds no
// person's. NotHeldUntil, when an answer that is not held stops being served under IAP identity, is
// left absent.
type PersonAnswer struct {
	Person       string     `json:"person"`
	MemberKind   string     `json:"member_kind" enum:"full,restricted,none"`
	Holder       *bool      `json:"holder,omitempty"`
	Held         *bool      `json:"held,omitempty"`
	AsOf         time.Time  `json:"as_of"`
	NotHeldUntil *time.Time `json:"not_held_until,omitempty"`
}
