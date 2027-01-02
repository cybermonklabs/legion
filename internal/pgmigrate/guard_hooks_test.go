//go:build testhooks

package pgmigrate

import "github.com/cybermonklabs/legion/internal/testkit/testwait"

func guardZeroDeadlineCuts() { PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt()) }
