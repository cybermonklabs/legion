//go:build testhooks

package documents

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type PremortemCheckForTest = premortemCheck

func PremortemCheckNodeOfForTest(v premortemCheck) model.GraphNode { return v.node }

var PremortemChecksForTest = premortemChecks

const TextNotFoundMessageForTest = textNotFoundMessage

var WithDocumentSocketCallerForTest = withDocumentSocketCaller
