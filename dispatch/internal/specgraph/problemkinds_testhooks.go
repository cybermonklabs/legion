//go:build testhooks

package specgraph

type ProblemKind struct {
	Format string
	Effect Effect
}

func ProblemKinds() []ProblemKind {
	kinds := make([]ProblemKind, 0, len(problemKinds)+len(ruleKinds)+len(approvalKinds))
	for _, k := range problemKinds {
		kinds = append(kinds, ProblemKind{Format: k.format, Effect: k.effect})
	}
	for _, format := range ruleKinds {
		kinds = append(kinds, ProblemKind{Format: format})
	}
	for _, format := range approvalKinds {
		kinds = append(kinds, ProblemKind{Format: format})
	}
	return kinds
}
