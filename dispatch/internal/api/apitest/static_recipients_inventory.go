//go:build testhooks

package apitest

import (
	"strings"
)

// Delivered and refused leavers must match senderTestSessions; atCommitRoleHolder must
// match the holder claimedRole returns.
const (
	AtCommitRouted    = "session-routed"
	AtCommitEditor    = "session-editor"
	AtCommitDelivered = "s1"
	AtCommitRefused   = "s2"
)

type AtCommitAddressee struct {
	Kind, Id string
}

func (a AtCommitAddressee) String() string { return "(" + a.Kind + " " + a.Id + ")" }

func SessionAddressee(id string) AtCommitAddressee { return AtCommitAddressee{Kind: "session", Id: id} }

type AtCommitWrite struct {
	Event int64
	Want  map[AtCommitAddressee]string
}

func MentionLink(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return "[@" + role + "](dispatch://role/" + role + ")"
	}
	session := strings.TrimPrefix(target, "session:")
	return "[@" + session + "](dispatch://agent/" + session + ")"
}
