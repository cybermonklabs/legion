//go:build testhooks

package wirekit

import (
	"net/http"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LogPageForTest[T any] = LogPage[T]

func PageOfForTest[T any](items []T, query PageQuery) Page[T] { return PageOf[T](items, query) }

type RecoverableWriteFieldsForTest struct {
	Replay func(http.ResponseWriter, *http.Request, StatusChangeRecovery, []byte)
}

var SettingsScopeForTest = SettingsScope

type StatusChangeMoveForTest = StatusChangeMove

var V2PersonScopeForTest = V2PersonScope

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
