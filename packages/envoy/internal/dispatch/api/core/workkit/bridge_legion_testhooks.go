//go:build testhooks

package workkit

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ReportSessionRefusalForTest = ReportSessionRefusal

const RaiseOutcomeInputForTest = RaiseOutcomeInput

const RaiseOutcomeRefusedForTest = RaiseOutcomeRefused
