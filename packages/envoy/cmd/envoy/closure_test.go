package main

import (
	"debug/elf"
	"debug/gosym"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

const (
	natsClient = "github.com/nats-io/nats.go"
	cobraPath  = "github.com/spf13/cobra"
)

// serverPackages may be imported by a server, which links no cobra.
var serverPackages = []string{"github.com/sjawhar/envoy/clikit/problem"}

func TestEnvoyLinksNoNATSClient(t *testing.T) {
	control := linkedPackages(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "natsprobe", Target: "./testdata/natsprobe"}))
	if !linksPackage(control, natsClient) {
		t.Fatalf("control: a binary that calls nats.Connect links no function of %s, so the check cannot see one", natsClient)
	}
	for _, tags := range [][]string{nil, {"testhooks"}} {
		envoy := linkedPackages(t, cmdtest.Build(t, "envoy", tags...))
		if !linksPackage(envoy, "github.com/sjawhar/envoy/clikit") {
			t.Fatalf("envoy (tags %q) links no clikit function: UNKNOWN", tags)
		}
		if linksPackage(envoy, natsClient) {
			t.Errorf("envoy (tags %q) links %s", tags, natsClient)
		}
	}
}

func TestServerPackagesLinkNoCobra(t *testing.T) {
	control := linkedPackages(t, cmdtest.Build(t, "envoy"))
	if !linksPackage(control, cobraPath) {
		t.Fatalf("control: envoy links no function of %s, so the check cannot see one", cobraPath)
	}
	probe := linkedPackages(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "serverprobe", Target: "./testdata/serverprobe"}))
	for _, pkg := range serverPackages {
		if !linksPackage(probe, pkg) {
			t.Fatalf("serverprobe links no function of %s: UNKNOWN", pkg)
		}
	}
	if linksPackage(probe, cobraPath) {
		t.Errorf("a binary that calls only %q links %s", serverPackages, cobraPath)
	}
}

func linkedPackages(t *testing.T, binary string) []string {
	t.Helper()
	file, err := elf.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pcln, text := file.Section(".gopclntab"), file.Section(".text")
	if pcln == nil || text == nil {
		t.Fatalf("%s has no Go function table or text section", binary)
	}
	data, err := pcln.Data()
	if err != nil {
		t.Fatal(err)
	}
	table, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		t.Fatalf("read Go function table from %s: %v", binary, err)
	}
	var packages []string
	for _, fn := range table.Funcs {
		packages = append(packages, strings.ReplaceAll(fn.PackageName(), "%2e", "."))
	}
	if !slices.Contains(packages, "main") {
		t.Fatalf("%s has no main package function: UNKNOWN", binary)
	}
	return packages
}

func linksPackage(packages []string, path string) bool {
	return slices.ContainsFunc(packages, func(pkg string) bool { return pkg == path || strings.HasPrefix(pkg, path+"/") })
}
