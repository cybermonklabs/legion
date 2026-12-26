package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/storesites"
)

func main() {
	flags := flag.NewFlagSet("store-site-index", flag.ContinueOnError)
	root := flags.String("root", ".", "Envoy module source directory")
	register := flags.String("register", "internal/storesites/sites.json", "register path, relative to root unless absolute")
	selection := storesites.AuditSelection()
	flags.StringVar(&selection.GOOS, "goos", selection.GOOS, "analyzed build GOOS")
	flags.StringVar(&selection.GOARCH, "goarch", selection.GOARCH, "analyzed build GOARCH")
	flags.StringVar(&selection.GoVersion, "go-version", selection.GoVersion, "analyzed Go runtime version")
	flags.BoolVar(&selection.CGO, "cgo", false, "analyzed build uses cgo (the audit requires false)")
	out := flags.String("out", "", "new derived semantic index output")
	check := flags.String("check", "", "verify an existing index instead of running analysis")
	if err := flags.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if flags.NArg() != 0 || (*out == "") == (*check == "") {
		fmt.Fprintln(os.Stderr, "store-site-index: pass --root and exactly one of --out or --check")
		os.Exit(2)
	}
	if err := run(*root, *register, *out, *check, selection); err != nil {
		fmt.Fprintln(os.Stderr, "store-site-index:", err)
		os.Exit(1)
	}
}

func run(root, register, out, check string, selection storesites.Selection) error {
	if !filepath.IsAbs(register) {
		register = filepath.Join(root, register)
	}
	data, err := os.ReadFile(register)
	if err != nil {
		return err
	}
	list, err := storesites.Parse(data)
	if err != nil {
		return err
	}
	if check != "" {
		_, err := storesites.ReadIndex(check, root, list, selection)
		return err
	}
	index, err := produce(root, list, []string{"github.com/sjawhar/envoy/cmd/listener", "github.com/sjawhar/envoy/cmd/dispatch"}, selection)
	if err != nil {
		return err
	}
	if err := storesites.WriteIndex(out, index); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "store-site-index: wrote %d obligations from %d packages to %s\n", len(index.Sites), len(index.Packages), out)
	return nil
}
