//go:build bazel && testhooks

package main

import "github.com/bazelbuild/rules_go/go/runfiles"

var dispatchRunfile string // Set by the Bazel target's x_defs.

func packagedDispatchBinary() (string, error) { return runfiles.Rlocation(dispatchRunfile) }
