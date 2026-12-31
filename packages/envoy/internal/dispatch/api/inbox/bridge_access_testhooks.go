//go:build testhooks

package inbox

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const MeInboxChunkEntriesForTest = meInboxChunkEntries

type MeInboxCountsForTest = meInboxCounts

type MeInboxEntryForTest = meInboxEntry

type MeInboxPriorityRankForTest = meInboxPriorityRank
