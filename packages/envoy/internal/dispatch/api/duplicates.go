package api

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func nearCopyCheckUnrecordedKey(note string) (key string, ok bool) {
	rest, ok := strings.CutPrefix(note, core.NearCopyCheckUnrecordedLead)
	if !ok {
		return "", false
	}
	key, _, ok = strings.Cut(rest, " (")
	return key, ok && key != "" && !strings.ContainsAny(key, " \t\n")
}

const nearCopyCheckUnrecordedUnreadable = core.NearCopyCheckUnrecordedLead + "an issue the caller may no longer read"
