//go:build !testhooks

package main

import "github.com/spf13/cobra"

func plantRead(string)              {}
func plantParseRead(*cobra.Command) {}
