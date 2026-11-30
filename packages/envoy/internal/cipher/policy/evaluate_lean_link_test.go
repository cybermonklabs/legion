//go:build leanlink

package policy

// The leanlink build links the Lean copy of the grant decision into the test binary (package
// lean of lean/link.go, built by `lake build` in lean/), and every comparison of
// evaluate_lean_test.go runs against it in this process rather than against a program over a
// pipe. The default build compiles neither this file nor any cgo.

import policylean "github.com/sjawhar/envoy/internal/cipher/policy/lean"

func init() { policyCopy.Link(policylean.Serve) }
