// Command testslices cuts the Go test files of one package down to what one test binary of several
// needs, for bazel/go/slices.bzl, which runs it as
//
//	testslices <file of arguments, one a line>
//
// It writes every source file it is given, under the same name, to -out, and to -tests the names of
// the top-level tests in the files it wrote, one a line. Each top-level test stands
// in one slice, by a hash of its file's name, so the tests of a file stay together and a new file
// moves no other. A slice holds its tests, TestMain, the init functions and every declaration of the
// test files that these reach. Each declaration keeps its line. A file of which a slice needs nothing
// is a package clause alone. So a change to a test file changes the slices that use what it changes
// or moves, and the sources of every other slice stay the same bytes.
//
// Each -slices gives a family of slices: a count, and after a = the package-qualified names, such as
// testbuild.EnvoyBinary, that send a test which reaches one of them there. The first family takes the
// other tests. A test that starts another by its name (-test.run=^TestX$) stands in one slice with it.
// Another -seed gives the files other slices.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var topLevel = regexp.MustCompile(`(?m)^func (\w+)\(`)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: testslices <file of arguments, one a line>")
		return 2
	}
	if err := runFile(args[0], stderr); err != nil {
		fmt.Fprintf(stderr, "testslices: %v\n", err)
		return 1
	}
	return 0
}

func runFile(name string, stderr io.Writer) error {
	text, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var want request
	flags := flag.NewFlagSet("testslices", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "the directory that takes the files")
	tests := flags.String("tests", "", "the file that takes the names of the slice's tests")
	flags.IntVar(&want.slice, "slice", 0, "the slice to write, counted from 0")
	flags.StringVar(&want.seed, "seed", "", "a word that the hash of each file's name starts with")
	flags.Func("tag", "a build tag of the test binary", func(tag string) error {
		want.tags = append(want.tags, tag)
		return nil
	})
	flags.Func("skip", "a test that another target runs", func(test string) error {
		want.skip = append(want.skip, test)
		return nil
	})
	flags.Func("slices", "a family of slices: <count>[=<name>,...]", func(given string) error {
		count, needs, _ := strings.Cut(given, "=")
		number, err := strconv.Atoi(count)
		if err != nil || number < 1 {
			return fmt.Errorf("%q is no count of slices", count)
		}
		added := family{slices: number}
		if needs != "" {
			added.needs = strings.Split(needs, ",")
		}
		want.families = append(want.families, added)
		return nil
	})
	if err := flags.Parse(strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")); err != nil {
		return err
	}
	total := 0
	for _, family := range want.families {
		total += family.slices
	}
	if *out == "" || *tests == "" || want.slice < 0 || want.slice >= total {
		return errors.New("give -out, -tests, a -slices for each family, and a -slice below their sum")
	}
	var sources []source
	for _, path := range flags.Args() {
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sources = append(sources, source{name: filepath.Base(path), text: text})
	}
	sliced, err := sliceSources(sources, want)
	if err != nil {
		return err
	}
	var names []string
	for _, file := range sliced {
		if err := os.WriteFile(filepath.Join(*out, file.name), file.text, 0o644); err != nil {
			return err
		}
		for _, match := range topLevel.FindAllSubmatch(file.text, -1) {
			if name := string(match[1]); isTest(name) && name != "TestMain" {
				names = append(names, name+"\n")
			}
		}
	}
	slices.Sort(names)
	return os.WriteFile(*tests, []byte(strings.Join(names, "")), 0o644)
}
