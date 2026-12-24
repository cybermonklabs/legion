package legionfacts

import "time"

func (row Row) At(now time.Time) Row {
	if len(row.Growth) == 0 || !now.After(row.AsOf) {
		return row
	}
	row.IssueFacts = row.FactsAt(now)
	row.AsOf = now
	return row
}
