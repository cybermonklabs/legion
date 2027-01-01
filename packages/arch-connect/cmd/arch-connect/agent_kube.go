package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const (
	typedPrefix = "k8s.io/client-go/kubernetes/typed/"
	dynamicPkg  = "k8s.io/client-go/dynamic"
	restPkg     = "k8s.io/client-go/rest"
	metav1Pkg   = "k8s.io/apimachinery/pkg/apis/meta/v1"
	schemaPkg   = "k8s.io/apimachinery/pkg/runtime/schema"
	apiServer   = "the Kubernetes API server, which no loaded module serves"
)

var kubeVerbs = map[string]string{
	"Create": "create", "Update": "update", "UpdateStatus": "update", "Patch": "update", "Apply": "update", "ApplyStatus": "update",
	"UpdateScale": "update", "UpdateEphemeralContainers": "update", "UpdateResize": "update", "Bind": "create", "Evict": "delete",
	"Delete": "delete", "DeleteCollection": "delete", "Get": "read", "List": "read", "GetScale": "read", "Watch": "watch",
}

var restVerbs = map[string]string{"Get": "read", "Post": "create", "Put": "update", "Patch": "update", "Delete": "delete"}

var restSends = []string{"Do", "DoRaw", "Stream", "Watch", "WatchList"}

var agentExecSends = []string{"Stream", "StreamWithContext"}

type kubeTarget struct {
	gv, kind, resource, sub string
	namespace               []phrase
	namespaced              bool
	role                    string
	how                     []string
	open                    string
	builder                 string
}

func agentStartedWords(name string) string { return "started by the REST client's " + name + "()" }

func (t kubeTarget) name() string {
	if t.gv == "" {
		return ""
	}
	switch {
	case t.sub != "":
		if t.resource == "" {
			return ""
		}
		return t.gv + " subresource:" + t.resource + "/" + t.sub
	case t.kind != "":
		return t.gv + " " + t.kind
	case t.resource != "":
		return t.gv + " resource:" + t.resource
	}
	return ""
}

func namedOf(t types.Type) *types.Named {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	n, _ := types.Unalias(t).(*types.Named)
	return n
}

func namedPkg(t types.Type) string {
	if n := namedOf(t); n != nil && n.Obj().Pkg() != nil {
		return n.Obj().Pkg().Path()
	}
	return ""
}

func apiGroupVersion(pkg *types.Package, fset *token.FileSet) string {
	group := ""
	if c, ok := pkg.Scope().Lookup("GroupName").(*types.Const); ok && c.Val().Kind() == constant.String {
		group = constant.StringVal(c.Val())
	} else {
		group = groupNameInSource(pkg, fset)
	}
	version := path.Base(pkg.Path())
	if group == "" {
		return version
	}
	return group + "/" + version
}

func typedKind(t types.Type, fset *token.FileSet) (gv, kind string) {
	for _, method := range []string{"Get", "Create", "Update"} {
		obj, _, _ := types.LookupFieldOrMethod(t, true, nil, method)
		f, ok := obj.(*types.Func)
		if !ok {
			continue
		}
		sig := f.Type().(*types.Signature)
		if sig.Results().Len() == 0 {
			continue
		}
		n := namedOf(sig.Results().At(0).Type())
		if n == nil || n.Obj().Pkg() == nil || !strings.HasPrefix(n.Obj().Pkg().Path(), "k8s.io/api/") {
			continue
		}
		return apiGroupVersion(n.Obj().Pkg(), fset), n.Obj().Name()
	}
	return "", ""
}

func typedGroupVersion(t types.Type, fset *token.FileSet) string {
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "RESTClient")
	if obj == nil {
		return ""
	}
	set := types.NewMethodSet(t)
	for i := range set.Len() {
		f, ok := set.At(i).Obj().(*types.Func)
		if !ok {
			continue
		}
		sig := f.Type().(*types.Signature)
		if sig.Results().Len() != 1 {
			continue
		}
		if gv, _ := typedKind(sig.Results().At(0).Type(), fset); gv != "" {
			return gv
		}
	}
	return ""
}

