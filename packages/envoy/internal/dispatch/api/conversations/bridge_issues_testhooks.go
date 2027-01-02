//go:build testhooks

package conversations

import "github.com/sjawhar/envoy/dispatchops/broadcasts"

type BroadcastForTest = broadcasts.Broadcast

type PostHistoryEntryForTest = postHistoryEntry
