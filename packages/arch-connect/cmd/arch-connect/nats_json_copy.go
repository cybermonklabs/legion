package main

import (
	"fmt"
	"go/types"
	"reflect"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (t *natsTracer) natsJSONCopyWrites(at binding, boxed *ssa.MakeInterface, field int) ([]natsLeaf, []string) {
	if _, pointer := at.value.Type().Underlying().(*types.Pointer); !pointer {
		return nil, nil
	}
	var leaves []natsLeaf
	var reasons []string
	for _, ref := range natsReferrers(boxed) {
		call, ok := ref.(ssa.CallInstruction)
		if !ok || !natsJSONCall(call.Common(), "Unmarshal") || len(call.Common().Args) != 2 || call.Common().Args[1] != ssa.Value(boxed) {
			continue
		}
		src, why := natsJSONSource(call.Common().Args[0])
		j := -1
		if why == "" {
			j, why = natsJSONField(at.value.Type(), src.Type(), field)
		}
		if why != "" {
			reasons = append(reasons, fmt.Sprintf("json.Unmarshal%s fills the config, and the trace does not follow it: %s", t.w.natsAt(call.Pos()), why))
			continue
		}
		if j < 0 {
			continue
		}
		var origins []natsOrigin
		if _, pointer := src.Type().Underlying().(*types.Pointer); pointer {
			origins = t.ptrOrigins(binding{src, at.frame}, nil)
		} else {
			origins = t.valueOrigins(binding{src, at.frame}, nil)
		}
		for _, o := range origins {
			l, more := t.fieldLeaves(o, j)
			leaves = append(leaves, l...)
			reasons = append(reasons, more...)
		}
	}
	return leaves, reasons
}

func natsJSONCall(c *ssa.CallCommon, name string) bool {
	f, _ := callTarget(c)
	return f != nil && packagePath(f) == "encoding/json" && f.Name() == name && f.Type().(*types.Signature).Recv() == nil
}

func natsJSONSource(data ssa.Value) (ssa.Value, string) {
	ext, ok := data.(*ssa.Extract)
	var marshal *ssa.Call
	if ok && ext.Index == 0 {
		marshal, _ = ext.Tuple.(*ssa.Call)
	}
	if marshal == nil || !natsJSONCall(marshal.Common(), "Marshal") || len(marshal.Call.Args) != 1 {
		return nil, "its data is not the result of a json.Marshal call"
	}
	for _, ref := range natsReferrers(ext) {
		if _, debug := ref.(*ssa.DebugRef); debug {
			continue
		}
		if call, ok := ref.(ssa.CallInstruction); !ok || !natsJSONCall(call.Common(), "Unmarshal") {
			return nil, "other code also uses the data json.Marshal gives"
		}
	}
	boxed, ok := marshal.Call.Args[0].(*ssa.MakeInterface)
	if !ok {
		return nil, "the value json.Marshal encodes is already an interface"
	}
	return boxed.X, ""
}

func natsJSONField(dst, src types.Type, field int) (int, string) {
	ds, why := natsJSONStruct(dst)
	if why != "" {
		return -1, why
	}
	ss, why := natsJSONStruct(src)
	if why != "" {
		return -1, why
	}
	if field < 0 || field >= ds.NumFields() {
		return -1, fmt.Sprintf("%s has no field %d", natsTypeName(dst), field)
	}
	key, why := natsJSONKey(ds, field)
	if key == "" || why != "" {
		return -1, why
	}
	var own, from []int
	for i := range ds.NumFields() {
		if k, _ := natsJSONKey(ds, i); strings.EqualFold(k, key) {
			own = append(own, i)
		}
	}
	for i := range ss.NumFields() {
		if k, _ := natsJSONKey(ss, i); strings.EqualFold(k, key) {
			from = append(from, i)
		}
	}
	switch {
	case len(own) != 1:
		return -1, fmt.Sprintf("several fields of %s take the JSON key %q", natsTypeName(dst), key)
	case len(from) != 1:
		return -1, fmt.Sprintf("%d fields of %s give the JSON key %q", len(from), natsTypeName(src), key)
	}
	j := from[0]
	if k, why := natsJSONKey(ss, j); k != key || why != "" {
		return -1, fmt.Sprintf("field %s of %s gives the JSON key %q differently (%q%s)", ss.Field(j).Name(), natsTypeName(src), key, k, why)
	}
	if !natsJSONText(ds.Field(field).Type()) || !types.Identical(ds.Field(field).Type(), ss.Field(j).Type()) {
		return -1, fmt.Sprintf("the trace copies only string and []string fields of one type, and %s.%s is %s while %s.%s is %s",
			natsTypeName(src), ss.Field(j).Name(), ss.Field(j).Type(), natsTypeName(dst), ds.Field(field).Name(), ds.Field(field).Type())
	}
	return j, ""
}

func natsJSONStruct(t types.Type) (*types.Struct, string) {
	t = types.Unalias(t)
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return nil, fmt.Sprintf("%s is not a struct", natsTypeName(t))
	}
	methods := types.NewMethodSet(types.NewPointer(t))
	for _, name := range []string{"MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText"} {
		if methods.Lookup(nil, name) != nil {
			return nil, fmt.Sprintf("%s has a method %s", natsTypeName(t), name)
		}
	}
	for i := range st.NumFields() {
		if st.Field(i).Embedded() {
			return nil, fmt.Sprintf("%s embeds %s, whose fields JSON flattens", natsTypeName(t), st.Field(i).Name())
		}
	}
	return st, ""
}

func natsJSONKey(st *types.Struct, i int) (string, string) {
	f := st.Field(i)
	tag := reflect.StructTag(st.Tag(i)).Get("json")
	if !f.Exported() || tag == "-" {
		return "", ""
	}
	key, options, _ := strings.Cut(tag, ",")
	if key == "" {
		key = f.Name()
	}
	for option := range strings.SplitSeq(options, ",") {
		if option != "" && option != "omitempty" && option != "omitzero" {
			return key, fmt.Sprintf("the tag of %s has the option %q", f.Name(), option)
		}
	}
	return key, ""
}

func natsJSONText(t types.Type) bool {
	if s, ok := types.Unalias(t).(*types.Slice); ok {
		t = s.Elem()
	}
	return types.Identical(types.Unalias(t), types.Typ[types.String])
}
