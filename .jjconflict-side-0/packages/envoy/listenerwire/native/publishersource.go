package native

import "strings"

// The publisher-source lane table: the subjects from which a copy whose envelope names a source
// that only its publishers send may come. A native session publishes directly and its grant
// decides only the subject, so a library takes such a source only from the copy's
// Envoy-Origin-Subject (HeaderOriginSubject), never from a field the publisher writes. The
// TypeScript twin is publisherSourceAllowed in packages/contracts/src/publisher-source.ts, and
// fixtures/envoy-native/publisher-source.json holds both to the same answers and to
// PublisherSourceTableVersion.

// PublisherSourceTableVersion is the version of PublisherSourceLanes, which each change of a row
// raises by one. A row reaches only the builds made after it, so a publisher writes on a new lane
// only once a census of builds, which reads this constant from each build's source, shows every
// build at the version that added it.
const PublisherSourceTableVersion = 1

// ForgedSourceReason is the reason a library refuses a copy with when PublisherSourceAllowed
// refuses its source.
const ForgedSourceReason = "forged_source"

// PublisherSourceLanes is the subject prefixes from which each source that only its publishers send
// may come, one row per source. A source with no row comes from no subject.
var PublisherSourceLanes = map[string][]string{
	"dispatch": {"notifications.dispatch.", "envoy.roles.v1.send.dispatch."},
	"github":   {"notifications.github.", "notifications.ci."},
}

// PublisherSourceAllowed reports whether an envelope whose source is source, "" for none, may come
// from a copy whose Envoy-Origin-Subject is originSubject. "agent" and no source come from any
// subject: they are the sender's own claim, and the grant alone decides where a session publishes.
// Every other source comes only from a subject under a prefix of its row in PublisherSourceLanes.
func PublisherSourceAllowed(source, originSubject string) bool {
	if source == "" || source == "agent" {
		return true
	}
	for _, prefix := range PublisherSourceLanes[source] {
		if strings.HasPrefix(originSubject, prefix) {
			return true
		}
	}
	return false
}
