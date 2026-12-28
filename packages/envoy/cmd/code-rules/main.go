package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis/multichecker"
	"golang.org/x/tools/go/analysis/unitchecker"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint"
)

func main() {
	if len(os.Args) == 2 && strings.HasSuffix(os.Args[1], ".cfg") && vetxOnly(os.Args[1]) {
		log.SetFlags(0)
		log.SetPrefix(filepath.Base(os.Args[0]) + ": ")
		unitchecker.Run(os.Args[1], lint.FactAnalyzers())
		return
	}
	multichecker.Main(lint.Analyzers()...)
}

func vetxOnly(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var config struct{ VetxOnly bool }
	return json.Unmarshal(data, &config) == nil && config.VetxOnly
}
