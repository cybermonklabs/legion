//go:build leanlink && cgo

package policy

// The leanlink build links the Lean copy of the grant decision into the test binary (package
// lean of lean/link.go, built by `lake build` in lean/), and every comparison of
// evaluate_lean_test.go runs against it in this process rather than against a program over a
// pipe. The default build compiles neither this file nor any cgo. The link needs cgo, so a
// leanlink build with cgo off (a vet for another platform, where Go turns cgo off) compiles
// neither, and its comparisons talk to POLICY_MODEL's program or skip, as the default build's do.

import policylean "github.com/sjawhar/envoy/internal/cipher/policy/lean"

func init() { policyCopy.Link(policylean.Serve) }
