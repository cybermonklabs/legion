package twopkg_test

import "testing"

const subName = "external"

func TestExternal(t *testing.T) {
	t.Run(subName, func(t *testing.T) {})
	runSub(t)
}

func runSub(t *testing.T) {
	t.Run("external helper", func(t *testing.T) {})
}
