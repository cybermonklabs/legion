//go:build testhooks

package wirekit

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CreateMessageInputForTest = CreateMessageInput

type ShapedMessageForTest = ShapedMessage
