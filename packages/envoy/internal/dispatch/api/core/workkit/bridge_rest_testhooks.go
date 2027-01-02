//go:build testhooks

package workkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func RuleCallerViewerForTest(v *RuleCaller) model.Viewer { return v.Viewer }

type StatusChangeRefusalForTest = StatusChangeRefusal
