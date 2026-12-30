//go:build !testhooks

package clikit

func checkParsing(parsed bool, name string) {
	if !parsed {
		panic("clikit: read of " + name + " before argument parsing ended")
	}
}
func markParsing()              {}
