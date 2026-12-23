package githubapp

import "github.com/sjawhar/envoy/cievidence"

// Conclusion is a conclusion GitHub gives a check run, a check suite, a job or a workflow run. It
// is the CI evidence contract's type (cievidence.Conclusion), so Dispatch and the listener class
// each conclusion by the one table; its constants are the contract's.
type Conclusion = cievidence.Conclusion

// ConclusionClass is what a conclusion proves, the contract's class (cievidence.ConclusionClass).
type ConclusionClass = cievidence.ConclusionClass
