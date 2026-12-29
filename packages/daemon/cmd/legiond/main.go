// legiond runs the Legion daemon.
package main

import (
	"os"

	"github.com/cybermonklabs/legion/packages/daemon/internal/app"
)

func main() { os.Exit(app.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
