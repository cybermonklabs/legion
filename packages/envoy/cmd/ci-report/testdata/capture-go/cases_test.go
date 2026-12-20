package capturego

import "testing"

func TestNested(t *testing.T) {
	t.Run("passes", func(t *testing.T) { t.Log("an ordinary output line") })
	t.Run("skips", func(t *testing.T) { t.Skip("deliberate capture skip") })
	t.Run("fails", func(t *testing.T) { t.Error("deliberate capture failure") })
}

func TestAnother(t *testing.T) { t.Log("another terminal pass") }
