//go:build !enginefault

package main

import (
	"io"

	"github.com/spf13/cobra"
)

func addTestEngineRequest(*cobra.Command, io.Writer) {}
