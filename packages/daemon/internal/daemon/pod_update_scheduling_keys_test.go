package daemon

import "strings"

func namesAskRow(key, token string, rows map[string]string) bool {
	for _, prefix := range []string{"legion-update-ask:" + token + ":", "legion-outbox:"} {
		_, rest, found := strings.Cut(key, prefix)
		if !found {
			continue
		}
		row, createdAt, timed := strings.Cut(rest, ":")
		want, ask := rows[row]
		return ask && (!timed || createdAt == want)
	}
	return false
}
