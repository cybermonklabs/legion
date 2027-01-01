package main

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (w *world) natsFieldWritesRetry(b binding, fields []int, value subjectShape, ok bool) (subjectShape, bool) {
	before := 1
	if ok {
		_, open := value.renderAll()
		if len(open) == 0 {
			return value, ok
		}
		before = len(open)
	}
	s := &subjectEval{evaluator: w.evaluator(), natsFieldWrites: true}
	again, ok2 := s.shape(b, fields)
	if !ok2 {
		return value, ok
	}
	names, open := again.renderAll()
	if len(names) == 0 || len(open) >= before {
		return value, ok
	}
	return again, true
}

func (s *subjectEval) natsFieldRead(x binding, field int, fields []int) (subjectShape, bool) {
	if s.natsFieldWrites {
		if written, ok := s.natsFieldWriteSet(x.value, field, fields); ok {
			return written, true
		}
	}
	return s.shape(x, append([]int{field}, fields...))
}

func (s *subjectEval) natsFieldWriteSet(x ssa.Value, field int, fields []int) (subjectShape, bool) {
	ix := s.w.natsIndex()
	key, ok := ix.fieldKey(x.Type(), field)
	if !ok || s.natsFieldActive[key] {
		return subjectShape{}, false
	}
	use := s.w.natsFieldUsesOf()[key]
	writes := ix.fields[key]
	if use == nil || use.escapes || len(writes) == 0 || len(writes) > natsUnionLimit {
		return subjectShape{}, false
	}
	if s.natsFieldActive == nil {
		s.natsFieldActive = map[natsFieldKey]bool{}
	}
	s.natsFieldActive[key] = true
	reader := s.natsReader
	s.natsReader = nil
	defer func() {
		delete(s.natsFieldActive, key)
		s.natsReader = reader
	}()
	var (
		values []subjectShape
		names  []string
		at     []string
	)
	for i, write := range writes {
		value, ok := s.shape(write.at, fields)
		if !ok {
			return subjectShape{}, false
		}
		rendered, open := value.renderAll()
		if len(open) > 0 || len(rendered) == 0 {
			return subjectShape{}, false
		}
		var these []string
		for _, n := range rendered {
			these = append(these, n.name)
		}
		slices.Sort(these)
		these = slices.Compact(these)
		if i > 0 && !slices.Equal(these, names) {
			return subjectShape{}, false
		}
		names = these
		values = append(values, value)
		at = append(at, s.w.subjectAt(write.pos))
	}
	value := values[0]
	if len(values) > 1 {
		if value, ok = natsUnion(values); !ok {
			return subjectShape{}, false
		}
	}
	value.facts = append(slices.Clone(value.facts), fmt.Sprintf(
		"field %s of %s is written at %s, and its address is used only to write or read it, so every read gives what those writes give (%s)",
		natsFieldName(key.owner.Type(), key.field), key.owner.Name(), strings.Join(natsUnique(at), ", "), strings.Join(names, ", ")))
	return value, true
}
