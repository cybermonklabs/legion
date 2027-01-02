//go:build testhooks

package wirekit

import (
	"context"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Reader any
	Sees   []byte
}
