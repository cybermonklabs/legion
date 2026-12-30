package api

import "strings"

func plantedCanary() string {
	return strings.Join([]string{"ghp", "canary" + strings.Repeat("Q", 30)}, "_")
}