type kubeIndex struct {
	kinds     map[*ssa.Global][]string
	resources map[string]agentTypedResource
}

var kubeIndexes = map[*world]*kubeIndex{}

func (w *world) kubeIndex() *kubeIndex {
	if k, ok := kubeIndexes[w]; ok {
		return k
	}
	k := &kubeIndex{kinds: map[*ssa.Global][]string{}}
	kubeIndexes[w] = k
	for _, fn := range w.agentIndex().funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				fa, ok := ins.(*ssa.FieldAddr)
				if !ok {
					continue
				}
				n := namedOf(fa.X.Type())
				if n == nil || namedPkg(fa.X.Type()) != metav1Pkg || (n.Obj().Name() != "TypeMeta" && n.Obj().Name() != "OwnerReference") {
					continue
				}
				if fieldIndex(fa.X.Type(), "APIVersion") != fa.Field {
					continue
				}
				var global *ssa.Global
				for _, use := range referrers(fa) {
					if st, ok := use.(*ssa.Store); ok && st.Addr == fa {
						global = gvrGlobalOfVersion(st.Val)
					}
				}
				if global == nil {
					continue
				}
				kindField := fieldIndex(fa.X.Type(), "Kind")
				for _, ref := range referrers(fa.X) {
					sibling, ok := ref.(*ssa.FieldAddr)
					if !ok || sibling.Field != kindField {
						continue
					}
					for _, use := range referrers(sibling) {
						st, ok := use.(*ssa.Store)
						if !ok || st.Addr != sibling {
							continue
						}
						if c, ok := st.Val.(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.String {
							if kind := constant.StringVal(c.Value); !slices.Contains(k.kinds[global], kind) {
								k.kinds[global] = append(k.kinds[global], kind)
							}
						}
					}
				}
			}
		}
	}
	for g := range k.kinds {
		slices.Sort(k.kinds[g])
	}
	return k
}

func gvrGlobalOfVersion(v ssa.Value) *ssa.Global {
	call, ok := peel(v).(*ssa.Call)
	if !ok || call.Common().StaticCallee() == nil || call.Common().StaticCallee().Name() != "String" || len(call.Common().Args) != 1 {
		return nil
	}
	inner, ok := peel(call.Common().Args[0]).(*ssa.Call)
	if !ok || inner.Common().StaticCallee() == nil || inner.Common().StaticCallee().Name() != "GroupVersion" || len(inner.Common().Args) != 1 {
		return nil
	}
	return loadedGlobal(inner.Common().Args[0])
}

func loadedGlobal(v ssa.Value) *ssa.Global {
	switch v := peel(v).(type) {
	case *ssa.UnOp:
		if v.Op == token.MUL {
			g, _ := v.X.(*ssa.Global)
			return g
		}
	case *ssa.Global:
		return v
	}
	return nil
}

func isGVR(t types.Type) bool {
	n := namedOf(t)
	return n != nil && namedPkg(t) == schemaPkg && n.Obj().Name() == "GroupVersionResource"
}

func (r *reader) gvrFields(b vb) (group, version, resource []phrase) {
	read := func(name string) []phrase {
		var out []phrase
		v := peel(b.v)
		if x, ok := b.e.lookup(v); ok {
			v, b = peel(x.v), x
		}
		var values []vb
		switch v := v.(type) {
		case *ssa.UnOp:
			if v.Op == token.MUL {
				values, _, _ = r.fieldSources(vb{v.X, b.e}, fieldIndex(v.X.Type(), name), true)
			}
		case *ssa.Global:
			values, _, _ = r.fieldSources(vb{v, b.e}, fieldIndex(v.Type(), name), true)
		default:
			values, _, _ = r.fieldSources(vb{v, b.e}, fieldIndex(v.Type(), name), false)
		}
		for _, x := range values {
			out = append(out, r.str(x)...)
		}
		return dedupe(out)
	}
	return read("Group"), read("Version"), read("Resource")
}

