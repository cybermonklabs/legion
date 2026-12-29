//go:build testhooks

package apitest

import (
	"testing"
)

func OutsideAskOfBlock(t *testing.T, asks []OutsideAsk, block string) OutsideAsk {
	t.Helper()
	for _, ask := range asks {
		if ask.BlockID == block {
			return ask
		}
	}
	t.Fatalf("no ask of the question block %s among %s", block, AsJSON(t, asks))
	return OutsideAsk{}
}
