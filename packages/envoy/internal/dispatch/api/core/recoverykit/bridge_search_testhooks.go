//go:build testhooks

package recoverykit

import (
	"sync/atomic"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func FillRecordReadLastForTest(v *FillRecordRead) *atomic.Int32 { return &v.last }

func FillRecordReadRereadAtForTest(v *FillRecordRead) *atomic.Int64 { return &v.rereadAt }

var FillRecordReadStateForTest = (*FillRecordRead).State

type FillRecordReadForTest = FillRecordRead

const FillRecordRereadForTest = fillRecordReread
