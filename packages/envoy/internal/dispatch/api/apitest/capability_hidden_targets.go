//go:build testhooks

package apitest

type PairCallAnswer struct {
	Status  int
	Code    string
	Message string
	Body    string
}

type PairAdviceAnswer struct {
	Raw  string
	Step *CapabilityStepForTest
	Gap  bool
}
