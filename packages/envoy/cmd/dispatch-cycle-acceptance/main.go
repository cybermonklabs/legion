// Command dispatch-cycle-acceptance is cf-production's program: collect reads production's record
// of the first complete cycle, evaluate judges a record by every failing rule of the check's
// negative control, alter writes the altered copies of a record the check lists, and probe runs the
// evaluation's controls against a server built from the head in a builds Job.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "not built")
	os.Exit(2)
}
