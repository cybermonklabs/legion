//go:build leanlink && !cgo

package classify

// A leanlink build asks for the comparison with the Lean copy linked into the test binary, which
// needs cgo. With cgo off (CGO_ENABLED=0, or a vet for another platform, where Go turns cgo off)
// it links no copy, and each comparison fails rather than skipping or falling back to the pipe
// (requireClassifyCopy). A vet compiles this file and runs nothing.
func init() { leanlinkWithoutCgo = true }
