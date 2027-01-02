//go:build testhooks

package apitest

import (
	"strings"
)

func PlantedCanary() string {
	return strings.Join([]string{"ghp", "canary" + strings.Repeat("Q", 30)}, "_")
}
