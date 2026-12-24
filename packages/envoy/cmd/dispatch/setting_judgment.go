package main

import "slices"

type judgmentState uint8

const (
	judgmentPending judgmentState = iota
	judgmentAccepted
	judgmentOpen
	judgmentRefused
)

type registration struct {
	origin     uintptr
	occurrence int
}

type settingJudgment struct {
	name, class  string
	err          error
	reads        []string
	dependencies []string
	facts        []judgmentFact
	state        judgmentState
	registration
	trigger string
	group   int
}

type judgmentRequirement struct {
	name  string
	check func(*judgmentView) error
	registration
	trigger string
	group   int
}
type judgmentFact struct {
	name  string
	valid bool
}

type settingJudgments struct {
	lookup       func(string) (string, bool)
	checks       []settingJudgment
	requirements []judgmentRequirement
	states       map[string]judgmentState
	valueStates  map[string]judgmentState
	byName       map[string][]int
	byGroup      map[int][]int
}

type judgmentView struct {
	set          *settingJudgments
	reads        []string
	dependencies []string
	facts        []judgmentFact
	requirement  bool
}

func newSettingJudgments(lookup func(string) (string, bool)) *settingJudgments {
	return &settingJudgments{lookup: lookup}
}

func (v *judgmentView) read(name string) {
	if !slices.Contains(v.reads, name) {
		v.reads = append(v.reads, name)
	}
	if !slices.Contains(v.dependencies, name) {
		v.dependencies = append(v.dependencies, name)
	}
}

func (v *judgmentView) lookup(name string) (string, bool) {
	v.read(name)
	return v.set.lookup(name)
}

func (v *judgmentView) get(name string) string {
	value, _ := v.lookup(name)
	return value
}

func (v *judgmentView) fact(name string, validate func(string) error) (string, bool) {
	if !slices.Contains(v.reads, name) {
		v.reads = append(v.reads, name)
	}
	value, _ := v.set.lookup(name)
	valid := validate == nil || validate(value) == nil
	v.facts = append(v.facts, judgmentFact{name, valid})
	return value, valid
}

func (v *judgmentView) accepted(name string) bool {
	if !v.requirement {
		panic("a value judgment cannot read settled state")
	}
	v.read(name)
	state, exists := v.set.valueStates[name]
	return !exists || state == judgmentAccepted
}

// triggers reports whether a set member switches its group's requirements on.
// An accepted member does. So does one that is open only through refused set
// members of the same group, or refused only by them, as two members that
// refuse each other are: each qualifying repair of those leaves a set, accepted
// member, which triggers the requirement itself, or unsets it and lets this
// member's own judgments settle. A refusal counts only where its judgment reads
// nothing but this member and refused set members of the group, since a setting
// outside the group could repair it and drop the requirement. Such a member is
// not recorded, so the requirement does not open with it.
func (v *judgmentView) triggers(name string, set []string) bool {
	if state, exists := v.set.valueStates[name]; !exists || state != judgmentOpen && state != judgmentRefused {
		return v.accepted(name)
	}
	refusedMember := func(other string) bool {
		return other != name && slices.Contains(set, other) && v.set.valueStates[other] == judgmentRefused
	}
	for _, index := range v.set.byName[name] {
		check := v.set.checks[index]
		if check.state == judgmentRefused {
			if !slices.ContainsFunc(check.reads, refusedMember) || slices.ContainsFunc(check.reads, func(read string) bool {
				return read != name && !refusedMember(read)
			}) {
				return v.accepted(name)
			}
			continue
		}
		for _, dependency := range check.dependencies {
			if state, exists := v.set.valueStates[dependency]; exists && state != judgmentAccepted && dependency != name && !refusedMember(dependency) {
				return v.accepted(name)
			}
		}
		for _, fact := range check.facts {
			if !fact.valid && !refusedMember(fact.name) {
				return v.accepted(name)
			}
		}
	}
	return true
}

func (s *settingJudgments) require(name string, check func(*judgmentView) error) {
	s.requirements = append(s.requirements, judgmentRequirement{name: name, check: check})
}

func (s *settingJudgments) state(name string) judgmentState {
	if state, exists := s.states[name]; exists {
		return state
	}
	return judgmentAccepted
}

func (s *settingJudgments) refresh(name string) {
	state := judgmentAccepted
	for _, index := range s.byName[name] {
		switch s.checks[index].state {
		case judgmentRefused:
			s.states[name] = judgmentRefused
			return
		case judgmentOpen:
			state = judgmentOpen
		case judgmentPending:
			if state == judgmentAccepted {
				state = judgmentPending
			}
		}
	}
	s.states[name] = state
}

