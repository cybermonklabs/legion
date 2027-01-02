//go:build testhooks

package clikit

import "os"

func checkParsing(parsed bool, name string) {
	if !parsed {
		panic("clikit: read of " + name + " before argument parsing ended")
	}
}

func markParsing() { _, _ = os.Stat("/dev/null/clikit-parsed") }
