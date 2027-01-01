package main

import (
	"cmp"
	"flag"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

var natsKVOpensOnly = flag.Bool("nats-kv-opens-only", false,
	"nats-kv fallback: make a row at each call that opens a key-value bucket, and hold every key-value read, write and watch as not resolved")

const natsKVHeldReason = "held as not resolved: with --nats-kv-opens-only only the calls that open a bucket are lines, not the reads, writes and watches of its keys"

func natsHoldKeyValueUse(r *row) {
	for i, v := range r.Via {
		if v.Medium != "nats-kv" || v.Store == "" {
			continue
		}
		held := fmt.Sprintf("the trace names bucket %q, which is %s", v.Store, natsKVHeldReason)
		r.Via[i].Open = strings.Join(natsUnique([]string{held, v.Open}), "; ")
		r.Via[i].Store = ""
	}
	r.To = openEnd{natsKVHeldReason}
}

func natsBucketOpenRole(f *types.Func) string {
	switch name := f.Name(); {
	case strings.HasPrefix(name, "Update"):
		return "update"
	case name == "KeyValue" || name == "OpenKeyValue" || name == "OpenKeyValueWaiting":
		return "read"
	}
	return "create"
}

func (w *world) natsBucketOpenRows(call ssa.CallInstruction) []row {
	if !*natsKVOpensOnly {
		return nil
	}
	c := call.Common()
	f, args := callTarget(c)
	if f == nil || !natsMakesBucket(f) {
		return nil
	}
	at, ok := w.callSite(call)
	if !ok {
		return nil
	}
	var bucket ssa.Value
	if i := natsConfigArg(args); i >= 0 {
		bucket = args[i]
	} else if i := natsStringArg(args, 0); i >= 0 {
		bucket = args[i]
	}
	inBus := natsSharedBus(call.Parent())
	t := w.natsTracer()
	api, role := f.FullName(), natsBucketOpenRole(f)
	var vias []via
	var buckets, why []string
	t.natsOpenByCaller(call.Parent(), bucket, 0, func(fr *frame, site token.Pos, named ssa.Value, unsplit string) {
		t.budget, t.active = natsTraceBudget, map[natsVisit]bool{}
		h := natsHandle{f: f, args: args, frame: fr, pos: c.Pos()}
		names, reasons := t.handleNames(h, "Bucket", 0)
		why = append(why, reasons...)
		opener := site
		if !opener.IsValid() {
			opener = c.Pos()
		}
		fixed, isFixed := natsFixedBucket(named, opener)
		notFixed := unsplit
		if notFixed == "" && !isFixed {
			notFixed = "the call that names it" + w.natsAt(opener) + " passes neither a string constant nor a config literal with a constant Bucket"
		}
		inBusCode := natsSharedBus(cmp.Or(w.natsFunctionAt(opener), call.Parent()))
		for _, n := range names {
			drawn := notFixed == "" && n.name == fixed
			if inBus && (!drawn || !inBusCode) {
				continue
			}
			how := fmt.Sprintf("opens the bucket: %s; bucket %q%s%s", api, n.name, w.natsAt(n.pos), natsValueHow(n.how))
			if site.IsValid() {
				how += "; named by the call" + w.natsAt(site)
			}
			if !drawn {
				held := cmp.Or(notFixed, fmt.Sprintf("the call that names it%s passes the constant %q", w.natsAt(opener), fixed))
				vias = append(vias, via{Medium: "nats-kv", Role: role, How: how, Open: fmt.Sprintf("bucket %q is not drawn: %s", n.name, held)})
				continue
			}
			vias = append(vias, via{Medium: "nats-kv", Store: n.name, Role: role, How: how, Opened: w.natsOpenerAt(opener)})
			buckets = append(buckets, n.name)
		}
	})
	if inBus && len(vias) == 0 {
		return nil
	}
	if why = natsUnique(why); len(why) > 0 && !inBus {
		vias = append(vias, via{Medium: "nats-kv", Role: role, How: "opens the bucket: " + api + w.natsAt(c.Pos()), Open: strings.Join(why, "; ")})
	}
	buckets = natsUniqueSorted(buckets)
	r := row{Kind: "nats", Name: strings.Join(buckets, ", "), From: []end{at}, Join: join{"call", api}, Via: natsMergeVias(vias),
		To: openEnd{"opens the bucket: the line runs from each program that runs this call and the code that names the bucket (via.opened) to the bucket its via names"}}
	if len(buckets) == 0 {
		r.Name, r.Call = "(runtime bucket)", f.Name()
		var open []string
		for _, v := range r.Via {
			open = append(open, v.Open)
		}
		r.To = openEnd{cmp.Or(natsFirst(open), "the call names no bucket the trace can resolve")}
	}
	return []row{r}
}

func (t *natsTracer) natsOpenByCaller(fn *ssa.Function, v ssa.Value, depth int, build func(fr *frame, site token.Pos, named ssa.Value, unsplit string)) {
	if v == nil || fn == nil {
		build(nil, token.NoPos, v, "")
		return
	}
	bind := func(outer *frame, at, site token.Pos, named ssa.Value, unsplit string, params map[ssa.Value]binding) {
		fr := t.frameFrom(outer)
		fr.natsSite = at
		maps.Copy(fr.params, params)
		if !site.IsValid() && unsplit == "" {
			site = at
		}
		build(fr, site, named, unsplit)
	}
	above := fmt.Sprintf("the bucket comes from more than %d calls above the open call", natsCallerDepth)
	switch p := peel(v).(type) {
	case *ssa.FreeVar:
		i := slices.Index(fn.FreeVars, p)
		made := natsClosureSites(fn)
		switch {
		case i < 0 || len(made) == 0:
			build(nil, token.NoPos, nil, fmt.Sprintf("%s captures the bucket, and the trace finds no making of it that binds it", fn.String()))
			return
		case depth >= natsCallerDepth:
			build(nil, token.NoPos, nil, above)
			return
		}
		for _, mc := range made {
			t.natsOpenByCaller(mc.Parent(), mc.Bindings[i], depth+1, func(outer *frame, site token.Pos, named ssa.Value, unsplit string) {
				params := map[ssa.Value]binding{}
				for j, value := range mc.Bindings {
					params[fn.FreeVars[j]] = binding{value, outer}
				}
				bind(outer, mc.Pos(), site, named, unsplit, params)
			})
		}
	case *ssa.Parameter:
		i := slices.Index(fn.Params, p)
		if i < 0 {
			build(nil, token.NoPos, v, "")
			return
		}
		if depth >= natsCallerDepth {
			build(nil, token.NoPos, nil, above)
			return
		}
		if why := t.w.natsCallersHidden(fn); why != "" {
			build(nil, token.NoPos, nil, why)
			return
		}
		sites := t.w.natsCallSites(fn)
		if len(sites) == 0 || len(sites) > natsCallerLimit {
			build(nil, token.NoPos, nil, fmt.Sprintf("%s has %d calls in the analyzed code", fn.String(), len(sites)))
			return
		}
		for _, call := range sites {
			if i >= len(call.args) {
				build(nil, token.NoPos, nil, fmt.Sprintf("a call of %s%s passes no argument for %s", fn.String(), t.w.natsAt(call.site.Pos()), p.Name()))
				continue
			}
			t.natsOpenByCaller(call.site.Parent(), call.args[i], depth+1, func(outer *frame, site token.Pos, named ssa.Value, unsplit string) {
				params := map[ssa.Value]binding{}
				for j, arg := range call.args {
					if j < len(fn.Params) {
						params[fn.Params[j]] = binding{arg, outer}
					}
				}
				bind(outer, call.site.Pos(), site, named, unsplit, params)
			})
		}
	default:
		build(nil, token.NoPos, v, "")
	}
}

func natsFixedBucket(v ssa.Value, at token.Pos) (string, bool) {
	if v == nil {
		return "", false
	}
	if bucket, ok := natsConstString(v); ok {
		return bucket, true
	}
	v = peel(v)
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		v = peel(load.X)
	}
	alloc, ok := v.(*ssa.Alloc)
	if !ok {
		return "", false
	}
	field := natsFieldIndex(alloc.Type(), "Bucket")
	if field < 0 {
		return "", false
	}
	var bucket string
	writes := 0
	for _, ref := range natsReferrers(alloc) {
		switch r := ref.(type) {
		case *ssa.FieldAddr:
			if r.Field != field {
				continue
			}
			for _, use := range natsReferrers(r) {
				switch u := use.(type) {
				case *ssa.Store:
					name, ok := natsConstString(u.Val)
					if u.Addr != ssa.Value(r) || !ok {
						return "", false
					}
					bucket, writes = name, writes+1
				case *ssa.UnOp:
					if u.Op != token.MUL {
						return "", false
					}
				case *ssa.DebugRef:
				default:
					return "", false
				}
			}
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return "", false
			}
		case *ssa.DebugRef:
		case ssa.CallInstruction:
			if r.Pos() != at {
				return "", false
			}
		default:
			return "", false
		}
	}
	return bucket, writes == 1
}

func natsConstString(v ssa.Value) (string, bool) {
	k, ok := peel(v).(*ssa.Const)
	if !ok || k.Value == nil || k.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(k.Value), true
}
