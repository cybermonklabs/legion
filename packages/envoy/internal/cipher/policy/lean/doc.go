// Package lean links the Lean copy of the policy's grant decision (the Lean project in this
// directory) into a Go test binary. Only the leanlink build tag, with cgo on, compiles its cgo
// (link.go), and only the comparison tests of package policy import it, so neither the default
// build nor any production binary links Lean or needs cgo. Run `lake build` in this directory
// first: it lays out .lake/build/cgo, which link.go's #cgo lines read.
package lean
