package cistore

import (
	"slices"

	"github.com/nats-io/nats.go/jetstream"
)

// LeaveAskedKeyOutOfCarriesHeadScans has each scan of w's CarriesHead leave out the key it was
// asked, as a scan does whose watch delivers a rewrite of that key after its first nil.
func (w *Writer) LeaveAskedKeyOutOfCarriesHeadScans() {
	w.store.carriesHeadScan = func(asked string, scanned []jetstream.KeyValueEntry) []jetstream.KeyValueEntry {
		return slices.DeleteFunc(scanned, func(entry jetstream.KeyValueEntry) bool { return entry.Key() == asked })
	}
}
