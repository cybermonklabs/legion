//go:build testhooks

package clikit

import "os"

func checkParsing(parsed bool, name string) {
	if !parsed {
		panic("clikit: read of " + name + " before argument parsing ended")
	}
}

func markParsing() { _, _ = os.Stat("/dev/null/clikit-parsed") }

// PlantRead exists in testhooks builds alone. When set, clikit calls it with the name of each place
// that reads the words of a call before Cobra's parse ends: "version-scan" (the root --version and
// --json scan), "completion-filter" (the held-rights filter of a completion request) and "json-scan"
// (the --json scan of a refusal). A test sets it to plant a read at that place.
var PlantRead func(place string)

func plantRead(place string) {
	if PlantRead != nil {
		PlantRead(place)
	}
}
