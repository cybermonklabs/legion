package wirekit

import (
	"strings"
)

func LegionProjectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}
