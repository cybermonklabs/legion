package writerhold

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A restored stream that the command then writes to holds its reading right after the restore
// (the archive's) plus its writes, less the writes that replaced a key the archive holds: a KV put
// to a key already there raises last_seq by one and leaves the message count as it was, as
// `buckets create`'s sentinel does when it replaces the archive's. So for a restored stream
// last_seq is that reading's plus Writes, and the message count that reading's plus Writes less
// Replaced. A restore followed by one new key and one replaced key passes; the same with the
// message count off by one is refused naming both counts. Control: a rule of message count =
// archive's plus Writes, which refuses the first case.
func TestThePostcheckAccountsARestoredStreamsReplacedKeys(t *testing.T) {
	archive := ArchiveState{LastSeq: 10, Messages: 8}
	was := StreamReading{Name: "KV_envoy_roles", Created: time.Unix(1, 0), LastSeq: 10, Messages: 8}
	change := Change{Kind: ChangeRestored, Writes: 2, Replaced: 1, Archive: archive, Restored: archive}

	now := StreamReading{Name: "KV_envoy_roles", Created: time.Unix(2, 0), LastSeq: 12, Messages: 9}
	require.NoError(t, compare(now.Name, was, now, change), "a restore, one new key and one replaced key")

	now.Messages = 10
	err := compare(now.Name, was, now, change)
	var refused *Refusal
	require.ErrorAs(t, err, &refused, "a message count off by one")
	require.ErrorContains(t, err, "holds 10 messages")
	require.ErrorContains(t, err, "1 replaced")
	require.ErrorContains(t, err, "is 9")
}

// A command that states more replaced keys than writes to a stream is refused before any stream is
// read: a replaced key is one of the writes. Control: a postcheck with no Replaced to check.
func TestThePostcheckRefusesMoreReplacedKeysThanWrites(t *testing.T) {
	step1 := []StreamReading{{Name: "KV_envoy_roles", Created: time.Unix(1, 0), LastSeq: 10, Messages: 8}}
	changes := map[string]Change{"KV_envoy_roles": {Kind: ChangeRestored, Writes: 1, Replaced: 2, Archive: ArchiveState{LastSeq: 10, Messages: 8}, Restored: ArchiveState{LastSeq: 10, Messages: 8}}}
	_, err := Postcheck(context.Background(), nil, step1, changes)
	var refused *Refusal
	require.ErrorAs(t, err, &refused)
	require.ErrorContains(t, err, "2 replaced")
	require.ErrorContains(t, err, "1 writes")
}

// A kept stream that the command writes to accounts for replaced keys in the same way: a first
// barrier put on a bucket without hold.barrier adds 1 message and advances last_seq by 1
// (Writes 1, Replaced 0), while a put replacing an existing hold.barrier leaves messages unchanged
// and advances last_seq by 1 (Writes 1, Replaced 1).
func TestThePostcheckAccountsAKeptStreamsReplacedKeys(t *testing.T) {
	was := StreamReading{Name: "KV_envoy_session_consumers", Created: time.Unix(1, 0), LastSeq: 10, Messages: 8}

	first := StreamReading{Name: "KV_envoy_session_consumers", Created: time.Unix(1, 0), LastSeq: 11, Messages: 9}
	require.NoError(t, compare(first.Name, was, first, Change{Kind: ChangeKept, Writes: 1, Replaced: 0}), "first barrier put adds 1 message")

	replaced := StreamReading{Name: "KV_envoy_session_consumers", Created: time.Unix(1, 0), LastSeq: 11, Messages: 8}
	require.NoError(t, compare(replaced.Name, was, replaced, Change{Kind: ChangeKept, Writes: 1, Replaced: 1}), "replacing barrier put leaves messages unchanged")

	err := compare(replaced.Name, was, replaced, Change{Kind: ChangeKept, Writes: 1, Replaced: 0})
	var refused *Refusal
	require.ErrorAs(t, err, &refused, "replacing barrier put miscounted as a new key")
	require.ErrorContains(t, err, "holds 8 messages")
	require.ErrorContains(t, err, "0 replaced")
	require.ErrorContains(t, err, "is 9")
}
