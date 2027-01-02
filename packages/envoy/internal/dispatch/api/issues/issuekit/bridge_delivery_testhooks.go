//go:build testhooks

package issuekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func HolderLivenessFetchedForTest(v *HolderLiveness) bool { return v.fetched }

func HolderLivenessHolderForTest(v *HolderLiveness) *envoy.Session { return v.holder }

var IssueComponentsEqualForTest = issueComponentsEqual

func ProjectOwnerForTest(key string) core.Owner { return core.Owner{ProjectKey: new(key)} }

var WriteIssueAdvancesForTest = writeIssueAdvances

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
