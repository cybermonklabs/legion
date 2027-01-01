//go:build testhooks

package requestkit

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GoingRunRefusedFieldsForTest struct {
	Key   string
	Login string
}

type GoingRunRefusedKeyForTest = GoingRunRefusedKey

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *GoingRunRefused {
	return &GoingRunRefused{Key: f.Key, Login: f.Login}
}

func PlannedStepBodyOfForTest(v PlannedStep) []byte { return v.Body }
