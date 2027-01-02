package contracts

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// CutoffGroup is a group of roles that moves from the listeners to the role service in one step.
type CutoffGroup string

const (
	CutoffSmall CutoffGroup = "small"
	CutoffRest  CutoffGroup = "rest"
)

// RoleCutoffs is how many cutoffs a group has in the notification stream, and in each stream of role mail. A
// server lets one write at a time rest on a cutoff, so the roles of a group share several.
const RoleCutoffs = 4

const (
	cutoffWord       = "cutoff."
	keptCutoffPrefix = keptPrefix + cutoffWord
)

// RoleCutoffNumber is the cutoff on which the writes for a role rest in those streams. claimKey is the key of the
// role's holder record. Each writer and each mover computes it alike, or a late write passes the cutoff.
func RoleCutoffNumber(claimKey string) uint64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(claimKey))
	return hash.Sum64() % RoleCutoffs
}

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

// CutoffRecord is what the value under the name of a cutoff says. One that is not Ours was written by no mover, and
// counts as no cutoff. One that is Ours without a Number stands for the first move that no record of the group tells
// of any more.
type CutoffRecord struct {
	Ours   bool
	Number uint64
}

// CutoffValue is the value of the cutoff of the move with this number.
func CutoffValue(number uint64) []byte { return fmt.Appendf(nil, `{"v":1,"number":%d}`, number) }

// ReadCutoff reads the value under the name of a cutoff, in any of the four stores.
func ReadCutoff(value []byte) CutoffRecord {
	var fields map[string]json.RawMessage
	var form int64
	if json.Unmarshal(value, &fields) != nil || !wholeNumber(fields["v"], &form) {
		return CutoffRecord{}
	}
	record := CutoffRecord{Ours: true}
	wholeNumber(fields["number"], &record.Number)
	return record
}

func wholeNumber[N int64 | uint64](value json.RawMessage, into *N) bool {
	return len(value) > 0 && string(value) != "null" && json.Unmarshal(value, into) == nil
}
