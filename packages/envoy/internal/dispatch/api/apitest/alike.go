//go:build testhooks

package apitest

import (
	"fmt"
	"regexp"
)

var unlikeOnEachRig = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z`)

// AlikeOnEachRig is body with each id and each time as its place among those of body, so that two rigs which took the same
// requests give the same text.
func AlikeOnEachRig(body string) string {
	places := map[string]string{}
	return unlikeOnEachRig.ReplaceAllStringFunc(body, func(found string) string {
		if places[found] == "" {
			places[found] = fmt.Sprintf("#%d", len(places)+1)
		}
		return places[found]
	})
}
