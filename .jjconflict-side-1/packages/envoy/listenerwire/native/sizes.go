package native

import (
	"fmt"
	"math/bits"
)

// The encoded maxima of the records, which the provisioning sizes the native stores by. Each text
// field of a record is bounded and holds no control character, and the codecs write JSON with no
// HTML escape, so a text field's JSON is at most twice its bytes and two quotes: a quote and a
// backslash are each written as two bytes. A session id holds none of them (sessionIDPattern), so
// its JSON is its bytes and two quotes. sizes_test.go encodes the maximal record of each and holds
// the constant to its length.

// PresenceMaxBytes is the encoded maximum of a presence (EncodePresence): the session id at
// NativeSessionIDMaxBytes, every other text field at its Presence*MaxBytes bound, each byte one
// JSON writes as two, a client instance id (so instance_missing is false), PresenceCapabilitiesMax
// capability words of PresenceCapabilityMaxBytes, and a tmux place at every bound, zoomed false,
// its indexes at PresenceTmuxIndexMax and its layout at PresenceTmuxLayoutMaxBytes.
const PresenceMaxBytes = 22200

// PositionMaxBytes is the encoded maximum of a native position (EncodeNativePosition), above the
// legacy position's: both stream identities at StreamIDMaxBytes, the mailbox subject of a session
// id at NativeSessionIDMaxBytes, whose characters JSON writes as they are, a registration_stream
// of 64 hexadecimal characters, every sequence and count at JSONSequenceMax, an accounted_at with
// nine fractional digits, and the longest outcome, OutcomeRegistered.
const PositionMaxBytes = 2559

// TransferMaxBytes is the encoded maximum of a transfer state (EncodeTransfer), the most a
// transfer key's value in envoy_transfers holds, which the provisioning sizes that bucket's value
// limit by: the largest of the exported state maxima, TransferActivatedMaxBytes. Those are
// TransferCommittedMaxBytes, 41,880 bytes, the size with the session id at SubjectMaxBytes as a
// subject token, each byte written as JSON's longest escape, and the digests of TransferMaxTopics
// followed subjects; TransferActivatedMaxBytes, that and the role-side cut's field at
// TransferRoleCutMaxBytes, each byte written as two; and TransferOpenMaxBytes, five bytes fewer
// for the shorter state word. Their derivation is in packages/contracts'
// ENVOY_TRANSFER_COMMITTED_MAX_BYTES. A transfer's topic key holds a followed subject of at most
// SubjectMaxBytes.
const TransferMaxBytes = TransferActivatedMaxBytes

// presenceRoomFactor is how many times the live client instances the envoy_presence bucket holds
// room for: ten times the instances measured.
const presenceRoomFactor = 10

// PresenceBucketBytes is the size of the envoy_presence bucket for liveSessions live sessions,
// each with connectionsPerSession native hub connections: ten times the live client instances,
// each at PresenceMaxBytes. Its inputs are the delivery benchmark's reading of live sessions (T5)
// and its reading of native hub connections for each live session (T15). A key keeps one entry, and
// the bucket keeps an entry one hour after its last put, so an instance that stopped within the
// hour still holds its room; the factor of ten covers those and growth. A product past 2^64 - 1 is
// refused.
func PresenceBucketBytes(liveSessions, connectionsPerSession uint64) (uint64, error) {
	product := uint64(presenceRoomFactor)
	for _, factor := range []uint64{liveSessions, connectionsPerSession, PresenceMaxBytes} {
		high, low := bits.Mul64(product, factor)
		if high != 0 {
			return 0, fmt.Errorf("native: the presence bucket for %d live sessions of %d connections each is past 2^64 - 1 bytes", liveSessions, connectionsPerSession)
		}
		product = low
	}
	return product, nil
}
