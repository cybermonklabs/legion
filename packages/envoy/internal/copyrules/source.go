package copyrules

import "github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"

// SourceRefusal judges the source a message's envelope states against the subject the message was
// first published on, by native's table of sources: "" where that source may stand there, and
// native.ForgedSourceReason where it may not.
func SourceRefusal(source, originSubject string) string {
	if native.PublisherSourceAllowed(source, originSubject) {
		return ""
	}
	return native.ForgedSourceReason
}