func (r *reader) gvrTargets(b vb, consumed *[]*hole) []kubeTarget {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.gvrTargets(x, consumed)
	}
	if p, ok := v.(*ssa.Parameter); ok && p.Parent() == r.root {
		*consumed = append(*consumed, &hole{what: "parameter " + p.Name(), param: p})
		return []kubeTarget{{open: "the resource is parameter " + p.Name() + " of " + shortFunc(p.Parent())}}
	}
	if g := loadedGlobal(v); g != nil {
		return []kubeTarget{r.gvrTarget(vb{v, b.e}, g)}
	}
	switch v.(type) {
	case *ssa.Alloc, *ssa.Call, *ssa.Phi, *ssa.Extract, *ssa.FreeVar, *ssa.Field:
		if _, isLoad := v.(*ssa.Call); !isLoad {
			if _, isUnOp := v.(*ssa.UnOp); !isUnOp && v.Type() != nil && isGVR(v.Type()) {
				return []kubeTarget{r.gvrTarget(vb{v, b.e}, nil)}
			}
		}
	}
	if u, ok := v.(*ssa.UnOp); ok && u.Op == token.MUL {
		if _, isAlloc := u.X.(*ssa.Alloc); isAlloc {
			return []kubeTarget{r.gvrTarget(vb{v, b.e}, nil)}
		}
	}
	leave, ok := r.enter(vb{v, b.e})
	if !ok {
		return []kubeTarget{{open: "the resource value depends on itself, or is past the reading budget"}}
	}
	defer leave()
	from, why, ok := r.flow(vb{v, b.e})
	if !ok || len(from) == 0 {
		if why == "" {
			why = fmt.Sprintf("a run-time %s", strings.TrimPrefix(fmt.Sprintf("%T", v), "*ssa."))
		}
		return []kubeTarget{{open: "the resource is " + why}}
	}
	var out []kubeTarget
	for _, f := range from {
		out = append(out, r.gvrTargets(f, consumed)...)
	}
	return out
}

func (r *reader) gvrTarget(b vb, g *ssa.Global) kubeTarget {
	groups, versions, resources := r.gvrFields(b)
	t := kubeTarget{}
	one := func(ps []phrase) (string, bool) {
		if len(ps) != 1 {
			return "", false
		}
		return ps[0].constant()
	}
	group, gok := one(groups)
	version, vok := one(versions)
	resource, rok := one(resources)
	if !gok || !vok || !rok || version == "" || resource == "" {
		t.open = "the GroupVersionResource's fields are run-time values"
		return t
	}
	t.gv = version
	if group != "" {
		t.gv = group + "/" + version
	}
	t.resource = resource
	where := "a GroupVersionResource value"
	if g != nil {
		where = "package variable " + g.Name()
		if kinds := r.w.kubeIndex().kinds[g]; len(kinds) == 1 {
			t.kind = kinds[0]
			t.how = append(t.how, fmt.Sprintf("kind %s from the TypeMeta or OwnerReference whose APIVersion is %s.GroupVersion().String()", kinds[0], g.Name()))
		}
	}
	if t.kind == "" {
		if tr, ok := r.w.agentTypedResources()[t.gv+" "+resource]; ok {
			t.kind = tr.kind
			t.how = append(t.how, fmt.Sprintf("kind %s from the typed client that serves %s %s (%s)", tr.kind, t.gv, resource, tr.where))
		}
	}
	if t.kind == "" {
		t.how = append(t.how, "the code names only the resource: no TypeMeta, OwnerReference or typed client of the build gives a kind for "+where)
	}
	t.how = append([]string{fmt.Sprintf("resource %s %s from %s", t.gv, resource, where)}, t.how...)
	return t
}

type kubeCall struct {
	api   string
	verb  string
	role  string
	recv  ssa.Value
	typed types.Type
	rest  bool
	exec  bool
}

