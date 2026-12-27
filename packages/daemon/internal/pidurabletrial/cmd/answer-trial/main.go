// Command answer-trial is the answer workload's stand-in daemon and tools for the Pi Durable trial.
package main

import (
	"os"

	"github.com/sjawhar/legion/daemon/internal/pidurabletrial"
)

func main() { os.Exit(pidurabletrial.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
