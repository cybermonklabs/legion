package main

import (
	"errors"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// The capability census decides its module-wide conditions in the test pass of package api over
// the packages that pass loads, so internal/dispatch/api/served_test.go blank-imports each package
// the served binary links that package api does not. These tests hold that list to the binary as
// packages/envoy/docker/Dockerfile builds it, the one build of ./cmd/dispatch whose output the
// image copies: its GOOS, cgo setting and tags, for each architecture the image is built for
// (servedArches). The Dockerfile's other builds of ./cmd/dispatch, such as the acceptance stage's
// test-hooks server, serve no deployment.

const (
	servedModule   = "github.com/sjawhar/envoy"
	servedAPI      = servedModule + "/internal/dispatch/api"
	servedCommand  = servedModule + "/cmd/dispatch"
	servedTestFile = "internal/dispatch/api/served_test.go"
)

// servedArches are the architectures the binary is read for: the Dockerfile takes GOARCH from the
// builder (`$(go env GOARCH)`), and the image is built on builders of each.
var servedArches = []string{"amd64", "arm64"}

// servedBuild is how the Dockerfile builds ./cmd/dispatch: its GOOS, its cgo setting, its build
// tags and the file it writes (-o).
type servedBuild struct {
	goos   string
	cgo    bool
	tags   []string
	output string
}

// readServedBuild reads the one go build of ./cmd/dispatch in dockerfile whose output a COPY
// --from of the Dockerfile copies, a RUN command whose continued lines it joins and whose &&
// steps it splits: the settings before go (CGO_ENABLED and GOOS, which must be literal, and
// GOARCH, which servedArches stand for) and its flags (-ldflags, whose value names no package, -o,
// -tags, literal, and -trimpath). It fails on no such build, on more than one, and on a setting, a
// flag or a variable of any build of ./cmd/dispatch it cannot read.
func readServedBuild(dockerfile string) (servedBuild, error) {
	copied := copiedPaths(dockerfile)
	var found []servedBuild
	for _, command := range runCommands(dockerfile) {
		for _, step := range splitSteps(command) {
			words := shellWords(step)
			at := slices.Index(words, "go")
			if at < 0 || at+1 >= len(words) || words[at+1] != "build" || !slices.Contains(words[at+2:], "./cmd/dispatch") {
				continue
			}
			each, err := readBuildStep(words, at)
			if err != nil {
				return servedBuild{}, err
			}
			if copied[each.output] {
				found = append(found, each)
			}
		}
	}
	switch len(found) {
	case 0:
		return servedBuild{}, errors.New("the Dockerfile holds no go build of ./cmd/dispatch whose output it copies")
	case 1:
		return found[0], nil
	}
	return servedBuild{}, fmt.Errorf("the Dockerfile copies the output of %d go builds of ./cmd/dispatch, and the served configuration is the one build's", len(found))
}

// copiedPaths is each source path a COPY --from instruction of dockerfile copies.
func copiedPaths(dockerfile string) map[string]bool {
	copied := map[string]bool{}
	for _, line := range strings.Split(dockerfile, "\n") {
		words := strings.Fields(line)
		if len(words) < 3 || words[0] != "COPY" || !slices.ContainsFunc(words, func(word string) bool { return strings.HasPrefix(word, "--from=") }) {
			continue
		}
		for _, word := range words[1 : len(words)-1] {
			if !strings.HasPrefix(word, "--") {
				copied[word] = true
			}
		}
	}
	return copied
}

func readBuildStep(words []string, at int) (servedBuild, error) {
	each := servedBuild{goos: "", cgo: true}
	for _, word := range words[:at] {
		key, value, ok := strings.Cut(word, "=")
		if !ok {
			return servedBuild{}, fmt.Errorf("the build of ./cmd/dispatch runs %q before go, which is no setting", word)
		}
		switch {
		case key == "GOARCH":
		case strings.Contains(value, "$"):
			return servedBuild{}, fmt.Errorf("the build of ./cmd/dispatch sets %s from a variable, %q, that the test cannot resolve", key, value)
		case key == "GOOS":
			each.goos = value
		case key == "CGO_ENABLED" && (value == "0" || value == "1"):
			each.cgo = value == "1"
		default:
			return servedBuild{}, fmt.Errorf("the build of ./cmd/dispatch sets %s=%s, a setting the test does not know", key, value)
		}
	}
	for index := at + 2; index < len(words); index++ {
		flag, value, inline := strings.Cut(words[index], "=")
		switch {
		case !strings.HasPrefix(flag, "-"):
			if words[index] != "./cmd/dispatch" {
				return servedBuild{}, fmt.Errorf("the build of ./cmd/dispatch builds %q too", words[index])
			}
			continue
		case flag == "-trimpath" && !inline:
			continue
		case flag != "-ldflags" && flag != "-o" && flag != "-tags":
			return servedBuild{}, fmt.Errorf("the build of ./cmd/dispatch passes %s, a flag the test does not know", flag)
		}
		if !inline {
			if index+1 >= len(words) {
				return servedBuild{}, fmt.Errorf("the build of ./cmd/dispatch passes %s with no value", flag)
			}
			index++
			value = words[index]
		}
		if flag == "-o" {
			each.output = value
		}
		if flag != "-tags" {
			continue
		}
		if strings.Contains(value, "$") {
			return servedBuild{}, fmt.Errorf("the build of ./cmd/dispatch takes its tags from a variable, %q, that the test cannot resolve", value)
		}
		each.tags = append(each.tags, strings.FieldsFunc(strings.Trim(value, `"'`), func(r rune) bool { return r == ',' || r == ' ' })...)
	}
	if each.goos == "" {
		return servedBuild{}, errors.New("the build of ./cmd/dispatch sets no GOOS, so its configuration is the builder's")
	}
	return each, nil
}

// runCommands is each RUN instruction of dockerfile, its continued lines joined.
func runCommands(dockerfile string) []string {
	var commands []string
	var current strings.Builder
	running := false
	for _, line := range strings.Split(dockerfile, "\n") {
		trimmed := strings.TrimSpace(line)
		if !running {
			if !strings.HasPrefix(trimmed, "RUN ") {
				continue
			}
			running, trimmed = true, strings.TrimPrefix(trimmed, "RUN ")
		}
		if strings.HasSuffix(trimmed, `\`) {
			current.WriteString(strings.TrimSuffix(trimmed, `\`) + " ")
			continue
		}
		current.WriteString(trimmed)
		commands = append(commands, current.String())
		current.Reset()
		running = false
	}
	return commands
}

// splitSteps splits command at each && outside quotes and command substitutions.
func splitSteps(command string) []string {
	var steps []string
	depth, quoted, start := 0, byte(0), 0
	for index := 0; index < len(command); index++ {
		switch c := command[index]; {
		case quoted != 0:
			if c == quoted {
				quoted = 0
			}
		case c == '"' || c == '\'':
			quoted = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && strings.HasPrefix(command[index:], "&&"):
			steps = append(steps, command[start:index])
			start = index + 2
			index++
		}
	}
	return append(steps, command[start:])
}

// shellWords splits step at spaces outside quotes and command substitutions, keeping quotes off
// a word that is quoted whole.
func shellWords(step string) []string {
	var words []string
	var word strings.Builder
	depth, quoted := 0, byte(0)
	flush := func() {
		if word.Len() > 0 {
			words = append(words, word.String())
			word.Reset()
		}
	}
	for index := 0; index < len(step); index++ {
		c := step[index]
		switch {
		case quoted != 0:
			if c == quoted {
				quoted = 0
				continue
			}
		case c == '"' || c == '\'':
			quoted = c
			continue
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && (c == ' ' || c == '\t'):
			flush()
			continue
		}
		word.WriteByte(c)
	}
	flush()
	return words
}

// servedPackages is each package of the module the package at command links under build for
// arch, read from the module's files at root with go/build, and for each the module's packages it
// imports.
func servedPackages(root, command string, configured servedBuild, arch string) (map[string][]string, error) {
	context := build.Default
	context.GOOS, context.GOARCH, context.CgoEnabled, context.BuildTags = configured.goos, arch, configured.cgo, configured.tags
	linked := map[string][]string{}
	queue := []string{command}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if _, seen := linked[path]; seen {
			continue
		}
		pkg, err := context.ImportDir(filepath.Join(root, strings.TrimPrefix(path, servedModule)), 0)
		if err != nil {
			return nil, fmt.Errorf("read %s for %s/%s: %w", path, configured.goos, arch, err)
		}
		linked[path] = []string{}
		for _, imported := range pkg.Imports {
			if strings.HasPrefix(imported, servedModule+"/") {
				linked[path] = append(linked[path], imported)
				queue = append(queue, imported)
			}
		}
	}
	return linked, nil
}

// servedImport is one import of served_test.go and its line.
type servedImport struct {
	path string
	line int
}

// readServedImports reads the imports of served_test.go's text.
func readServedImports(text string) ([]servedImport, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, servedTestFile, text, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var imports []servedImport
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		imports = append(imports, servedImport{path: path, line: fset.Position(spec.Pos()).Line})
	}
	return imports, nil
}

// servedLinkFaults is each difference between the packages the binary links (linked, each with
// the module's packages it imports) and served_test.go's imports: a package the binary links that
// package api does not link and that does not import package api, which served_test.go must
// import, and an import of served_test.go that is no such package. A package that imports package
// api is read by the census's pass of cmd/dispatch instead, since no file of package api can
// import it.
func servedLinkFaults(linked, apiLinked map[string][]string, imports []servedImport, configuration string) []string {
	reaches := map[string]bool{}
	var reachesAPI func(path string, seen map[string]bool) bool
	reachesAPI = func(path string, seen map[string]bool) bool {
		if path == servedAPI {
			return true
		}
		if done, ok := reaches[path]; ok || seen[path] {
			return done
		}
		seen[path] = true
		found := slices.ContainsFunc(linked[path], func(imported string) bool { return reachesAPI(imported, seen) })
		reaches[path] = found
		return found
	}
	want := map[string]bool{}
	for path := range linked {
		if _, apiLinks := apiLinked[path]; !apiLinks && path != servedCommand && !reachesAPI(path, map[string]bool{}) {
			want[path] = true
		}
	}
	var faults []string
	held := map[string]bool{}
	for _, each := range imports {
		held[each.path] = true
		if !want[each.path] {
			faults = append(faults, fmt.Sprintf("%s:%d: delete the import of %s: the binary as %s builds it does not need it there", servedTestFile, each.line, each.path, configuration))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if held[path] {
			continue
		}
		line := 1
		for _, each := range imports {
			if each.path < path {
				line = each.line
			}
		}
		faults = append(faults, fmt.Sprintf("%s:%d: add the import _ %q after this line: the binary as %s builds it links it and package api does not", servedTestFile, line, path, configuration))
	}
	return faults
}

// TestServedTestFileListsTheServedPackages holds served_test.go to the served binary, for each
// architecture of the image.
func TestServedTestFileListsTheServedPackages(t *testing.T) {
	t.Parallel()
	root := filepath.Clean(filepath.Join(testcheckout.Dir(t), "..", ".."))
	dockerfile, err := os.ReadFile(filepath.Join(root, "docker", "Dockerfile"))
	if err != nil {
		t.Fatalf("read the image's Dockerfile, the one build of the served binary: %v", err)
	}
	configured, err := readServedBuild(string(dockerfile))
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join(root, servedTestFile))
	if err != nil {
		t.Fatal(err)
	}
	imports, err := readServedImports(string(text))
	if err != nil {
		t.Fatal(err)
	}
	for _, arch := range servedArches {
		configuration := fmt.Sprintf("docker/Dockerfile (GOOS=%s GOARCH=%s CGO_ENABLED=%t tags %q)", configured.goos, arch, configured.cgo, configured.tags)
		linked, err := servedPackages(root, servedCommand, configured, arch)
		if err != nil {
			t.Fatal(err)
		}
		apiLinked, err := servedPackages(root, servedAPI, configured, arch)
		if err != nil {
			t.Fatal(err)
		}
		for _, fault := range servedLinkFaults(linked, apiLinked, imports, configuration) {
			t.Error(fault)
		}
	}
}

// TestTheServedBuildIsReadOrRefused drives readServedBuild and servedLinkFaults with each case
// that must fail and the cases that pass.
func TestTheServedBuildIsReadOrRefused(t *testing.T) {
	t.Parallel()
	const good = "RUN build=x \\\n    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \\\n    go build -ldflags \"-X main.c=${C} $build\" -o /out/envoy-dispatch ./cmd/dispatch \\\n    && CGO_ENABLED=0 GOOS=linux go build -o /out/l ./cmd/listener\n"
	const copied = "COPY --from=build /out/envoy-dispatch /usr/local/bin/envoy-dispatch\n"
	for _, each := range []struct {
		name, dockerfile, refusal string
		want                      servedBuild
	}{
		{name: "the build", dockerfile: good + copied, want: servedBuild{goos: "linux"}},
		{name: "tags", dockerfile: "RUN GOOS=linux CGO_ENABLED=1 go build -tags a,b -trimpath -o /out/envoy-dispatch ./cmd/dispatch\n" + copied,
			want: servedBuild{goos: "linux", cgo: true, tags: []string{"a", "b"}}},
		{name: "a test build beside it", dockerfile: good + "RUN CGO_ENABLED=0 GOOS=linux go build -tags testhooks -o /out/dispatchd-test ./cmd/dispatch\n" + copied,
			want: servedBuild{goos: "linux"}},
		{name: "no build", dockerfile: "RUN CGO_ENABLED=0 GOOS=linux go build ./cmd/listener\n", refusal: "no go build of ./cmd/dispatch"},
		{name: "a build the image does not copy", dockerfile: good, refusal: "no go build of ./cmd/dispatch whose output it copies"},
		{name: "two builds", dockerfile: good + good + copied, refusal: "2 go builds"},
		{name: "a variable", dockerfile: "RUN CGO_ENABLED=0 GOOS=$TARGETOS go build ./cmd/dispatch\n", refusal: "cannot resolve"},
		{name: "a variable in the tags", dockerfile: "RUN GOOS=linux go build -tags $TAGS ./cmd/dispatch\n", refusal: "cannot resolve"},
		{name: "an unknown flag", dockerfile: "RUN GOOS=linux go build -race ./cmd/dispatch\n", refusal: "-race, a flag the test does not know"},
		{name: "an unknown setting", dockerfile: "RUN GOOS=linux GOEXPERIMENT=x go build ./cmd/dispatch\n", refusal: "GOEXPERIMENT=x, a setting the test does not know"},
		{name: "no GOOS", dockerfile: "RUN CGO_ENABLED=0 go build ./cmd/dispatch\n", refusal: "sets no GOOS"},
	} {
		t.Run(each.name, func(t *testing.T) {
			got, err := readServedBuild(each.dockerfile)
			switch {
			case each.refusal != "" && (err == nil || !strings.Contains(err.Error(), each.refusal)):
				t.Fatalf("readServedBuild answers %+v, %v; want a refusal holding %q", got, err, each.refusal)
			case each.refusal == "" && err != nil:
				t.Fatal(err)
			case each.refusal == "" && (got.goos != each.want.goos || got.cgo != each.want.cgo || !slices.Equal(got.tags, each.want.tags)):
				t.Fatalf("readServedBuild answers %+v, want %+v", got, each.want)
			}
		})
	}
	served := servedModule + "/internal/served"
	reader := servedModule + "/internal/dispatch/routes"
	linked := map[string][]string{servedCommand: {servedAPI, served, reader}, servedAPI: {}, served: {}, reader: {servedAPI}}
	apiLinked := map[string][]string{servedAPI: {}}
	for _, each := range []struct {
		name    string
		imports []servedImport
		faults  []string
	}{
		{name: "the list", imports: []servedImport{{path: served, line: 3}}},
		{name: "a linked package missing", faults: []string{servedTestFile + ":1: add the import _ \"" + served + "\""}},
		{name: "a package no longer linked", imports: []servedImport{{path: served, line: 3}, {path: servedModule + "/internal/gone", line: 4}},
			faults: []string{servedTestFile + ":4: delete the import of " + servedModule + "/internal/gone"}},
		{name: "a package that imports api", imports: []servedImport{{path: served, line: 3}, {path: reader, line: 5}},
			faults: []string{servedTestFile + ":5: delete the import of " + reader}},
	} {
		t.Run(each.name, func(t *testing.T) {
			got := servedLinkFaults(linked, apiLinked, each.imports, "the case")
			if len(got) != len(each.faults) {
				t.Fatalf("servedLinkFaults answers %q, want %d faults starting %q", got, len(each.faults), each.faults)
			}
			for index := range got {
				if !strings.HasPrefix(got[index], each.faults[index]) {
					t.Fatalf("servedLinkFaults answers %q, want %q", got[index], each.faults[index])
				}
			}
		})
	}
}
