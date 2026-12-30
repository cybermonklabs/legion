//go:build testhooks

package access

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const MeInboxChunkEntriesForTest = meInboxChunkEntries

type MeInboxCountsForTest = meInboxCounts

type MeInboxEntryForTest = meInboxEntry

type MeInboxPriorityRankForTest = meInboxPriorityRank

type SessionMoveAnswerForTest = sessionMoveAnswer

type SessionMoveConsumedForTest = sessionMoveConsumed

var TokenScopesForTest = tokenScopes
