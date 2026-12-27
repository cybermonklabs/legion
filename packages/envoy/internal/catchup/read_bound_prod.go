//go:build !natslive

package catchup

import "time"

const (
	readBoundAbove    = 20 * time.Second
	readBoundRuleText = "Go duration such as 5m, above 20s"
)

func validReadBound(d time.Duration) bool {
	return d > readBoundAbove
}