func kubeCallOf(call ssa.CallInstruction) (kubeCall, bool) {
	c := call.Common()
	var recvType types.Type
	var recv ssa.Value
	var name string
	switch {
	case c.IsInvoke():
		recvType, recv, name = c.Value.Type(), c.Value, c.Method.Name()
	case c.StaticCallee() != nil && c.StaticCallee().Signature.Recv() != nil && len(c.Args) > 0:
		recvType, recv, name = c.StaticCallee().Signature.Recv().Type(), c.Args[0], c.StaticCallee().Name()
	default:
		return kubeCall{}, false
	}
	pkg := namedPkg(recvType)
	n := namedOf(recvType)
	switch {
	case strings.HasPrefix(pkg, typedPrefix):
		if role, ok := kubeVerbs[name]; ok {
			return kubeCall{api: "the typed client " + path.Base(path.Dir(pkg)) + "/" + path.Base(pkg) + "." + n.Obj().Name(), verb: name, role: role, recv: recv, typed: recvType}, true
		}
	case pkg == dynamicPkg && (n.Obj().Name() == "ResourceInterface" || n.Obj().Name() == "NamespaceableResourceInterface"):
		if role, ok := kubeVerbs[name]; ok {
			return kubeCall{api: "the dynamic client dynamic." + n.Obj().Name(), verb: name, role: role, recv: recv}, true
		}
	case pkg == restPkg && (n.Obj().Name() == "Request" || n.Obj().Name() == "ResponseWrapper") && slices.Contains(restSends, name):
		api := "a REST request (rest.Request)"
		if n.Obj().Name() == "ResponseWrapper" {
			api = "a REST response wrapper (rest.ResponseWrapper)"
		}
		return kubeCall{api: api, verb: name, recv: recv, rest: true}, true
	case pkg == agentRemotePkg && slices.Contains(agentExecSends, name):
		return kubeCall{api: agentExecAPI, verb: name, role: "call", recv: recv, exec: true}, true
	}
	return kubeCall{}, false
}

func forwarding(call ssa.CallInstruction, verb string) bool {
	fn := call.Parent()
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	return fn.Signature.Recv() != nil && fn.Name() == verb && !strings.HasPrefix(namedPkg(fn.Signature.Recv().Type()), "k8s.io/")
}

func (r *reader) clientTargets(b vb, consumed *[]*hole, depth int) []kubeTarget {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.clientTargets(x, consumed, depth)
	}
	if p, ok := v.(*ssa.Parameter); ok && p.Parent() == r.root {
		*consumed = append(*consumed, &hole{what: "parameter " + p.Name(), param: p})
		return []kubeTarget{{open: "the client is parameter " + p.Name() + " of " + shortFunc(p.Parent())}}
	}
	if depth > 24 {
		return []kubeTarget{{open: "the client comes from too far away"}}
	}
	if call, ok := v.(*ssa.Call); ok {
		c := call.Common()
		var name string
		var recvType types.Type
		var recv ssa.Value
		args := c.Args
		switch {
		case c.IsInvoke():
			name, recvType, recv = c.Method.Name(), c.Value.Type(), c.Value
		case c.StaticCallee() != nil && c.StaticCallee().Signature.Recv() != nil && len(args) > 0:
			name, recvType, recv, args = c.StaticCallee().Name(), c.StaticCallee().Signature.Recv().Type(), args[0], args[1:]
		}
		pkg := namedPkg(recvType)
		switch {
		case strings.HasPrefix(pkg, typedPrefix) && namedPkg(call.Type()) == pkg:
			t := kubeTarget{how: []string{"scoped by " + name + "()"}}
			if len(args) == 1 && isString(args[0].Type()) {
				t.namespaced = true
				t.namespace = r.namespaceOf(vb{args[0], b.e}, consumed)
				t.how = []string{"namespace from the argument of " + name + "()"}
			} else {
				t.how = []string{name + "() takes no namespace: the kind is cluster-scoped"}
			}
			return []kubeTarget{t}
		case pkg == dynamicPkg && name == "Namespace" && len(args) == 1:
			ns := r.namespaceOf(vb{args[0], b.e}, consumed)
			var out []kubeTarget
			for _, t := range r.clientTargets(vb{recv, b.e}, consumed, depth+1) {
				t.namespaced, t.namespace = true, ns
				t.how = append(t.how, "namespace from the argument of Namespace()")
				out = append(out, t)
			}
			return out
		case pkg == dynamicPkg && name == "Resource" && len(args) == 1:
			return r.gvrTargets(vb{args[0], b.e}, consumed)
		}
	}
	leave, ok := r.enter(vb{v, b.e})
	if !ok {
		return []kubeTarget{{open: "the client value depends on itself, or is past the reading budget"}}
	}
	defer leave()
	from, why, ok := r.flow(vb{v, b.e})
	if !ok || len(from) == 0 {
		if why == "" {
			why = fmt.Sprintf("a run-time %s", strings.TrimPrefix(fmt.Sprintf("%T", v), "*ssa."))
		}
		return []kubeTarget{{open: "the client is " + why}}
	}
	var out []kubeTarget
	for _, f := range from {
		out = append(out, r.clientTargets(f, consumed, depth+1)...)
	}
	return out
}

