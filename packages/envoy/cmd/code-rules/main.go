// Command code-rules judges the module's Go code by its code rules: it runs every analyzer of
// lint.Analyzers, each the rule of a test that once checked it by reading the source. Every rule
// is its analyzer's; the command states none of its own.
//
// Usage:
//
//	go build -o <dir>/code-rules ./cmd/code-rules
//	go vet -vettool=<dir>/code-rules [-tags <tags>] ./...
//	code-rules help [<analyzer>]
//
// CI's vet step builds it and runs go vet with it in packages/envoy over every package of the
// module, once for each build tag set, so each package's test files are judged too. Each
// diagnostic is one line on standard error, "<file>:<line>:<column>: <analyzer>: <detail>",
// naming the file and line that break the rule and the analyzer that holds it, and go vet exits
// non-zero. code-rules help lists the analyzers by name, and code-rules help <analyzer> prints
// one analyzer's rule.
//
// go vet also runs the command on each package that a vetted package imports, for its facts
// alone (the config's VetxOnly), and drops what that run reports. There the command runs only
// lint.FactAnalyzers, the analyzers that export facts, so no rule judges a package whose verdict
// is thrown away; the facts it writes are the same.
package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis/multichecker"
	"golang.org/x/tools/go/analysis/unitchecker"

	"github.com/sjawhar/envoy/internal/lint"
)

func main() {
	if len(os.Args) == 2 && strings.HasSuffix(os.Args[1], ".cfg") && vetxOnly(os.Args[1]) {
		// The log prefix multichecker.Main sets, for an error unitchecker.Run logs.
		log.SetFlags(0)
		log.SetPrefix(filepath.Base(os.Args[0]) + ": ")
		unitchecker.Run(os.Args[1], lint.FactAnalyzers)
		return
	}
	multichecker.Main(lint.Analyzers...)
}

// vetxOnly is whether the go vet config file at path asks for the package's facts alone. A file
// that cannot be read or decoded is left to multichecker.Main, which reports it as before.
func vetxOnly(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var config struct{ VetxOnly bool }
	return json.Unmarshal(data, &config) == nil && config.VetxOnly
}
