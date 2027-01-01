//go:build testhooks

package graph

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type PersonNodesV2QueryForTest = personNodesV2Query

func PersonNodesV2QueryPageQueryForTest(v *personNodesV2Query) core.PageQuery { return v.PageQuery }

var ServerQuestionMapAADForTest = (*Server).questionMapAAD

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var PersonNodeTitleTreesForTest = PersonNodeTitleTrees

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
