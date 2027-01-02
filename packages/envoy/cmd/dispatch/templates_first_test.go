package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const templatesFirstEnv = "DISPATCH_TEST_TEMPLATES_FIRST"

func makeTemplatesFirst(m *testing.M) {
	if os.Getenv(templatesFirstEnv) != "1" {
		return
	}
	for _, name := range []string{"test.list", "test.bench", "test.coverprofile", "test.cpuprofile", "test.memprofile", "test.blockprofile", "test.mutexprofile", "test.trace"} {
		if set := flag.Lookup(name); set != nil && set.Value.String() != "" {
			return
		}
	}
	if flag.Lookup("test.failfast").Value.String() == "true" {
		return
	}
	path := os.DevNull
	if outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); outputs != "" {
		path = filepath.Join(outputs, "templates-before-the-tests.log")
	}
	output, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		panic("open the output of the run that makes the tests' templates: " + err.Error())
	}
	defer func() { _ = output.Close() }()
	began := time.Now()
	for name, value := range map[string]string{"test.v": "true", "test.count": "1"} {
		previous := flag.Lookup(name).Value.String()
		setTestFlag(name, value)
		defer setTestFlag(name, previous)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = output, output
	dispatchSlots.makeTemplatesOnly(true)
	testwait.Run(m)
	dispatchSlots.makeTemplatesOnly(false)
	os.Stdout, os.Stderr = stdout, stderr
	fmt.Fprintf(os.Stderr, "the templates of these tests were made before the tests in %s (%s)\n", time.Since(began).Round(time.Millisecond), path)
}

func setTestFlag(name, value string) {
	if err := flag.Set(name, value); err != nil {
		panic(fmt.Sprintf("set -%s to %q: %v", name, value, err))
	}
}
