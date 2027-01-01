//go:build testhooks

package issuekit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func HolderLivenessFetchedForTest(v *HolderLiveness) bool { return v.fetched }

func HolderLivenessHolderForTest(v *HolderLiveness) *envoy.Session { return v.holder }

var IssueComponentsEqualForTest = issueComponentsEqual

var ProjectOwnerForTest = ProjectOwner

var WriteIssueAdvancesForTest = writeIssueAdvances

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
