//go:build leancopy && !cgo

package leancopy_test

import "testing"

// A build without the Lean bridge must fail the named comparison, not run no test.
func TestChildTodoAgreesWithLean(t *testing.T) { requireLean(t) }
