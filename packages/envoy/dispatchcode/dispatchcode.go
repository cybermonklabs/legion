// Package dispatchcode tells a client outside Dispatch's module whether a refusal's code is one
// that Dispatch's API declares (apicode). Dispatch chose no word of such a code for one answer, so
// a client may print it where it prints none of the answer's other words.
package dispatchcode

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var known = func() map[string]bool {
	names := map[string]bool{}
	for _, code := range apicode.All() {
		for _, name := range []string{code.Name(), code.V1Name()} {
			if name != "" {
				names[name] = true
			}
		}
	}
	return names
}()

// Known reports whether Dispatch's API answers code, under /api/v1 or /api/v2.
func Known(code string) bool { return known[code] }
