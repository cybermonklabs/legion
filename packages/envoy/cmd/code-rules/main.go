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
package main

import (
	"golang.org/x/tools/go/analysis/multichecker"

	"github.com/sjawhar/envoy/internal/lint"
)

func main() {
	multichecker.Main(lint.Analyzers...)
}
