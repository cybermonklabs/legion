package main

import (
	"context"
	"errors"
	"flag"
	"io"
)

// collectOptions are collect's flags.
type collectOptions struct{}

func collectFlags(flags *flag.FlagSet) *collectOptions { return &collectOptions{} }

func (o collectOptions) validate() error { return errors.New("collect is not built") }

func runCollect(ctx context.Context, o collectOptions, stdout io.Writer) error {
	return errors.New("collect is not built")
}
