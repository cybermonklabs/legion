package main

import (
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
)

func main() {
	var block strings.Builder
	for _, variable := range sandbox.GitConfigEnv() {
		if strings.ContainsFunc(variable.Value, unicode.IsControl) {
			fmt.Fprintf(os.Stderr, "rolegitconfig: %s (%q) holds a control character, so it cannot be printed as one line\n", variable.Name, variable.Value)
			os.Exit(1)
		}
		fmt.Fprintf(&block, "%s=%s\n", variable.Name, variable.Value)
	}
	if _, err := os.Stdout.WriteString(block.String()); err != nil {
		fmt.Fprintf(os.Stderr, "rolegitconfig: %v\n", err)
		os.Exit(1)
	}
}
