package contextstate

import (
	"crypto/sha256"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// A source's header. nats-server v2.15.4 writes Nats-Stream-Source on each message a source stores
// (server/stream.go, genSourceHeader), and refuses it on every publish that is not a source's: the
// first field of the source's index name, the origin sequence, the source's filters and its
// transforms, the origin subject and the origin stream's identity, separated by spaces. The first
// field (composeIName) is the origin stream's name, then ":" and the hash of the source's external
// API prefix for a source in another account or domain, then ":C=" and the hash of its consumer's
// name for a source through a durable consumer.

const (
	// sourceHashDigits and sourceHashBytes are nats-server's getHash (server/events.go): a
	// base-62 digit of each of the first eight bytes of the SHA-256 of a name.
	sourceHashDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	sourceHashBytes  = 8
	// chargedHash stands for each hash of a charged header, whose length alone counts.
	chargedHash = "00000000"
	// headSourceFilters and headSourceDestinations are the two subject transforms of the bucket's
	// source in ENVOY_NOTIFICATIONS, each head key to its head subject and h.sync to the sync
	// subject, joined as the server joins them into the source's index name.
	headSourceFilters      = "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*\f" + native.ContextSyncKeySubject
	headSourceDestinations = native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}\f" + native.ContextSyncSubject
)

// SourceHash is nats-server's getHash of name, the 8 characters by which a Nats-Stream-Source
// header names a source's external API prefix and its consumer.
func SourceHash(name string) string {
	sum := sha256.Sum256([]byte(name))
	var hash [sourceHashBytes]byte
	for i := range hash {
		hash[i] = sourceHashDigits[int(sum[i])%len(sourceHashDigits)]
	}
	return string(hash[:])
}

// SourceOrigin is what a Nats-Stream-Source header names of its origin: the origin sequence, a
// bucket's revision, and the hash of the consumer the source came through, "" for a source that
// names none.
type SourceOrigin struct {
	Revision     uint64
	ConsumerHash string
}

// ReadSourceOrigin reads value, a Nats-Stream-Source header, as a message the source of the stream
// named stream stored. apiPrefix is the external API prefix the reader's source of stream is
// configured with, "" for a source in stream's own account. The direct form,
// <stream>[:C=<consumer hash>], is taken under any apiPrefix, since a record sourced before the
// source moved to another account stays readable; the cross-account form,
// <stream>:<prefix hash>[:C=<consumer hash>], only where the prefix hash is SourceHash(apiPrefix).
// It refuses a value of fewer than two fields, another stream's name, a prefix hash under no
// apiPrefix or other than SourceHash(apiPrefix), a C= part that is no hash, and a revision of 0 or
// one that does not parse.
func ReadSourceOrigin(value, stream, apiPrefix string) (SourceOrigin, bool) {
	first, rest, ok := strings.Cut(value, " ")
	if !ok {
		return SourceOrigin{}, false
	}
	field, _, _ := strings.Cut(rest, " ")
	revision, err := strconv.ParseUint(field, 10, 64)
	if err != nil || revision == 0 {
		return SourceOrigin{}, false
	}
	name, parts, qualified := strings.Cut(first, ":")
	if name != stream {
		return SourceOrigin{}, false
	}
	origin := SourceOrigin{Revision: revision}
	if !qualified {
		return origin, true
	}
	if !strings.HasPrefix(parts, "C=") {
		prefix, after, consumer := strings.Cut(parts, ":")
		if apiPrefix == "" || prefix != SourceHash(apiPrefix) {
			return SourceOrigin{}, false
		}
		if !consumer {
			return origin, true
		}
		parts = after
	}
	hash, ok := strings.CutPrefix(parts, "C=")
	if !ok || !sourceHash(hash) {
		return SourceOrigin{}, false
	}
	origin.ConsumerHash = hash
	return origin, true
}

// sourceHash reports whether s is a hash SourceHash can give.
func sourceHash(s string) bool {
	if len(s) != sourceHashBytes {
		return false
	}
	for i := range len(s) {
		if strings.IndexByte(sourceHashDigits, s[i]) < 0 {
			return false
		}
	}
	return true
}

// ChargedSourceHeader is the Nats-Stream-Source value the bucket's source of ENVOY_NOTIFICATIONS
// writes for a write of the key whose subject is keySubject at revision, in its cross-account
// form, the longer one: a charge of it is never below the record's stored size, whichever account
// the source reads the bucket from when the record lands.
func ChargedSourceHeader(keySubject string, revision uint64) string {
	return "KV_" + native.ContextRecordsBucket + ":" + chargedHash + ":C=" + chargedHash + " " + strconv.FormatUint(revision, 10) + " " +
		headSourceFilters + " " + headSourceDestinations + " " + keySubject + " " + chargedHash
}
