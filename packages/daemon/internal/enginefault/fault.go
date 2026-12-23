// Package enginefault provides fault switches for engine tests, inert unless built with enginefault.
package enginefault

const (
	AfterIntent        = "after-intent"
	AfterReceipt       = "after-receipt"
	AfterRequestCommit = "after-request-commit"
)
