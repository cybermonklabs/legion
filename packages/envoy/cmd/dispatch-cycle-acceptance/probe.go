package main

import (
	"context"
	"errors"
	"flag"
	"io"
)

// probeOptions are probe's flags.
type probeOptions struct{}

func probeFlags(flags *flag.FlagSet) *probeOptions { return &probeOptions{} }

func (o probeOptions) validate() error { return errors.New("probe is not built") }

func runProbe(ctx context.Context, o probeOptions, stdout, stderr io.Writer) int { return 1 }
