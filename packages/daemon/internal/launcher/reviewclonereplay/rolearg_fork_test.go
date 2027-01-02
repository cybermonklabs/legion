//go:build linux

package main

import (
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

func TestAFakeLegionWrittenWhileTheProcessForksAnswersItsHelp(t *testing.T) {
	t.Parallel()
	testexec.RunsBeside(t, 400, func(int) error {
		_, err := roleInitFlagsOf(fakeLegion(t, helpBeforeTheirCoverFlags))
		return err
	})
}
