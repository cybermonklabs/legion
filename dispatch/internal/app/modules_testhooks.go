//go:build testhooks

package app

import "slices"

// Modules is a copy of the module list, which a test composes with a module of its own added.
func Modules() []Module { return slices.Clone(modules) }
