package wirekit

import (
	"slices"
	"strings"
)

func (d *V2Request) StateOutside(allowed []string) (string, bool) {
	found := false
	for name, raw := range d.Members {
		if !strings.EqualFold(name, "state") {
			continue
		}
		found = true
		if state := MemberValue(raw); !slices.Contains(allowed, state) {
			return state, true
		}
	}
	return "", !found
}
