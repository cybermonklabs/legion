//go:build e2e

package daemon

import (
	"io"
	"net/http"
	"regexp"
	"strconv"
)

var (
	upgradeWorkLine     = regexp.MustCompile(`UPGRADE-WORK (\d+) ([0-9a-f]{40})`)
	upgradeAncestryLine = regexp.MustCompile(`(?m)^UPGRADE-ANCESTRY ([0-9a-f]{40}) (absent|[0-9a-f]{40})$`)
)

func workOf(output string, n int) string {
	for _, match := range upgradeWorkLine.FindAllStringSubmatch(output, -1) {
		if match[1] == strconv.Itoa(n) {
			return match[2]
		}
	}
	return ""
}

func notFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}
