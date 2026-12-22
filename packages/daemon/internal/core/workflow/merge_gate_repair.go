package workflow

import "slices"

// A gate repairs evidence for the inputs it reads. An attester on main cannot rejoin, so each
// stale ordinal gets one extra run reading the union of inputs that the waiting gates need.
func (st *stepping) repairStaleFinishedAttesters() {
	s := st.s
	if !s.Attests || s.Lingers || aTaskVerifies(s.Tasks) {
		return
	}
	var gates []Task
	for _, m := range s.Tasks {
		if m.State == TaskRunning && WaitsAtMergeGate(m) && !onMain(m) {
			gates = append(gates, m)
		}
	}
	if len(gates) == 0 {
		return
	}
	for i, t := range s.Tasks {
		if t.State != TaskDone || implements(t) {
			continue
		}
		for p := range t.Line {
			place := int64(p + 1)
			if !isStepPlace(t, place) {
				continue
			}
			var inputs []Input
			for _, id := range attestedInputs(s, t, place) {
				input, ok := taskOf(s.Tasks, id)
				if !ok || input.State != TaskPassed && input.State != TaskDone || input.PassedHead == "" || Merges(input) ||
					!slices.ContainsFunc(gates, func(m Task) bool { return reads(s.Tasks, m.ID, id) }) || attestationCovered(s, t, place, id) {
					continue
				}
				inputs = putInput(inputs, Input{Key: id, Head: input.PassedHead})
			}
			if len(inputs) == 0 {
				continue
			}
			if !onMain(t) {
				st.rejoinAttester(i, false)
				break
			}
			st.requestAuxiliary(t, place, &AuxiliaryRead{Head: t.PassedHead, Inputs: inputs})
		}
	}
}
