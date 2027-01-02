//go:build testhooks

package eventkit

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AsOfParameterForTest = AsOfParameter

type DeliveryWriteForTest = DeliveryWrite

const EventSelectForTest = EventSelect

type InboxCountRowForTest = InboxCountRow

const MaxEventReplayForTest = MaxEventReplay

const MaxIntegerColumnForTest = MaxIntegerColumn

var SignalForTest = Signal

var UnreadDirectRepliesArgsForTest = UnreadDirectRepliesArgs
