package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: broker-refgen <repository root> <out dir> | broker-refgen --refusals <repository root>")
		os.Exit(2)
	}
	var err error
	if os.Args[1] == "--refusals" {
		err = printRefusals(os.Args[2])
	} else {
		err = writePages(os.Args[1], os.Args[2])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "broker-refgen:", err)
		os.Exit(1)
	}
}

func printRefusals(rootArg string) error {
	root, err := filepath.Abs(rootArg)
	if err != nil {
		return err
	}
	a, err := readAPI(root)
	if err != nil {
		return err
	}
	return writeRefusals(os.Stdout, a)
}

func writePages(rootArg, out string) error {
	root, err := filepath.Abs(rootArg)
	if err != nil {
		return err
	}
	a, err := readAPI(root)
	if err != nil {
		return err
	}
	api, err := apiPage(a)
	if err != nil {
		return err
	}
	config, err := configPage(root)
	if err != nil {
		return err
	}
	errs, err := errorsPage(root, a)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for name, page := range map[string]string{"api.md": api, "config.md": config, "errors.md": errs} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(page), 0o644); err != nil {
			return err
		}
	}
	return nil
}
