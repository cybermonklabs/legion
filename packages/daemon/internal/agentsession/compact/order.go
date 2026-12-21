package compact

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Order chooses the first configured order. An explicit request selects a single method.
func Order(def agentdef.Definition, deployment []Name, requested string) ([]Name, error) {
	var order []Name
	switch {
	case requested != "":
		order = []Name{Name(requested)}
	case len(def.Compaction) > 0:
		order = names(def.Compaction)
	case len(deployment) > 0:
		order = slices.Clone(deployment)
	default:
		order = names(agentdef.DefaultCompaction)
	}
	unique := order[:0]
	for _, name := range order {
		if !agentdef.ValidCompactionMethod(event.Method(name)) {
			return nil, fmt.Errorf("unknown compaction method %q", name)
		}
		if !slices.Contains(unique, name) {
			unique = append(unique, name)
		}
	}
	return unique, nil
}

func names(methods []event.Method) []Name {
	order := make([]Name, len(methods))
	for i, method := range methods {
		order[i] = Name(method)
	}
	return order
}
