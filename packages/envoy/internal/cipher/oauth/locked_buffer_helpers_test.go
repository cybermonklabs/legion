package oauth_test

import (
	"strings"

	"github.com/sjawhar/envoy/internal/logtest"
)

// lockedBuffer is the log capturedLog writes into, read back by lines; its writes share the
// embedded logtest.Buffer's mutex.
type lockedBuffer struct {
	logtest.Buffer
}

// lines is every logged line carrying each of fragments.
func (b *lockedBuffer) lines(fragments ...string) []string {
	var found []string
	for _, line := range strings.Split(b.String(), "\n") {
		matches := line != ""
		for _, fragment := range fragments {
			matches = matches && strings.Contains(line, fragment)
		}
		if matches {
			found = append(found, line)
		}
	}
	return found
}
