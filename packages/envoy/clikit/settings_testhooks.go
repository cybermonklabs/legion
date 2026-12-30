//go:build testhooks

package clikit

import "os"

func checkParsing(parsed bool, name string) {
	_, _ = parsed, name
}

func markParsing() { _, _ = os.Stat("/dev/null/clikit-parsed") }
