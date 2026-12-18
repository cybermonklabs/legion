// The control run's idle process for google/gvisor#15504 (INFRA-8839): it waits until killed,
// whatever its arguments say, so a reader's filter on argv can match it. With spawn-child as its
// first argument, or CTL_SPAWN=1 in its environment, it first starts one copy of itself as its only
// child.
package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "spawn-child" || os.Getenv("CTL_SPAWN") == "1" {
		child := exec.Command(os.Args[0], "child")
		child.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "CTL_SPAWN=") })
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
	}
	for {
		time.Sleep(time.Hour)
	}
}
