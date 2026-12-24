//go:build leanlink && cgo

package policy

import policylean "github.com/sjawhar/envoy/internal/cipher/policy/lean"

func init() { policyCopy.Link(policylean.Serve) }
