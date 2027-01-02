// Package relay imports the library that a control patches.
package relay

import (
	"github.com/sjawhar/legion/bazel/controltest/fixture"
	"github.com/sjawhar/legion/bazel/controltest/unrelated"
)

// Answer returns the fixture's answer.
func Answer() int { return fixture.Answer() + unrelated.Zero() }