func (s *settingJudgments) propagate() bool {
	changed := false
	for index := range s.checks {
		check := &s.checks[index]
		if check.state != judgmentPending {
			continue
		}
		pending, open := false, false
		for _, name := range check.dependencies {
			if name == check.name {
				continue
			}
			switch s.state(name) {
			case judgmentPending:
				pending = true
			case judgmentOpen, judgmentRefused:
				open = true
			}
		}
		for _, fact := range check.facts {
			if !fact.valid {
				open = true
				continue
			}
		}
		if open {
			check.state = judgmentOpen
		} else if !pending {
			check.state = judgmentAccepted
			if check.err != nil {
				check.state = judgmentRefused
			}
		}
		if check.state != judgmentPending {
			s.refresh(check.name)
			changed = true
		}
	}
	return changed
}

func (s *settingJudgments) settle() {
	s.settleGraph()
	s.valueStates = make(map[string]judgmentState, len(s.states))
	for name, state := range s.states {
		s.valueStates[name] = state
	}
	if len(s.requirements) == 0 {
		return
	}
	for _, requirement := range s.requirements {
		view := &judgmentView{set: s, requirement: true}
		err := requirement.check(view)
		if err == nil {
			continue
		}
		s.checks = append(s.checks, settingJudgment{
			name: requirement.name, class: "required", err: err, reads: view.reads,
			registration: requirement.registration, trigger: requirement.trigger,
			group:        requirement.group,
			dependencies: view.dependencies,
		})
	}
	s.settleGraph()
}

func (s *settingJudgments) settleGraph() {
	s.byName = make(map[string][]int)
	s.byGroup = make(map[int][]int)
	s.states = make(map[string]judgmentState)
	for index := range s.checks {
		check := &s.checks[index]
		check.state = judgmentPending
		s.byName[check.name] = append(s.byName[check.name], index)
		if check.group != 0 {
			s.byGroup[check.group] = append(s.byGroup[check.group], index)
		}
		s.states[check.name] = judgmentPending
	}
	for {
		for s.propagate() {
		}
		components := s.unresolvedComponents()
		if len(components) == 0 {
			break
		}
		// Tarjan emits a dependency component before its readers.
		component := components[0]
		hasRequirement := slices.ContainsFunc(component, func(index int) bool {
			return s.checks[index].class == "required" && s.checks[index].err != nil
		})
		refuses := slices.ContainsFunc(component, func(index int) bool { return s.checks[index].err != nil })
		for _, index := range component {
			check := &s.checks[index]
			check.state = judgmentAccepted
			switch {
			case hasRequirement && check.class != "required":
				check.state = judgmentOpen
			case check.err != nil:
				check.state = judgmentRefused
			case refuses:
				check.state = judgmentOpen
			}
		}
		for _, index := range component {
			s.refresh(s.checks[index].name)
		}
	}
}

func (s *settingJudgments) unresolvedComponents() [][]int {
	indices := make([]int, len(s.checks))
	low := make([]int, len(s.checks))
	onStack := make([]bool, len(s.checks))
	for index := range indices {
		indices[index] = -1
	}
	var stack []int
	var components [][]int
	next := 0
	var visit func(int)
	visit = func(index int) {
		indices[index], low[index] = next, next
		next++
		stack = append(stack, index)
		onStack[index] = true
		edge := func(dependency int) {
			if s.checks[dependency].state != judgmentPending {
				return
			}
			if indices[dependency] < 0 {
				visit(dependency)
				low[index] = min(low[index], low[dependency])
			} else if onStack[dependency] {
				low[index] = min(low[index], indices[dependency])
			}
		}
		for _, name := range s.checks[index].dependencies {
			if name == s.checks[index].name || s.state(name) != judgmentPending {
				continue
			}
			for _, dependency := range s.byName[name] {
				edge(dependency)
			}
		}
		// A group's missing members share its internal permission, never its exported acceptance.
		for _, sibling := range s.byGroup[s.checks[index].group] {
			edge(sibling)
		}
		if low[index] != indices[index] {
			return
		}
		var component []int
		for {
			member := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[member] = false
			component = append(component, member)
			if member == index {
				break
			}
		}
		components = append(components, component)
	}
	for index := range s.checks {
		if s.checks[index].state == judgmentPending && indices[index] < 0 {
			visit(index)
		}
	}
	return components
}
