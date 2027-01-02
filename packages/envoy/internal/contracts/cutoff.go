package contracts

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// CutoffGroup is a group of roles that moves from the listeners to the role service in one step.
type CutoffGroup string

const (
	CutoffSmall CutoffGroup = "small"
	CutoffRest  CutoffGroup = "rest"
)

const (
	cutoffWord       = "cutoff."
	keptCutoffPrefix = keptPrefix + cutoffWord
)

// KeptCutoffSubject is the subject of a cutoff in the notification stream: a message by which the stream
// refuses the late writes of a group that has moved.
func KeptCutoffSubject(group CutoffGroup, number uint64) string {
	return fmt.Sprintf("%s%s-%d", keptCutoffPrefix, group, number)
}

// RoleMailboxCutoffSubject is the subject of one message of a cutoff in a stream of role mail. Such a
// stream takes one message for each subject, so each message of a cutoff has a number of its own.
func RoleMailboxCutoffSubject(stream uint64, group CutoffGroup, number, message uint64) string {
	return fmt.Sprintf("%s%d", roleMailboxCutoff(stream, group, number), message)
}

// RoleMailboxCutoffs takes every message of every cutoff in a stream of role mail, after the stream's prefix.
const RoleMailboxCutoffs = cutoffWord + "*.n.*"

// RoleMailboxCutoffFilter takes every message of one cutoff in a stream of role mail, for the condition of
// a write.
func RoleMailboxCutoffFilter(stream uint64, group CutoffGroup, number uint64) string {
	return roleMailboxCutoff(stream, group, number) + "*"
}

func roleMailboxCutoff(stream uint64, group CutoffGroup, number uint64) string {
	return fmt.Sprintf("%s%d.%s%s-%d.n.", native.RoleMailboxPrefix, stream, cutoffWord, group, number)
}

// IsRoleMailboxCutoff says whether a message in a stream of role mail is one of a cutoff. A copy for a role
// that is called cutoff is none: its project stands between the number of the stream and the role.
func IsRoleMailboxCutoff(subject string) bool {
	rest, ok := strings.CutPrefix(subject, native.RoleMailboxPrefix)
	stream, after, found := strings.Cut(rest, ".")
	return ok && found && stream != "" && strings.Trim(stream, "0123456789") == "" && strings.HasPrefix(after, cutoffWord)
}

// CutoffKey is the key of a group's cutoff among the holder records of the listeners and among the leases
// of the role service. The record under it is an object with a whole number v, as each lease is: the role
// service takes any other value among the leases for a spoiled one, and deletes it.
func CutoffKey(group CutoffGroup) string { return fmt.Sprintf("%s%s-0", cutoffWord, group) }

// IsCutoffKey says whether a key of one of those two stores names a cutoff and not a role.
func IsCutoffKey(key string) bool { return strings.HasPrefix(key, cutoffWord) }
