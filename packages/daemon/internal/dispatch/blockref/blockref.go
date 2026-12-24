package blockref

import (
	"net/url"
	"regexp"
	"strings"
)

var pin = regexp.MustCompile(`^v[1-9][0-9]*$`)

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
	id, _ := url.PathUnescape(encoded)
	return id
}

func Unpinned(reference string) string {
	if at := strings.LastIndex(reference, "@"); at >= 0 && pin.MatchString(reference[at+1:]) {
		return reference[:at]
	}
	return reference
}