func (r *reader) namespaceOf(b vb, consumed *[]*hole) []phrase {
	ps := r.str(b)
	for _, p := range ps {
		*consumed = append(*consumed, p.holes()...)
	}
	return ps
}

func (r *reader) restTargets(b vb, consumed *[]*hole, depth int) []kubeTarget {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.restTargets(x, consumed, depth)
	}
	if p, ok := v.(*ssa.Parameter); ok && p.Parent() == r.root {
		*consumed = append(*consumed, &hole{what: "parameter " + p.Name(), param: p})
		return []kubeTarget{{open: "the request is parameter " + p.Name() + " of " + shortFunc(p.Parent())}}
	}
	if depth > 40 {
		return []kubeTarget{{open: "the request is built too far away"}}
	}
	if call, ok := v.(*ssa.Call); ok {
		c := call.Common()
		var name string
		var recvType types.Type
		var recv ssa.Value
		args := c.Args
		switch {
		case c.IsInvoke():
			name, recvType, recv = c.Method.Name(), c.Value.Type(), c.Value
		case c.StaticCallee() != nil && c.StaticCallee().Signature.Recv() != nil && len(args) > 0:
			name, recvType, recv, args = c.StaticCallee().Name(), c.StaticCallee().Signature.Recv().Type(), args[0], args[1:]
		}
		n := namedOf(recvType)
		if n != nil && strings.HasPrefix(namedPkg(recvType), typedPrefix) && agentBuildsRequest(call.Type()) {
			return r.agentTypedRequestTargets(vb{recv, b.e}, recvType, name, consumed, depth)
		}
		switch {
		case n != nil && namedPkg(recvType) == restPkg && n.Obj().Name() == "Request":
			inner := r.restTargets(vb{recv, b.e}, consumed, depth+1)
			for i := range inner {
				t := &inner[i]
				switch name {
				case "Namespace":
					if len(args) == 1 {
						t.namespaced, t.namespace = true, r.namespaceOf(vb{args[0], b.e}, consumed)
					}
				case "Resource":
					if len(args) == 1 {
						t.setResource(r, vb{args[0], b.e})
					}
				case "SubResource":
					if len(args) == 1 {
						for _, ws := range r.list(vb{args[0], b.e}) {
							var parts []string
							for _, e := range ws {
								if e.spread == nil {
									if s, ok := e.word.constant(); ok {
										parts = append(parts, s)
									}
								}
							}
							t.sub = strings.Join(parts, "/")
						}
					}
				}
			}
			return inner
		case n != nil && (namedPkg(recvType) == restPkg && (n.Obj().Name() == "Interface" || n.Obj().Name() == "RESTClient")):
			role, ok := restVerbs[name]
			if !ok && name == "Verb" && len(args) == 1 {
				if ps := r.str(vb{args[0], b.e}); len(ps) == 1 {
					if s, ok := ps[0].constant(); ok {
						role = restVerbs[strings.ToUpper(s[:1])+strings.ToLower(s[1:])]
					}
				}
			}
			if role == "" {
				return []kubeTarget{{open: "the request's method " + name + " is not one the lane reads"}}
			}
			t := kubeTarget{role: role, how: []string{agentStartedWords(name)}, builder: name}
			if gv, how := r.restGroupVersion(vb{recv, b.e}, depth+1); gv != "" {
				t.gv = gv
				t.how = append(t.how, how)
			}
			return []kubeTarget{t}
		}
	}
	leave, ok := r.enter(vb{v, b.e})
	if !ok {
		return []kubeTarget{{open: "the request depends on itself, or is past the reading budget"}}
	}
	defer leave()
	from, why, ok := r.flow(vb{v, b.e})
	if !ok || len(from) == 0 {
		if why == "" {
			why = fmt.Sprintf("a run-time %s", strings.TrimPrefix(fmt.Sprintf("%T", v), "*ssa."))
		}
		return []kubeTarget{{open: "the request is " + why}}
	}
	var out []kubeTarget
	for _, f := range from {
		out = append(out, r.restTargets(f, consumed, depth+1)...)
	}
	return out
}

