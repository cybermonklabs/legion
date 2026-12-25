package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: buildtemplate <postgres-socket-directory>")
		os.Exit(2)
	}
	if err := testpg.BuildBazelTemplate(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
