package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/statecontract"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("legion-state-contract", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "Directory for the three daemon state schemas")
	check := flags.Bool("check", false, "Compare the schemas without writing files")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	if strings.TrimSpace(*out) == "" {
		return fmt.Errorf("--out must name the schema output directory")
	}
	artifacts, err := statecontract.Render()
	if err != nil {
		return err
	}
	if !*check {
		if err := os.MkdirAll(*out, 0o755); err != nil {
			return fmt.Errorf("create schema directory %s: %w", *out, err)
		}
	}
	for _, artifact := range artifacts {
		path := filepath.Join(*out, artifact.Path)
		if *check {
			held, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read %s: %w", path, err)
			}
			if !bytes.Equal(held, artifact.Bytes) {
				return fmt.Errorf("%s differs from the producer schema; run legion-state-contract --out %s", path, *out)
			}
			continue
		}
		if err := os.WriteFile(path, artifact.Bytes, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	return nil
}
