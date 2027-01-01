//go:build testhooks

package asks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func SideAnswerAnswerForTest(v *SideAnswer) reviewer.Answer { return v.answer }

func SideAnswerMessageForTest(v *SideAnswer) string { return v.message }