func (t *kubeTarget) setResource(r *reader, b vb) {
	v := peel(b.v)
	if u, ok := v.(*ssa.UnOp); ok && u.Op == token.MUL {
		if fa, ok := u.X.(*ssa.FieldAddr); ok {
			if g, ok := fa.X.(*ssa.Global); ok && isGVR(g.Type()) {
				gt := r.gvrTarget(vb{g, nil}, g)
				gt.role, gt.namespaced, gt.namespace, gt.sub = t.role, t.namespaced, t.namespace, t.sub
				gt.how = append(slices.Clone(t.how), gt.how...)
				if t.gv != "" && gt.gv != "" && t.gv != gt.gv {
					gt.how = append(gt.how, "the client's group/version "+t.gv+" differs")
				}
				*t = gt
				return
			}
		}
	}
	ps := r.str(b)
	if len(ps) == 1 {
		if s, ok := ps[0].constant(); ok {
			t.resource = s
			if tr, ok := r.w.agentTypedResources()[t.gv+" "+s]; ok && t.gv != "" {
				t.kind = tr.kind
				t.how = append(t.how, fmt.Sprintf("resource %s, kind %s from the typed client that serves %s %s (%s)", s, tr.kind, t.gv, s, tr.where))
			} else {
				t.how = append(t.how, "the code names only the resource "+s)
			}
			return
		}
	}
	t.open = "the request's resource is a run-time value"
}

func (r *reader) restGroupVersion(b vb, depth int) (string, string) {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.restGroupVersion(x, depth)
	}
	if depth > 40 {
		return "", ""
	}
	if call, ok := v.(*ssa.Call); ok {
		c := call.Common()
		if c.IsInvoke() && c.Method.Name() == "RESTClient" && strings.HasPrefix(namedPkg(c.Value.Type()), typedPrefix) {
			return typedGroupVersion(c.Value.Type(), r.w.fset), agentTypedClientWords
		}
		if callee := c.StaticCallee(); callee != nil && callee.Name() == "RESTClient" && callee.Signature.Recv() != nil && strings.HasPrefix(namedPkg(callee.Signature.Recv().Type()), typedPrefix) {
			return typedGroupVersion(callee.Signature.Recv().Type(), r.w.fset), agentTypedClientWords
		}
	}
	if call := agentCallOf(v); call != nil {
		if callee := call.Common().StaticCallee(); callee != nil && callee.Pkg != nil && callee.Pkg.Pkg.Path() == restPkg && callee.Name() == "RESTClientFor" && len(call.Common().Args) == 1 {
			return r.agentConfigGroupVersion(vb{call.Common().Args[0], b.e})
		}
	}
	leave, ok := r.enter(vb{v, b.e})
	if !ok {
		return "", ""
	}
	defer leave()
	from, _, ok := r.flow(vb{v, b.e})
	if !ok {
		return "", ""
	}
	for _, f := range from {
		if gv, how := r.restGroupVersion(f, depth+1); gv != "" {
			return gv, how
		}
	}
	return "", ""
}

