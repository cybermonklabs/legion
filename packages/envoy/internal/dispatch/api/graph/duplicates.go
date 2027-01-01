package graph

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
)

func NearCopyCheckUnrecordedKey(note string) (key string, ok bool) {
	rest, ok := strings.CutPrefix(note, graphkit.NearCopyCheckUnrecordedLead)
	if !ok {
		return "", false
	}
	key, _, ok = strings.Cut(rest, " (")
	return key, ok && key != "" && !strings.ContainsAny(key, " \t\n")
}

const NearCopyCheckUnrecordedUnreadable = graphkit.NearCopyCheckUnrecordedLead + "an issue the caller may no longer read"
