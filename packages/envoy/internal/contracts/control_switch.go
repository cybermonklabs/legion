package contracts

import (
	"os"
	"strings"
)

// selectedControl is the control that the test's arguments name: -test.skip=control:<name> skips no test.
var selectedControl = func() string {
	for _, arg := range os.Args {
		if name, found := strings.CutPrefix(arg, "-test.skip=control:"); found {
			return name
		}
	}
	return ""
}()
