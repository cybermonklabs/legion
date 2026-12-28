//go:build cgo

package sqlcheck

import (
	"sync"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

var parseMu sync.Mutex

func parseJSON(text string) (string, error) {
	parseMu.Lock()
	defer parseMu.Unlock()
	return pg_query.ParseToJSON(text)
}
