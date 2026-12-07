package claimwalk

import (
	"fmt"
	"go/constant"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

func (r *ssaValueReader) mapValue(value *ssa.MakeMap, frame *ssaReadFrame) ([]ssaAlternative, error) {
	if err := r.checkLocalMemory(value, frame.init, false); err != nil {
		return nil, err
	}
	out := oneSSAData(ssaData{typ: value.Type()})
	for _, reference := range r.program.references(value) {
		update, ok := reference.(*ssa.MapUpdate)
		if !ok || update.Map != value {
			continue
		}
		if update.Block() != value.Block() {
			return nil, fmt.Errorf("a map write outside its literal initialization block")
		}
		keys, err := r.read(update.Key, frame)
		if err != nil {
			return nil, err
		}
		values, err := r.read(update.Value, frame)
		if err != nil {
			return nil, err
		}
		var next []ssaAlternative
		for _, before := range out {
			for _, key := range keys {
				if key.data.constant == nil {
					return oneSSAData(unknownSSAData(value, "a map with an unread key")), nil
				}
				for _, element := range values {
					withKey, ok := combineSSA(before, key)
					if !ok {
						continue
					}
					combined, ok := combineSSA(withKey, element)
					if !ok {
						continue
					}
					combined.data = before.data
					combined.data.keys = append(append([]ssaData(nil), before.data.keys...), key.data)
					combined.data.elements = append(append([]ssaData(nil), before.data.elements...), element.data)
					next = append(next, combined)
				}
			}
		}
		out, err = boundedSSAAlternatives(next)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r *ssaValueReader) lookup(value *ssa.Lookup, index int, frame *ssaReadFrame) ([]ssaAlternative, error) {
	maps, err := r.read(value.X, frame)
	if err != nil {
		return nil, err
	}
	keys, err := r.read(value.Index, frame)
	if err != nil {
		return nil, err
	}
	var out []ssaAlternative
	for _, entries := range maps {
		if entries.data.reason != "" {
			return oneSSAData(unknownSSAData(value, entries.data.reason)), nil
		}
		for _, key := range keys {
			combined, ok := combineSSA(entries, key)
			if !ok {
				continue
			}
			matched := false
			for i, candidate := range entries.data.keys {
				if key.data.constant != nil && candidate.constant.ExactString() != key.data.constant.ExactString() {
					continue
				}
				matched = true
				selected := combined
				selected.data = entries.data.elements[i]
				if index == 1 {
					selected.data = constantSSAData(constant.MakeBool(true), types.Typ[types.Bool])
				}
				out = append(out, selected)
			}
			if !matched || key.data.constant == nil {
				combined.data = zeroSSAData(value.X.Type().Underlying().(*types.Map).Elem())
				if index == 1 {
					combined.data = constantSSAData(constant.MakeBool(false), types.Typ[types.Bool])
				}
				out = append(out, combined)
			}
		}
	}
	return boundedSSAAlternatives(out)
}

func (r *ssaValueReader) mapNext(next *ssa.Next, index int, frame *ssaReadFrame) ([]ssaAlternative, error) {
	rangeValue, ok := next.Iter.(*ssa.Range)
	if !ok || next.IsString {
		return oneSSAData(unknownSSAData(next, "a range outside the closed map reading")), nil
	}
	maps, err := r.read(rangeValue.X, frame)
	if err != nil {
		return nil, err
	}
	var out []ssaAlternative
	for _, entries := range maps {
		if entries.data.reason != "" {
			return oneSSAData(unknownSSAData(next, entries.data.reason)), nil
		}
		for i, element := range entries.data.elements {
			selected, ok := chooseSSA(entries, ssaChoice{value: next, frame: frame}, i)
			if !ok {
				continue
			}
			switch index {
			case 0:
				selected.data = constantSSAData(constant.MakeBool(true), types.Typ[types.Bool])
			case 1:
				selected.data = entries.data.keys[i]
			case 2:
				selected.data = element
			}
			out = append(out, selected)
		}
	}
	return boundedSSAAlternatives(out)
}
