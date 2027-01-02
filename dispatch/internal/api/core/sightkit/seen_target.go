package sightkit

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	askrows "github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
)

var (
	SeenAskStatement = `select a.sees from ` + askrows.Sight("$2") + ` a where a.id = $1`
)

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
