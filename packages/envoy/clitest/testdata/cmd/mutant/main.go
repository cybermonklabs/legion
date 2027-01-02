// Command mutant is the clitest command fixture in sensitive mode with one planted fault, which
// the link chooses: -ldflags=-X main.mutant=NAME, where NAME is cobra-help (cobra's help command
// quotes an unknown topic), cobra-complete (cobra answers __complete and __completeNoDesc),
// completion-exit-0 (a refused completion request exits 0), first-word (a refusal names the
// first space-separated word of the refused word), directive-only (a valid completion request
// prints its directive and no candidate), lookup-candidate (a valid completion request also
// offers a word that the tree does not declare) or prose-candidate (a valid completion request
// offers only "store", a word that the help prints in a command's description).
package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/clitest/testdata/command"
)

var mutant string

func main() {
	m := command.Mode{Sensitive: true}
	switch mutant {
	case "cobra-help":
		m.CobraHelp = true
	case "cobra-complete":
		m.CobraComplete = true
	case "completion-exit-0":
		m.RefusedCompletionExitsZero = true
	case "first-word":
		m.FirstWord = true
	case "directive-only":
		m.NoCandidates = true
	case "lookup-candidate":
		m.UndeclaredCandidate = true
	case "prose-candidate":
		m.ProseCandidate = true
	default:
		fmt.Fprintf(os.Stderr, "mutant: the link chose no mutant (%q)\n", mutant)
		os.Exit(1)
	}
	os.Exit(command.Main(m, os.Args[1:], os.Stdout, os.Stderr))
}
