// Package blockref reads a Dispatch block reference (`<document>#b-<id>[@v<N>]`) as Dispatch reads
// one: the block id it names and the reference with its version pin left out. It is the daemon's
// one reader of that form, the twin of dispatch.DocumentRef, which writes a reference's document.
// It imports nothing of the daemon, so package plan reads references with it while package
// dispatch's tests read plans.
package blockref

import (
	"net/url"
	"regexp"
	"strings"
)

// pin is the `@v<N>` that pins a reference to version N, as Dispatch reads one.
var pin = regexp.MustCompile(`^v[1-9][0-9]*$`)

// ID is the id of the block reference names: the block id after its last `#b-`, read as Dispatch
// reads a block reference's fragment (EncodeBlockID and blockID in
// packages/envoy/internal/dispatch/text): an `@` is only ever a pin, which names a version of the
// document and no other block, and the rest is percent-decoded. A word with no `#b-` is the id
// itself, as a plan's `needs` names a task of its own document. It is "" for a fragment with a
// malformed pin or an escape that does not decode, an id no block has. It reads the id alone: the
// document a reference names is its text before the `#b-` (dispatch.DocumentRef).
func ID(reference string) string {
	at := strings.LastIndex(reference, "#b-")
	if at < 0 {
		return reference
	}
	encoded := reference[at+len("#b-"):]
	if unpinned, version, pinned := strings.Cut(encoded, "@"); pinned {
		if !pin.MatchString(version) {
			return ""
		}
		encoded = unpinned
	}
	// url.PathUnescape answers "" with its error, for an escape that does not decode.
	id, _ := url.PathUnescape(encoded)
	return id
}

// Unpinned is reference without its trailing `@v<N>` (pin), and reference itself where it ends in
// none: the same block or document, whatever its version.
func Unpinned(reference string) string {
	if at := strings.LastIndex(reference, "@"); at >= 0 && pin.MatchString(reference[at+1:]) {
		return reference[:at]
	}
	return reference
}
