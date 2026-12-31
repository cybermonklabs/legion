package supervise

import "strings"

// The sentences a claim's failure starts with when one of its failure budgets ran out: its launch failures, its
// deaths with work outstanding, or its prompt retirements.
const (
	LaunchFailuresRanOut = "launch failures ran out"
	DeathsRanOut         = "deaths with work outstanding ran out"
	PromptRetiresRanOut  = "prompt retirements ran out"
)

// BudgetRanOut answers whether a claim's recorded failure is one of its failure budgets running out. Every other
// failure ends the claim for its cause alone: a system prompt too large to launch, a GitHub token not minted
// within the hour, a provider error that cannot clear, or a session name the claim does not hold.
func BudgetRanOut(failure string) bool {
	for _, ranOut := range []string{LaunchFailuresRanOut, DeathsRanOut, PromptRetiresRanOut} {
		if strings.HasPrefix(failure, ranOut) {
			return true
		}
	}
	return false
}
