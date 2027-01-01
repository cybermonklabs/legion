//go:build testhooks || cistore_check_written

package cistore

// Every test of the package checks each record the store takes from its own write in place of a
// decode (writtenRecords) against the decode.
func init() { checkWritten = failWrittenDifference }
