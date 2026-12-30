package cistore

// TEMPORARY (INFRA-9347): every build checks each record the store takes from its own write in
// place of a decode (writtenRecords) against the decode, so this pull request's Full CI runs every
// package that uses cistore with the check. The next commit restores the cistore_check_written tag.
func init() { checkWritten = failWrittenDifference }
