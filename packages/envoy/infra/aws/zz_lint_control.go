package aws

import "os"

func lintControl() { os.Remove("lint-control") }
