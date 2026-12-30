//go:build cistore_check_written

package cistore

// A build with the cistore_check_written tag checks each record the store takes from its own
// write in place of a decode (writtenRecords) against the decode, as the package's own tests do,
// so another package's tests can run with the check.
func init() { checkWritten = failWrittenDifference }
