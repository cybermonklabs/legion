// Package enginefault provides fault switches for engine tests, inert unless built with enginefault.
package enginefault

const (
	AfterIntent        = "after-intent"
	AfterGrantCommit   = "after-grant-commit"
	AfterReceipt       = "after-receipt"
	AfterRequestCommit = "after-request-commit"
)
