package oauth_test

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type lockedBuffer struct {
	logtest.Buffer
}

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