const agentTypedClientWords = "group/version from the typed client whose RESTClient() it is"

func (r *reader) agentConfigGroupVersion(config vb) (string, string) {
	for _, ref := range referrers(config.v) {
		content, ok := ref.(*ssa.FieldAddr)
		if !ok {
			continue
		}
		for _, ref := range referrers(content) {
			field, ok := ref.(*ssa.FieldAddr)
			if !ok {
				continue
			}
			for _, use := range referrers(field) {
				st, ok := use.(*ssa.Store)
				if !ok || st.Addr != field {
					continue
				}
				lit, ok := peel(st.Val).(*ssa.Alloc)
				if !ok {
					continue
				}
				group, gfrom := r.agentLitString(lit, "Group", config.e)
				version, vfrom := r.agentLitString(lit, "Version", config.e)
				if version == "" {
					continue
				}
				gv := strings.TrimPrefix(group+"/"+version, "/")
				how := fmt.Sprintf("group/version %s from the GroupVersion of the rest.Config that rest.RESTClientFor makes the client from, set at %s", gv, r.agentWhere(st.Parent(), st.Pos()))
				if gfrom != "" && gfrom == vfrom {
					how += " from the Group and Version of package variable " + gfrom
				}
				return gv, how
			}
		}
	}
	return "", ""
}

func agentFieldName(fa *ssa.FieldAddr) string {
	if _, field := structField(fa.X.Type(), fa.Field, true); field != nil {
		return field.Name()
	}
	return ""
}

func (r *reader) agentLitString(lit *ssa.Alloc, name string, e *env) (string, string) {
	for _, ref := range referrers(lit) {
		fa, ok := ref.(*ssa.FieldAddr)
		if !ok || agentFieldName(fa) != name {
			continue
		}
		for _, use := range referrers(fa) {
			st, ok := use.(*ssa.Store)
			if !ok || st.Addr != fa {
				continue
			}
			ps := r.str(vb{st.Val, e})
			if len(ps) != 1 {
				continue
			}
			s, ok := ps[0].constant()
			if !ok {
				continue
			}
			from := ""
			if load, ok := peel(st.Val).(*ssa.UnOp); ok && load.Op == token.MUL {
				if gfa, ok := load.X.(*ssa.FieldAddr); ok {
					if g, ok := gfa.X.(*ssa.Global); ok {
						from = g.Name()
					}
				}
			}
			return s, from
		}
	}
	return "", ""
}

