//go:build !envoyrefgen

package main

import (
	"context"
	"os"
)

func main() { os.Exit(newProgram(migration).Run(context.Background(), os.Args[1:])) }
