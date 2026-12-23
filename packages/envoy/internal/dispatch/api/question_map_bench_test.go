package api

import (
	"fmt"
	"strings"
)

const productionSpecBytes = 45_793

// productionQuestionBlocks are the question blocks of the shape's second spec, as settlement
// stores each once it has opened its ask: open asks carry no stored state attribute.
var productionQuestionBlocks = []struct{ id, text string }{
	{"q1", ":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n:::\n"},
	{"q2", ":::ask{#q2 urgency=\"med\" multiple=\"false\"}\nWho holds the rollout?\n:::\n"},
	{"q3", ":::ask{#q3 urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n:::\n"},
}

func productionSpec(blocks int) string {
	var spec strings.Builder
	spec.WriteString("# The rollout plan\n\n")
	written := 0
	for paragraph := 0; spec.Len() < productionSpecBytes-1_000; paragraph++ {
		if paragraph%75 == 74 && written < blocks {
			spec.WriteString(productionQuestionBlocks[written].text + "\n")
			written++
			continue
		}
		fmt.Fprintf(&spec, "Paragraph %d of the plan says which region moves first, who holds the rollout, and what the team checks before each step moves on to the next one.\n\n", paragraph)
	}
	for ; written < blocks; written++ {
		spec.WriteString(productionQuestionBlocks[written].text + "\n")
	}
	fill := productionSpecBytes - spec.Len() - len("\n")
	spec.WriteString(strings.Repeat("x", fill) + "\n")
	return spec.String()
}
