package main

import (
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (w *world) natsRawStreamRows(call ssa.CallInstruction) []row {
	c := call.Common()
	if !c.IsInvoke() || c.Method.Name() != "RequestWithContext" || len(c.Args) != 3 || !natsRequesterSignature(c.Method) {
		return nil
	}
	var vias []via
	var names []string
	for _, n := range w.natsValues(binding{value: c.Args[1]}, "") {
		role, stream, ok := natsRawStreamSubject(n.name)
		if !ok {
			continue
		}
		names = append(names, n.name)
		v := via{Medium: "jetstream", Role: role, Defines: "stream",
			How: c.Method.FullName() + w.natsAt(c.Pos()) + ", argument 2 " + n.name + natsValueHow(n.how)}
		if stream == "" || strings.ContainsAny(stream, "*>.") {
			v.Open = "the request names no one stream: " + n.name
		} else {
			v.Store = stream
			v.Open = "the stream's subjects travel in the request body (a JSON nats.StreamConfig), which the generator does not read"
		}
		vias = append(vias, v)
	}
	if len(vias) == 0 {
		return nil
	}
	at, ok := w.callSite(call)
	if !ok {
		return nil
	}
	vias = natsMergeVias(vias)
	return []row{{Kind: "nats", Name: strings.Join(natsUniqueSorted(names), ", "), From: []end{at},
		Join: join{"call", c.Method.FullName()}, Via: vias,
		To: openEnd{"a stream definition: the parts that publish into or read this stream's subjects are rows of their own, joined through via"}}}
}

func natsRawStreamSubject(name string) (role, stream string, ok bool) {
	if s, found := strings.CutPrefix(name, "$JS.API.STREAM.CREATE."); found {
		return "create", s, true
	}
	if s, found := strings.CutPrefix(name, "$JS.API.STREAM.UPDATE."); found {
		return "update", s, true
	}
	return "", "", false
}

func natsRequesterSignature(f *types.Func) bool {
	sig, ok := f.Type().(*types.Signature)
	if !ok || sig.Params().Len() != 3 || sig.Results().Len() != 2 {
		return false
	}
	p, r := sig.Params(), sig.Results()
	if !natsNamedType(p.At(0).Type(), "context", "Context") || !types.Identical(p.At(1).Type(), types.Typ[types.String]) ||
		!types.Identical(p.At(2).Type(), types.NewSlice(types.Typ[types.Byte])) {
		return false
	}
	msg, ok := r.At(0).Type().(*types.Pointer)
	return ok && natsNamedType(msg.Elem(), natsPkg, "Msg") && types.Identical(r.At(1).Type(), types.Universe.Lookup("error").Type())
}

func natsNamedType(t types.Type, pkg, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}
