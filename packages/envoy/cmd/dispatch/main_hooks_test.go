//go:build testhooks

package main

import (
	"fmt"
	"os"
	"testing"
)

func dispatchCopy(t *testing.T) string {
	t.Helper()
	if err := dispatchCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func dispatchCopyRefusal() error {
	for _, marker := range []string{memoryTestServeEnv, iapFixtureServeEnv} {
		if os.Getenv(marker) == "1" {
			return fmt.Errorf("this process has %s=1, so it was started as a Dispatch server, but it runs the tests: this build of the tests has no TestMain that runs the server, and a copy started here would run the tests again", marker)
		}
	}
	return nil
}
