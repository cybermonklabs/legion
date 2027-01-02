//go:build testhooks

package inbox

import inboxops "github.com/sjawhar/envoy/dispatchops/inbox"

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const MeInboxChunkEntriesForTest = meInboxChunkEntries

var ConditionalMeInboxForTest = conditionalMeInbox

type MeInboxCountsForTest = inboxops.MeInboxCounts

type MeInboxEntryForTest = inboxops.MeInboxEntry

type MeInboxPriorityRankForTest = inboxops.MeInboxPriorityRank