func kubernetesRows(worlds ...*world) []row {
	var rows []row
	for _, w := range worlds {
		ix := w.agentIndex()
		type found struct {
			at    end
			fn    *ssa.Function
			kc    kubeCall
			reads []lift[kubeTarget]
		}
		var all []found
		interest := map[*ssa.Function]bool{}
		for _, call := range w.calls {
			kc, ok := kubeCallOf(call)
			if !ok || forwarding(call, kc.verb) {
				continue
			}
			at, ok := w.callSite(call)
			if !ok {
				continue
			}
			reads := liftRead(w, call.Parent(), func(r *reader, e *env) ([]kubeTarget, []*hole) {
				var consumed []*hole
				var targets []kubeTarget
				switch {
				case kc.typed != nil:
					gv, kind := typedKind(kc.typed, w.fset)
					sub, subHow := r.agentCallSubresource(call, e, kc)
					for _, t := range r.clientTargets(vb{kc.recv, e}, &consumed, 0) {
						t.gv, t.kind, t.open = gv, kind, ""
						if kind == "" {
							t.open = "the typed client's methods name no API type"
						}
						t.how = append([]string{"kind from the type " + kc.verb + " serves"}, t.how...)
						if sub != "" {
							t.sub, t.resource = sub, w.agentResourceOf(gv, kind)
							t.how = append(t.how, subHow)
						}
						targets = append(targets, t)
					}
				case kc.exec:
					targets = r.agentExecTargets(vb{kc.recv, e}, &consumed, 0)
					for i := range targets {
						targets[i].role = "call"
					}
				case kc.rest:
					targets = r.restTargets(vb{kc.recv, e}, &consumed, 0)
					if kc.verb == "Watch" || kc.verb == "WatchList" {
						for i := range targets {
							targets[i].role = "watch"
						}
					}
				default:
					sub, subHow := r.agentCallSubresource(call, e, kc)
					for _, t := range r.clientTargets(vb{kc.recv, e}, &consumed, 0) {
						if sub != "" {
							t.sub = sub
							t.how = append(t.how, subHow)
						}
						targets = append(targets, t)
					}
				}
				dry := r.agentDryRun(call, e)
				for i := range targets {
					if targets[i].role == "" {
						targets[i].role = kc.role
					}
					targets[i].how = append(targets[i].how, dry...)
				}
				return targets, consumed
			})
			all = append(all, found{at, call.Parent(), kc, reads})
			interest[call.Parent()] = true
		}
		ix.reachBinaries(interest)
		for _, f := range all {
			var vias []via
			for _, rd := range f.reads {
				for _, t := range rd.found {
					v := via{Medium: "kubernetes", Role: t.role, Name: t.name(), Waits: true}
					if v.Role == "" {
						v.Role = "read"
					}
					how := append([]string{f.kc.api + " " + f.kc.verb}, t.how...)
					if t.namespaced {
						var spaces []string
						for _, p := range t.namespace {
							if s, ok := p.constant(); ok {
								spaces = append(spaces, s)
							} else {
								spaces = append(spaces, "")
								how = append(how, "the namespace is a run-time value ("+programHole(p)+")")
							}
						}
						slices.Sort(spaces)
						if spaces = slices.Compact(spaces); len(spaces) == 1 {
							v.Store = spaces[0]
						} else if len(spaces) > 1 {
							how = append(how, "namespaces "+strings.Join(spaces, ", "))
						}
					}
					how = append(how, rd.notes...)
					if c := chainWords(rd.chain); c != "" {
						how = append(how, strings.TrimPrefix(c, "; "))
					}
					how = append(how, runsIn(ix.binaries[f.fn]))
					v.How = strings.Join(slices.Compact(how), "; ")
					if v.Name == "" {
						v.Open = t.open
						if v.Open == "" {
							v.Open = "the kind is not a constant the code names"
						}
					}
					if !slices.Contains(vias, v) {
						vias = append(vias, v)
					}
				}
			}
			if len(vias) == 0 {
				continue
			}
			name := vias[0].Name
			for _, v := range vias {
				if v.Name != "" {
					name = v.Name
					break
				}
			}
			rows = append(rows, row{Kind: kindKubernetes, Name: name, From: []end{f.at}, To: openEnd{apiServer},
				Join: join{"call", f.kc.api + " " + f.kc.verb}, Via: vias})
		}
	}
	return rows
}

var groupNames = map[string]string{}

func groupNameInSource(pkg *types.Package, fset *token.FileSet) string {
	if g, ok := groupNames[pkg.Path()]; ok {
		return g
	}
	groupNames[pkg.Path()] = ""
	dir := ""
	for _, name := range pkg.Scope().Names() {
		if p := pkg.Scope().Lookup(name).Pos(); p.IsValid() {
			if f := fset.File(p); f != nil {
				dir = filepath.Dir(f.Name())
				break
			}
		}
	}
	if dir == "" || dir == "." {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil || file.Name.Name != pkg.Name() {
			continue
		}
		for _, d := range file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range vs.Names {
					if n.Name != "GroupName" || i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil {
							groupNames[pkg.Path()] = s
							return s
						}
					}
				}
			}
		}
	}
	return ""
}
