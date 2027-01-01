package sightkit

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
)

var SeenAskStatement = seenAskBy("$2")

func seenAskBy(viewer string) string {
	return `select a.sees from ` + askrows.Sight(viewer) + ` a where a.id = $1`
}

func ScanSeen(row pgx.Row, what string) (bool, bool, error) {
	var sees bool
	if err := row.Scan(&sees); err != nil {
		if Unaddressed(err) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("read whether the caller sees %s: %w", what, err)
	}
	return true, sees, nil
}
