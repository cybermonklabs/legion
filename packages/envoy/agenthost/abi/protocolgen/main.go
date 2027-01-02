package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", "agenthost/abi", "ABI directory containing engine/ and mod/")
	check := flag.Bool("check", false, "report stale files without changing them")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := generate(*root, *check); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(root string, check bool) error {
	var failures []error
	for _, output := range outputs() {
		path := filepath.Join(root, output.directory, output.name)
		want := output.render()
		got, err := os.ReadFile(path)
		if err == nil && bytes.Equal(got, want) {
			continue
		}
		if check {
			failures = append(failures, fmt.Errorf("%s differs from its Go source", path))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			failures = append(failures, err)
			continue
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
