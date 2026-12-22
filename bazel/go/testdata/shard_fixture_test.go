// The Bash partition test lists these names through the real rules_go test main.
package shardfixture

import "testing"

func TestA(*testing.T) {}
func TestB(*testing.T) {}
func TestC(*testing.T) {}
func TestD(*testing.T) {}
func TestE(*testing.T) {}
func TestF(*testing.T) {}
func TestG(*testing.T) {}

func BenchmarkListing(*testing.B) {}
