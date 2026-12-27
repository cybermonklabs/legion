package cievidence

import "time"

// StoredRecord is an undecoded CI record read from its bucket's leader.
type StoredRecord struct {
	Key     string
	Value   []byte
	Created time.Time
}
