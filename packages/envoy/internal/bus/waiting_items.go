package bus

import "github.com/cybermonklabs/legion/packages/envoy/topology"

// WaitingItemsBucket is the bucket of the items that wait because a listener cannot learn whether their receiver may have
// them. No listener of this release opens it.
//
// A key names no project, no person and no text of the item, since every reader of the stream's info can list the keys.
const WaitingItemsBucket = topology.WaitingItemsBucket

// WaitingItemsReplyPrefix starts each address on which the server answers a listener about WaitingItemsBucket. An answer can
// hold an item's text, and the users of hosts and Dispatch see every address under the ordinary inbox prefix, so a listener
// asks on no other address.
const WaitingItemsReplyPrefix = "_INBOX_envoy._waiting_items."
