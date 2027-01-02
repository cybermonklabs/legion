//go:build testhooks

package recoverykit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ReadOutageItemForTest = ReadOutageItem

var RecoveryHandleDecodeForTest = RecoveryHandle[wirekit.StatusChangeRecovery].Decode

const RecoveryPointReadForTest = RecoveryPointRead
