//go:build natslive

package catchup

import "time"

const readBoundRuleText = "Go duration such as 30s, at least 1s"

func validReadBound(d time.Duration) bool {
	return d >= time.Second
}
